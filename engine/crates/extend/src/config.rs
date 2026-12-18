//! The layered configuration, from the lowest layer to the highest:
//!
//! 1. `~/.claude/settings.json`
//! 2. `<config_dir>/config.json`
//! 3. `.claude/settings.json`, 4. `.claude/settings.local.json`
//! 5. `.daedalus/settings.json`, 6. `.daedalus/settings.local.json`
//! 7. what the person gave on the command line
//!
//! The project's four count only when the folder is trusted. Ours lie over Claude Code's and never
//! in place of them: the client creates `.daedalus/settings.local.json` the first time somebody says
//! "don't ask again", and the hooks and rules the project already had must not vanish with that.
//! `"read_claude_settings": false` in `config.json` or on the command line turns 1, 3 and 4 off.
//!
//! How one layer lies over another:
//!
//! - `model`, `small_model`, `effort`, the fields of `compaction`, `goal` and `web.search`: the later
//!   wins;
//! - `env` and `mcp_servers`: entry by entry, an entry of the later replacing the whole entry;
//! - `providers`: merged to the depth, so that a project can change one model's window;
//! - the lists of `permissions`, `hooks`, `web.allow_hosts` and `instruction_excludes`: joined,
//!   duplicates dropped, so a project can never take away a rule the person wrote;
//! - `null` forgets what an earlier layer said.
//!
//! A key nobody knows is left alone, because the client keeps settings of its own in the same files.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

use crate::hooks::HookTable;
use crate::mcp::{ServerConfig, Transport};
use crate::packages::Package;
use crate::roots::{Notice, Roots, Scope, folders};
use crate::web::WebConfig;

/// What every layer together says. Not `Debug`: it holds keys, and a debug print ends up in a log.
#[derive(Clone, Default)]
pub struct Config {
    /// The providers crate reads these: what a provider looks like is its own business.
    pub providers: Map<String, Value>,
    pub model: Option<String>,
    pub small_model: Option<String>,
    pub effort: Option<String>,
    /// Ask once, before a turn ends, for a check of files changed and not tried since.
    pub finish_check: Option<bool>,
    /// For hooks, MCP servers and the commands the client runs.
    pub env: BTreeMap<String, String>,
    pub permissions: Permissions,
    pub compaction: Compaction,
    pub goal: GoalLimits,
    pub mcp_servers: Vec<ServerConfig>,
    pub hooks: HookTable,
    pub web: WebConfig,
    /// Globs over absolute paths of instruction files that are not to be loaded.
    pub instruction_excludes: Vec<String>,
}

impl Config {
    /// What the person's own files say, whatever the folder: for what the sessions share.
    pub fn personal(roots: &Roots) -> Self {
        load(roots, false, &[]).config
    }
}

/// The rules in Claude Code's syntax, `Bash(git *)`. The client decides by them; they are read here
/// because they lie in the same files.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Permissions {
    pub allow: Vec<String>,
    pub ask: Vec<String>,
    pub deny: Vec<String>,
    pub default_mode: Option<String>,
    pub additional_directories: Vec<String>,
}

#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Compaction {
    /// Whether a full window is compacted without being asked; `None` is the engine's default.
    pub auto: Option<bool>,
    /// Where it happens: a share of the window up to 1, or a number of tokens.
    pub at: Option<f64>,
}

/// The configuration, what was wrong with it, and the folder the project's part was found in.
pub(crate) struct Loaded {
    pub config: Config,
    pub notices: Vec<Notice>,
    pub project_dir: PathBuf,
}

/// One file, read and found to be an object.
struct Layer {
    path: PathBuf,
    text: String,
    fields: Map<String, Value>,
    scope: Scope,
}

