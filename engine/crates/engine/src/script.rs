//! Models that say what a file tells them to, for trying the engine without a network.
//!
//! `docs/engine-testing.md` describes the file.

use std::collections::{HashMap, VecDeque};
use std::path::Path;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
use dae_providers::{
    Group, Opened, Price, PromptCache, ProviderInfo, ProviderProblem, Reason, SearchReport,
    SearchRequest, TokenUsage, Wire,
};
use futures::future::BoxFuture;
use protocore::contracts::llm::{
    FinishReason, LLMRequest, LLMResponse, LlmError, LlmErrorKind, ProviderDelta,
    ProviderDeltaKind, ProviderFailure, ProviderFailureReason,
};
use protocore::contracts::types::{Message, MessageRole, StopReason, ToolDefinition, ToolResult};
use protocore::ports::contract::ToolContext;
use protocore::ports::drive::{CallCx, PortStream};
use protocore::ports::llm::{LlmProvider, ProviderStream, StreamItem};
use protocore::ports::tools::Tool;
use protocore::ports::{PortError, PortFuture, Raised, native};
use serde::Deserialize;
use serde_json::{Map, Value, json};

use crate::host::error;
use crate::models::{Callbacks, Catalogue, Model};
use crate::protocol::Problem;
use crate::tools::definition;

#[derive(Debug, Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
struct Script {
    models: Option<Vec<ScriptedModel>>,
    /// Replies by purpose: `main`, `task`, `compact`, `side`, `title`, `suggest`, `goal`, `ask`,
    /// `search`, `refresh`.
    replies: HashMap<String, VecDeque<Reply>>,
    /// A file every request is added to, as one line of JSON.
    record: Option<String>,
    /// Tools of an extension, as an MCP server would bring them.
    tools: Vec<ScriptedTool>,
    /// How long the models' prompt cache keeps what is not read. Without it there is none to keep.
    cache_lifetime_ms: Option<u64>,
}

#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct ScriptedModel {
    id: String,
    label: String,
    context_window: i64,
    max_output_tokens: i64,
    #[serde(default)]
    efforts: Vec<String>,
    default_effort: Option<String>,
    #[serde(default)]
    images: bool,
    #[serde(default)]
    search: bool,
    price: Option<Price>,
}

impl From<ScriptedModel> for Model {
    fn from(model: ScriptedModel) -> Self {
        Self {
            id: model.id,
            label: model.label,
            provider: "script".into(),
            context_window: model.context_window,
            max_output_tokens: model.max_output_tokens,
            efforts: model.efforts,
            default_effort: model.default_effort,
            images: model.images,
            search: model.search,
            price: model.price,
            plan: false,
        }
    }
}

#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct ScriptedTool {
    name: String,
    description: String,
    #[serde(default)]
    input_schema: Value,
    output: String,
    /// How many model requests pass before the tool is there.
    #[serde(default)]
    after: u64,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
struct Reply {
    thinking: String,
    text: String,
    tools: Vec<ToolCall>,
    /// Before the first word, and between two pieces of text.
    delay_ms: u64,
    pause_ms: u64,
    error: Option<Failure>,
    usage: Option<Map<String, Value>>,
    /// Text the last message must contain; the engine's own mistake otherwise.
    expect: Option<String>,
}

#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct ToolCall {
    name: String,
    #[serde(default)]
    input: Value,
    id: Option<String>,
}

#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Failure {
    reason: ProviderFailureReason,
    message: String,
    retry_after_seconds: Option<f64>,
    /// Fail after the text instead of before it.
    #[serde(default)]
    after_text: bool,
}

