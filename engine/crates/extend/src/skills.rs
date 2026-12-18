//! Skills and custom commands. They are one thing in two places: a command is a skill of one file,
//! written for a person to start.

use std::collections::{BTreeMap, HashSet};
use std::path::{Path, PathBuf};
use std::sync::Arc;

use globset::GlobSet;
use protocore::contracts::tools::ToolContext;
use protocore::contracts::types::records::{ToolDefinition, ToolResult};
use protocore::ports::tools::Tool;
use protocore::ports::{CallCx, PortError, PortFuture};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};

use crate::Extensions;
use crate::expand::Values;
use crate::frontmatter::{self, Document};
use crate::hooks::HookTable;
use crate::host::{Call, Fork, Host, arguments, definition};
use crate::instructions::path_globs;
use crate::packages::{Origin, Package};
use crate::roots::{Notice, Reader, Roots, Scope, Unread, files_below, folders, relative};
use crate::switches::Switches;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Kind {
    Skill,
    Command,
}

#[derive(Clone)]
pub struct Skill {
    pub name: String,
    pub kind: Kind,
    pub scope: Scope,
    pub description: String,
    pub argument_hint: Option<String>,
    pub arguments: Vec<String>,
    /// Permission rules it brings. Empty for a folder that is not trusted.
    pub allowed_tools: Vec<String>,
    pub disallowed_tools: Vec<String>,
    pub model: Option<String>,
    pub effort: Option<String>,
    /// The model may start it by itself.
    pub for_model: bool,
    /// It is in the person's menu.
    pub for_person: bool,
    /// The agent whose own conversation it runs in, for `context: fork`.
    pub fork: Option<String>,
    pub path: PathBuf,
    /// The person has not switched it off here.
    pub on: bool,
    pub(crate) hooks: HookTable,
    /// The folder's name, which starts it as well when `name` says something else.
    alias: String,
    /// The package that brought it.
    pub(crate) origin: Option<Origin>,
    when: When,
    /// The model has been told of it.
    announced: bool,
}

/// What has to be touched before the model is told of a skill.
#[derive(Clone, Default)]
struct When {
    /// For one that lies below the working folder.
    below: Option<PathBuf>,
    /// `paths`, and the folder they are relative to.
    paths: Option<(GlobSet, PathBuf)>,
}

/// The longest description the index carries, as in Claude Code.
const LONGEST_DESCRIPTION: usize = 1536;

pub(crate) struct Skills {
    list: Vec<Skill>,
    scanned: HashSet<PathBuf>,
    project: PathBuf,
    reader: Reader,
    trusted: bool,
    switches: Switches,
    /// What was switched when the session began or in it, for skills that are found later.
    switched: BTreeMap<String, bool>,
}

/// What somebody is told who asks for a skill that is off.
pub(crate) fn off(name: &str) -> String {
    format!("The skill `{name}` is switched off. /skills switches it on.")
}

impl Skills {
    pub(crate) fn load(
        roots: &Roots,
        reader: Reader,
        trusted: bool,
        packages: &[Package],
        notices: &mut Vec<Notice>,
    ) -> Self {
        let folders = folders(&roots.cwd);
        let switches = Switches::new(&roots.data_dir, "skills", &folders[0]);
        let mut this = Self {
            switched: switches.read(),
            switches,
            list: Vec::new(),
            scanned: HashSet::new(),
            project: folders[0].clone(),
            reader,
            trusted,
        };
        // A person's own skill outweighs a project's of the same name: what they type does what
        // they are used to, whatever the repository brings.
        let mut own = vec![roots.config_dir.clone()];
        if let Some(home) = &roots.home {
            own.extend([home.join(".claude"), home.join(".agents")]);
        }
        this.scan(&own, Scope::User, None, None, notices);
        for folder in folders {
            this.scan_project(&folder, None, notices);
        }
        for package in packages {
            let origin = package.origin();
            let parts = package.skills.iter().map(|it| (Kind::Skill, it));
            let parts = parts.chain(package.commands.iter().map(|it| (Kind::Command, it)));
            let found = parts.map(|(kind, it)| (kind, it.name.clone(), package.path(it)));
            let found = found.collect();
            this.add(found, Scope::Package, Some(&origin), None, None, notices);
        }
        // Last, because a skill that came with the program gives way to any other of its name.
        let set = [roots.data_dir.join("skills").join("set")];
        let found = skills_in(&set);
        this.add(found, Scope::Builtin, None, None, None, notices);
        // Skills first, so that one outweighs a command of its name wherever either lies.
        for skill in &mut this.list {
            skill.announced = skill.when.paths.is_none();
        }
        this
    }

