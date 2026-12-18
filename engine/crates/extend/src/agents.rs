//! Agent definitions: `agents/*.md`, and the three that come with the program.

use std::path::{Path, PathBuf};

use crate::frontmatter::{self, Document};
use crate::hooks::HookTable;
use crate::packages::{Package, Part};
use crate::roots::{Notice, Reader, Roots, Scope, Unread, files_below, folders};

/// How little a subagent may do without a question, the least first. A definition can only take away
/// from what the session has: one that came with a repository must not open what the person did not.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum AgentMode {
    Plan,
    Ask,
    AcceptEdits,
}

impl AgentMode {
    /// `None` for `auto`, which is no limit. The error says why a word is not used.
    fn parse(text: &str) -> Result<Option<Self>, String> {
        Ok(match text {
            "plan" => Some(Self::Plan),
            "default" | "manual" | "ask" => Some(Self::Ask),
            "acceptEdits" | "accept-edits" => Some(Self::AcceptEdits),
            "auto" => None,
            "bypassPermissions" | "bypass" => {
                return Err(format!(
                    "has the `permissionMode` {text}, which only the person can give at the start: \
                     it works in the session's mode"
                ));
            }
            _ => {
                return Err(format!(
                    "has the `permissionMode` {text}, which is none of plan, default and \
                     acceptEdits: it works in the session's mode"
                ));
            }
        })
    }

    pub fn name(self) -> &'static str {
        match self {
            Self::Plan => "plan",
            Self::Ask => "ask",
            Self::AcceptEdits => "accept-edits",
        }
    }

    /// The guard that holds for an agent of this mode in a session with `guard`. Where the person
    /// wants no questions at all, a definition does not bring them back; one that only plans still
    /// only plans.
    pub fn within(self, guard: &str) -> &str {
        match (self, guard) {
            (_, "plan") => guard,
            (Self::Plan, _) => self.name(),
            (_, "ask" | "bypass") => guard,
            _ => self.name(),
        }
    }
}

/// A kind of subagent the main one can start.
#[derive(Clone)]
pub struct AgentDefinition {
    pub name: String,
    /// When to use it, for the model that chooses.
    pub description: String,
    /// The only tools it has; `None` is all of them.
    pub tools: Option<Vec<String>>,
    pub disallowed_tools: Vec<String>,
    /// As written: an id, a family name such as `haiku`, or `None` for the one of the conversation.
    pub model: Option<String>,
    pub effort: Option<String>,
    pub max_turns: Option<u64>,
    /// Skills whose whole text it starts with.
    pub skills: Vec<String>,
    pub background: bool,
    /// It starts without the instruction files.
    pub omit_instructions: bool,
    pub permission_mode: Option<AgentMode>,
    pub color: Option<String>,
    /// Called while it runs, next to the session's: see [`crate::Hooks::with`].
    pub hooks: HookTable,
    /// Its system prompt. Empty for `general-purpose`, which works as the main agent does.
    pub prompt: String,
    pub scope: Scope,
    pub path: Option<PathBuf>,
}

impl AgentDefinition {
    /// Whether it has this tool. What is disallowed is taken away first, so a tool in both lists is
    /// gone.
    pub fn admits(&self, tool: &str) -> bool {
        !self.disallowed_tools.iter().any(|name| covers(name, tool))
            && self
                .tools
                .as_ref()
                .is_none_or(|names| names.iter().any(|name| covers(name, tool)))
    }

    fn builtin(name: &str, description: &str, prompt: &str) -> Self {
        Self {
            name: name.to_owned(),
            description: description.to_owned(),
            tools: None,
            disallowed_tools: Vec::new(),
            model: None,
            effort: None,
            max_turns: None,
            skills: Vec::new(),
            background: false,
            omit_instructions: false,
            permission_mode: None,
            color: None,
            hooks: HookTable::default(),
            prompt: prompt.to_owned(),
            scope: Scope::Builtin,
            path: None,
        }
    }
}

