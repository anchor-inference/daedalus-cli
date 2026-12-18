//! Anthropic's Messages API.
//!
//! Two things decide what a long session costs here, and both are about sending back exactly what
//! came. The prompt cache reads a prefix only while its bytes stay the same, so every block of a
//! conversation is written the same way on every request, and the cache breakpoints stand where
//! the previous requests left theirs. And a thinking block is signed: it counts only unchanged and
//! in its place, so a reply's thinking is kept whole beside its text and its calls.

use std::collections::BTreeMap;
use std::time::Duration;

use protocore::contracts::llm::{
    FinishReason, LLMRequest, ProviderDelta, ProviderDeltaKind as Kind,
};
use protocore::contracts::turn_context::VOLATILE_SUFFIX_MESSAGES_EXTRA_KEY;
use protocore::contracts::types::{
    ContentBlock, Message, MessageRole, ToolResultBlock, message_image_refs,
};
use protocore_openai::spec::ProviderCapabilities;
use protocore_openai::util::truthy;
use protocore_openai::wire::tools_to_wire;
use serde::Deserialize;
use serde_json::{Map, Value, json};

use crate::price::CACHE_WRITE_LONG_KEY;
use crate::wire::{
    Dialect, Images, KeptCache, OpenCall, Reader, StreamError, closing, content_delta, declined,
    usage_map,
};

pub(crate) const VERSION: &str = "2026-10-21";
/// Lets a request say what happens to thinking that no longer matches its conversation. The loop
/// edits history on purpose (compaction, a stale tool result shortened), and the answer to that
/// must be a block dropped, not a refused request.
const BINDING_BETA: &str = "thinking-binding-controls-2026-08-01";
/// How the replayed content of a reply is marked among a message's reasoning items.
const REPLAY_FORMAT: &str = "anthropic.content";
/// The most cache breakpoints a request may carry.
const BREAKPOINTS: usize = 4;
/// How long a cache entry lives after the start of the last request that read or wrote it, unless it
/// was written for an hour.
const CACHE_LIFETIME: Duration = Duration::from_secs(300);
/// Begins the part of a system prompt that is about this machine and this project. The tools and what
/// comes before it are the same for every conversation, so they get a cache entry of their own and a
/// new conversation reads what the last one wrote.
pub const ENVIRONMENT: &str = "\n# Environment\n";
/// In a request's `extra`: nobody will pause in this conversation, so nothing needs an hour in the
/// cache, which costs twice the price of the input instead of five quarters.
pub const NO_PAUSES: &str = "no_pauses";
/// The thinking budget of the models that take a number instead of an effort.
const BUDGET: i64 = 16_000;
const LEAST_BUDGET: i64 = 1_024;

/// What a server that speaks this API supports besides its core. A gateway gets none of it until
/// its configuration says so; a field it does not know is a refused request.
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
pub(crate) struct AnthropicCapabilities {
    /// Stream a tool call's arguments as they are written, not once they are whole.
    pub eager_tools: bool,
    /// Ask for thinking that lost its place to be dropped.
    pub thinking_binding: bool,
    /// Keep the tools and the system prompt in the cache for an hour.
    pub long_cache: bool,
    /// Take a request for no tokens at all, which reads the prompt and so renews its cache entry.
    pub cache_refresh: bool,
    /// The body field that names the conversation, for a router that keeps it on one upstream.
    pub session_field: Option<String>,
}

pub(crate) struct Anthropic {
    pub provider: String,
    pub capabilities: AnthropicCapabilities,
    /// Whether the model takes the `effort` setting at all.
    pub takes_effort: bool,
}

/// How a model is told to think.
#[derive(Clone, Copy, Debug, PartialEq)]
enum Off {
    /// It always thinks; the lowest effort is the closest to off.
    Never,
    Disabled,
    /// Claude Sonnet 5.5's word for it.
    BetweenTools,
}