    fn scan_project(&mut self, folder: &Path, below: Option<&Path>, notices: &mut Vec<Notice>) {
        if !self.scanned.insert(folder.to_owned()) {
            return;
        }
        let places = [".daedalus", ".claude", ".agents"].map(|name| folder.join(name));
        self.scan(&places, Scope::Project, Some(folder), below, notices);
    }

    /// Reads the skills and then the commands of one level. `folder` is the project's folder the
    /// places belong to; `None` for the person's own.
    fn scan(
        &mut self,
        places: &[PathBuf],
        scope: Scope,
        folder: Option<&Path>,
        below: Option<&Path>,
        notices: &mut Vec<Notice>,
    ) {
        let skills: Vec<PathBuf> = places.iter().map(|it| it.join("skills")).collect();
        let mut found = skills_in(&skills);
        for place in places {
            let commands = place.join("commands");
            for path in files_below(&commands, "md", 8) {
                let name = relative(&path.with_extension(""), &commands).unwrap_or_default();
                found.push((Kind::Command, name.replace('/', ":"), path));
            }
        }
        self.add(found, scope, None, folder, below, notices);
    }

    /// Takes up the files of one level: what each is, the name of its folder or file, and where it is.
    fn add(
        &mut self,
        found: Vec<(Kind, String, PathBuf)>,
        scope: Scope,
        origin: Option<&Origin>,
        folder: Option<&Path>,
        below: Option<&Path>,
        notices: &mut Vec<Notice>,
    ) {
        let level = self.list.len();
        let trusted = self.trusted || scope < Scope::Project;
        for (kind, alias, path) in found {
            let document = match self.reader.read(&path, scope) {
                Ok((text, _)) => frontmatter::parse(&text),
                Err(Unread::Missing) => continue,
                Err(Unread::Refused(why)) => {
                    notices.push(Notice::new(&path, None, why));
                    continue;
                }
            };
            let Some(mut skill) =
                Self::read(kind, &alias, &path, scope, trusted, &document, notices)
            else {
                continue;
            };
            if let Some(origin) = origin {
                // The client has read the names of a package's parts, and the person has seen them.
                skill.name = origin.named(&alias);
                skill.hooks = std::mem::take(&mut skill.hooks).of_package(origin);
                skill.origin = Some(origin.clone());
            }
            let base = folder.unwrap_or(&self.project).to_owned();
            let patterns = document
                .list("paths", frontmatter::commas)
                .unwrap_or_default();
            skill.when = When {
                below: below.map(Path::to_owned),
                paths: (!patterns.is_empty()).then(|| (path_globs(&patterns), base)),
            };
            let taken = self.list.iter().position(|it| it.name == skill.name);
            if let Some(at) = taken
                && scope != Scope::Builtin
                && self.list[at].scope == Scope::Builtin
            {
                // The project's, met while the agent works.
                self.list.remove(at);
            } else if let Some(taken) = taken {
                // Within one level, and against the person's own, the first stays. Two folders of
                // one project may each have a `deploy`, and both are wanted.
                let prefix = folder.and_then(|folder| relative(folder, &self.project));
                let same_level = taken >= level;
                let prefix = prefix.filter(|prefix| !prefix.is_empty());
                let nested = self.list[taken].scope == Scope::Project && !same_level;
                match prefix {
                    Some(prefix) if nested => {
                        skill.name = format!("{prefix}:{}", skill.name);
                        skill.description =
                            format!("{} (for work in {prefix}/)", skill.description);
                    }
                    _ => continue,
                }
            }
            skill.on = self.switched.get(&skill.name).copied().unwrap_or(true);
            self.list.push(skill);
        }
    }

    pub(crate) fn set(&mut self, name: &str, on: bool) -> Result<(), String> {
        let skill = self.list.iter_mut().find(|skill| skill.name == name);
        let skill = skill.ok_or_else(|| format!("There is no skill `{name}`."))?;
        if skill.scope >= Scope::Project {
            self.switches.set(name, on)?;
        } else {
            self.switches.set_everywhere(name, on)?;
        }
        self.switched.insert(name.to_owned(), on);
        skill.on = on;
        Ok(())
    }