impl Failure {
    fn raise(&self) -> PortError {
        use ProviderFailureReason as R;
        let kind = match self.reason {
            R::RateLimit => LlmErrorKind::RateLimit,
            R::Timeout => LlmErrorKind::Timeout,
            R::ContextOverflow => LlmErrorKind::ContextWindowExceeded,
            _ => LlmErrorKind::Provider,
        };
        let again = [
            R::RateLimit,
            R::Timeout,
            R::Overloaded,
            R::ServerError,
            R::Connection,
        ];
        let mut verdict =
            ProviderFailure::new(self.reason, again.contains(&self.reason), &self.message);
        verdict.retry_after_seconds = self.retry_after_seconds;
        let failure = LlmError::new(kind, &self.message, None, Some(verdict));
        let raised = Raised::new(kind.class_chain(), self.message.clone());
        PortError::Exception(raised.with_native(Arc::new(failure)))
    }
}

pub struct Scripted {
    models: Vec<Model>,
    tools: Vec<ScriptedTool>,
    shared: Arc<Shared>,
    cache_lifetime: Option<Duration>,
}

struct Shared {
    replies: Mutex<HashMap<String, VecDeque<Reply>>>,
    record: Option<Mutex<std::fs::File>>,
    calls: Mutex<u64>,
    requests: AtomicU64,
    /// What each conversation sent last: what begins with it again is read from the cache.
    seen: Mutex<HashMap<String, Vec<String>>>,
}

impl Shared {
    fn next(&self, purpose: &str) -> Option<Reply> {
        let mut replies = self.replies.lock().unwrap();
        replies.get_mut(purpose).and_then(VecDeque::pop_front)
    }
}

impl Scripted {
    pub fn read(path: &Path) -> Result<Self, Problem> {
        let failed = |error: String| Problem::invalid(format!("{}: {error}", path.display()));
        let text = std::fs::read_to_string(path).map_err(|error| failed(error.to_string()))?;
        let script: Script =
            serde_json::from_str(&text).map_err(|error| failed(error.to_string()))?;
        let record = script.record.map(|record| {
            let mut options = std::fs::OpenOptions::new();
            options.create(true).append(true).open(&record)
        });
        let record = record
            .transpose()
            .map_err(|error| failed(error.to_string()))?;
        Ok(Self {
            models: match script.models {
                Some(given) => given.into_iter().map(Model::from).collect(),
                None => models(),
            },
            tools: script.tools,
            cache_lifetime: script.cache_lifetime_ms.map(Duration::from_millis),
            shared: Arc::new(Shared {
                replies: Mutex::new(script.replies),
                record: record.map(Mutex::new),
                calls: Mutex::default(),
                requests: AtomicU64::new(0),
                seen: Mutex::default(),
            }),
        })
    }
}

impl Scripted {
    /// The script's tools that are there by now.
    pub fn tools(&self) -> impl Iterator<Item = Arc<dyn Tool>> {
        let passed = self.shared.requests.load(Ordering::Relaxed);
        let there = self.tools.iter().filter(move |tool| passed >= tool.after);
        there.map(|tool| Arc::new(tool.clone()) as Arc<dyn Tool>)
    }
}

/// Two models of different families and prices.
fn models() -> Vec<Model> {
    let model = |id: &str, label: &str, window: i64, price: f64| Model {
        id: id.into(),
        label: label.into(),
        provider: "script".into(),
        context_window: window,
        max_output_tokens: window / 10,
        efforts: vec!["low".into(), "medium".into(), "high".into()],
        default_effort: Some("medium".into()),
        images: true,
        search: false,
        price: Some(Price {
            input: price,
            output: 5.0 * price,
            cache_read: Some(0.1 * price),
            cache_write: Some(1.25 * price),
            ..Price::default()
        }),
        plan: false,
    };
    vec![
        model("script/claude-scripted", "Scripted", 200_000, 3.0),
        model("script/gpt-scripted", "Scripted too", 100_000, 1.0),
    ]
}