#[derive(Clone, Copy, Debug, PartialEq)]
struct Traits {
    /// Takes `adaptive` and an effort; else a budget in tokens.
    adaptive: bool,
    off: Off,
    /// Whether `tool_choice` may name a tool. While thinking is on, the older ones refuse it.
    forced_tool: ForcedTool,
}

#[derive(Clone, Copy, Debug, PartialEq)]
enum ForcedTool {
    Never,
    WithoutThinking,
    Always,
}

impl Traits {
    /// Read from the model's name, since nothing in the API says it. A name that is not a known
    /// Claude is taken for a current one.
    fn of(model: &str) -> Self {
        let name = model.to_lowercase().replace('.', "-");
        let mut words = name
            .split_once("claude-")
            .map_or("", |(_, rest)| rest)
            .split('-');
        let family = words.next().unwrap_or_default();
        let mut number = || {
            words
                .next()
                // A date (`20251001`) is no version.
                .filter(|word| word.len() <= 2)
                .and_then(|word| word.parse::<u32>().ok())
        };
        let version = (number().unwrap_or(u32::MAX), number().unwrap_or(0));
        let strict = |forced_tool, off| Self {
            adaptive: true,
            off,
            forced_tool,
        };
        match family {
            "fable" | "mythos" if version >= (5, 1) => strict(ForcedTool::Never, Off::Never),
            "fable" | "mythos" => strict(ForcedTool::WithoutThinking, Off::Never),
            "opus" if version >= (5, 5) => strict(ForcedTool::Never, Off::Never),
            "sonnet" if version >= (5, 5) => strict(ForcedTool::Never, Off::BetweenTools),
            "haiku" if version >= (5, 5) => strict(ForcedTool::Always, Off::Disabled),
            "opus" | "sonnet" | "haiku" if version < (4, 6) => Self {
                adaptive: false,
                off: Off::Disabled,
                forced_tool: ForcedTool::WithoutThinking,
            },
            _ => strict(ForcedTool::WithoutThinking, Off::Disabled),
        }
    }
}

impl Dialect for Anthropic {
    fn path(&self) -> &'static str {
        "/messages"
    }

    fn headers(&self, body: &Map<String, Value>) -> Vec<(String, String)> {
        let mut headers = Vec::new();
        if body
            .get("thinking")
            .is_some_and(|thinking| thinking.get("block_binding").is_some())
        {
            headers.push(("anthropic-beta".to_owned(), BINDING_BETA.to_owned()));
        }
        headers
    }

    fn body(&self, request: &LLMRequest, images: &Images) -> Map<String, Value> {
        let traits = Traits::of(&request.model);
        let mut body = Map::new();
        body.insert("model".into(), json!(request.model));
        body.insert("max_tokens".into(), json!(request.max_tokens));
        body.insert("stream".into(), json!(true));
        let thinks = self.think(&mut body, request, traits);

        let mut tools = self.tools(request);
        let mut prompt = Prompt::of(&request.messages, volatile_messages(request), self, images);
        let pauses = !request.extra.get(NO_PAUSES).is_some_and(truthy);
        prompt.mark(self.capabilities.long_cache && pauses, &mut tools);
        if !tools.is_empty() {
            body.insert("tools".into(), Value::Array(tools));
            if let Some(choice) = tool_choice(&request.extra, traits, thinks) {
                body.insert("tool_choice".into(), choice);
            }
        }
        if !prompt.system.is_empty() {
            body.insert("system".into(), Value::Array(prompt.system));
        }
        let messages = prompt.turns.into_iter().map(Turn::into_value).collect();
        body.insert("messages".into(), Value::Array(messages));
        if let Some(field) = &self.capabilities.session_field
            && let Some(key) = request
                .observability
                .as_ref()
                .and_then(|context| context.routing_key())
        {
            body.insert(field.clone(), json!(key));
        }
        body
    }

    fn constrain(&self, body: &mut Map<String, Value>, schema: &Map<String, Value>) {
        let mut schema = Value::Object(schema.clone());
        close_objects(&mut schema);
        let format = json!({"type": "json_schema", "schema": schema});
        match body.get_mut("output_config") {
            Some(Value::Object(config)) => {
                config.insert("format".into(), format);
            }
            _ => {
                body.insert("output_config".into(), json!({ "format": format }));
            }
        }
    }

    fn reader(&self, request: &LLMRequest) -> Box<dyn Reader> {
        Box::new(MessageReader::new(&self.provider, &request.model))
    }

    fn kept_cache(&self) -> Option<&dyn KeptCache> {
        self.capabilities.cache_refresh.then_some(self)
    }
}