    /// One that is not trusted brings no rights and no hooks.
    pub(crate) fn read(
        kind: Kind,
        alias: &str,
        path: &Path,
        scope: Scope,
        trusted: bool,
        document: &Document,
        notices: &mut Vec<Notice>,
    ) -> Option<Skill> {
        if let Some(problem) = &document.problem {
            let message = format!(
                "has a front matter that cannot be read ({problem}): its fields are not used"
            );
            notices.push(Notice::new(path, Some(1), message));
        }
        let usable = |name: &str| {
            !name.is_empty()
                && name.trim() == name
                && !name.contains("  ")
                && !name.contains(['<', '>'])
                && !name
                    .chars()
                    .any(|it| it.is_control() || (it.is_whitespace() && it != ' '))
        };
        if !usable(alias) {
            notices.push(Notice::new(
                path,
                None,
                "has a name that cannot be typed: not used",
            ));
            return None;
        }
        let name = match kind {
            Kind::Skill => document.text("name").filter(|name| usable(name)),
            Kind::Command => None,
        };
        let first_line = || {
            let line = document
                .body
                .lines()
                .map(str::trim)
                .find(|line| !line.is_empty());
            line.unwrap_or_default()
                .trim_start_matches(['#', ' '])
                .to_owned()
        };
        let mut description = document.text("description").unwrap_or_else(first_line);
        if let Some(when) = document
            .text("when_to_use")
            .or(document.text("when-to-use"))
        {
            description = format!("{description} - {when}");
        }
        let description = description.split_whitespace().collect::<Vec<_>>().join(" ");
        let list = |name: &str| document.list(name, frontmatter::tools).unwrap_or_default();
        let hooks = match document.field("hooks").filter(|_| trusted) {
            Some(hooks) => {
                let (table, problems) = HookTable::read(hooks, path, scope);
                for (at, message) in problems {
                    let message = format!("`{}` {message}: not used", at.join("."));
                    notices.push(Notice::new(path, None, message));
                }
                table
            }
            None => HookTable::default(),
        };
        let forks = document.text("context").as_deref() == Some("fork");
        let agent = document
            .text("agent")
            .unwrap_or_else(|| "general-purpose".to_owned());
        Some(Skill {
            name: name.unwrap_or_else(|| alias.to_owned()),
            kind,
            scope,
            description: shortened(&description, LONGEST_DESCRIPTION),
            argument_hint: match document.field("argument-hint") {
                // `argument-hint: [file]` is a list to YAML and a hint to everybody else.
                Some(Value::Array(items)) => {
                    let items: Vec<&str> = items.iter().filter_map(Value::as_str).collect();
                    Some(format!("[{}]", items.join(", ")))
                }
                _ => document.text("argument-hint"),
            },
            arguments: list("arguments"),
            allowed_tools: if trusted {
                list("allowed-tools")
            } else {
                Vec::new()
            },
            disallowed_tools: list("disallowed-tools"),
            model: document.text("model").filter(|model| model != "inherit"),
            effort: document.text("effort"),
            for_model: !document.flag("disable-model-invocation").unwrap_or(false),
            for_person: document.flag("user-invocable").unwrap_or(true),
            fork: forks.then_some(agent),
            path: path.to_owned(),
            on: true,
            hooks,
            alias: alias.to_owned(),
            origin: None,
            when: When::default(),
            announced: false,
        })
    }

    /// What is here now and was not before, of what the model may start. What was told to it already
    /// is not told again.
    pub(crate) fn since(&mut self, before: &Self) -> Vec<Skill> {
        let mut new = Vec::new();
        for skill in &mut self.list {
            let was = before.list.iter().find(|it| it.name == skill.name);
            match was {
                Some(was) if was.on => skill.announced = was.announced,
                _ if skill.announced && skill.for_model && skill.on => new.push(skill.clone()),
                _ => {}
            }
        }
        new
    }

    pub(crate) fn list(&self) -> &[Skill] {
        &self.list
    }

    pub(crate) fn get(&self, name: &str) -> Option<&Skill> {
        let name = name.trim().trim_start_matches('/');
        let named = self.list.iter().find(|skill| skill.name == name);
        named.or_else(|| self.list.iter().find(|skill| skill.alias == name))
    }

    /// The text of a skill as it is now: one that was put right while the session ran is used.
    pub(crate) fn body(&self, skill: &Skill) -> Result<String, String> {
        match self.reader.read(&skill.path, skill.scope) {
            Ok((text, _)) => Ok(frontmatter::parse(&text).body),
            Err(Unread::Missing) => Err(format!("{} is no longer there.", skill.path.display())),
            Err(Unread::Refused(why)) => Err(format!("{} {why}.", skill.path.display())),
        }
    }

