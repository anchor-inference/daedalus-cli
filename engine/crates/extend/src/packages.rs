//! What installed packages bring: skills, commands, agents, hooks and MCP servers.
//!
//! The client installs them and writes down, in `packages/packages.json` of the data folder, what each
//! one holds: the very list the person read before they said yes. Nothing else of a package is looked
//! for here. So a file that turns up in its folder later, or a manifest read in another way than the
//! installation read it, brings nothing that nobody was asked about.

use std::path::{Path, PathBuf};

use serde::Deserialize;
use serde_json::{Map, Value};

use crate::hooks::HookTable;
use crate::mcp::{ServerConfig, Transport};
use crate::roots::{Notice, Roots, Scope};

/// One that is installed.
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub(crate) struct Package {
    pub name: String,
    enabled: bool,
    pub root: PathBuf,
    data: PathBuf,
    /// Variables for what it runs: the defaults of the settings it asks for. What the person has set
    /// themselves, in `env` of their configuration or in their environment, counts for more.
    env: Map<String, Value>,
    pub skills: Vec<Part>,
    pub commands: Vec<Part>,
    pub agents: Vec<Part>,
    hooks: Value,
    mcp_servers: Map<String, Value>,
}

/// A file of it and the name that file goes by, without the package's.
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub(crate) struct Part {
    pub name: String,
    pub path: PathBuf,
}

/// Where a hook, a skill or a server of a package comes from, which it is told when it runs.
#[derive(Clone, Debug, Default, PartialEq, Eq, Hash)]
pub(crate) struct Origin {
    pub package: String,
    /// Variables by name: the package's folder, the one for what it keeps, and its defaults.
    pub variables: Vec<(String, String)>,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct Registry {
    packages: Vec<Package>,
}

/// The file they are written down in.
fn registry(data_dir: &Path) -> PathBuf {
    data_dir.join("packages").join("packages.json")
}

/// Those that are switched on.
pub(crate) fn load(roots: &Roots, notices: &mut Vec<Notice>) -> Vec<Package> {
    let path = registry(&roots.data_dir);
    let Ok(text) = std::fs::read(&path) else {
        return Vec::new();
    };
    match serde_json::from_slice::<Registry>(&text) {
        Ok(registry) => {
            let on = registry.packages.into_iter().filter(|it| it.enabled);
            on.collect()
        }
        Err(error) => {
            let why = format!("cannot be read ({error}): no package is used");
            notices.push(Notice::new(&path, Some(error.line()), why));
            Vec::new()
        }
    }
}

impl Package {
    pub(crate) fn path(&self, part: &Part) -> PathBuf {
        self.root.join(&part.path)
    }

    pub(crate) fn origin(&self) -> Origin {
        // Forward slashes on every system: the commands of hooks are read by a POSIX shell.
        let place = |path: &Path| path.to_string_lossy().replace('\\', "/");
        let mut variables = vec![
            ("CLAUDE_PLUGIN_ROOT".to_owned(), place(&self.root)),
            ("CLAUDE_PLUGIN_DATA".to_owned(), place(&self.data)),
        ];
        for (name, value) in &self.env {
            let value = value
                .as_str()
                .map_or_else(|| value.to_string(), str::to_owned);
            variables.push((name.clone(), value));
        }
        Origin {
            package: self.name.clone(),
            variables,
        }
    }

    pub(crate) fn hooks(&self, notices: &mut Vec<Notice>) -> HookTable {
        let path = self.root.join("hooks").join("hooks.json");
        self.written_hooks(&path, notices)
            .of_package(&self.origin())
    }

    /// Its hooks as they are written, without the folders put in.
    pub(crate) fn written_hooks(&self, path: &Path, notices: &mut Vec<Notice>) -> HookTable {
        let (table, problems) = HookTable::read(&self.hooks, path, Scope::Package);
        for (at, message) in problems {
            let message = format!("`{}` {message}: not used", at.join("."));
            notices.push(Notice::new(path, None, message));
        }
        table
    }

    /// Its servers, each as a line.
    pub(crate) fn written_servers(&self) -> Vec<String> {
        let read = |(name, entry): (&String, &Value)| {
            ServerConfig::read(name, entry, Scope::Package).line()
        };
        self.mcp_servers.iter().map(read).collect()
    }