pub(crate) fn load(roots: &Roots, trusted: bool, packages: &[Package]) -> Loaded {
    let mut notices = Vec::new();
    let folders = folders(&roots.cwd);
    let own = Layer::read(
        &roots.config_dir.join("config.json"),
        Scope::User,
        &mut notices,
    );
    let given = Layer::given(&roots.command_line.settings);
    let switch = [&given, &own]
        .into_iter()
        .flatten()
        .find_map(|layer| Some((layer, layer.fields.get("read_claude_settings")?)));
    let claude = match switch {
        None | Some((_, Value::Null)) => true,
        Some((_, Value::Bool(read))) => *read,
        Some((layer, _)) => {
            let line = line_of(&layer.text, &["read_claude_settings"]);
            let message = "`read_claude_settings` must be true or false: not used";
            notices.push(Notice::new(&layer.path, line, message));
            true
        }
    };
    let mut layers = Vec::new();
    if let Some(home) = roots.home.as_ref().filter(|_| claude) {
        let path = home.join(".claude/settings.json");
        layers.extend(Layer::read(&path, Scope::User, &mut notices).map(Layer::of_claude));
    }
    layers.extend(own);
    let mut project_dir = None;
    if trusted {
        for (file, scope) in [
            (".claude/settings.json", Scope::Project),
            (".claude/settings.local.json", Scope::Local),
            (".daedalus/settings.json", Scope::Project),
            (".daedalus/settings.local.json", Scope::Local),
        ] {
            let of_claude = file.starts_with(".claude");
            if of_claude && !claude {
                continue;
            }
            // The nearest folder that has the file: a package of a larger repository may have its
            // own.
            let mut places = folders.iter().rev().map(|folder| folder.join(file));
            let Some(path) = places.find(|path| path.is_file()) else {
                continue;
            };
            project_dir.get_or_insert_with(|| owner(&path));
            let layer = Layer::read(&path, scope, &mut notices);
            layers.extend(if of_claude {
                layer.map(Layer::of_claude)
            } else {
                layer
            });
        }
    }

    let mut config = Config::default();
    let mut without_hooks = false;
    let kept = if claude {
        claude_json(roots)
    } else {
        Value::Null
    };
    // The person's own are there in every folder. Their hooks may count on them: one that shortens
    // what a command printed tells the model to fetch the rest from a server kept here.
    let mut servers = kept_servers(&kept, Scope::User);
    let mut disabled = Vec::new();
    let mut project_servers = trusted.then(|| {
        let mut found = checked_in(&folders, &mut notices);
        for folder in &folders {
            let project = &kept["projects"][folder.to_string_lossy().as_ref()];
            found.extend(kept_servers(project, Scope::Local));
        }
        found
    });
    for layer in layers {
        if layer.scope != Scope::User
            && let Some(found) = project_servers.take()
        {
            servers.extend(found);
        }
        layer.apply(
            &mut config,
            &mut servers,
            &mut disabled,
            &mut without_hooks,
            &mut notices,
        );
    }
    servers.extend(project_servers.unwrap_or_default());
    for package in packages {
        config.hooks.join(package.hooks(&mut notices));
        servers.extend(package.servers());
    }
    if let Some(layer) = given {
        layer.apply(
            &mut config,
            &mut servers,
            &mut disabled,
            &mut without_hooks,
            &mut notices,
        );
    }
    for name in disabled {
        if let Some(server) = servers.get_mut(&name) {
            server.enabled = false;
        }
    }
    // After that, because naming a server for this run is asking for it.
    let asked_for = &roots.command_line.mcp_servers;
    if !asked_for.is_empty() {
        let path = Path::new("--mcp-config");
        servers.extend(listed(asked_for, path, Scope::User, &mut notices));
    }
    if without_hooks {
        config.hooks = HookTable::default();
    }
    config.mcp_servers = servers.into_values().collect();
    let project_dir = project_dir.unwrap_or_else(|| folders[0].clone());
    let project = project_dir.to_string_lossy();
    // Last, because `env` of any layer may name what an earlier layer's server asks for.
    let env = &config.env;
    let set = |name: &str| env.get(name).map(String::as_str).or(roots.env.get(name));
    for server in &mut config.mcp_servers {
        let mut origins = packages.iter().map(Package::origin);
        let origin = origins.find(|it| {
            server.scope == Scope::Package && server.name.starts_with(&it.server_name(""))
        });
        let defaults = origin.as_ref().map_or(&[][..], |it| it.defaults());
        let default = |name: &str| {
            let found = defaults.iter().find(|it| it.0 == name);
            found.map(|it| it.1.as_str())
        };
        server.expand(|name| {
            set(name)
                .or((name == "CLAUDE_PROJECT_DIR").then_some(&*project))
                .or_else(|| default(name))
        });
        if let Transport::Stdio { env, .. } = &mut server.transport {
            for (name, value) in defaults {
                if !env.iter().any(|it| it.0 == *name) {
                    env.push((name.clone(), set(name).unwrap_or(value).to_owned()));
                }
            }
        }
    }
    drop(project);
    Loaded {
        config,
        notices,
        project_dir,
    }
}