    /// The skills the model hears of for the first time because `path` was touched.
    pub(crate) fn touched(&mut self, path: &Path, notices: &mut Vec<Notice>) -> Vec<Skill> {
        let mut folders: Vec<&Path> = path
            .ancestors()
            .skip(1)
            .take_while(|it| it.starts_with(&self.project))
            .collect();
        folders.reverse();
        for folder in folders.into_iter().map(Path::to_owned).collect::<Vec<_>>() {
            self.scan_project(&folder, Some(&folder), notices);
        }
        let mut new = Vec::new();
        for skill in self
            .list
            .iter_mut()
            .filter(|it| !it.announced && it.for_model && it.on)
        {
            let below = skill
                .when
                .below
                .as_ref()
                .is_none_or(|folder| path.starts_with(folder));
            let fits = skill.when.paths.as_ref().is_none_or(|(globs, base)| {
                relative(path, base).is_some_and(|path| globs.is_match(path))
            });
            if below && fits {
                skill.announced = true;
                new.push(skill.clone());
            }
        }
        new
    }

    pub(crate) fn forget_touched(&mut self) {
        for skill in &mut self.list {
            skill.announced = skill.when.below.is_none() && skill.when.paths.is_none();
        }
    }

    /// The list for the system prompt, within `most` characters. Descriptions get shorter before
    /// they go, and they go before any name does: a name alone can still be started.
    pub(crate) fn index(&self, most: usize) -> Option<String> {
        let skills: Vec<&Skill> = self
            .list
            .iter()
            .filter(|it| it.for_model && it.on)
            .filter(|it| it.when.below.is_none() && it.when.paths.is_none())
            .collect();
        if skills.is_empty() {
            return None;
        }
        let render = |longest: usize| {
            let lines: Vec<String> = skills.iter().map(|skill| line(skill, longest)).collect();
            lines.join("\n")
        };
        let mut longest = LONGEST_DESCRIPTION;
        let mut text = render(longest);
        while text.chars().count() > most && longest > 0 {
            longest = if longest > 24 { longest * 3 / 4 } else { 0 };
            text = render(longest);
        }
        if text.chars().count() > most {
            let mut kept = String::new();
            let mut count = 0;
            for line in text.lines() {
                if kept.chars().count() + line.chars().count() + 1 > most {
                    break;
                }
                kept.push_str(line);
                kept.push('\n');
                count += 1;
            }
            kept.push_str(&format!("({} more are not listed)", skills.len() - count));
            text = kept;
        }
        Some(text)
    }
}

/// The folders with a skill in them, as [`Skills::add`] takes them.
fn skills_in(places: &[PathBuf]) -> Vec<(Kind, String, PathBuf)> {
    let mut found = Vec::new();
    for place in places {
        let Ok(entries) = std::fs::read_dir(place) else {
            continue;
        };
        let mut paths: Vec<PathBuf> = entries.flatten().map(|entry| entry.path()).collect();
        paths.sort();
        for path in paths {
            let name = path.file_name().unwrap_or_default().to_string_lossy();
            found.push((Kind::Skill, name.into_owned(), path.join("SKILL.md")));
        }
    }
    found
}

pub(crate) fn line(skill: &Skill, longest: usize) -> String {
    match longest {
        0 => format!("- {}", skill.name),
        _ => format!(
            "- {}: {}",
            skill.name,
            shortened(&skill.description, longest)
        ),
    }
}

fn shortened(text: &str, longest: usize) -> String {
    match text.char_indices().nth(longest) {
        Some((at, _)) => format!("{}…", text[..at].trim_end()),
        None => text.to_owned(),
    }
}

/// A skill or a command made into a prompt.
#[derive(Clone)]
pub struct Expanded {
    pub text: String,
    /// What it came from; `None` for a prompt of an MCP server.
    pub skill: Option<Skill>,
}

/// What [`Extensions::expand`] needs to know.
pub struct Expand<'a> {
    pub session_id: &'a str,
    pub name: &'a str,
    pub args: &'a str,
    pub effort: &'a str,
    pub host: &'a dyn Host,
}

impl Extensions {
    pub(crate) async fn expand_skill(
        &self,
        skill: &Skill,
        request: &Expand<'_>,
    ) -> Result<String, String> {
        let body = crate::held(&self.skills).body(skill)?;
        let folder = skill.path.parent().unwrap_or(&skill.path).to_string_lossy();
        let project = self.project_dir.to_string_lossy();
        let mut variables = vec![
            ("CLAUDE_SESSION_ID", request.session_id),
            ("DAEDALUS_SESSION_ID", request.session_id),
            ("CLAUDE_EFFORT", request.effort),
            ("DAEDALUS_EFFORT", request.effort),
            ("CLAUDE_SKILL_DIR", &folder),
            ("DAEDALUS_SKILL_DIR", &folder),
            ("CLAUDE_PROJECT_DIR", &project),
            ("DAEDALUS_PROJECT_DIR", &project),
        ];
        if let Some(origin) = &skill.origin {
            let own = origin.places().iter();
            variables.extend(own.map(|(name, value)| (&**name, &**value)));
        }
        let values = Values {
            args: request.args,
            names: &skill.arguments,
            variables: &variables,
        };
        let text = crate::expand::expand(
            skill,
            &body,
            &values,
            &self.roots.cwd,
            request.session_id,
            request.host,
        )
        .await?;
        self.hooks.add(skill.hooks.clone());
        Ok(match skill.kind {
            Kind::Skill => format!("Base directory for this skill: {folder}\n\n{}", text.trim()),
            Kind::Command => text.trim().to_owned(),
        })
    }
}