impl KeptCache for Anthropic {
    fn lifetime(&self) -> Duration {
        CACHE_LIFETIME
    }

    /// Everything the prompt is made of stays, the thinking settings, the effort and the breakpoints
    /// among it: a difference in one of them is another cache entry, and this would write it.
    fn only_read(&self, body: &mut Map<String, Value>) -> bool {
        // Each of these asks for output, and the API refuses it beside `max_tokens: 0`.
        let budget = body
            .get("thinking")
            .is_some_and(|thinking| thinking["type"] == "enabled");
        let format = body
            .get("output_config")
            .is_some_and(|config| config.get("format").is_some());
        if budget || format || body.contains_key("tool_choice") {
            return false;
        }
        body.insert("max_tokens".into(), json!(0));
        body.insert("stream".into(), json!(false));
        true
    }

    fn usage(&self, answer: &Map<String, Value>) -> Map<String, Value> {
        let mut reader = MessageReader::new(&self.provider, "");
        if let Some(Value::Object(usage)) = answer.get("usage") {
            reader.count(usage);
        }
        reader.counted()
    }
}

impl Anthropic {
    /// Writes the thinking settings and says whether the model will think.
    fn think(&self, body: &mut Map<String, Value>, request: &LLMRequest, traits: Traits) -> bool {
        let wanted = request.extra.get("enable_thinking").is_none_or(truthy);
        let effort = request
            .extra
            .get("reasoning_effort")
            .and_then(Value::as_str)
            .filter(|_| self.takes_effort);
        let effort = if wanted {
            if let Some(thinking) = self.thinking(traits, request.max_tokens) {
                body.insert("thinking".into(), thinking);
            }
            effort
        } else {
            match traits.off {
                Off::Never => {
                    body.insert("thinking".into(), self.adaptive());
                    self.takes_effort.then_some("low")
                }
                // Both are refused beside the two highest efforts, and an effort says nothing
                // about a model that does not think.
                Off::Disabled => {
                    body.insert("thinking".into(), json!({"type": "disabled"}));
                    None
                }
                Off::BetweenTools => {
                    body.insert("thinking".into(), json!({"type": "between_tools"}));
                    None
                }
            }
        };
        if let Some(effort) = effort {
            body.insert("output_config".into(), json!({ "effort": effort }));
        }
        wanted || traits.off == Off::Never
    }

    fn thinking(&self, traits: Traits, max_tokens: i64) -> Option<Value> {
        if traits.adaptive {
            return Some(self.adaptive());
        }
        // The budget is part of `max_tokens`: half is left for the reply.
        let budget = BUDGET.min(max_tokens / 2);
        (budget >= LEAST_BUDGET).then(|| json!({"type": "enabled", "budget_tokens": budget}))
    }

    fn adaptive(&self) -> Value {
        // The summary is off unless asked for, and then a long thought is a silent screen.
        let mut thinking = json!({"type": "adaptive", "display": "summarized"});
        if self.capabilities.thinking_binding {
            thinking["block_binding"] = json!({"prefix_mismatch_behavior": "drop_block"});
        }
        thinking
    }

    fn tools(&self, request: &LLMRequest) -> Vec<Value> {
        tools_to_wire(&request.tools, &ProviderCapabilities::default())
            .into_iter()
            .map(|tool| {
                let function = &tool["function"];
                let mut tool = json!({
                    "name": function["name"],
                    "description": function["description"],
                    "input_schema": function["parameters"],
                });
                if self.capabilities.eager_tools {
                    tool["eager_input_streaming"] = json!(true);
                }
                tool
            })
            .collect()
    }
}

