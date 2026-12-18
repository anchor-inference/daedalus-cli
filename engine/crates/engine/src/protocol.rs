//! The shapes of `docs/engine-protocol.md`.

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};

pub const PROTOCOL: u32 = 1;

/// Why a request failed, as a client can act on it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Reason {
    Unauthorized,
    RateLimited,
    Overloaded,
    ContextTooLong,
    Unreachable,
    UnknownModel,
    UnknownSession,
    Busy,
    NotRunning,
    Cancelled,
    Invalid,
    Internal,
}

impl Reason {
    fn code(self) -> i64 {
        match self {
            Self::Invalid => -32602,
            Self::Internal => -32603,
            Self::Cancelled => -32800,
            _ => -32000,
        }
    }
}

/// An error a person can read, with the reason a client reads.
#[derive(Clone, Debug, PartialEq, thiserror::Error)]
#[error("{message}")]
pub struct Problem {
    pub reason: Reason,
    pub message: String,
    pub provider: Option<String>,
    pub retry_after_ms: Option<u64>,
    code: Option<i64>,
}

impl Problem {
    pub fn new(reason: Reason, message: impl Into<String>) -> Self {
        Self {
            reason,
            message: message.into(),
            provider: None,
            retry_after_ms: None,
            code: None,
        }
    }

    pub fn invalid(message: impl Into<String>) -> Self {
        Self::new(Reason::Invalid, message)
    }

    pub fn internal(message: impl Into<String>) -> Self {
        Self::new(Reason::Internal, message)
    }

    pub fn with_code(mut self, code: i64) -> Self {
        self.code = Some(code);
        self
    }

    pub fn of_provider(mut self, provider: impl Into<String>) -> Self {
        self.provider = Some(provider.into());
        self
    }

    fn data(&self) -> Map<String, Value> {
        let mut data = Map::new();
        data.insert("reason".into(), json!(self.reason));
        if let Some(provider) = &self.provider {
            data.insert("provider".into(), json!(provider));
        }
        if let Some(wait) = self.retry_after_ms {
            data.insert("retry_after_ms".into(), json!(wait));
        }
        data
    }

    pub fn to_wire(&self) -> Value {
        json!({
            "code": self.code.unwrap_or_else(|| self.reason.code()),
            "message": self.message,
            "data": self.data(),
        })
    }

    /// The same error inside an event: the reason beside the message.
    pub fn to_event(&self) -> Value {
        let mut event = self.data();
        event.insert("message".into(), json!(self.message));
        Value::Object(event)
    }

    pub fn from_wire(error: &Value) -> Self {
        let reason = error
            .pointer("/data/reason")
            .and_then(|reason| serde_json::from_value(reason.clone()).ok())
            .unwrap_or(Reason::Internal);
        let message = error.get("message").and_then(Value::as_str);
        Self::new(reason, message.unwrap_or("the client refused"))
    }
}

#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Price {
    pub input: f64,
    pub output: f64,
    pub cache_read: f64,
    pub cache_write: f64,
}

/// A model of a provider; prices in dollars per million tokens.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Model {
    pub id: String,
    pub label: String,
    pub provider: String,
    pub context_window: i64,
    pub max_output_tokens: i64,
    #[serde(default)]
    pub efforts: Vec<String>,
    #[serde(default)]
    pub default_effort: Option<String>,
    #[serde(default)]
    pub images: bool,
    #[serde(default)]
    pub price: Option<Price>,
}

#[derive(Clone, Debug, Serialize)]
pub struct ProviderInfo {
    pub id: String,
    pub label: String,
    pub wire: String,
    pub configured: bool,
    pub env: Option<String>,
    pub key_url: Option<String>,
}

/// One of the client's hands.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct ToolSpec {
    pub name: String,
    pub description: String,
    #[serde(default)]
    pub input_schema: Value,
    #[serde(default)]
    pub read_only: bool,
    #[serde(default)]
    pub parallel: bool,
    #[serde(default)]
    pub timeout_ms: Option<u64>,
    /// The model families it is offered to; all of them when absent.
    #[serde(default)]
    pub families: Option<Vec<String>>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct SessionInfo {
    pub id: String,
    pub title: String,
    pub cwd: String,
    pub branch: String,
    pub model: String,
    pub effort: Option<String>,
    pub created_at: i64,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct OpenParams {
    pub cwd: String,
    pub trusted: bool,
    pub resume: Option<String>,
    #[serde(rename = "continue")]
    pub continue_last: bool,
    pub fork: bool,
    pub model: Option<String>,
    pub effort: Option<String>,
    pub tools: Vec<ToolSpec>,
    pub append_system_prompt: Option<String>,
    pub headless: bool,
    pub ephemeral: bool,
    pub max_turns: Option<i64>,
    pub max_cost_usd: Option<f64>,
    pub deadline_ms: Option<i64>,
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SendMode {
    #[default]
    Auto,
    Queue,
}

#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Image {
    pub mime: String,
    pub data_b64: String,
    #[serde(default)]
    pub name: String,
}

/// What the client attaches to a message: a file named with `@`, the output of a `!` command.
#[derive(Clone, Debug, Default, PartialEq, Deserialize)]
pub struct Attachment {
    pub title: String,
    pub text: String,
}

#[derive(Clone, Debug, Deserialize)]
pub struct SendParams {
    pub session_id: String,
    pub text: String,
    #[serde(default)]
    pub images: Vec<Image>,
    #[serde(default)]
    pub client_id: String,
    #[serde(default)]
    pub mode: SendMode,
    #[serde(default)]
    pub context: Vec<Attachment>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum TodoStatus {
    Pending,
    Active,
    Done,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Todo {
    pub text: String,
    pub active_text: String,
    pub status: TodoStatus,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Event {
    pub kind: String,
    pub payload: Value,
}

impl Event {
    pub fn new(kind: &str, payload: Value) -> Self {
        Self {
            kind: kind.to_owned(),
            payload,
        }
    }
}

/// Read a request's parameters; what is missing or of the wrong type is the caller's mistake.
pub fn params<T: serde::de::DeserializeOwned>(value: Value) -> Result<T, Problem> {
    let value = if value.is_null() { json!({}) } else { value };
    serde_json::from_value(value).map_err(|error| Problem::invalid(error.to_string()))
}

/// Milliseconds since the epoch, the one clock of the protocol and of the session files.
pub fn now_ms() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |since| since.as_millis() as i64)
}