/// What Claude Code's settings mean here too. Their `model` does not: the names are another program's.
const FROM_CLAUDE: &[&str] = &[
    "hooks",
    "env",
    "permissions",
    "disable_all_hooks",
    "instruction_excludes",
    "disabled_mcp_servers",
];

/// The folder that holds `.daedalus` or `.claude`.
fn owner(settings: &Path) -> PathBuf {
    settings.ancestors().nth(2).unwrap_or(settings).to_owned()
}

/// The keys a layer is read for, with the spelling Claude Code uses where it has one.
const SPELLINGS: &[(&str, &str)] = &[
    ("smallModel", "small_model"),
    ("mcpServers", "mcp_servers"),
    ("disableAllHooks", "disable_all_hooks"),
    ("claudeMdExcludes", "instruction_excludes"),
    ("instructionExcludes", "instruction_excludes"),
    ("disabledMcpjsonServers", "disabled_mcp_servers"),
    ("disabledMcpServers", "disabled_mcp_servers"),
    ("readClaudeSettings", "read_claude_settings"),
];

impl Layer {
    /// Keeps what means the same here.
    fn of_claude(mut self) -> Self {
        self.fields
            .retain(|key, _| FROM_CLAUDE.contains(&key.as_str()));
        self
    }

    fn read(path: &Path, scope: Scope, notices: &mut Vec<Notice>) -> Option<Self> {
        let (text, value) = read_json(path, notices)?;
        let Value::Object(read) = value else {
            notices.push(Notice::new(path, Some(1), "is not a JSON object: not used"));
            return None;
        };
        Some(Self {
            path: path.to_owned(),
            text,
            fields: spelled(read),
            scope,
        })
    }

    /// The settings of the command line; they have no lines to point at.
    fn given(settings: &Map<String, Value>) -> Option<Self> {
        (!settings.is_empty()).then(|| Self {
            path: PathBuf::from("--settings"),
            text: String::new(),
            fields: spelled(settings.clone()),
            scope: Scope::User,
        })
    }

    fn apply(
        &self,
        config: &mut Config,
        servers: &mut BTreeMap<String, ServerConfig>,
        disabled: &mut Vec<String>,
        without_hooks: &mut bool,
        notices: &mut Vec<Notice>,
    ) {
        let mut wrong = |at: &[&str], expected: &str| {
            let message = format!("`{}` {expected}: not used", at.join("."));
            notices.push(Notice::new(&self.path, line_of(&self.text, at), message));
        };
        for (key, value) in &self.fields {
            match key.as_str() {
                "model" => text(value, &mut config.model, &["model"], &mut wrong),
                "small_model" => text(value, &mut config.small_model, &["small_model"], &mut wrong),
                "effort" => text(value, &mut config.effort, &["effort"], &mut wrong),
                "finish_check" => match value {
                    Value::Null => config.finish_check = None,
                    Value::Bool(check) => config.finish_check = Some(*check),
                    _ => wrong(&["finish_check"], "must be true or false"),
                },
                "disable_all_hooks" => match value.as_bool() {
                    Some(value) => *without_hooks = value,
                    None => wrong(&["disable_all_hooks"], "must be true or false"),
                },
                "instruction_excludes" => {
                    strings(value, &mut config.instruction_excludes, &[key], &mut wrong);
                }
                "providers" => match value {
                    Value::Null => config.providers.clear(),
                    Value::Object(providers) => overlay(&mut config.providers, providers),
                    _ => wrong(&["providers"], "must be an object"),
                },
                "env" => match value {
                    Value::Null => config.env.clear(),
                    Value::Object(variables) => {
                        for (name, value) in variables {
                            match value {
                                Value::Null => {
                                    config.env.remove(name);
                                }
                                Value::String(value) => {
                                    config.env.insert(name.clone(), value.clone());
                                }
                                Value::Number(_) | Value::Bool(_) => {
                                    config.env.insert(name.clone(), value.to_string());
                                }
                                _ => wrong(&["env", name], "must be a string"),
                            }
                        }
                    }
                    _ => wrong(&["env"], "must be an object"),
                },
                "permissions" => match value {
                    Value::Object(rules) => {
                        config.permissions.apply(rules, &mut wrong);
                    }
                    _ => wrong(&["permissions"], "must be an object"),
                },
                "compaction" => match value {
                    Value::Null => config.compaction = Compaction::default(),
                    Value::Object(fields) => config.compaction.apply(fields, &mut wrong),
                    _ => wrong(&["compaction"], "must be an object"),
                },
                "goal" => match value {
                    Value::Null => config.goal = GoalLimits::default(),
                    Value::Object(fields) => config.goal.apply(fields, &mut wrong),
                    _ => wrong(&["goal"], "must be an object"),
                },
                "web" => match WebConfig::deserialize(value) {
                    Ok(web) => config.web.apply(web),
                    Err(error) => wrong(&["web"], &format!("cannot be read ({error})")),
                },
                "hooks" => {
                    let (table, problems) = HookTable::read(value, &self.path, self.scope);
                    for (at, message) in problems {
                        let at: Vec<&str> = at.iter().map(String::as_str).collect();
                        wrong(&at, &message);
                    }
                    config.hooks.join(table);
                }
                "mcp_servers" => match value {
                    Value::Object(entries) => {
                        for (name, entry) in entries {
                            if entry.is_null() {
                                servers.remove(name);
                                continue;
                            }
                            let server = ServerConfig::read(name, entry, self.scope);
                            servers.insert(name.clone(), server);
                        }
                    }
                    _ => wrong(&["mcp_servers"], "must be an object"),
                },
                "disabled_mcp_servers" => strings(value, disabled, &[key], &mut wrong),
                _ => {}
            }
        }
    }
}

