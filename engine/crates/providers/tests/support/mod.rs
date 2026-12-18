//! A provider that answers from a script, and what drives a wire against it: single requests, or
//! whole turns of protocore's own loop.

#![allow(dead_code)]

use std::collections::{BTreeMap, VecDeque};
use std::path::Path;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use dae_providers::{Callbacks, Catalogue, Opened, ProviderProblem, Retries, Retry, TokenUsage};
use protocore::contracts::llm::{LLMRequest, ProviderDelta, ProviderDeltaKind as Kind};
use protocore::contracts::skills::{SkillBundle, SkillFileRef, SkillIndexEntry, SkillUpsertInput};
use protocore::contracts::types::{
    ContentBlock, Message, MessageRole, SkillManifest, TextBlock, ThinkingBlock, ToolDefinition,
    ToolResult, ToolResultBlock, ToolUseBlock,
};
use protocore::ports::contract::ToolContext;
use protocore::ports::drive::{CallCx, DriveId, NativeDrive};
use protocore::ports::llm::{LlmProvider, StreamItem};
use protocore::ports::stores::SkillStore;
use protocore::ports::tools::{Tool, ToolRegistry as _};
use protocore::ports::{PortError, PortFuture, Ports, ready};
use protocore::runtime::query_engine::snapshot::EngineSnapshot;
use protocore::runtime::query_engine::{EngineSeams, QueryEngine, QueryEngineConfig};
use protocore::runtime::tool_registry::{LexiconChoice, ToolRegistry};
use protocore::tests_support::adapters::{
    InMemoryBlobStore, InMemoryEventStream, InMemoryHookManager,
};
use serde_json::{Map, Value, json};
use wiremock::matchers::method;
use wiremock::{Mock, MockServer, Request, Respond, ResponseTemplate};

/// Answers one `POST` after another; past the end of the script it answers 418, which nothing
/// retries.
struct Script(Mutex<VecDeque<ResponseTemplate>>);

impl Respond for Script {
    fn respond(&self, _: &Request) -> ResponseTemplate {
        let next = self.0.lock().unwrap().pop_front();
        next.unwrap_or_else(|| ResponseTemplate::new(418).set_body_string("the script is over"))
    }
}

pub async fn server(replies: Vec<ResponseTemplate>) -> MockServer {
    let server = MockServer::start().await;
    Mock::given(method("POST"))
        .respond_with(Script(Mutex::new(replies.into())))
        .mount(&server)
        .await;
    server
}

/// A stream of events, each with the `event:` line the two native APIs send.
pub fn sse(events: &[Value]) -> ResponseTemplate {
    let mut body = String::new();
    for event in events {
        if let Some(kind) = event["type"].as_str() {
            body.push_str(&format!("event: {kind}\n"));
        }
        body.push_str(&format!("data: {event}\n\n"));
    }
    ResponseTemplate::new(200).set_body_raw(body, "text/event-stream")
}

pub fn error(status: u16, body: Value) -> ResponseTemplate {
    ResponseTemplate::new(status).set_body_json(body)
}

/// The JSON bodies of the `POST`s so far.
pub async fn bodies(server: &MockServer) -> Vec<Value> {
    let requests = server.received_requests().await.unwrap();
    requests
        .iter()
        .filter(|request| request.method.as_str() == "POST")
        .map(|request| request.body_json().unwrap())
        .collect()
}

/// Waits too short to notice.
pub const QUICK: Retries = Retries {
    attempts: 4,
    first_wait: Duration::from_millis(1),
    longest_wait: Duration::from_millis(5),
    patience: Duration::from_secs(5),
};

/// A catalogue whose `provider` is at `address`, with a key, and with nothing of this machine's
/// environment in it.
pub fn catalogue(provider: &str, address: &str, more: Value) -> Catalogue {
    let folder = tempfile::tempdir().unwrap();
    catalogue_in(provider, address, more, folder.path())
}

pub fn catalogue_in(provider: &str, address: &str, more: Value, folder: &Path) -> Catalogue {
    let mut definition = more.as_object().cloned().unwrap_or_default();
    definition.insert("base_url".into(), json!(address));
    let configuration = json!({ provider: definition });
    let key = BTreeMap::from([(provider.to_owned(), "key-1".to_owned())]);
    let catalogue = Catalogue::with_environment(
        configuration.as_object().unwrap(),
        key,
        folder,
        Arc::new(|_| None),
    );
    assert_eq!(catalogue.warnings(), [] as [String; 0]);
    catalogue.with_retries(QUICK)
}