#[async_trait]
impl Catalogue for Scripted {
    fn models(&self) -> Vec<Model> {
        self.models.clone()
    }
    fn model(&self, id: &str) -> Option<Model> {
        self.models.iter().find(|model| model.id == id).cloned()
    }
    fn default_model(&self) -> Option<Model> {
        self.models.first().cloned()
    }
    fn small_model(&self, id: &str) -> Option<Model> {
        self.model(id)
    }
    fn open_with(
        &self,
        id: &str,
        session_key: &str,
        callbacks: Callbacks,
    ) -> Result<Opened, ProviderProblem> {
        let model = self.model(id).ok_or_else(|| {
            ProviderProblem::new(Reason::UnknownModel, "script", format!("no model {id}"))
        })?;
        let llm = Arc::new(Voice {
            shared: Arc::clone(&self.shared),
            key: session_key.to_owned(),
            callbacks,
        });
        let cache = self.cache_lifetime.map(|lifetime| {
            let voice = Arc::clone(&llm);
            Arc::new(ScriptedCache { voice, lifetime }) as Arc<dyn PromptCache>
        });
        Ok(Opened { llm, model, cache })
    }
    async fn search(
        &self,
        _: &str,
        request: &SearchRequest,
    ) -> Result<SearchReport, ProviderProblem> {
        let reply = self.shared.next("search").unwrap_or_default();
        Ok(SearchReport {
            text: format!("{}\n(asked: {})", reply.text, request.prompt),
            usage: TokenUsage {
                reported_cost: Some(0.01),
                ..TokenUsage::default()
            },
        })
    }
    fn providers(&self) -> Vec<ProviderInfo> {
        vec![ProviderInfo {
            id: "script".into(),
            label: "Script".into(),
            wire: Wire::Chat,
            configured: true,
            env: None,
            key_url: None,
            group: Group::Api,
            sign_in: None,
            note: None,
        }]
    }
    async fn check(&self, _: &str, _: Option<&str>) -> Result<Option<usize>, ProviderProblem> {
        Ok(Some(self.models.len()))
    }
    fn set_credential(&self, _: &str, _: Option<String>) {}
    fn warnings(&self) -> &[String] {
        &[]
    }
    async fn refresh(&self) {}
}

impl Tool for ScriptedTool {
    fn name(&self, _: &CallCx) -> Result<String, PortError> {
        Ok(self.name.clone())
    }
    fn definition(&self, _: &CallCx) -> Result<ToolDefinition, PortError> {
        definition(&self.name, &self.description, &self.input_schema)
            .map_err(|problem| error(problem.message))
    }
    fn invoke<'a>(
        &'a self,
        _: &CallCx,
        _: ToolContext,
        _: Map<String, Value>,
    ) -> PortFuture<'a, ToolResult> {
        protocore::ports::ready(Ok(ToolResult::new("", &self.output)))
    }
}

struct Voice {
    shared: Arc<Shared>,
    key: String,
    callbacks: Callbacks,
}

impl Voice {
    fn purpose(&self, request: &LLMRequest) -> String {
        let about = request
            .observability
            .as_ref()
            .and_then(|about| about.call_purpose.clone());
        match about.as_deref() {
            Some(purpose @ ("compact" | "side" | "title" | "suggest" | "goal" | "ask")) => {
                purpose.to_owned()
            }
            // A helper's key is its session's with one more id behind it.
            _ if self.key.len() > 40 => "task".to_owned(),
            _ => "main".to_owned(),
        }
    }

    fn write(&self, purpose: &str, request: &LLMRequest) {
        let Some(file) = &self.shared.record else {
            return;
        };
        let mut line = serde_json::to_value(request).unwrap_or_default();
        line["purpose"] = json!(purpose);
        line["session_key"] = json!(self.key);
        let line = format!("{line}\n");
        let _ = std::io::Write::write_all(&mut *file.lock().unwrap(), line.as_bytes());
    }