/// The key under which a `Skill` result says what the skill brings.
pub const SKILL_METADATA_KEY: &str = "dae.skill";

/// Loads a skill into the conversation.
pub(crate) struct SkillTool {
    pub extensions: Arc<Extensions>,
    pub host: Arc<dyn Host>,
}

#[derive(Deserialize)]
struct SkillInput {
    skill: String,
    #[serde(default)]
    args: String,
}

const SKILL_DESCRIPTION: &str = "\
Loads a skill: instructions written for a kind of task, with the files that go with them. The skills \
are listed in the system prompt. When one fits the task, load it before you do anything else, and \
follow it. Do not name a skill without loading it, and do not load one that is loaded already.";

impl SkillTool {
    async fn run(&self, call: Call, input: Map<String, Value>) -> ToolResult {
        let SkillInput { skill: name, args } = match arguments(&input) {
            Ok(read) => read,
            Err(why) => return call.fail(why),
        };
        let skill = crate::held(&self.extensions.skills).get(&name).cloned();
        let Some(skill) = skill else {
            return call.fail(format!(
                "There is no skill `{name}`. Use a name from the list."
            ));
        };
        if !skill.on {
            return call.fail(format!(
                "The person switched the skill `{}` off. Go on without it.",
                skill.name
            ));
        }
        if !skill.for_model {
            return call.fail(format!(
                "Only the person can start `{0}`: they type /{0}.",
                skill.name
            ));
        }
        let title = format!("Use the skill {}", skill.name);
        if let Err(refused) = call.permit(&*self.host, "Skill", &input, true, title).await {
            return *refused;
        }
        let request = Expand {
            session_id: &call.session_id,
            name: &skill.name,
            args: &args,
            effort: self.extensions.config.effort.as_deref().unwrap_or_default(),
            host: &*self.host,
        };
        let text = match self.extensions.expand_skill(&skill, &request).await {
            Ok(text) => text,
            Err(why) => return call.fail(why),
        };
        if let Some(agent) = &skill.fork {
            let fork = Fork {
                session_id: call.session_id.clone(),
                call_id: call.call_id.clone(),
                agent: agent.clone(),
                description: skill.name.clone(),
                prompt: text,
                model: skill.model.clone(),
                effort: skill.effort.clone(),
                allowed_tools: skill.allowed_tools.clone(),
            };
            return match self.host.fork(fork).await {
                Ok(answer) => call.answer(answer),
                Err(why) => call.fail(why),
            };
        }
        let mut result = call.answer(text);
        result.metadata.insert(
            SKILL_METADATA_KEY.to_owned(),
            json!({
                "name": skill.name, "path": skill.path, "allowed_tools": skill.allowed_tools,
                "disallowed_tools": skill.disallowed_tools, "model": skill.model,
                "effort": skill.effort,
            }),
        );
        result
    }
}

impl Tool for SkillTool {
    fn name(&self, _: &CallCx) -> Result<String, PortError> {
        Ok("Skill".to_owned())
    }

    fn definition(&self, _: &CallCx) -> Result<ToolDefinition, PortError> {
        let schema = json!({
            "type": "object",
            "properties": {
                "skill": {"type": "string", "description": "The name from the list"},
                "args": {"type": "string", "description": "Arguments, when the skill takes any"},
            },
            "required": ["skill"],
            "additionalProperties": false,
        });
        Ok(definition("Skill", SKILL_DESCRIPTION, schema))
    }

    /// A skill that forks, or whose commands take long, keeps its own time.
    fn should_defer(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    /// In the model's list from the first request.
    fn always_load(&self) -> bool {
        true
    }

    fn invoke<'a>(
        &'a self,
        _: &CallCx,
        context: ToolContext,
        arguments: Map<String, Value>,
    ) -> PortFuture<'a, ToolResult> {
        protocore::ports::native(async move { Ok(self.run(Call::of(&context), arguments).await) })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testing::{Asked, Folder, ScriptedHost};