fn tool_choice(extra: &Map<String, Value>, traits: Traits, thinks: bool) -> Option<Value> {
    let allowed = match traits.forced_tool {
        ForcedTool::Always => true,
        ForcedTool::WithoutThinking => !thinks,
        ForcedTool::Never => false,
    };
    if !allowed {
        return None;
    }
    if let Some(name) = extra.get("forced_tool_choice").and_then(Value::as_str) {
        return Some(json!({"type": "tool", "name": name}));
    }
    extra
        .get("tool_choice_required")
        .is_some_and(truthy)
        .then(|| json!({"type": "any"}))
}

/// How many messages at the end of the request will be gone or different in the next one.
pub(crate) fn volatile_messages(request: &LLMRequest) -> usize {
    request
        .extra
        .get(VOLATILE_SUFFIX_MESSAGES_EXTRA_KEY)
        .and_then(Value::as_u64)
        .map_or(0, |count| count as usize)
}

/// The API constrains a reply only to schemas that close every object.
fn close_objects(schema: &mut Value) {
    match schema {
        Value::Object(map) => {
            if map.get("type").and_then(Value::as_str) == Some("object") {
                map.insert("additionalProperties".into(), json!(false));
            }
            map.values_mut().for_each(close_objects);
        }
        Value::Array(items) => items.iter_mut().for_each(close_objects),
        _ => {}
    }
}

/// One turn of the conversation on the wire: consecutive messages of one side are one turn.
struct Turn {
    user: bool,
    content: Vec<Value>,
    /// How many of the blocks will be there, unchanged, in the next request.
    stable: usize,
}

impl Turn {
    fn into_value(self) -> Value {
        let role = if self.user { "user" } else { "assistant" };
        json!({"role": role, "content": self.content})
    }
}

struct Prompt {
    system: Vec<Value>,
    turns: Vec<Turn>,
}

impl Prompt {
    fn of<M: AsRef<Message>>(
        messages: &[M],
        volatile: usize,
        wire: &Anthropic,
        images: &Images,
    ) -> Self {
        let mut prompt = Self {
            system: Vec::new(),
            turns: Vec::new(),
        };
        let stable = messages.len().saturating_sub(volatile);
        for (index, message) in messages.iter().enumerate() {
            let message = message.as_ref();
            if message.role == MessageRole::System && prompt.turns.is_empty() {
                let text = message.text();
                let (shared, own) = text.split_at(text.find(ENVIRONMENT).unwrap_or(text.len()));
                prompt.system.extend(text_block(shared));
                prompt.system.extend(text_block(own));
                continue;
            }
            let user = message.role != MessageRole::Assistant;
            let blocks = if user {
                user_blocks(message, images)
            } else {
                assistant_blocks(message, &wire.provider)
            };
            if blocks.is_empty() {
                continue;
            }
            if prompt.turns.last().is_none_or(|turn| turn.user != user) {
                prompt.turns.push(Turn {
                    user,
                    content: Vec::new(),
                    stable: 0,
                });
            }
            if let Some(turn) = prompt.turns.last_mut() {
                turn.content.extend(blocks);
                if index < stable {
                    turn.stable = turn.content.len();
                }
            }
        }
        prompt
    }

    /// Places the cache breakpoints: the end of what all conversations share, the end of the system
    /// prompt, the end of what this request shares with the next, and where the request before this
    /// one ended.
    ///
    /// The API looks only twenty blocks back from a breakpoint for an earlier entry, and one step
    /// with many parallel calls adds more than that. A breakpoint on the very block where the
    /// previous request wrote its entry is a hit however much was added since.
    fn mark(&mut self, long_cache: bool, tools: &mut [Value]) {
        let mut left = BREAKPOINTS;
        // Longer lifetimes must come first, and this is the part a pause would otherwise write again
        // whole.
        let mut marker = json!({"type": "ephemeral"});
        if long_cache {
            marker["ttl"] = json!("1h");
        }
        let prefix = if self.system.is_empty() {
            tools.last_mut().into_iter().collect::<Vec<_>>()
        } else {
            self.system.iter_mut().take(2).collect()
        };
        for block in prefix {
            block["cache_control"] = marker.clone();
            left -= 1;
        }
        for turn in self.turns.iter_mut().rev().filter(|turn| turn.user) {
            if left == 0 {
                break;
            }
            if let Some(block) = turn.content[..turn.stable].last_mut() {
                block["cache_control"] = json!({"type": "ephemeral"});
                left -= 1;
            }
        }
    }
}