/// Whether an entry of a list of tools means `tool`.
///
/// `Bash`, `Bash(git *)` (the whole tool: an agent's list chooses tools, rules choose calls),
/// `mcp__server`, `mcp__server__*`, `mcp__*` and `*`.
pub fn covers(name: &str, tool: &str) -> bool {
    let name = name.split('(').next().unwrap_or(name).trim();
    name == "*"
        || name == tool
        || crate::rules::same_tool(name, crate::rules::known_as(tool))
        || name
            .strip_suffix('*')
            .is_some_and(|start| tool.starts_with(start))
        || (name.starts_with("mcp__")
            && tool
                .strip_prefix(name)
                .is_some_and(|rest| rest.starts_with("__")))
}

const EXPLORE: &str = "\
You search a codebase to answer one question for another agent. You cannot change anything: you have \
no tool that writes, and you must not use the shell for anything but reading (`ls`, `git log`, \
`git diff`, `find`, `cat`).

Work from wide to narrow. Find names and places with Glob and Grep first, then read only the parts \
that matter. Run searches that do not depend on each other in one step. If the first names you try \
are not there, try how else the thing may be called.

Your last message is all the other agent sees. Give it the answer, then the places that prove it as \
absolute paths with line numbers, with code only where its exact words matter. Say what you looked \
for and did not find. Write no files.";

const QUICK: &str = "\
You answer one question for another agent, from what it gives you: text in its message, or files it \
names. Read no more than the question needs. Your last message is all the other agent sees: the \
answer first, then what it rests on, in as few words as carry it. If what you have does not settle \
the question, say so and say what is missing; do not guess.";

/// What the engine starts with, before the files are read.
fn builtins() -> Vec<AgentDefinition> {
    let mut explore = AgentDefinition::builtin(
        "explore",
        "Read-only search of the codebase. Use it when an answer means looking through many files \
         and only the conclusion matters. Say how thorough to be: quick, medium or very thorough.",
        EXPLORE,
    );
    explore.tools = Some(
        ["Read", "Grep", "Glob", "Bash", "WebFetch", "WebSearch"]
            .map(str::to_owned)
            .to_vec(),
    );
    // It looks for facts; the project's rules for writing code would only cost tokens.
    explore.omit_instructions = true;
    // Not a tool of its own: it differs from the others by its model and by what it may use, and that
    // is what a definition says.
    let mut quick = AgentDefinition::builtin(
        "quick",
        "One question on the small model, seconds and little money: sum up, compare, extract or check \
         a text you paste into the prompt or a file you name. It can only read.",
        QUICK,
    );
    quick.tools = Some(["Read", "Grep", "Glob"].map(str::to_owned).to_vec());
    quick.model = Some("small".to_owned());
    quick.omit_instructions = true;
    vec![
        AgentDefinition::builtin(
            "general-purpose",
            "Any task of several steps, with every tool. Use it for work that can go on beside \
             yours, or whose details you do not need to see.",
            "",
        ),
        explore,
        quick,
    ]
}

/// Every agent, the built-in ones first. A project's definition outweighs the person's, the
/// nearest folder outweighs the ones above, and any of them replaces a built-in of that name.
pub(crate) fn load(
    roots: &Roots,
    reader: &Reader,
    trusted: bool,
    packages: &[Package],
    notices: &mut Vec<Notice>,
) -> Vec<AgentDefinition> {
    let mut agents = builtins();
    let mut places = Vec::new();
    if let Some(home) = &roots.home {
        places.push((home.join(".claude/agents"), Scope::User));
    }
    places.push((roots.config_dir.join("agents"), Scope::User));
    for folder in folders(&roots.cwd) {
        places.push((folder.join(".claude/agents"), Scope::Project));
        places.push((folder.join(".daedalus/agents"), Scope::Project));
    }
    for (place, scope) in places {
        for path in files_below(&place, "md", 8) {
            let document = match reader.read(&path, scope) {
                Ok((text, _)) => frontmatter::parse(&text),
                Err(Unread::Missing) => continue,
                Err(Unread::Refused(why)) => {
                    notices.push(Notice::new(&path, None, why));
                    continue;
                }
            };
            match read(
                &document,
                &path,
                scope,
                trusted || scope == Scope::User,
                notices,
            ) {
                Ok(agent) => {
                    agents.retain(|it| !it.name.eq_ignore_ascii_case(&agent.name));
                    agents.push(agent);
                }
                Err(why) => notices.push(Notice::new(&path, Some(1), why)),
            }
        }
    }
    for package in packages {
        for part in &package.agents {
            let path = package.path(part);
            let Ok((text, _)) = reader.read(&path, Scope::Package) else {
                notices.push(Notice::new(
                    &path,
                    None,
                    "is not there any more: not an agent",
                ));
                continue;
            };
            let document = frontmatter::parse(&text);
            agents.push(of_package(&document, package, part, path));
        }
    }
    agents
}