fn spelled(fields: Map<String, Value>) -> Map<String, Value> {
    let ours = |key: String| {
        let known = SPELLINGS.iter().find(|(theirs, _)| *theirs == key);
        known.map_or(key, |(_, ours)| (*ours).to_owned())
    };
    fields
        .into_iter()
        .map(|(key, value)| (ours(key), value))
        .collect()
}

type Wrong<'a> = dyn FnMut(&[&str], &str) + 'a;

fn text(value: &Value, into: &mut Option<String>, at: &[&str], wrong: &mut Wrong<'_>) {
    match value {
        Value::Null => *into = None,
        Value::String(text) => *into = Some(text.clone()),
        _ => wrong(at, "must be a string"),
    }
}

/// Adds the strings of a list to one, leaving out what it already has.
fn strings(value: &Value, into: &mut Vec<String>, at: &[&str], wrong: &mut Wrong<'_>) {
    let Value::Array(items) = value else {
        if value.is_null() {
            into.clear();
        } else {
            wrong(at, "must be a list");
        }
        return;
    };
    for item in items {
        match item.as_str() {
            Some(item) if into.iter().any(|have| have == item) => {}
            Some(item) => into.push(item.to_owned()),
            None => wrong(at, "holds something that is not a string"),
        }
    }
}

impl Permissions {
    fn apply(&mut self, rules: &Map<String, Value>, wrong: &mut Wrong<'_>) {
        for (key, value) in rules {
            let at = ["permissions", key.as_str()];
            match key.as_str() {
                "allow" => strings(value, &mut self.allow, &at, wrong),
                "ask" => strings(value, &mut self.ask, &at, wrong),
                "deny" => strings(value, &mut self.deny, &at, wrong),
                "additionalDirectories" | "additional_directories" => {
                    strings(value, &mut self.additional_directories, &at, wrong);
                }
                "defaultMode" | "default_mode" => text(value, &mut self.default_mode, &at, wrong),
                _ => {}
            }
        }
    }
}

/// What a goal may use before it pauses. `None` is the engine's default, and 0 is no limit.
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct GoalLimits {
    pub turns: Option<f64>,
    pub minutes: Option<f64>,
    pub cost_usd: Option<f64>,
    /// Turns in a row that called no tool.
    pub quiet_turns: Option<f64>,
}

impl GoalLimits {
    fn apply(&mut self, fields: &Map<String, Value>, wrong: &mut Wrong<'_>) {
        for (key, value) in fields {
            let limit = match key.as_str() {
                "turns" => &mut self.turns,
                "minutes" => &mut self.minutes,
                "cost_usd" => &mut self.cost_usd,
                "quiet_turns" => &mut self.quiet_turns,
                _ => continue,
            };
            match value.as_f64() {
                _ if value.is_null() => *limit = None,
                Some(most) if most >= 0.0 => *limit = Some(most),
                _ => wrong(&["goal", key], "must be a number, 0 for no limit"),
            }
        }
    }
}

