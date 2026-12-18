//! Everything the engine says to a model, as text files, and the order they are put together in.
//!
//! The system prompt is fixed when the session opens: what never changes first, then the
//! environment, then the project's instructions. A later change is told in the next message, never
//! here, because one changed byte at the front makes a provider read the whole conversation anew.

use std::path::Path;

use dae_extend::{AgentDefinition, Extensions, TimeRange};
use dae_providers::ENVIRONMENT;

use crate::tuning;

pub const SYSTEM: &str = include_str!("system.txt");
pub const TASK: &str = include_str!("task.txt");
pub const COMPACT: &str = include_str!("compact.txt");
pub const TITLE: &str = include_str!("title.txt");
pub const SUGGEST: &str = include_str!("suggest.txt");
pub const PLAN: &str = include_str!("plan.txt");
pub const SIDE: &str = include_str!("side.txt");
pub const LAST_ANSWER: &str = include_str!("last_answer.txt");
pub const GOAL: &str = include_str!("goal.txt");
pub const GOAL_JUDGE: &str = include_str!("goal_judge.txt");

const ALONE: &str = "\n- Nobody is at the terminal, so there is no one to ask and no AskUser. Decide yourself, and say in your answer what you assumed. The run ends with your answer and background commands end with it: wait for those that matter.";
const REACHES: &str = "\n# Tools outside your list\nCallTool reaches tools that are not in your list. Their names are announced in the conversation as they come; with a name alone it tells you the tool's arguments. Use them as you would your own: where one of them fits, it beats a workaround in the shell.\n";
/// For a subagent, which proposes nothing to the person.
pub const PLANS: &str = "You work in plan mode: read and search, but change nothing. Edits are refused. Put what should be changed, and where, into your report.";
const PLAN_OFF: &str = "Plan mode is off: you may change things again.";

/// The note that tells of another guard, when there is something to tell.
pub fn guard_note(guard: &str, told: &str) -> Option<&'static str> {
    if guard == told {
        None
    } else if guard == "plan" {
        Some(PLAN.trim())
    } else {
        (told == "plan").then_some(PLAN_OFF)
    }
}

/// The guard a conversation believes to be in force: `plan` or nothing.
pub fn guard_told(texts: impl DoubleEndedIterator<Item = String>) -> &'static str {
    let last = texts.rev().find_map(|text| {
        let (on, off) = (text.rfind(PLAN.trim()), text.rfind(PLAN_OFF));
        (on.is_some() || off.is_some()).then_some(on > off)
    });
    if last == Some(true) { "plan" } else { "" }
}

/// The system prompt in its parts, kept apart so `session.context` can weigh them.
#[derive(Clone, Debug, Default)]
pub struct SystemPrompt {
    pub core: String,
    pub instructions: String,
    pub skills: String,
    /// What the client's components say of themselves. It stands last, because it is what changes
    /// most often from one session to the next.
    pub notes: String,
}

impl SystemPrompt {
    /// `reaches` says that there may be tools outside the list.
    pub fn main(
        environment: &str,
        extensions: &Extensions,
        append: Option<&str>,
        headless: bool,
        reaches: bool,
    ) -> Self {
        let mut instructions = instructions(&extensions.instructions_text());
        if let Some(append) = append.filter(|text| !text.trim().is_empty()) {
            instructions.push_str("\n\n");
            instructions.push_str(append.trim());
        }
        Self {
            core: format!(
                "{SYSTEM}{}{ENVIRONMENT}{environment}{}",
                if reaches { REACHES } else { "" },
                if headless { ALONE } else { "" }
            ),
            instructions,
            skills: skills(extensions),
            notes: String::new(),
        }
    }

    /// The prompt of a subagent: what holds for all of them, and its definition's own text.
    pub fn task(environment: &str, extensions: &Extensions, agent: &AgentDefinition) -> Self {
        let own = match agent.prompt.trim() {
            "" => String::new(),
            own => format!("\n{own}\n"),
        };
        Self {
            core: format!("{TASK}{own}{ENVIRONMENT}{environment}"),
            instructions: if agent.omit_instructions {
                String::new()
            } else {
                instructions(&extensions.instructions_text())
            },
            skills: if agent.admits("Skill") {
                skills(extensions)
            } else {
                String::new()
            },
            notes: String::new(),
        }
    }

    pub fn text(&self) -> String {
        let mut text = self.core.clone();
        for part in [&self.instructions, &self.skills, &self.notes] {
            if !part.is_empty() {
                text.push_str("\n\n");
                text.push_str(part.trim());
            }
        }
        text
    }
}

fn instructions(files: &str) -> String {
    if files.is_empty() {
        return String::new();
    }
    format!(
        "# Instructions\nThe person wrote these for you. They go before your own habits; where two disagree, the later one counts.\n\n{files}"
    )
}

fn skills(extensions: &Extensions) -> String {
    let Some(index) = extensions.skill_index(tuning::SKILL_INDEX_CHARS) else {
        return String::new();
    };
    format!(
        "# Skills\nInstructions for particular kinds of work. When one fits, load it with the Skill tool before you begin.\n{index}"
    )
}

/// What the machine looked like when the session was made. It is stored with the session, so a
/// session taken up again tomorrow begins with the same bytes.
pub fn environment(cwd: &str, branch: &str) -> String {
    let shell = std::env::var("SHELL").unwrap_or_default();
    let shell = Path::new(&shell).file_name().map_or_else(
        || default_shell().to_owned(),
        |name| name.to_string_lossy().into_owned(),
    );
    let git = match branch {
        "" => "not a git repository".to_owned(),
        branch => format!("git repository, on branch {branch} when the session began"),
    };
    format!(
        "- Working directory: {cwd} ({git})\n- System: {} {}, shell {shell}\n- Date when the session began: {}",
        std::env::consts::OS,
        std::env::consts::ARCH,
        today(),
    )
}

fn default_shell() -> &'static str {
    if cfg!(windows) { "powershell" } else { "sh" }
}

pub fn today() -> String {
    jiff::Zoned::now().date().to_string()
}

/// The goal and how it is worked toward: when it is set, and again when a summary took that away.
pub fn goal(text: &str) -> String {
    GOAL.trim().replace("{goal}", text)
}

/// The question to a model whose provider searches for it.
pub fn search(query: &str, within: Option<TimeRange>) -> String {
    let within = within.map_or_else(String::new, |it| {
        format!("Use only pages published within the last {}. ", it.name())
    });
    format!(
        "Search the web for this and report what you find:\n\n{query}\n\n{within}The report goes to another agent at work, not to a person. Give the facts the pages state, with names, versions, dates and numbers, and quote short passages where the wording matters. Say which page each fact is from, and where pages disagree. Say so when nothing answers the question. Ask nothing back."
    )
}

/// What a model must know of a conversation that began in another program.
pub fn imported(program: &str) -> String {
    format!(
        "Everything before this message took place in {program} and was brought over here. Where its tools are the same as yours their calls stand as calls of yours; what any other tool did is told in [brackets], which is not a way to call one. Files may have changed since, so read them again before you edit them."
    )
}

/// A fact from the engine, in the form the system prompt announces.
pub fn note(text: &str) -> String {
    format!("<note>\n{}\n</note>", text.trim())
}