    fn load(folder: &Folder, cwd: &str, trusted: bool) -> Arc<Extensions> {
        Extensions::load(folder.roots(cwd), trusted)
    }

    async fn use_skill(
        extensions: &Arc<Extensions>,
        host: Arc<ScriptedHost>,
        input: Value,
    ) -> ToolResult {
        let tool = SkillTool {
            extensions: extensions.clone(),
            host,
        };
        let call = Call {
            session_id: "s1".to_owned(),
            call_id: "c1".to_owned(),
        };
        tool.run(call, input.as_object().unwrap().clone()).await
    }

    #[test]
    fn skills_and_commands_come_from_every_folder_in_their_order() {
        let folder = Folder::new();
        let skill = |name: &str| format!("---\ndescription: from {name}\n---\nDo it.");
        folder.write("repo/.claude/skills/build/SKILL.md", &skill("claude"));
        folder.write("repo/.daedalus/skills/build/SKILL.md", &skill("ours"));
        folder.write("repo/.agents/skills/lint/SKILL.md", &skill("agents"));
        folder.write("repo/.claude/skills/test/SKILL.md", &skill("project"));
        folder.write(".claude/skills/test/SKILL.md", &skill("person"));
        folder.write("repo/.claude/commands/git/push.md", "# Push it\nNow.");
        folder.write("repo/.claude/commands/lint.md", "the skill outweighs this");
        let extensions = load(&folder, "repo", true);
        let commands: Vec<String> = extensions
            .commands()
            .iter()
            .map(|it| format!("{} {} {}", it.source, it.name, it.description))
            .collect();
        assert_eq!(
            commands,
            [
                "skill test from person",
                "skill build from ours",
                "skill lint from agents",
                "command git:push Push it",
            ]
        );
        assert!(extensions.notices().is_empty());
    }

    #[test]
    fn the_index_shortens_descriptions_before_it_drops_names() {
        let folder = Folder::new();
        for at in 0..10 {
            let text = format!(
                "---\ndescription: {}\n---\n",
                format!("word{at} ").repeat(40)
            );
            folder.write(&format!("repo/.claude/skills/skill-{at}/SKILL.md"), &text);
        }
        folder.write(
            "repo/.claude/skills/hidden/SKILL.md",
            "---\ndescription: mine\ndisable-model-invocation: true\n---\n",
        );
        let extensions = load(&folder, "repo", true);
        let whole = extensions.skill_index(100_000).unwrap();
        assert!(whole.len() > 2_000 && !whole.contains("hidden"));
        let short = extensions.skill_index(600).unwrap();
        assert!(short.chars().count() <= 600);
        assert_eq!(short.lines().count(), 10);
        assert!(short.contains("- skill-9: word9"), "{short}");
        let names = extensions.skill_index(60).unwrap();
        assert!(names.ends_with("more are not listed)"), "{names}");
        assert_eq!(load(&folder, "elsewhere", true).skill_index(100), None);
    }

    #[test]
    fn skills_of_a_folder_below_and_for_some_files_wait_for_a_touch() {
        let folder = Folder::new();
        folder.write(
            "repo/.claude/skills/deploy/SKILL.md",
            "---\ndescription: all\n---\n",
        );
        folder.write(
            "repo/.claude/skills/sql/SKILL.md",
            "---\ndescription: queries\npaths: '**/*.sql'\n---\n",
        );
        folder.write(
            "repo/web/.claude/skills/deploy/SKILL.md",
            "---\ndescription: web\n---\n",
        );
        folder.write("repo/web/app.ts", "");
        let extensions = load(&folder, "repo", true);
        assert_eq!(extensions.skill_index(1_000).unwrap(), "- deploy: all");
        let told = extensions.touched(Path::new("web/app.ts")).unwrap();
        assert!(
            told.contains("- web:deploy: web (for work in web/)"),
            "{told}"
        );
        assert!(!told.contains("sql"));
        assert_eq!(extensions.touched(Path::new("web/app.ts")), None);
        assert!(
            extensions
                .touched(Path::new("db/a.sql"))
                .unwrap()
                .contains("- sql: queries")
        );
        // What the model was given at the start is as it was.
        assert_eq!(extensions.skill_index(1_000).unwrap(), "- deploy: all");
        extensions.forget_touched();
        assert!(extensions.touched(Path::new("web/app.ts")).is_some());
    }