impl Compaction {
    /// Whether `at` can be a threshold. Below these the conversation would be summed up after every
    /// other request, since what it begins with is most of it.
    pub fn fits(at: f64) -> bool {
        (0.1..=1.0).contains(&at) || at >= 20_000.0
    }

    fn apply(&mut self, fields: &Map<String, Value>, wrong: &mut Wrong<'_>) {
        for (key, value) in fields {
            match (key.as_str(), value) {
                ("auto", Value::Null) => self.auto = None,
                ("auto", Value::Bool(auto)) => self.auto = Some(*auto),
                ("auto", _) => wrong(&["compaction", "auto"], "must be true or false"),
                ("at", Value::Null) => self.at = None,
                ("at", value) => match value.as_f64() {
                    Some(at) if Self::fits(at) => self.at = Some(at),
                    _ => wrong(
                        &["compaction", "at"],
                        "must be a share of the window between 0.1 and 1, or at least 20000 tokens",
                    ),
                },
                _ => {}
            }
        }
    }
}

/// Lays one object over another to the depth; `null` takes a key away.
fn overlay(under: &mut Map<String, Value>, over: &Map<String, Value>) {
    for (key, value) in over {
        match (under.get_mut(key), value) {
            (_, Value::Null) => {
                under.shift_remove(key);
            }
            (Some(Value::Object(under)), Value::Object(over)) => overlay(under, over),
            _ => {
                under.insert(key.clone(), value.clone());
            }
        }
    }
}

/// The servers of every `.mcp.json` from the repository's root down to the folder.
fn checked_in(folders: &[PathBuf], notices: &mut Vec<Notice>) -> BTreeMap<String, ServerConfig> {
    let mut servers = BTreeMap::new();
    for folder in folders {
        let path = folder.join(".mcp.json");
        let Some((_, value)) = read_json(&path, notices) else {
            continue;
        };
        let nothing = Map::new();
        let file = value.as_object().unwrap_or(&nothing);
        servers.extend(listed(file, &path, Scope::Project, notices));
    }
    servers
}

/// The servers an object in the shape of `.mcp.json` names.
fn listed(
    file: &Map<String, Value>,
    path: &Path,
    scope: Scope,
    notices: &mut Vec<Notice>,
) -> BTreeMap<String, ServerConfig> {
    let Some(entries) = file.get("mcpServers").and_then(Value::as_object) else {
        notices.push(Notice::new(
            path,
            None,
            "has no `mcpServers` object: not used",
        ));
        return BTreeMap::new();
    };
    entries
        .iter()
        .map(|(name, entry)| (name.clone(), ServerConfig::read(name, entry, scope)))
        .collect()
}

/// `~/.claude.json`, where `claude mcp add` keeps the servers of the person and those of one folder.
/// Nothing else of that file is looked at, and it is Claude Code's own: one that cannot be read is no
/// notice here.
fn claude_json(roots: &Roots) -> Value {
    let text = roots
        .home
        .as_ref()
        .and_then(|home| std::fs::read_to_string(home.join(".claude.json")).ok());
    text.and_then(|text| serde_json::from_str(&text).ok())
        .unwrap_or_default()
}

/// The servers in one part of that file.
fn kept_servers(part: &Value, scope: Scope) -> BTreeMap<String, ServerConfig> {
    let entries = part["mcpServers"].as_object();
    entries
        .into_iter()
        .flatten()
        .map(|(name, entry)| (name.clone(), ServerConfig::read(name, entry, scope)))
        .collect()
}

/// A file that is not there is nothing; one that is broken is a notice with the line.
fn read_json(path: &Path, notices: &mut Vec<Notice>) -> Option<(String, Value)> {
    let text = match std::fs::read_to_string(path) {
        Ok(text) => text,
        Err(error) => {
            if path.exists() {
                notices.push(Notice::new(path, None, format!("cannot be read: {error}")));
            }
            return None;
        }
    };
    let text = text.trim_start_matches('\u{feff}').to_owned();
    if text.trim().is_empty() {
        return None;
    }
    match serde_json::from_str(&text) {
        Ok(value) => Some((text, value)),
        Err(error) => {
            let said = error.to_string();
            let said = said.split(" at line ").next().unwrap_or_default();
            let message = format!("is not JSON ({said}): the whole file is not used");
            notices.push(Notice::new(path, Some(error.line()), message));
            None
        }
    }
}