/// `None` for text of nothing but spaces, which the API refuses.
fn text_block(text: &str) -> Option<Value> {
    (!text.trim().is_empty()).then(|| json!({"type": "text", "text": text}))
}

fn user_blocks(message: &Message, images: &Images) -> Vec<Value> {
    let mut blocks = Vec::new();
    for block in &message.content_blocks {
        match block {
            ContentBlock::Text(text) => blocks.extend(text_block(&text.text)),
            ContentBlock::ToolResult(result) => blocks.push(tool_result(result, images)),
            _ => {}
        }
    }
    blocks.extend(
        message_image_refs(message)
            .iter()
            .map(|image| image_block(Some(&image.blob_ref), images)),
    );
    blocks
}

fn image_block(reference: Option<&str>, images: &Images) -> Value {
    match reference.and_then(|reference| images.get(reference)) {
        Some((media_type, data)) => image_source(media_type, data),
        None => json!({"type": "text", "text": "[an image that could not be loaded]"}),
    }
}

fn image_source(media_type: &str, data: &str) -> Value {
    json!({
        "type": "image",
        "source": {"type": "base64", "media_type": media_type, "data": data},
    })
}

fn tool_result(result: &ToolResultBlock, images: &Images) -> Value {
    let mut block = json!({
        "type": "tool_result",
        "tool_use_id": tool_id(&result.tool_call_id),
    });
    if result.images.is_empty() {
        if !result.content.trim().is_empty() {
            block["content"] = json!(result.content);
        }
    } else {
        let mut content: Vec<Value> = text_block(&result.content).into_iter().collect();
        for image in &result.images {
            content.push(match &image.data {
                Some(data) => image_source(&image.mime_type, &crate::wire::encode(data)),
                None => image_block(image.blob_ref.as_deref(), images),
            });
        }
        block["content"] = Value::Array(content);
    }
    if result.is_error {
        block["is_error"] = json!(true);
    }
    block
}

/// Ids of other providers' calls may hold characters this API refuses; a conversation can change
/// its model half way.
fn tool_id(id: &str) -> String {
    id.chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || c == '_' || c == '-' {
                c
            } else {
                '_'
            }
        })
        .collect()
}