    /// Tokens counted as a provider with a cache would: four characters each.
    fn count(&self, purpose: &str, request: &LLMRequest, reply: &Reply) -> Map<String, Value> {
        let mut parts = vec![format!(
            "{}{}",
            request.model,
            serde_json::to_string(&request.tools).unwrap_or_default()
        )];
        let digest = protocore::runtime::request_budget::message_json_without_created_at;
        parts.extend(request.messages.iter().map(|message| digest(message)));
        let tokens = |parts: &[String]| parts.iter().map(String::len).sum::<usize>() as i64 / 4;
        let mut seen = self.shared.seen.lock().unwrap();
        let before = seen.get(&self.key).cloned().unwrap_or_default();
        let same = before
            .iter()
            .zip(&parts)
            .take_while(|(a, b)| a == b)
            .count();
        let (read, all) = (tokens(&parts[..same]), tokens(&parts));
        if purpose == "main" || purpose == "task" {
            seen.insert(self.key.clone(), parts);
        }
        let said = reply.text.len() + reply.thinking.len();
        let called: usize = reply
            .tools
            .iter()
            .map(|call| call.input.to_string().len())
            .sum();
        let usage = json!({
            "input_tokens": all,
            "output_tokens": (said + called) as i64 / 4 + 1,
            "cache_read_input_tokens": read,
            "cache_creation_input_tokens": all - read,
        });
        usage.as_object().cloned().unwrap_or_default()
    }

    async fn reply(&self, request: LLMRequest) -> Result<Vec<Piece>, PortError> {
        let purpose = self.purpose(&request);
        self.write(&purpose, &request);
        self.shared.requests.fetch_add(1, Ordering::Relaxed);
        let reply = self.shared.next(&purpose).unwrap_or_else(|| Reply {
            text: "(the script has no more replies)".into(),
            ..Reply::default()
        });
        if let Some(expected) = &reply.expect {
            let last = request
                .messages
                .last()
                .map(|m| serde_json::to_string(m).unwrap_or_default());
            let last = last.unwrap_or_default();
            if !last.contains(expected) {
                return Err(error(format!("the script expected {expected:?} in {last}")));
            }
        }
        tokio::time::sleep(Duration::from_millis(reply.delay_ms)).await;
        let failure = reply.error.as_ref();
        if let Some(failure) = failure.filter(|failure| !failure.after_text) {
            return Err(failure.raise());
        }
        let counted = self.count(&purpose, &request, &reply);
        let mut pieces = Vec::new();
        for (kind, text) in [
            (ProviderDeltaKind::Thinking, &reply.thinking),
            (ProviderDeltaKind::Text, &reply.text),
        ] {
            for word in text.split_inclusive(' ') {
                let mut delta = ProviderDelta::new(kind);
                delta.content = Some(word.to_owned());
                pieces.push(Piece::Say(Box::new(delta), reply.pause_ms));
            }
        }
        if let Some(failure) = failure {
            pieces.push(Piece::Fail(failure.raise()));
            return Ok(pieces);
        }
        for call in &reply.tools {
            let id = call.id.clone().unwrap_or_else(|| {
                let mut calls = self.shared.calls.lock().unwrap();
                *calls += 1;
                format!("call_{calls}")
            });
            let input = if call.input.is_null() {
                json!({})
            } else {
                named(&call.input, &request)
            };
            let mut start = ProviderDelta::new(ProviderDeltaKind::ToolUseStart);
            start.tool_call_id = Some(id.clone());
            start.tool_name = Some(call.name.clone());
            let mut written = ProviderDelta::new(ProviderDeltaKind::ToolUseInput);
            written.tool_call_id = Some(id.clone());
            written.tool_input_delta = Some(input.to_string());
            let mut stop = ProviderDelta::new(ProviderDeltaKind::ToolUseStop);
            stop.tool_call_id = Some(id);
            stop.tool_input_final = input.as_object().cloned();
            pieces.extend([start, written, stop].map(|delta| Piece::Say(Box::new(delta), 0)));
        }
        let counted = reply.usage.clone().unwrap_or(counted);
        if let Some(tell) = &self.callbacks.on_usage {
            tell(TokenUsage::from_map(&counted));
        }
        let mut usage = ProviderDelta::new(ProviderDeltaKind::Usage);
        usage.usage = Some(counted);
        let mut finish = ProviderDelta::new(ProviderDeltaKind::Finish);
        let calls = !reply.tools.is_empty();
        finish.finish_reason = Some(if calls {
            FinishReason::ToolUse
        } else {
            FinishReason::Stop
        });
        pieces.extend([usage, finish].map(|delta| Piece::Say(Box::new(delta), 0)));
        Ok(pieces)
    }
}