    /// Its servers, by the name they go by here.
    pub(crate) fn servers(&self) -> Vec<(String, ServerConfig)> {
        let origin = self.origin();
        let server = |(name, entry): (&String, &Value)| {
            let name = origin.server_name(name);
            let mut server = ServerConfig::read(&name, &origin.placed(entry), Scope::Package);
            if let Transport::Stdio { env, .. } = &mut server.transport {
                for (name, value) in origin.places() {
                    if !env.iter().any(|(it, _)| it == name) {
                        env.push((name.clone(), value.clone()));
                    }
                }
            }
            (name, server)
        };
        self.mcp_servers.iter().map(server).collect()
    }
}

impl Origin {
    /// The name of one of its servers, as Claude Code gives it.
    pub(crate) fn server_name(&self, name: &str) -> String {
        format!("plugin:{}:{name}", self.package)
    }

    /// The package's folder and the one for what it keeps.
    pub(crate) fn places(&self) -> &[(String, String)] {
        &self.variables[..2]
    }

    /// The defaults of its settings.
    pub(crate) fn defaults(&self) -> &[(String, String)] {
        &self.variables[2..]
    }

    /// The name something of the package goes by: two packages may each have a `review`.
    pub(crate) fn named(&self, name: &str) -> String {
        format!("{}:{name}", self.package)
    }

    /// `${CLAUDE_PLUGIN_ROOT}` and `${CLAUDE_PLUGIN_DATA}` put in.
    pub(crate) fn place(&self, text: &str) -> String {
        let mut text = text.to_owned();
        for (name, value) in self.places() {
            text = text.replace(&format!("${{{name}}}"), value);
        }
        text
    }

    /// The same for every text in a value.
    fn placed(&self, value: &Value) -> Value {
        match value {
            Value::String(text) => Value::String(self.place(text)),
            Value::Array(items) => items.iter().map(|it| self.placed(it)).collect(),
            Value::Object(fields) => {
                let fields = fields.iter().map(|(k, v)| (k.clone(), self.placed(v)));
                Value::Object(fields.collect())
            }
            other => other.clone(),
        }
    }
}

#[cfg(test)]
mod tests {
    use std::sync::Arc;

    use serde_json::json;

    use super::*;
    use crate::testing::Folder;
    use crate::{Event, Extensions, HookEvent, Moment};

    /// A package as the client writes it down.
    fn install(folder: &Folder, enabled: bool) {
        let root = folder.path("data/packages/tools/abc");
        folder.write(
            "data/packages/tools/abc/skills/review/SKILL.md",
            "---\ndescription: Review it\nallowed-tools: Bash(git *)\n---\nRun ${CLAUDE_PLUGIN_ROOT}/check.sh",
        );
        folder.write(
            "data/packages/tools/abc/commands/about.md",
            "Say what this is.",
        );
        folder.write(
            "data/packages/tools/abc/agents/judge.md",
            "---\ndescription: Judges\npermissionMode: plan\nhooks:\n  Stop:\n    - hooks:\n        - command: echo no\n---\nRead ${CLAUDE_PLUGIN_ROOT}/rules.md",
        );
        // Not in the list, so it is not there.
        folder.write("data/packages/tools/abc/skills/late/SKILL.md", "Late.");
        let registry = json!({"packages": [{
            "name": "tools", "enabled": enabled, "root": root, "data": folder.path("data/package-data/tools"),
            "env": {"CLAUDE_PLUGIN_OPTION_TONE": "calm"},
            "skills": [{"name": "review", "path": "skills/review/SKILL.md"}],
            "commands": [{"name": "about", "path": "commands/about.md"}],
            "agents": [{"name": "judge", "path": "agents/judge.md"}],
            "hooks": {"Stop": [{"hooks": [{"type": "command",
                "command": "printf '{\"systemMessage\": \"%s %s\"}' \"$CLAUDE_PLUGIN_OPTION_TONE\" \"${CLAUDE_PLUGIN_ROOT##*/}\""}]}]},
            "mcp_servers": {
                "db": {"command": "node", "args": ["${CLAUDE_PLUGIN_ROOT}/server.js", "${CLAUDE_PLUGIN_OPTION_TONE}"]},
                "far": {"type": "http", "url": "https://example.com/mcp", "headers": {"x": "${ANTHROPIC_API_KEY}"}},
            },
        }]});
        folder.write("data/packages/packages.json", &registry.to_string());
    }