    #[tokio::test]
    async fn a_skill_is_loaded_with_its_folder_arguments_and_output() {
        let folder = Folder::new();
        folder.write(
            "repo/.claude/skills/review/SKILL.md",
            "---\ndescription: Reviews\nallowed-tools: Bash(git *), Read\nmodel: haiku\n---\n\
             Look at $0 in ${CLAUDE_SKILL_DIR}. State: !`git status`\n",
        );
        let extensions = load(&folder, "repo", true);
        let host = ScriptedHost::allowing();
        let input = json!({"skill": "review", "args": "main.rs"});
        let result = use_skill(&extensions, host.clone(), input).await;
        assert!(!result.is_error, "{}", result.content);
        let at = folder.path("repo/.claude/skills/review");
        assert!(
            result
                .content
                .starts_with(&format!("Base directory for this skill: {}", at.display()))
        );
        assert!(
            result
                .content
                .contains(&format!("Look at main.rs in {}.", at.display()))
        );
        assert!(result.content.contains("State: <git status>"));
        let brought = &result.metadata[SKILL_METADATA_KEY];
        assert_eq!(brought["allowed_tools"], json!(["Bash(git *)", "Read"]));
        assert_eq!(brought["model"], "haiku");
        let asked = host.asked();
        assert!(matches!(&asked[0], Asked::Permit(ask) if ask.name == "Skill" && ask.read_only));
        assert_eq!(
            asked[1],
            Asked::Shell(
                "git status".into(),
                vec!["Bash(git *)".into(), "Read".into()]
            )
        );

        // A project nobody vouched for gives its text and no rights.
        let extensions = load(&folder, "repo", false);
        assert!(extensions.skills()[0].allowed_tools.is_empty());
    }

    #[tokio::test]
    async fn a_skill_with_its_own_conversation_is_handed_over() {
        let folder = Folder::new();
        folder.write(
            "repo/.claude/skills/dig/SKILL.md",
            "---\ndescription: Digs\ncontext: fork\nagent: Explore\n---\nFind $ARGUMENTS",
        );
        let host = ScriptedHost::allowing();
        let extensions = load(&folder, "repo", true);
        let result = use_skill(
            &extensions,
            host.clone(),
            json!({"skill": "dig", "args": "gold"}),
        )
        .await;
        assert_eq!(result.content, "forked");
        let Some(Asked::Fork(fork)) = host.asked().pop() else {
            panic!("no fork")
        };
        assert_eq!(fork.agent, "Explore");
        assert!(fork.prompt.ends_with("Find gold"));
    }

    #[tokio::test]
    async fn what_is_the_persons_or_the_models_alone_stays_so() {
        let folder = Folder::new();
        folder.write(
            "repo/.claude/skills/ship/SKILL.md",
            "---\ndisable-model-invocation: true\n---\nShip",
        );
        folder.write(
            "repo/.claude/skills/lore/SKILL.md",
            "---\nuser-invocable: false\n---\nLore",
        );
        let extensions = load(&folder, "repo", true);
        let host = ScriptedHost::allowing();
        let refused = use_skill(&extensions, host.clone(), json!({"skill": "ship"})).await;
        assert!(refused.is_error && refused.content.contains("they type /ship"));
        assert!(host.asked().is_empty());
        let type_it = |name| Expand {
            session_id: "s1",
            name,
            args: "",
            effort: "",
            host: &*host,
        };
        assert!(
            extensions
                .expand(type_it("/ship"))
                .await
                .unwrap()
                .text
                .ends_with("Ship")
        );
        assert!(extensions.expand(type_it("lore")).await.is_err());
        let names: Vec<_> = extensions
            .commands()
            .into_iter()
            .map(|it| it.name)
            .collect();
        assert_eq!(names, ["ship"]);
    }

    #[tokio::test]
    async fn a_skill_that_is_off_is_neither_told_nor_run() {
        let folder = Folder::new();
        let skill = "---\ndescription: it\n---\nDo it.";
        folder.write("repo/.claude/skills/ship/SKILL.md", skill);
        folder.write("repo/.claude/skills/lint/SKILL.md", skill);
        let running = load(&folder, "repo", true);
        running.set_skill("ship", false).unwrap();
        assert!(running.set_skill("nothing", false).is_err());
        let next = load(&folder, "repo", true);
        assert_eq!(next.skill_index(1_000).unwrap(), "- lint: it");
        let host = ScriptedHost::allowing();
        for extensions in [&running, &next] {
            let names: Vec<_> = extensions
                .commands()
                .into_iter()
                .map(|it| it.name)
                .collect();
            assert_eq!(names, ["lint"]);
            let refused = use_skill(extensions, host.clone(), json!({"skill": "ship"})).await;
            assert!(refused.is_error && refused.content.contains("switched"));
            let typed = Expand {
                session_id: "s1",
                name: "ship",
                args: "",
                effort: "",
                host: &*host,
            };
            let refused = extensions.expand(typed).await.map(|it| it.text);
            assert!(refused.unwrap_err().contains("/skills"));
        }
        assert!(host.asked().is_empty());

        // Without any that the model may start there is no tool for them either.
        next.set_skill("lint", false).unwrap();
        let tools = load(&folder, "repo", true).tools(host);
        assert_eq!(tools.len(), 2);
        next.set_skill("ship", true).unwrap();
        let index = load(&folder, "repo", true).skill_index(1_000);
        assert_eq!(index.unwrap(), "- ship: it");
    }