/// An assistant message as the reply it was.
///
/// The loop keeps a reply as its text and its calls, and the thinking in a reasoning item of this
/// wire's making, which also says in what order the blocks came. When the text or the calls were
/// edited since, the thinking goes first, as a reply starts with it.
fn assistant_blocks(message: &Message, provider: &str) -> Vec<Value> {
    let text = message.text();
    let mut calls: Vec<(&str, Value)> = message
        .content_blocks
        .iter()
        .filter_map(|block| match block {
            ContentBlock::ToolUse(call) => {
                let input: Map<String, Value> =
                    serde_json::from_str(&call.arguments_json).unwrap_or_default();
                Some((
                    call.tool_call_id.as_str(),
                    json!({
                        "type": "tool_use",
                        "id": tool_id(&call.tool_call_id),
                        "name": call.name,
                        "input": input,
                    }),
                ))
            }
            _ => None,
        })
        .collect();
    let replayed: Vec<&Value> = message
        .reasoning_items
        .iter()
        .flatten()
        .filter(|item| {
            item.get("format").and_then(Value::as_str) == Some(REPLAY_FORMAT)
                && item.get("provider").and_then(Value::as_str) == Some(provider)
        })
        .filter_map(|item| item.get("blocks").and_then(Value::as_array))
        .flatten()
        .collect();
    let kind = |block: &Value| block["type"].as_str().unwrap_or_default().to_owned();
    let written: u64 = replayed
        .iter()
        .filter(|block| kind(block) == "text")
        .filter_map(|block| block["chars"].as_u64())
        .sum();
    let unchanged = written == text.chars().count() as u64
        && replayed
            .iter()
            .filter(|block| kind(block) == "tool_use")
            .map(|block| block["id"].as_str().unwrap_or_default())
            .eq(calls.iter().map(|(id, _)| *id));

    let mut blocks = Vec::new();
    if !unchanged {
        blocks.extend(
            replayed
                .into_iter()
                .filter(|block| matches!(kind(block).as_str(), "thinking" | "redacted_thinking"))
                .cloned(),
        );
        blocks.extend(text_block(&text));
        blocks.extend(calls.into_iter().map(|(_, call)| call));
        return blocks;
    }
    let mut rest = text.chars();
    let mut calls = calls.drain(..);
    for block in replayed {
        match kind(block).as_str() {
            "text" => {
                let length = block["chars"].as_u64().unwrap_or(0) as usize;
                let piece: String = rest.by_ref().take(length).collect();
                blocks.extend(text_block(&piece));
            }
            "tool_use" => blocks.extend(calls.next().map(|(_, call)| call)),
            _ => blocks.push(block.clone()),
        }
    }
    blocks
}

#[derive(Clone, Copy, Default)]
struct Counts {
    fresh: i64,
    read: i64,
    written: i64,
    written_long: i64,
}

enum OpenBlock {
    /// A thinking or redacted block, kept as the API gave it.
    Thinking(Map<String, Value>),
    Text(u64),
    Tool(OpenCall),
    Other,
}

struct MessageReader {
    provider: String,
    model: String,
    /// Blocks not finished yet, by index.
    blocks: BTreeMap<u64, OpenBlock>,
    /// The finished ones in order, as [`assistant_blocks`] reads them.
    layout: Vec<(u64, Value)>,
    input: Counts,
    output: i64,
    reasoning: Option<i64>,
    cost: Option<f64>,
    stop: Option<String>,
    finished: bool,
}

impl Reader for MessageReader {
    fn event(&mut self, event: &Map<String, Value>) -> Result<Vec<ProviderDelta>, StreamError> {
        let index = event.get("index").and_then(Value::as_u64).unwrap_or(0);
        let empty = Map::new();
        let object = |key: &str| event.get(key).and_then(Value::as_object).unwrap_or(&empty);
        // Events and block types this does not know are new ones: the API asks for them to be
        // passed over.
        Ok(match event.get("type").and_then(Value::as_str) {
            Some("message_start") => {
                if let Some(Value::Object(usage)) = object("message").get("usage") {
                    self.count(usage);
                }
                // The connection is proven and the model has begun.
                vec![ProviderDelta::new(Kind::Progress)]
            }
            Some("content_block_start") => self.start(index, object("content_block")),
            Some("content_block_delta") => self.delta(index, object("delta")),
            Some("content_block_stop") => self.stop(index).into_iter().collect(),
            Some("message_delta") => {
                if let Some(Value::Object(usage)) = event.get("usage") {
                    self.count(usage);
                }
                let delta = object("delta");
                if let Some(Value::String(reason)) = delta.get("stop_reason") {
                    if reason == "refusal" {
                        return Err(StreamError::Refused(declined(
                            &self.provider,
                            &why_refused(delta.get("stop_details")),
                        )));
                    }
                    self.stop = Some(reason.clone());
                }
                Vec::new()
            }
            Some("message_stop") => {
                self.finished = true;
                Vec::new()
            }
            Some("ping") => vec![ProviderDelta::new(Kind::Progress)],
            Some("error") => {
                let error = event.get("error").cloned().unwrap_or_default();
                let status = match error["type"].as_str().unwrap_or_default() {
                    "invalid_request_error" => 400,
                    "authentication_error" => 401,
                    "billing_error" => 402,
                    "permission_error" => 403,
                    "not_found_error" => 404,
                    "request_too_large" => 413,
                    "rate_limit_error" => 429,
                    "timeout_error" => 504,
                    "overloaded_error" => 529,
                    _ => 500,
                };
                return Err(StreamError::Reported { status, error });
            }
            _ => Vec::new(),
        })
    }