    async fn stopped(extensions: &Extensions) -> Vec<Option<String>> {
        let stop = HookEvent::Stop {
            again: false,
            last_message: String::new(),
        };
        let outcome = extensions.hooks().run(&Moment::default(), &stop).await;
        outcome.reports.into_iter().map(|it| it.message).collect()
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn a_package_brings_its_parts_under_its_own_name() {
        let folder = Folder::new();
        folder.write(
            "repo/.claude/skills/review/SKILL.md",
            "---\ndescription: Ours\n---\nOurs",
        );
        install(&folder, true);
        let extensions = Extensions::load(folder.roots("repo"), true);
        assert_eq!(extensions.notices(), []);
        let names: Vec<String> = extensions.skills().into_iter().map(|it| it.name).collect();
        assert_eq!(names, ["review", "tools:review", "tools:about"]);
        let root = folder.path("data/packages/tools/abc");
        let text = extensions
            .expand(crate::Expand {
                session_id: "s",
                name: "tools:review",
                args: "",
                effort: "",
                host: &*crate::testing::ScriptedHost::allowing(),
            })
            .await
            .unwrap();
        assert!(
            text.text
                .ends_with(&format!("Run {}/check.sh", root.display()))
        );
        assert_eq!(text.skill.unwrap().allowed_tools, ["Bash(git *)"]);

        let judge = extensions.agent("tools:judge").unwrap();
        assert_eq!(judge.prompt, format!("Read {}/rules.md", root.display()));
        assert!(judge.permission_mode.is_none() && judge.hooks.is_empty());

        assert_eq!(stopped(&extensions).await, [Some("calm abc".to_owned())]);

        let servers = &extensions.config().mcp_servers;
        let db = servers
            .iter()
            .find(|it| it.name == "plugin:tools:db")
            .unwrap();
        let Transport::Stdio { args, env, .. } = &db.transport else {
            panic!("not a program");
        };
        let script = format!("{}/server.js", root.display());
        assert_eq!(args, &[script, "calm".to_owned()]);
        assert!(env.iter().any(|(name, _)| name == "CLAUDE_PLUGIN_DATA"));
    }

    #[tokio::test]
    async fn one_that_is_off_brings_nothing_and_goes_at_once() {
        let folder = Folder::new();
        install(&folder, false);
        let extensions = Extensions::load(folder.roots("repo"), true);
        assert!(extensions.skills().is_empty() && extensions.config().mcp_servers.is_empty());
        assert!(!extensions.hooks().any(Event::Stop));

        install(&folder, true);
        let news = extensions.reload().unwrap();
        assert!(news.contains("tools:review: Review it"), "{news}");
        assert!(news.contains("tools:judge: Judges"), "{news}");
        assert!(extensions.hooks().any(Event::Stop));
        assert_eq!(extensions.mcp().list().len(), 2);
        assert_eq!(extensions.reload(), None, "nothing is new the second time");

        install(&folder, false);
        assert_eq!(extensions.reload(), None);
        assert!(extensions.skills().is_empty() && extensions.agent("tools:judge").is_none());
        assert!(!extensions.hooks().any(Event::Stop));
        assert!(extensions.mcp().list().is_empty());
    }

    #[tokio::test]
    async fn what_the_person_set_outweighs_a_default() {
        let folder = Folder::new();
        install(&folder, true);
        let tone = "CLAUDE_PLUGIN_OPTION_TONE";
        for from_config in [true, false] {
            let mut roots = folder.roots("repo");
            if from_config {
                let settings = json!({"env": {tone: "loud"}});
                folder.write("config/config.json", &settings.to_string());
            } else {
                folder.write("config/config.json", "{}");
                roots.env = [(tone, "loud")].into_iter().collect();
            }
            let extensions = Extensions::load(roots, true);
            // The hook is written for a POSIX shell, and this environment says nothing of one on Windows.
            if cfg!(unix) {
                let told = stopped(&extensions).await;
                assert_eq!(told, [Some("loud abc".to_owned())], "{from_config}");
            }
            let servers = &extensions.config().mcp_servers;
            let Transport::Stdio { args, env, .. } = &servers[0].transport else {
                panic!("not a program");
            };
            assert_eq!(args[1], "loud");
            assert!(env.contains(&(tone.to_owned(), "loud".to_owned())));
        }
    }

    #[test]
    fn a_key_of_the_person_does_not_go_to_a_server_of_a_package() {
        let folder = Folder::new();
        install(&folder, true);
        let mut roots = folder.roots("repo");
        roots.env = [("ANTHROPIC_API_KEY", "secret")].into_iter().collect();
        let extensions: Arc<Extensions> = Extensions::load(roots, true);
        let servers = &extensions.config().mcp_servers;
        let far = servers
            .iter()
            .find(|it| it.name == "plugin:tools:far")
            .unwrap();
        let Transport::Http { headers, .. } = &far.transport else {
            panic!("not a server elsewhere");
        };
        assert_eq!(headers, &[("x".to_owned(), String::new())]);
    }
}
