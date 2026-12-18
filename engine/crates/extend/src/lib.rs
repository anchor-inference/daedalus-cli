//! What the person and the project add to the agent: instructions, skills, commands, agents, hooks,
//! MCP and the web tools.

use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};

use protocore::ports::tools::Tool;
use serde::Serialize;

mod agents;
mod answers;
mod config;
mod expand;
mod frontmatter;
mod hooks;
mod host;
mod instructions;
mod mcp;
mod process;
mod roots;
mod rules;
mod skills;
mod switches;
#[cfg(test)]
mod testing;
mod web;

pub use agents::{AgentDefinition, AgentMode, covers};
pub use config::{Compaction, Config, GoalLimits, Permissions};
pub use hooks::{
    Event, HookEvent, HookInfo, HookTable, Hooks, Moment, Outcome, Permission, Report, Went,
};
pub use host::{Ask, Fork, Gate, Host, Search, Verdict};
pub use instructions::{Beside, InstructionFile};
pub use mcp::{McpHub, ServerConfig, ServerInfo, ServerState, Toolbox, Transport};
pub use roots::{CommandLine, Env, Notice, Roots, Scope};
pub use skills::{Expand, Expanded, Kind, SKILL_METADATA_KEY, Skill};
pub use web::{SearchConfig, WebConfig};

use instructions::Instructions;
use roots::{Reader, folders, tidy};
use skills::{SkillTool, Skills};

/// Everything the person and the project add for one session's folder.
pub struct Extensions {
    roots: Roots,
    project_dir: PathBuf,
    config: Config,
    notices: Mutex<Vec<Notice>>,
    instructions: Mutex<Instructions>,
    skills: Mutex<Skills>,
    agents: Vec<AgentDefinition>,
    hooks: Arc<Hooks>,
    mcp: Arc<McpHub>,
    search: Option<web::Engine>,
}

/// A line of the person's menu: `commands.list`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct CommandInfo {
    pub name: String,
    pub description: String,
    /// What to type after it, as a hint.
    pub args: String,
    /// `command`, `skill` or `mcp`.
    pub source: &'static str,
    pub scope: Scope,
}

impl Extensions {
    /// Reads everything there is for the folder. Nothing is started and nothing fails: what is
    /// wrong ends up in [`Extensions::notices`].
    ///
    /// `trusted` says the person has vouched for the folder. Without it the project contributes
    /// text alone: no hooks, servers, variables or permission rules, and no file from outside it.
    pub fn load(roots: Roots, trusted: bool) -> Arc<Self> {
        let config::Loaded {
            config,
            mut notices,
            project_dir,
        } = config::load(&roots, trusted);
        let reader = Reader::new(&folders(&roots.cwd)[0], trusted);
        let instructions = Instructions::load(
            &roots,
            reader.clone(),
            &config.instruction_excludes,
            &mut notices,
        );
        let skills = Skills::load(&roots, reader.clone(), trusted, &mut notices);
        let agents = agents::load(&roots, &reader, trusted, &mut notices);
        let hooks = Hooks::new(
            config.hooks.clone(),
            &project_dir,
            roots.env.clone(),
            &config.env,
        );
        let mcp = McpHub::new(&config, &roots, &project_dir);
        let search = web::Engine::choose(&config, &roots).unwrap_or_else(|why| {
            let path = roots.config_dir.join("config.json");
            notices.push(Notice::new(&path, None, format!("{why}: not used")));
            None
        });
        Arc::new(Self {
            project_dir,
            config,
            notices: Mutex::new(notices),
            instructions: Mutex::new(instructions),
            skills: Mutex::new(skills),
            agents,
            hooks: Arc::new(hooks),
            mcp,
            search,
            roots,
        })
    }

    /// What hooks and skills know as `CLAUDE_PROJECT_DIR`: the folder the project's settings lie
    /// in, or the repository's root.
    pub fn project_dir(&self) -> &Path {
        &self.project_dir
    }

    pub fn config(&self) -> &Config {
        &self.config
    }

    /// What was wrong with the files, each said once: the list is empty afterwards.
    pub fn notices(&self) -> Vec<Notice> {
        std::mem::take(&mut *held(&self.notices))
    }

    /// The instruction files for the system prompt, in its order. The same for the whole session.
    pub fn instructions(&self) -> Vec<InstructionFile> {
        held(&self.instructions).startup().to_vec()
    }

    /// Those files as one text, each under its path.
    pub fn instructions_text(&self) -> String {
        instructions::rendered(held(&self.instructions).startup())
    }

    /// The skills the model may start, a line each, within `max_chars`. `None` when there are none.
    pub fn skill_index(&self, max_chars: usize) -> Option<String> {
        held(&self.skills).index(max_chars)
    }

    /// What applies from now on because a tool touched this file: instructions of its folder, rules
    /// for such files, skills that go with them. To be sent as a message; each is given once.
    pub fn touched(&self, path: &Path) -> Option<String> {
        let path = tidy(&self.roots.cwd.join(path));
        let mut notices = Vec::new();
        let files = held(&self.instructions).touched(&path, &mut notices);
        let skills = held(&self.skills).touched(&path, &mut notices);
        held(&self.notices).extend(notices);
        let mut parts = Vec::new();
        if !files.is_empty() {
            parts.push(instructions::told(&path, &files));
        }
        if !skills.is_empty() {
            let lines: Vec<String> = skills
                .iter()
                .map(|skill| skills::line(skill, usize::MAX))
                .collect();
            parts.push(format!(
                "These skills go with the files you are working on:\n\n{}",
                lines.join("\n")
            ));
        }
        (!parts.is_empty()).then(|| parts.join("\n\n"))
    }