    fn finished(&self) -> bool {
        self.finished
    }

    fn finish(&mut self) -> Vec<ProviderDelta> {
        let capped = matches!(
            self.stop.as_deref(),
            Some("max_tokens" | "model_context_window_exceeded")
        );
        let mut deltas = Vec::new();
        for (index, block) in std::mem::take(&mut self.blocks) {
            if let OpenBlock::Tool(call) = block {
                deltas.push(call.stop(capped));
                self.layout
                    .push((index, json!({"type": "tool_use", "id": call.id})));
            }
        }
        let called = self
            .layout
            .iter()
            .any(|(_, block)| block["type"] == "tool_use");
        let finish = if capped {
            FinishReason::Length
        } else if called {
            FinishReason::ToolUse
        } else {
            FinishReason::Stop
        };
        deltas.extend(closing(self.counted(), finish, self.replay()));
        deltas
    }

    fn usage(&self) -> Option<Map<String, Value>> {
        (self.input.fresh + self.input.read + self.input.written > 0).then(|| self.counted())
    }
}

fn why_refused(details: Option<&Value>) -> String {
    let said = |key: &str| {
        details
            .and_then(|details| details.get(key))
            .and_then(Value::as_str)
            .filter(|text| !text.is_empty())
    };
    match (said("category"), said("explanation")) {
        (Some(category), Some(why)) => format!(" ({category}): {why}"),
        (Some(only), None) | (None, Some(only)) => format!(" ({only})"),
        (None, None) => String::new(),
    }
}

impl MessageReader {
    fn new(provider: &str, model: &str) -> Self {
        Self {
            provider: provider.to_owned(),
            model: model.to_owned(),
            blocks: BTreeMap::new(),
            layout: Vec::new(),
            input: Counts::default(),
            output: 0,
            reasoning: None,
            cost: None,
            stop: None,
            finished: false,
        }
    }

    fn start(&mut self, index: u64, block: &Map<String, Value>) -> Vec<ProviderDelta> {
        let text = |key: &str| block.get(key).and_then(Value::as_str).unwrap_or_default();
        let (open, delta) = match text("type") {
            "text" => {
                let first = text("text");
                (
                    OpenBlock::Text(first.chars().count() as u64),
                    content_delta(Kind::Text, first),
                )
            }
            "thinking" => (
                OpenBlock::Thinking(block.clone()),
                content_delta(Kind::Thinking, text("thinking")),
            ),
            "redacted_thinking" => (OpenBlock::Thinking(block.clone()), None),
            "tool_use" => {
                let call = OpenCall {
                    id: text("id").to_owned(),
                    name: text("name").to_owned(),
                    arguments: String::new(),
                };
                let start = call.start();
                (OpenBlock::Tool(call), Some(start))
            }
            _ => (OpenBlock::Other, None),
        };
        self.blocks.insert(index, open);
        delta.into_iter().collect()
    }

    fn delta(&mut self, index: u64, delta: &Map<String, Value>) -> Vec<ProviderDelta> {
        let text = |key: &str| delta.get(key).and_then(Value::as_str).unwrap_or_default();
        let append = |block: &mut Map<String, Value>, key: &str, piece: &str| {
            let mut whole = block
                .get(key)
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_owned();
            whole.push_str(piece);
            block.insert(key.to_owned(), Value::String(whole));
        };
        let out = match (self.blocks.get_mut(&index), text("type")) {
            (Some(OpenBlock::Text(chars)), "text_delta") => {
                *chars += text("text").chars().count() as u64;
                content_delta(Kind::Text, text("text"))
            }
            (Some(OpenBlock::Thinking(block)), "thinking_delta") => {
                append(block, "thinking", text("thinking"));
                content_delta(Kind::Thinking, text("thinking"))
            }
            (Some(OpenBlock::Thinking(block)), "signature_delta") => {
                append(block, "signature", text("signature"));
                None
            }
            (Some(OpenBlock::Tool(call)), "input_json_delta") => call.push(text("partial_json")),
            _ => None,
        };
        // Whatever it was, the model is at work.
        vec![out.unwrap_or_else(|| ProviderDelta::new(Kind::Progress))]
    }

