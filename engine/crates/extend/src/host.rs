//! What the engine does for the tools of this crate, and what every one of those tools shares.

use std::path::{Path, PathBuf};

use async_trait::async_trait;
use protocore::contracts::tools::ToolContext;
use protocore::contracts::types::records::{ToolDefinition, ToolParameterSchema, ToolResult};
use serde::Deserialize;
use serde::de::DeserializeOwned;
use serde_json::{Map, Value};

/// Asks the client whether a tool may run: its rules, its guard and, if need be, the person.
#[async_trait]
pub trait Gate: Send + Sync {
    async fn permit(&self, ask: Ask) -> Verdict;
}

/// The question of `permission.request`.
#[derive(Clone, Debug, PartialEq)]
pub struct Ask {
    pub session_id: String,
    pub call_id: String,
    pub name: String,
    pub input: Map<String, Value>,
    /// Nothing outside the conversation changes.
    pub read_only: bool,
    /// One line for the person, when there is a question to draw.
    pub title: String,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Verdict {
    Allow,
    /// With the words the model should read, if the person or the rule left any.
    Deny(Option<String>),
}

/// The hands and the model the engine lends. Every answer that is an error is a sentence the model
/// can read.
#[async_trait]
pub trait Host: Gate {
    /// One question to the small model, with nothing else in its context.
    async fn ask_small(&self, session_id: &str, prompt: String) -> Result<String, String>;

    /// Runs a command through the client's `Bash`, guard and all, and gives its output. `allowed`
    /// are the rules the skill brings, `Bash(git *)`.
    async fn shell(
        &self,
        session_id: &str,
        command: &str,
        allowed: &[String],
    ) -> Result<String, String>;

    /// Reads a file through the client's `Read`, so that a rule that hides it counts here too.
    async fn read(&self, session_id: &str, path: &Path) -> Result<String, String>;

    /// Has the provider of the conversation's model search the web, where the person set up no
    /// search service: what it found, as text with the addresses.
    async fn search(&self, session_id: &str, search: Search) -> Result<String, String>;

    /// Runs a subagent to its end and gives its last message.
    async fn fork(&self, fork: Fork) -> Result<String, String>;
}

/// The arguments of `WebSearch`.
#[derive(Clone, Debug, Default, PartialEq, Eq, Deserialize)]
pub struct Search {
    pub query: String,
    /// Only results from these; not both lists at once.
    #[serde(default)]
    pub allowed_domains: Vec<String>,
    #[serde(default)]
    pub blocked_domains: Vec<String>,
}

/// A skill that asks for a conversation of its own.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Fork {
    pub session_id: String,
    pub call_id: String,
    pub agent: String,
    pub description: String,
    pub prompt: String,
    pub model: Option<String>,
    pub effort: Option<String>,
    pub allowed_tools: Vec<String>,
}

/// Who a call belongs to.
#[derive(Clone, Debug)]
pub(crate) struct Call {
    pub session_id: String,
    pub call_id: String,
}

impl Call {
    pub(crate) fn of(context: &ToolContext) -> Self {
        let call_id = context
            .metadata
            .get("tool_call_id")
            .and_then(|value| value.as_json());
        Self {
            session_id: context.session_id.clone(),
            call_id: call_id
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_owned(),
        }
    }

    pub(crate) fn answer(&self, text: impl Into<String>) -> ToolResult {
        ToolResult::new(&self.call_id, text)
    }

    pub(crate) fn fail(&self, text: impl Into<String>) -> ToolResult {
        let mut result = ToolResult::new(&self.call_id, text);
        result.is_error = true;
        result
    }

    /// Asks the gate; a refusal is the result the model gets in place of the tool's.
    pub(crate) async fn permit(
        &self,
        gate: &(impl Gate + ?Sized),
        name: &str,
        input: &Map<String, Value>,
        read_only: bool,
        title: String,
    ) -> Result<(), Box<ToolResult>> {
        let ask = Ask {
            session_id: self.session_id.clone(),
            call_id: self.call_id.clone(),
            name: name.to_owned(),
            input: input.clone(),
            read_only,
            title,
        };
        match gate.permit(ask).await {
            Verdict::Allow => Ok(()),
            Verdict::Deny(Some(message)) => Err(Box::new(self.fail(message))),
            Verdict::Deny(None) => Err(Box::new(
                self.fail(format!("The person did not allow {name}.")),
            )),
        }
    }
}

/// The arguments as a type. The message names the field, so the model can put it right.
pub(crate) fn arguments<T: DeserializeOwned>(input: &Map<String, Value>) -> Result<T, String> {
    serde_json::from_value(Value::Object(input.clone()))
        .map_err(|error| format!("The arguments are wrong: {error}."))
}

/// A tool's definition out of a schema written as JSON. The core keeps the properties, what is
/// required and whether others are allowed, and nothing else of it.
pub(crate) fn definition(name: &str, description: &str, schema: Value) -> ToolDefinition {
    let parameters: ToolParameterSchema = serde_json::from_value(schema).unwrap_or_else(|_| {
        serde_json::from_value(serde_json::json!({})).expect("every field has a default")
    });
    ToolDefinition::new(name, description, parameters)
}

/// Writes a text too long for the conversation to a file of the data folder, and says where.
pub(crate) fn set_aside(data_dir: &Path, call: &Call, text: &str) -> std::io::Result<PathBuf> {
    let folder = data_dir.join("outputs").join(safe_name(&call.session_id));
    std::fs::create_dir_all(&folder)?;
    let path = folder.join(format!("{}.txt", safe_name(&call.call_id)));
    write_private(&path, text.as_bytes())?;
    Ok(path)
}

fn safe_name(text: &str) -> String {
    let name: String = text
        .chars()
        .map(|it| {
            if it.is_ascii_alphanumeric() || it == '-' || it == '_' {
                it
            } else {
                '_'
            }
        })
        .take(80)
        .collect();
    if name.is_empty() {
        "unnamed".to_owned()
    } else {
        name
    }
}

/// Writes a file only its owner can read, whole or not at all: another process may be reading it.
pub(crate) fn write_private(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    use std::io::Write;
    use std::sync::atomic::{AtomicU64, Ordering};
    static NEXT: AtomicU64 = AtomicU64::new(0);
    let mut name = path.file_name().unwrap_or_default().to_owned();
    name.push(format!(
        ".{}.{}.tmp",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::Relaxed)
    ));
    let unfinished = path.with_file_name(name);
    let mut options = std::fs::OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    std::os::unix::fs::OpenOptionsExt::mode(&mut options, 0o600);
    let written = options.open(&unfinished).and_then(|mut file| {
        file.write_all(bytes)?;
        file.sync_all()
    });
    written
        .and_then(|()| std::fs::rename(&unfinished, path))
        .inspect_err(|_| {
            let _ = std::fs::remove_file(&unfinished);
        })
}