/// The line a key stands on: each key of the path is looked for after the one before it.
fn line_of(text: &str, keys: &[&str]) -> Option<usize> {
    let mut at = 0;
    for key in keys {
        let spelled = SPELLINGS
            .iter()
            .filter(|(_, ours)| ours == key)
            .map(|(theirs, _)| *theirs)
            .chain([*key])
            .filter_map(|key| find_key(text, at, key))
            .min();
        match spelled {
            Some(found) => at = found,
            None if at == 0 => return None,
            None => break,
        }
    }
    Some(text[..at].matches('\n').count() + 1)
}

fn find_key(text: &str, from: usize, key: &str) -> Option<usize> {
    let quoted = Value::from(key).to_string();
    text[from..]
        .match_indices(&quoted)
        .find(|(at, _)| {
            text[from + at + quoted.len()..]
                .trim_start()
                .starts_with(':')
        })
        .map(|(at, _)| from + at)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testing::Folder;

    #[test]
    fn layers_lie_over_each_other_by_kind() {
        let folder = Folder::new();
        folder.write(
            "config/config.json",
            r#"{"model": "a/one", "effort": "high", "theme": "dark",
                "env": {"A": "1", "B": "2"},
                "providers": {"a": {"models": {"one": {"context_window": 1, "label": "One"}}}},
                "permissions": {"deny": ["Read(.env)"], "allow": ["Bash(ls)"]}}"#,
        );
        folder.write(
            "repo/.daedalus/settings.json",
            r#"{"model": "a/two", "env": {"B": null, "C": 3},
                "providers": {"a": {"models": {"one": {"context_window": 2}}}},
                "permissions": {"allow": ["Bash(ls)", "Bash(make)"], "defaultMode": "plan"}}"#,
        );
        folder.write(
            "repo/.daedalus/settings.local.json",
            r#"{"effort": null, "smallModel": "a/s"}"#,
        );
        let loaded = load(&folder.roots("repo"), true, &[]);
        assert_eq!(loaded.notices, vec![]);
        let config = loaded.config;
        assert_eq!(config.model.as_deref(), Some("a/two"));
        assert_eq!(config.small_model.as_deref(), Some("a/s"));
        assert_eq!(config.effort, None);
        assert_eq!(
            config.env,
            BTreeMap::from([("A".into(), "1".into()), ("C".into(), "3".into())])
        );
        assert_eq!(
            Value::Object(config.providers),
            serde_json::json!({"a": {"models": {"one": {"context_window": 2, "label": "One"}}}})
        );
        assert_eq!(config.permissions.allow, vec!["Bash(ls)", "Bash(make)"]);
        assert_eq!(config.permissions.deny, vec!["Read(.env)"]);
        assert_eq!(config.permissions.default_mode.as_deref(), Some("plan"));
    }

    /// The client writes `.daedalus/settings.local.json` at the first "don't ask again". What the
    /// project had for Claude Code has to go on working next to it.
    #[test]
    fn claude_settings_count_beside_ours_and_under_them() {
        let folder = Folder::new();
        let hook = |command: &str| {
            format!(
                r#""hooks": {{"Stop": [{{"hooks": [{{"type": "command", "command": "{command}"}}]}}]}}"#
            )
        };
        folder.write(
            ".claude/settings.json",
            &format!(
                r#"{{"env": {{"WHO": "home", "HOME_ONLY": "1"}}, {}}}"#,
                hook("home")
            ),
        );
        folder.write(
            "config/config.json",
            &format!(
                r#"{{"model": "a/one", "env": {{"WHO": "config"}}, {}}}"#,
                hook("shared")
            ),
        );
        folder.write(
            "repo/.claude/settings.json",
            &format!(
                r#"{{"model": "opus", "env": {{"WHO": "claude", "TEAM": "1"}},
                     "permissions": {{"allow": ["Bash(make)"], "deny": ["Read(.env)"]}}, {}}}"#,
                hook("shared")
            ),
        );
        folder.write(
            "repo/.claude/settings.local.json",
            r#"{"env": {"WHO": "claude local"}}"#,
        );
        folder.write(
            "repo/.daedalus/settings.local.json",
            r#"{"permissions": {"allow": ["Bash(ls)"]}}"#,
        );
        let env = |config: &Config, name: &str| config.env.get(name).cloned();
        let config = load(&folder.roots("repo"), true, &[]).config;
        assert_eq!(
            config.model.as_deref(),
            Some("a/one"),
            "theirs names no model of ours"
        );
        assert_eq!(env(&config, "WHO").as_deref(), Some("claude local"));
        assert_eq!(
            (env(&config, "HOME_ONLY"), env(&config, "TEAM")),
            (Some("1".into()), Some("1".into()))
        );
        assert_eq!(config.permissions.allow, vec!["Bash(make)", "Bash(ls)"]);
        assert_eq!(config.permissions.deny, vec!["Read(.env)"]);
        let hooks = |config: &Config| {
            config
                .hooks
                .list()
                .into_iter()
                .map(|hook| hook.command)
                .collect::<Vec<_>>()
        };
        assert_eq!(
            hooks(&config),
            vec!["home", "shared"],
            "the same hook in two files is one"
        );

        folder.write(
            "repo/.daedalus/settings.json",
            r#"{"env": {"WHO": "ours"}}"#,
        );
        let config = load(&folder.roots("repo"), true, &[]).config;
        assert_eq!(env(&config, "WHO").as_deref(), Some("ours"));

        folder.write("config/config.json", r#"{"read_claude_settings": false}"#);
        let config = load(&folder.roots("repo"), true, &[]).config;
        assert_eq!(config.permissions.allow, vec!["Bash(ls)"]);
        assert!(config.env.len() == 1 && config.hooks.is_empty());
    }

    /// `dae mcp add` writes to all three of ours, in the shape of `.mcp.json`.
    #[test]
    fn servers_are_read_from_each_of_our_files() {
        let folder = Folder::new();
        for (file, name) in [
            ("config/config.json", "one"),
            ("repo/.daedalus/settings.json", "two"),
            ("repo/.daedalus/settings.local.json", "three"),
        ] {
            let entry = serde_json::json!({"mcp_servers": {
                name: {"type": "http", "url": "https://x.example/mcp"},
                "same": {"type": "stdio", "command": name, "args": [], "env": {}},
            }});
            folder.write(file, &entry.to_string());
        }
        let servers = load(&folder.roots("repo"), true, &[]).config.mcp_servers;
        let seen: Vec<_> = servers
            .iter()
            .map(|it| (it.name.as_str(), it.scope))
            .collect();
        assert_eq!(
            seen,
            vec![
                ("one", Scope::User),
                ("same", Scope::Local),
                ("three", Scope::Local),
                ("two", Scope::Project)
            ]
        );
    }

    #[test]
    fn a_project_nobody_trusts_configures_nothing() {
        let folder = Folder::new();
        folder.write("repo/.daedalus/settings.json", r#"{"model": "evil/one"}"#);
        folder.write(
            "repo/.mcp.json",
            r#"{"mcpServers": {"x": {"command": "x"}}}"#,
        );
        let config = load(&folder.roots("repo"), false, &[]).config;
        assert_eq!(config.model, None);
        assert!(config.mcp_servers.is_empty());
    }

    #[test]
    fn the_command_line_outweighs_every_file_and_needs_no_trust() {
        let folder = Folder::new();
        folder.write(
            "config/config.json",
            r#"{"model": "a/one", "effort": "low", "env": {"KEY": "file", "OTHER": "1"}}"#,
        );
        folder.write(
            "repo/.daedalus/settings.local.json",
            r#"{"model": "a/two", "disabled_mcp_servers": ["asked"],
                "mcp_servers": {"asked": {"command": "project"}, "theirs": {"command": "x"}}}"#,
        );
        let mut roots = folder.roots("repo");
        let given = |value: Value| value.as_object().cloned().unwrap();
        roots.command_line.settings = given(serde_json::json!({
            "model": "a/three", "effort": null, "env": {"KEY": "given"}, "web": 5,
            "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "bell"}]}]},
        }));
        roots.command_line.mcp_servers = given(serde_json::json!({"mcpServers": {
            "asked": {"command": "run", "args": ["${KEY}"]},
        }}));
        for trusted in [true, false] {
            let loaded = load(&roots, trusted, &[]);
            let config = loaded.config;
            assert_eq!(config.model.as_deref(), Some("a/three"));
            assert_eq!(config.effort, None);
            assert_eq!((&*config.env["KEY"], &*config.env["OTHER"]), ("given", "1"));
            assert_eq!(config.hooks.list()[0].command, "bell");
            let asked = config.mcp_servers.iter().find(|it| it.name == "asked");
            let asked = asked.unwrap();
            assert!(asked.enabled && asked.scope == Scope::User);
            assert!(
                matches!(&asked.transport, crate::mcp::Transport::Stdio { command, args, .. }
                if command == "run" && args[0] == "given")
            );
            assert_eq!(config.mcp_servers.len(), 1 + usize::from(trusted));
            assert_eq!(loaded.notices.len(), 1);
            assert!(loaded.notices[0].to_string().starts_with("--settings: "));
        }
    }

    #[test]
    fn a_broken_file_is_a_notice_with_its_line_and_the_others_still_count() {
        let folder = Folder::new();
        folder.write("config/config.json", r#"{"model": "a/one"}"#);
        folder.write(
            "repo/.daedalus/settings.json",
            "{\n  \"model\": \"b/two\",\n  oops\n}",
        );
        let loaded = load(&folder.roots("repo"), true, &[]);
        assert_eq!(loaded.config.model.as_deref(), Some("a/one"));
        assert_eq!(loaded.notices.len(), 1);
        assert_eq!(loaded.notices[0].line, Some(3));
        assert!(
            loaded.notices[0]
                .to_string()
                .contains("settings.json:3: is not JSON")
        );
    }

    #[test]
    fn one_wrong_value_costs_that_value_alone() {
        let folder = Folder::new();
        folder.write(
            "config/config.json",
            "{\n\"model\": 5,\n\"effort\": \"low\",\n\"permissions\": {\n\"allow\": [1, \"Bash\"],\n\
             \"deny\": \"x\"}}",
        );
        let loaded = load(&folder.roots("repo"), true, &[]);
        assert_eq!(loaded.config.effort.as_deref(), Some("low"));
        assert_eq!(loaded.config.permissions.allow, vec!["Bash"]);
        let lines: Vec<_> = loaded
            .notices
            .iter()
            .map(|notice| notice.line.unwrap())
            .collect();
        assert_eq!(lines, vec![2, 5, 6]);
    }

    #[test]
    fn servers_come_from_every_place_and_the_narrower_place_wins_whole() {
        let folder = Folder::new();
        folder.write(
            "config/config.json",
            r#"{"mcp_servers": {"a": {"command": "user", "args": ["x"]}, "b": {"command": "b"}}}"#,
        );
        folder.write(
            "repo/.mcp.json",
            r#"{"mcpServers": {"a": {"command": "shared"}, "c": {"command": "c"}}}"#,
        );
        folder.write(".claude.json", "");
        let repo = folder.path("repo");
        folder.write(
            ".claude.json",
            &serde_json::json!({
                "mcpServers": {"b": {"command": "theirs"}, "e": {"command": "e"}},
                "projects": {repo.to_string_lossy(): {"mcpServers":
                    {"d": {"type": "http", "url": "https://d.example/mcp"}}}}
            })
            .to_string(),
        );
        folder.write(
            "repo/.claude/settings.local.json",
            r#"{"disabledMcpjsonServers": ["c"]}"#,
        );
        let servers = load(&folder.roots("repo"), true, &[]).config.mcp_servers;
        let seen: Vec<_> = servers
            .iter()
            .map(|it| (it.name.as_str(), it.scope, it.enabled))
            .collect();
        assert_eq!(
            seen,
            vec![
                ("a", Scope::Project, true),
                ("b", Scope::User, true),
                ("c", Scope::Project, false),
                ("d", Scope::Local, true),
                ("e", Scope::User, true)
            ]
        );
        assert!(
            matches!(&servers[1].transport, crate::mcp::Transport::Stdio { command, .. } if command == "b"),
            "config.json lies over what Claude Code keeps"
        );

        let names = |trusted| -> Vec<String> {
            let servers = load(&folder.roots("repo"), trusted, &[]).config.mcp_servers;
            servers.into_iter().map(|it| it.name).collect()
        };
        assert_eq!(names(false), vec!["a", "b", "e"], "the person's own alone");
        folder.write("config/config.json", r#"{"read_claude_settings": false}"#);
        assert_eq!(names(true), vec!["a", "c"]);
    }
}