    fn stop(&mut self, index: u64) -> Option<ProviderDelta> {
        let (kept, delta) = match self.blocks.remove(&index)? {
            OpenBlock::Thinking(block) => (Value::Object(block), None),
            OpenBlock::Text(chars) => (json!({"type": "text", "chars": chars}), None),
            OpenBlock::Tool(call) if call.is_whole() => (
                json!({"type": "tool_use", "id": call.id}),
                Some(call.stop(false)),
            ),
            // Cut short, most likely by the output cap: only the stop reason, which comes later,
            // says so.
            open @ OpenBlock::Tool(_) => {
                self.blocks.insert(index, open);
                return None;
            }
            OpenBlock::Other => return None,
        };
        self.layout.push((index, kept));
        delta
    }

    /// Counts are running totals; the last one told of each kind holds.
    fn count(&mut self, usage: &Map<String, Value>) {
        let told = |key: &str| usage.get(key).and_then(Value::as_i64);
        let set = |slot: &mut i64, count: Option<i64>| {
            if let Some(count) = count {
                *slot = count.max(0);
            }
        };
        set(&mut self.input.fresh, told("input_tokens"));
        set(&mut self.input.read, told("cache_read_input_tokens"));
        set(&mut self.input.written, told("cache_creation_input_tokens"));
        let nested = |key: &str, inner: &str| {
            usage
                .get(key)
                .and_then(|map| map.get(inner))
                .and_then(Value::as_i64)
        };
        set(
            &mut self.input.written_long,
            nested("cache_creation", "ephemeral_1h_input_tokens"),
        );
        set(&mut self.output, told("output_tokens"));
        if let Some(thought) = nested("output_tokens_details", "thinking_tokens") {
            self.reasoning = Some(thought.max(0));
        }
        if let Some(cost) = usage.get("cost").and_then(Value::as_f64) {
            self.cost = Some(cost);
        }
    }

    fn counted(&self) -> Map<String, Value> {
        let input = self.input;
        let mut usage = usage_map(
            input.fresh + input.read + input.written,
            self.output,
            input.read,
            input.written,
            self.reasoning.unwrap_or(0),
        );
        if input.written_long > 0 {
            usage.insert(CACHE_WRITE_LONG_KEY.into(), json!(input.written_long));
        }
        if let Some(cost) = self.cost {
            usage.insert("cost_usd".into(), json!(cost));
        }
        usage
    }

    /// The reply's blocks for the next request; `None` when it held no thinking, as text and calls
    /// alone need no help.
    fn replay(&mut self) -> Option<Vec<Map<String, Value>>> {
        self.layout.sort_by_key(|(index, _)| *index);
        let blocks: Vec<Value> = self.layout.drain(..).map(|(_, block)| block).collect();
        let thought = |block: &&Value| {
            matches!(
                block["type"].as_str(),
                Some("thinking" | "redacted_thinking")
            )
        };
        let size: usize = blocks
            .iter()
            .filter(thought)
            .map(|block| block.to_string().len())
            .sum();
        if size == 0 {
            return None;
        }
        let item = json!({
            "format": REPLAY_FORMAT,
            "provider": self.provider,
            "model": self.model,
            "blocks": blocks,
            // What the item adds to the next prompt, for the loop's own estimate.
            "tokens": self.reasoning.unwrap_or((size / 4) as i64),
        });
        match item {
            Value::Object(item) => Some(vec![item]),
            _ => None,
        }
    }
}