/// What the callbacks heard.
#[derive(Clone, Default)]
pub struct Heard {
    pub retries: Arc<Mutex<Vec<Retry>>>,
    pub usage: Arc<Mutex<Vec<TokenUsage>>>,
    pub failures: Arc<Mutex<Vec<ProviderProblem>>>,
}

impl Heard {
    pub fn callbacks(&self) -> Callbacks {
        let Self {
            retries,
            usage,
            failures,
        } = self.clone();
        Callbacks {
            on_retry: Some(Arc::new(move |retry| retries.lock().unwrap().push(retry))),
            on_usage: Some(Arc::new(move |used| usage.lock().unwrap().push(used))),
            on_failure: Some(Arc::new(move |p| failures.lock().unwrap().push(p))),
            load_image: None,
        }
    }
}

/// Every delta of a streamed reply, and the error that ended it.
pub async fn stream(
    opened: &Opened,
    request: LLMRequest,
) -> (Vec<ProviderDelta>, Option<PortError>) {
    let cx = witness();
    let mut stream = opened.llm.stream_with_tools(&cx, request).await.unwrap();
    let mut deltas = Vec::new();
    loop {
        match stream.next(&cx).await {
            Ok(Some(StreamItem::Delta(delta))) if delta.kind == Kind::Progress => {}
            Ok(Some(StreamItem::Delta(delta))) => deltas.push(delta),
            Ok(Some(StreamItem::Event(_))) => unreachable!("only deltas are streamed"),
            Ok(None) => return (deltas, None),
            Err(error) => return (deltas, Some(error)),
        }
    }
}

/// The reply of a request that must succeed, as the message the loop makes of it.
pub async fn reply(opened: &Opened, request: LLMRequest) -> Message {
    let (deltas, error) = stream(opened, request).await;
    assert!(error.is_none(), "{error:?}");
    message_of(&deltas)
}

pub fn message_of(deltas: &[ProviderDelta]) -> Message {
    let text = joined(deltas, Kind::Text);
    let thought = joined(deltas, Kind::Thinking);
    let mut blocks = Vec::new();
    if !thought.is_empty() {
        blocks.push(ContentBlock::Thinking(ThinkingBlock { text: thought }));
    }
    if !text.is_empty() {
        blocks.push(ContentBlock::Text(TextBlock::new(text)));
    }
    for stop in deltas.iter().filter(|d| d.kind == Kind::ToolUseStop) {
        blocks.push(ContentBlock::ToolUse(ToolUseBlock {
            tool_call_id: stop.tool_call_id.clone().unwrap(),
            name: stop.tool_name.clone().unwrap(),
            arguments_json: serde_json::to_string(&stop.tool_input_final).unwrap(),
        }));
    }
    let mut message = Message::new(MessageRole::Assistant, blocks);
    message.reasoning_items = deltas.last().unwrap().reasoning_items.clone();
    message
}

pub fn joined(deltas: &[ProviderDelta], kind: Kind) -> String {
    deltas
        .iter()
        .filter(|delta| delta.kind == kind)
        .filter_map(|delta| delta.content.as_deref())
        .collect()
}

pub fn user(text: &str) -> Message {
    Message::text_message(MessageRole::User, text)
}

pub fn system(text: &str) -> Message {
    Message::text_message(MessageRole::System, text)
}

pub fn result(id: &str, text: &str) -> Message {
    Message::new(
        MessageRole::Tool,
        vec![ContentBlock::ToolResult(ToolResultBlock::new(id, text))],
    )
}

pub fn request(messages: Vec<Message>) -> LLMRequest {
    let mut request = LLMRequest::new("whatever the loop calls it", messages);
    request.max_tokens = 8_000;
    request
}

pub fn extra(mut request: LLMRequest, key: &str, value: Value) -> LLMRequest {
    request.extra.insert(key.to_owned(), value);
    request
}

pub fn read_tool() -> ToolDefinition {
    serde_json::from_value(json!({
        "name": "Read",
        "description": "Reads a file.",
        "parameters": {
            "type": "object",
            "properties": {"path": {"type": "string"}},
            "required": ["path"],
        },
    }))
    .unwrap()
}

/// The tool of the loop's tests: a file is its name, many times over.
struct Read;

impl Tool for Read {
    fn name(&self, _: &CallCx) -> Result<String, PortError> {
        Ok("Read".into())
    }

    fn definition(&self, _: &CallCx) -> Result<ToolDefinition, PortError> {
        Ok(read_tool())
    }