    /// The same for a subagent's conversation, which begins without any.
    pub fn beside(&self) -> Beside {
        held(&self.instructions).beside()
    }

    /// After a compaction the messages of [`Extensions::touched`] are gone: the next touch gives
    /// them again.
    pub fn forget_touched(&self) {
        held(&self.instructions).forget_touched();
        held(&self.skills).forget_touched();
    }

    pub fn skills(&self) -> Vec<Skill> {
        held(&self.skills).list().to_vec()
    }

    /// Turns a skill on or off, for this folder and from now on. What the system prompt of a running
    /// conversation lists stays as it is, so that its cache does; one that is off does not start.
    pub fn set_skill(&self, name: &str, on: bool) -> Result<(), String> {
        held(&self.skills).set(name, on)
    }

    /// What the person can type after a slash.
    pub fn commands(&self) -> Vec<CommandInfo> {
        let mut commands: Vec<CommandInfo> = held(&self.skills)
            .list()
            .iter()
            .filter(|skill| skill.for_person && skill.on)
            .map(|skill| CommandInfo {
                name: skill.name.clone(),
                description: skill.description.clone(),
                args: skill.argument_hint.clone().unwrap_or_default(),
                source: match skill.kind {
                    Kind::Skill => "skill",
                    Kind::Command => "command",
                },
                scope: skill.scope,
            })
            .collect();
        commands.extend(self.mcp.prompts());
        commands
    }

    /// Makes a command, a skill or an MCP server's prompt the person typed into the text to send.
    /// A skill with `fork` set is the engine's to run in a subagent.
    pub async fn expand(&self, request: Expand<'_>) -> Result<Expanded, String> {
        let name = request.name.trim_start_matches('/');
        let skill = held(&self.skills)
            .get(name)
            .filter(|skill| skill.for_person)
            .cloned();
        if let Some(skill) = skill {
            if !skill.on {
                return Err(skills::off(&skill.name));
            }
            let text = self.expand_skill(&skill, &request).await?;
            return Ok(Expanded {
                text,
                skill: Some(skill),
            });
        }
        match self.mcp.prompt(name, request.args).await {
            Some(text) => Ok(Expanded {
                text: text?,
                skill: None,
            }),
            None => Err(format!("There is no command /{name}.")),
        }
    }

    /// The whole text of a skill, whoever may start it: what an agent's definition names under
    /// `skills` is in its conversation from the beginning.
    pub async fn skill_text(&self, request: Expand<'_>) -> Result<String, String> {
        let skill = held(&self.skills).get(request.name).cloned();
        match skill {
            Some(skill) if !skill.on => Err(skills::off(&skill.name)),
            Some(skill) => self.expand_skill(&skill, &request).await,
            None => Err(format!("There is no skill `{}`.", request.name)),
        }
    }

    pub fn agents(&self) -> Vec<AgentDefinition> {
        self.agents.clone()
    }

    /// An agent by its name, in whatever case: models write both `Explore` and `explore`.
    pub fn agent(&self, name: &str) -> Option<AgentDefinition> {
        let exact = self.agents.iter().find(|agent| agent.name == name);
        exact
            .or_else(|| {
                self.agents
                    .iter()
                    .find(|it| it.name.eq_ignore_ascii_case(name))
            })
            .cloned()
    }

    pub fn hooks(&self) -> Arc<Hooks> {
        self.hooks.clone()
    }

    pub fn mcp(&self) -> Arc<McpHub> {
        self.mcp.clone()
    }

    /// Whether the person set up a search service. Otherwise `WebSearch` asks the host, and is of
    /// use only with a model whose provider searches.
    pub fn searches(&self) -> bool {
        self.search.is_some()
    }

    /// `Skill` when there is one the model may start, `WebFetch` and `WebSearch`.
    pub fn tools(self: &Arc<Self>, host: Arc<dyn Host>) -> Vec<Arc<dyn Tool>> {
        let mut tools: Vec<Arc<dyn Tool>> = Vec::new();
        if held(&self.skills)
            .list()
            .iter()
            .any(|skill| skill.for_model && skill.on)
        {
            tools.push(Arc::new(SkillTool {
                extensions: self.clone(),
                host: host.clone(),
            }));
        }
        let allowed = self.config.web.allow_hosts.clone();
        tools.push(Arc::new(web::WebFetch::new(
            host.clone(),
            allowed,
            &self.roots.env,
        )));
        tools.push(Arc::new(web::WebSearch::new(host, self.search.clone())));
        tools
    }

    /// The tools above and those of the MCP servers, with what may stand in the model's list and
    /// what is reached without it.
    pub fn toolbox(self: &Arc<Self>, host: Arc<dyn Host>) -> Arc<Toolbox> {
        Toolbox::new(self.mcp.clone(), host.clone(), self.tools(host))
    }
}

/// Nothing that is held is left half changed by a panic, so one that happened does not matter.
fn held<T>(lock: &Mutex<T>) -> MutexGuard<'_, T> {
    lock.lock().unwrap_or_else(PoisonError::into_inner)
}