    #[tokio::test]
    async fn a_command_whose_shell_line_fails_is_not_sent() {
        let folder = Folder::new();
        folder.write("repo/.claude/commands/state.md", "State: !`false`");
        folder.write(
            "repo/.claude/commands/fix.md",
            "Fix #$ARGUMENTS as @notes.md says",
        );
        folder.write("repo/notes.md", "Carefully.");
        let extensions = load(&folder, "repo", true);
        let host = ScriptedHost::allowing();
        let expand = |name, args| Expand {
            session_id: "s1",
            name,
            args,
            effort: "",
            host: &*host,
        };
        assert!(extensions.expand(expand("state", "")).await.is_err());
        let text = extensions.expand(expand("fix", "12")).await.unwrap().text;
        assert!(text.starts_with("Fix #12 as @notes.md says"), "{text}");
        assert!(text.contains("Carefully."), "{text}");
    }

    #[test]
    fn a_skill_that_came_with_the_program_gives_way() {
        let folder = Folder::new();
        for name in ["writing", "charts", "deploy"] {
            let text = format!("---\ndescription: {name} of the program\n---\nA");
            folder.write(&format!("data/skills/set/{name}/SKILL.md"), &text);
        }
        folder.write(
            "repo/.claude/skills/writing/SKILL.md",
            "---\ndescription: Ours\n---\nB",
        );
        folder.write(
            "repo/web/.claude/skills/deploy/SKILL.md",
            "---\ndescription: Deploys the site\n---\nC",
        );
        let extensions = load(&folder, "repo", true);
        let found = |name: &str| {
            let skills = extensions.skills();
            let skill = skills.into_iter().find(|it| it.name == name).unwrap();
            (skill.description, skill.scope)
        };
        assert_eq!(found("writing"), ("Ours".to_owned(), Scope::Project));
        assert_eq!(found("charts").1, Scope::Builtin);
        // Met while the agent works, the project's still comes first.
        extensions.touched(Path::new("web/a.ts"));
        assert_eq!(found("deploy").0, "Deploys the site");
        assert_eq!(extensions.skills().len(), 3);
    }

    #[test]
    fn one_of_the_person_is_switched_for_every_folder_and_one_of_the_project_for_this() {
        let folder = Folder::new();
        for path in [
            "config/skills/mine",
            "repo/.claude/skills/ours",
            "other/.claude/skills/ours",
        ] {
            folder.write(&format!("{path}/SKILL.md"), "Text");
        }
        let first = load(&folder, "repo", true);
        first.set_skill("mine", false).unwrap();
        first.set_skill("ours", false).unwrap();
        let on = |cwd: &str| -> Vec<(String, bool)> {
            let skills = load(&folder, cwd, true).skills().into_iter();
            skills.map(|it| (it.name, it.on)).collect()
        };
        let both = |mine, ours| vec![("mine".to_owned(), mine), ("ours".to_owned(), ours)];
        assert_eq!(on("repo"), both(false, false));
        assert_eq!(on("other"), both(false, true));
        first.set_skill("mine", true).unwrap();
        assert_eq!(on("other"), both(true, true));
    }

    #[tokio::test]
    async fn one_that_is_installed_can_be_used_in_the_same_conversation() {
        let folder = Folder::new();
        folder.write(
            "config/skills/old/SKILL.md",
            "---\ndescription: Old\n---\nA",
        );
        let extensions = load(&folder, "repo", true);
        assert_eq!(extensions.reload(), None);
        folder.write(
            "config/skills/new/SKILL.md",
            "---\ndescription: New\n---\nB",
        );
        let news = extensions.reload().unwrap();
        assert!(
            news.contains("- new: New") && !news.contains("- old:"),
            "{news}"
        );
        assert_eq!(extensions.reload(), None);
        let host = ScriptedHost::allowing();
        let result = use_skill(&extensions, host, json!({"skill": "new"})).await;
        assert!(!result.is_error);
    }
}