/// `$agent` stands for the id of the agent the conversation spoke of last: no script can know it
/// beforehand.
fn named(input: &Value, request: &LLMRequest) -> Value {
    let mut input = input.clone();
    if input["agent_id"] == "$agent" {
        let read = serde_json::to_string(&request.messages).unwrap_or_default();
        let id = read
            .rsplit("(agent_id: ")
            .next()
            .and_then(|rest| rest.split(')').next());
        input["agent_id"] = json!(id);
    }
    input
}

struct ScriptedCache {
    voice: Arc<Voice>,
    lifetime: Duration,
}

impl PromptCache for ScriptedCache {
    fn lifetime(&self) -> Duration {
        self.lifetime
    }

    fn refresh(&self, request: LLMRequest) -> BoxFuture<'_, Result<TokenUsage, ProviderProblem>> {
        const PURPOSE: &str = "refresh";
        let voice = &self.voice;
        voice.write(PURPOSE, &request);
        let reply = voice.shared.next(PURPOSE).unwrap_or_default();
        Box::pin(async move {
            tokio::time::sleep(Duration::from_millis(reply.delay_ms)).await;
            if let Some(failure) = &reply.error {
                let message = &failure.message;
                return Err(ProviderProblem::new(Reason::Overloaded, "script", message));
            }
            let counted = voice.count(PURPOSE, &request, &reply);
            Ok(TokenUsage {
                output: 0,
                ..TokenUsage::from_map(reply.usage.as_ref().unwrap_or(&counted))
            })
        })
    }
}

enum Piece {
    Say(Box<ProviderDelta>, u64),
    Fail(PortError),
}

struct Speech(VecDeque<Piece>);

impl PortStream<StreamItem> for Speech {
    fn next<'a>(&'a mut self, _: &CallCx) -> PortFuture<'a, Option<StreamItem>> {
        native(async move {
            match self.0.pop_front() {
                None => Ok(None),
                Some(Piece::Fail(error)) => Err(error),
                Some(Piece::Say(delta, pause)) => {
                    if pause > 0 {
                        tokio::time::sleep(Duration::from_millis(pause)).await;
                    }
                    Ok(Some(StreamItem::Delta(*delta)))
                }
            }
        })
    }
    fn aclose<'a>(&'a mut self, _: &CallCx) -> PortFuture<'a, ()> {
        self.0.clear();
        protocore::ports::ready(Ok(()))
    }
}

impl LlmProvider for Voice {
    fn stream_with_tools<'a>(
        &'a self,
        _: &CallCx,
        request: LLMRequest,
    ) -> PortFuture<'a, ProviderStream> {
        native(async move {
            let pieces = self.reply(request).await?;
            Ok(Box::new(Speech(pieces.into())) as ProviderStream)
        })
    }

    fn complete_structured<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
        _: Map<String, Value>,
    ) -> PortFuture<'a, LLMResponse> {
        self.complete_text(cx, request)
    }

    fn complete_text<'a>(&'a self, _: &CallCx, request: LLMRequest) -> PortFuture<'a, LLMResponse> {
        native(async move {
            let pieces = self.reply(request).await?;
            let mut text = String::new();
            for piece in pieces {
                match piece {
                    Piece::Fail(error) => return Err(error),
                    Piece::Say(delta, _) if delta.kind == ProviderDeltaKind::Text => {
                        text.push_str(&delta.content.unwrap_or_default());
                    }
                    Piece::Say(..) => {}
                }
            }
            Ok(LLMResponse {
                message: Message::text_message(MessageRole::Assistant, text),
                stop_reason: StopReason::EndTurn,
                usage: Default::default(),
            })
        })
    }

    fn count_tokens(&self, _: &CallCx, text: &str, _: Option<&str>) -> Result<i64, PortError> {
        Ok(text.len() as i64 / 4)
    }
}