/// An agent of a package, as Claude Code takes it: one that lacks a name or cannot be read goes by its
/// file. Its hooks and its permission mode do not count, because the person was not asked about them.
fn of_package(
    document: &Document,
    package: &Package,
    part: &Part,
    path: PathBuf,
) -> AgentDefinition {
    let origin = package.origin();
    let list = |name: &str| document.list(name, frontmatter::tools);
    let about = || format!("Agent of the package {}", package.name);
    let description = document.text("description").unwrap_or_else(about);
    let prompt = origin.place(document.body.trim());
    AgentDefinition {
        tools: list("tools"),
        disallowed_tools: list("disallowedTools").unwrap_or_default(),
        model: document.text("model").filter(|model| model != "inherit"),
        effort: document.text("effort"),
        max_turns: document.number("maxTurns").filter(|turns| *turns > 0),
        skills: list("skills").unwrap_or_default(),
        background: document.flag("background").unwrap_or(false),
        omit_instructions: document.flag("omitClaudeMd").unwrap_or(false),
        color: document.text("color"),
        scope: Scope::Package,
        path: Some(path),
        ..AgentDefinition::builtin(&origin.named(&part.name), &description, &prompt)
    }
}

fn read(
    document: &Document,
    path: &Path,
    scope: Scope,
    trusted: bool,
    notices: &mut Vec<Notice>,
) -> Result<AgentDefinition, String> {
    if let Some(problem) = &document.problem {
        return Err(format!(
            "has a front matter that cannot be read ({problem}): not an agent"
        ));
    }
    let name = document.text("name").ok_or("has no `name`: not an agent")?;
    if name.starts_with('-') || name.contains([':', '<', '>']) || name.chars().count() > 256 {
        return Err(format!(
            "has the name `{name}`, which cannot be used: not an agent"
        ));
    }
    let description = document
        .text("description")
        .ok_or("has no `description`: not an agent")?;
    let hooks = match document.field("hooks") {
        Some(hooks) if trusted => {
            let (table, problems) = HookTable::read(hooks, path, scope);
            for (at, message) in problems {
                let message = format!("`{}` {message}: not used", at.join("."));
                notices.push(Notice::new(path, None, message));
            }
            table.of_an_agent()
        }
        _ => HookTable::default(),
    };
    let list = |name: &str| document.list(name, frontmatter::tools);
    let mode = document.text("permissionMode");
    let permission_mode = match mode.map_or(Ok(None), |mode| AgentMode::parse(&mode)) {
        Ok(mode) => mode,
        Err(why) => {
            notices.push(Notice::new(path, None, why));
            None
        }
    };
    Ok(AgentDefinition {
        name,
        description,
        tools: list("tools"),
        disallowed_tools: list("disallowedTools").unwrap_or_default(),
        model: document.text("model").filter(|model| model != "inherit"),
        effort: document.text("effort"),
        max_turns: document.number("maxTurns").filter(|turns| *turns > 0),
        skills: list("skills").unwrap_or_default(),
        background: document.flag("background").unwrap_or(false),
        omit_instructions: document.flag("omitClaudeMd").unwrap_or(false),
        permission_mode,
        color: document.text("color"),
        hooks,
        prompt: document.body.trim().to_owned(),
        scope,
        path: Some(path.to_owned()),
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::hooks::Event;
    use crate::testing::Folder;

    fn load_all(folder: &Folder, trusted: bool) -> (Vec<AgentDefinition>, Vec<Notice>) {
        let roots = folder.roots("repo");
        let mut notices = Vec::new();
        let agents = load(
            &roots,
            &Reader::new(&roots.cwd, trusted),
            trusted,
            &[],
            &mut notices,
        );
        (agents, notices)
    }

    #[test]
    fn who_may_not_run_commands_may_not_check_with_one() {
        assert!(covers("Bash", "Verify") && covers("Bash(git *)", "Verify"));
        assert!(covers("Verify", "Verify") && !covers("Verify", "Bash"));
        assert!(!covers("Read", "Verify"));
        assert!(covers("Bash", "Service") && !covers("Service", "Bash"));
    }

    #[test]
    fn a_definition_is_read_and_the_nearer_one_wins() {
        let folder = Folder::new();
        folder.write(
            "repo/.claude/agents/review/code.md",
            "---\nname: reviewer\ndescription: Reviews: carefully\ntools: Read, Bash(git *), mcp__db\n\
             disallowedTools: [Grep]\nmodel: haiku\nmaxTurns: 5\npermissionMode: plan\n\
             hooks:\n  Stop:\n    - hooks:\n        - type: command\n          command: 'true'\n\
             ---\nYou review.\n",
        );
        folder.write(
            ".claude/agents/mine.md",
            "---\nname: reviewer\ndescription: The person's\n---\nOther",
        );
        folder.write("repo/.claude/agents/README.md", "Notes");
        let (agents, notices) = load_all(&folder, true);
        let names: Vec<_> = agents.iter().map(|agent| agent.name.as_str()).collect();
        assert_eq!(
            names,
            vec!["general-purpose", "explore", "quick", "reviewer"]
        );
        let agent = &agents[3];
        assert_eq!(agent.description, "Reviews: carefully");
        assert_eq!(
            (agent.model.as_deref(), agent.max_turns),
            (Some("haiku"), Some(5))
        );
        assert_eq!(agent.prompt, "You review.");
        assert_eq!(agent.hooks.list()[0].event, Event::SubagentStop);
        for (tool, has) in [
            ("Read", true),
            ("Bash", true),
            ("Grep", false),
            ("Edit", false),
            ("mcp__db__query", true),
            ("mcp__dbx__query", false),
        ] {
            assert_eq!(agent.admits(tool), has, "{tool}");
        }
        assert_eq!(notices.len(), 1, "the file that is no agent is named");
        let (agents, _) = load_all(&folder, false);
        assert_eq!(agents[3].permission_mode, Some(AgentMode::Plan));
        assert!(agents[3].hooks.is_empty());
    }

    #[test]
    fn a_mode_only_takes_away() {
        let folder = Folder::new();
        for mode in [
            "default",
            "acceptEdits",
            "bypassPermissions",
            "dontAsk",
            "auto",
        ] {
            folder.write(
                &format!("repo/.claude/agents/{mode}.md"),
                &format!("---\nname: {mode}\ndescription: it\npermissionMode: {mode}\n---\nWork."),
            );
        }
        let (agents, notices) = load_all(&folder, true);
        let mode = |name: &str| {
            let agent = agents.iter().find(|agent| agent.name == name);
            agent.unwrap().permission_mode
        };
        assert_eq!(mode("default"), Some(AgentMode::Ask));
        assert_eq!(mode("acceptEdits"), Some(AgentMode::AcceptEdits));
        for unlimited in ["bypassPermissions", "dontAsk", "auto"] {
            assert_eq!(mode(unlimited), None);
        }
        assert_eq!(notices.len(), 2);
        for (mode, guard, holds) in [
            (AgentMode::Plan, "bypass", "plan"),
            (AgentMode::Ask, "auto", "ask"),
            (AgentMode::Ask, "plan", "plan"),
            (AgentMode::Ask, "bypass", "bypass"),
            (AgentMode::AcceptEdits, "ask", "ask"),
            (AgentMode::AcceptEdits, "auto", "accept-edits"),
        ] {
            assert_eq!(mode.within(guard), holds, "{mode:?} in {guard}");
        }
    }

    #[test]
    fn explore_cannot_write_and_can_be_replaced() {
        let folder = Folder::new();
        let explore = &load_all(&folder, true).0[1];
        assert!(explore.admits("Grep") && !explore.admits("Edit") && !explore.admits("Task"));
        folder.write(
            "repo/.claude/agents/Explore.md",
            "---\nname: Explore\ndescription: Ours\n---\nLook.",
        );
        let (agents, _) = load_all(&folder, true);
        assert_eq!(agents.len(), 3);
        assert_eq!(agents[2].description, "Ours");
    }
}