    fn invoke<'a>(
        &'a self,
        _: &CallCx,
        context: ToolContext,
        arguments: Map<String, Value>,
    ) -> PortFuture<'a, ToolResult> {
        let id = context
            .metadata
            .get("tool_call_id")
            .and_then(|value| value.as_json())
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned();
        let path = arguments["path"].as_str().unwrap_or_default();
        ready(Ok(ToolResult::new(id, format!("the text of {path}"))))
    }
}

/// protocore's loop over `llm`, with one tool and a system prompt.
pub fn engine(llm: Arc<dyn LlmProvider>) -> QueryEngine {
    let tools = Arc::new(ToolRegistry::new(LexiconChoice::Off, None));
    let engine = bare_engine(llm, tools.clone());
    tools
        .register(&cx_of(&engine), Arc::new(Read))
        .expect("the tool registers");
    engine
}

fn bare_engine(llm: Arc<dyn LlmProvider>, tools: Arc<ToolRegistry>) -> QueryEngine {
    let ports = Ports::new(
        llm,
        tools,
        Arc::new(InMemoryEventStream::new()),
        Arc::new(InMemoryHookManager::new()),
        Arc::new(NoSkills),
        Arc::new(InMemoryBlobStore::new()),
    );
    let mut config = QueryEngineConfig::new("run-1", "tenant-1", "session-1", "a-model");
    config.system_prompt_sections = vec!["You are a coding agent.".into()];
    let engine = QueryEngine::new(config, ports).expect("a valid configuration");
    engine.set_seams(EngineSeams {
        snapshot: Some(EngineSnapshot::shared()),
        ..EngineSeams::default()
    });
    engine
}

fn cx_of(engine: &QueryEngine) -> CallCx {
    let (drive, _events) = NativeDrive::open();
    engine.call_cx(drive, DriveId::next())
}

/// What a port method is called with outside a turn.
pub fn witness() -> CallCx {
    let llm = protocore::tests_support::adapters::InMemoryLLMProvider::new();
    let tools = Arc::new(ToolRegistry::new(LexiconChoice::Off, None));
    cx_of(&bare_engine(Arc::new(llm), tools))
}

/// One turn of the loop, to its end.
pub async fn turn(engine: &QueryEngine, text: &str) {
    if engine.is_terminal() {
        engine.rearm().expect("the engine takes another turn");
    }
    let admitted = engine.admit(Some(user(text))).expect("a turn");
    let (drive, mut events) = NativeDrive::open();
    let cx = engine.call_cx(drive, DriveId::next());
    let turn = tokio::spawn(engine.drive(cx, admitted));
    while events.next().await.is_some() {}
    turn.await.unwrap().expect("the turn ends normally");
}

struct NoSkills;

fn none<'a, T: Send + 'a>() -> PortFuture<'a, T> {
    ready(Err(PortError::exception(
        ["builtins.LookupError", "builtins.Exception"],
        "there are no skills here",
    )))
}

impl SkillStore for NoSkills {
    fn list<'a>(&'a self, _: &CallCx, _: &str) -> PortFuture<'a, Vec<SkillIndexEntry>> {
        ready(Ok(Vec::new()))
    }
    fn load<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, SkillBundle> {
        none()
    }
    fn upsert<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: SkillManifest,
        _: String,
    ) -> PortFuture<'a, ()> {
        none()
    }
    fn create<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: SkillUpsertInput,
    ) -> PortFuture<'a, SkillIndexEntry> {
        none()
    }
    fn update<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: &str,
        _: SkillUpsertInput,
    ) -> PortFuture<'a, SkillIndexEntry> {
        none()
    }
    fn delete<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, ()> {
        none()
    }
    fn set_enabled<'a>(&'a self, _: &CallCx, _: &str, _: &str, _: bool) -> PortFuture<'a, ()> {
        none()
    }
    fn list_subset<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: Vec<String>,
    ) -> PortFuture<'a, Vec<SkillIndexEntry>> {
        ready(Ok(Vec::new()))
    }
    fn list_enabled_subset<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: Vec<String>,
    ) -> PortFuture<'a, Vec<SkillIndexEntry>> {
        ready(Ok(Vec::new()))
    }
    fn list_files<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, Vec<SkillFileRef>> {
        ready(Ok(Vec::new()))
    }
    fn load_file<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: &str,
        _: &str,
    ) -> PortFuture<'a, Option<Vec<u8>>> {
        ready(Ok(None))
    }
}
