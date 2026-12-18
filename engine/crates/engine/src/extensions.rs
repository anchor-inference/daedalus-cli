//! What a session gets from the person's and the project's configuration: instruction files, skills,
//! commands, agents, hooks and the tools of MCP servers. `dae-extend` finds and runs them; the
//! engine knows only this trait.

use std::sync::Arc;

use async_trait::async_trait;
use protocore::ports::hooks::HookManager;
use protocore::ports::tools::Tool;
use serde::Serialize;
use serde_json::{Value, json};

use crate::host::NoHooks;
use crate::protocol::{Problem, Reason};
use crate::rpc::Answer;

#[derive(Clone, Debug, Serialize)]
pub struct InstructionFile {
    pub path: String,
    pub text: String,
}

/// Something with a name the model or the person can choose by its description.
#[derive(Clone, Debug, Serialize)]
pub struct Listed {
    pub name: String,
    pub description: String,
}

/// A kind of subagent the person defined.
#[derive(Clone, Debug, Serialize)]
pub struct AgentDefinition {
    pub name: String,
    pub description: String,
    pub prompt: String,
    /// The tools it is given; all that a subagent gets when absent.
    pub tools: Option<Vec<String>>,
    /// `small`, or a model id; the session's model when absent.
    pub model: Option<String>,
}

#[async_trait]
pub trait Extensions: Send + Sync {
    /// In prompt order.
    fn instructions(&self) -> Vec<InstructionFile>;
    fn skills(&self) -> Vec<Listed>;
    fn agents(&self) -> Vec<AgentDefinition>;
    /// The tools there are now. One whose `always_load` is true is in the model's list from the
    /// beginning and must be there when the session opens; the others may come and go, and are
    /// reached through `CallTool`.
    fn tools(&self) -> Vec<Arc<dyn Tool>>;
    fn hooks(&self) -> Arc<dyn HookManager>;
    /// The prompt a custom command or a skill stands for.
    async fn expand(&self, name: &str, args: &str) -> Result<String, Problem>;
    /// Answers `commands.list`, `agents.list`, `hooks.list`, `memory.files` and the `mcp.` methods.
    async fn call(&self, method: &str, params: Value) -> Answer;
}

/// A session without any.
pub struct Bare;

#[async_trait]
impl Extensions for Bare {
    fn instructions(&self) -> Vec<InstructionFile> {
        Vec::new()
    }
    fn skills(&self) -> Vec<Listed> {
        Vec::new()
    }
    fn agents(&self) -> Vec<AgentDefinition> {
        Vec::new()
    }
    fn tools(&self) -> Vec<Arc<dyn Tool>> {
        Vec::new()
    }
    fn hooks(&self) -> Arc<dyn HookManager> {
        Arc::new(NoHooks)
    }
    async fn expand(&self, name: &str, _: &str) -> Result<String, Problem> {
        Err(Problem::invalid(format!("there is no command /{name}")))
    }
    async fn call(&self, method: &str, _: Value) -> Answer {
        match method {
            "commands.list" => Ok(json!({"commands": []})),
            "agents.list" => Ok(json!({"agents": []})),
            "hooks.list" => Ok(json!({"hooks": []})),
            "memory.files" => Ok(json!({"files": []})),
            "mcp.list" => Ok(json!({"servers": []})),
            _ => Err(Problem::new(Reason::Invalid, "no such MCP server")),
        }
    }
}
