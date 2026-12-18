//! OpenAI's Responses API, which xAI speaks too.
//!
//! Nothing is stored at the provider: every request carries the whole conversation, and the
//! model's reasoning travels with it encrypted. The reply's items go back in the order they came,
//! because a model that finds its reasoning beside the wrong call, or not at all, starts over.

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicBool, Ordering};

use protocore::contracts::llm::{
    FinishReason, LLMRequest, ProviderDelta, ProviderDeltaKind as Kind,
};
use protocore::contracts::types::{
    ContentBlock, Message, MessageRole, ToolResultBlock, message_image_refs,
};
use protocore_openai::spec::ProviderCapabilities;
use protocore_openai::util::truthy;
use protocore_openai::wire::tools_to_wire;
use serde::Deserialize;
use serde_json::{Map, Value, json};

use crate::anthropic::volatile_messages;
use crate::wire::{
    Dialect, Images, OpenCall, Reader, StreamError, closing, content_delta, declined, encode,
    usage_map,
};

const REPLAY_FORMAT: &str = "openai.responses";
/// ChatGPT's word for a plan that gives no more for now.
pub(crate) const PLAN_USED_UP: &str = "subscription_sharing_usage_limit_exceeded";
/// The API refuses a smaller limit.
const LEAST_OUTPUT: i64 = 16;

/// What a server that speaks this API supports.
#[derive(Clone, Debug, Deserialize)]
#[serde(default, deny_unknown_fields)]
pub(crate) struct ResponsesCapabilities {
    /// The role of the system prompt's message: `developer` at OpenAI, `system` elsewhere.
    pub system_role: String,
    /// Ask for a summary of the reasoning to show.
    pub summary: bool,
    /// Whether `tool_choice` may name a function.
    pub forced_tool_choice: bool,
    /// Whether a request may say how long the reply can be.
    pub output_limit: bool,
    /// Functions are taken only in a group with a name, which calls then carry.
    pub tool_namespace: Option<String>,
}

impl Default for ResponsesCapabilities {
    fn default() -> Self {
        Self {
            system_role: "developer".to_owned(),
            summary: true,
            forced_tool_choice: true,
            output_limit: true,
            tool_namespace: None,
        }
    }
}

pub(crate) struct Responses {
    provider: String,
    capabilities: ResponsesCapabilities,
    /// Whether the model reasons, so that it may be asked how much.
    reasons: bool,
    /// OpenAI shows reasoning only to organisations it has verified, and refuses the whole request
    /// of any other. Learnt from the first refusal.
    summary_refused: AtomicBool,
    /// Not every server that has the model takes marks for its cache.
    breakpoint_refused: AtomicBool,
}

impl Responses {
    pub fn new(provider: String, capabilities: ResponsesCapabilities, reasons: bool) -> Self {
        Self {
            provider,
            capabilities,
            reasons,
            summary_refused: AtomicBool::new(false),
            breakpoint_refused: AtomicBool::new(false),
        }
    }

    fn input(&self, request: &LLMRequest, images: &Images) -> Vec<Value> {
        let marks =
            takes_breakpoints(&request.model) && !self.breakpoint_refused.load(Ordering::Relaxed);
        let stable = request
            .messages
            .len()
            .saturating_sub(volatile_messages(request));
        let mut items = Vec::new();
        let mut stable_items = 0;
        for (index, message) in request.messages.iter().enumerate() {
            match message.role {
                // In `instructions` the prompt would stand outside the cached prefix.
                MessageRole::System if items.is_empty() => items.push(json!({
                    "type": "message",
                    "role": self.capabilities.system_role,
                    "content": [{"type": "input_text", "text": message.text()}],
                })),
                MessageRole::Assistant => {
                    items.extend(assistant_items(message, &self.provider, &request.model));
                }
                _ => items.extend(user_items(message, images, marks)),
            }
            if index < stable {
                stable_items = items.len();
            }
        }
        // By itself the API writes its cache entry at the end of the latest message, which is gone
        // from the next request when that message was a passing one.
        if marks && stable_items < items.len() {
            mark_last(&mut items[..stable_items]);
        }
        if let Some(namespace) = &self.capabilities.tool_namespace {
            for item in &mut items {
                if item["type"] == "function_call" {
                    item["namespace"] = json!(namespace);
                }
            }
        }
        items
    }
}

impl Dialect for Responses {
    fn path(&self) -> &'static str {
        "/responses"
    }

    fn headers(&self, _body: &Map<String, Value>) -> Vec<(String, String)> {
        Vec::new()
    }

    fn body(&self, request: &LLMRequest, images: &Images) -> Map<String, Value> {
        let extra = &request.extra;
        let mut body = Map::new();
        body.insert("model".into(), json!(request.model));
        body.insert("input".into(), Value::Array(self.input(request, images)));
        body.insert("stream".into(), json!(true));
        body.insert("store".into(), json!(false));
        if self.capabilities.output_limit {
            body.insert(
                "max_output_tokens".into(),
                json!(request.max_tokens.max(LEAST_OUTPUT)),
            );
        }
        if self.reasons {
            body.insert("include".into(), json!(["reasoning.encrypted_content"]));
            let mut reasoning = Map::new();
            if let Some(effort) = extra.get("reasoning_effort").and_then(Value::as_str) {
                reasoning.insert("effort".into(), json!(effort));
            }
            if self.capabilities.summary && !self.summary_refused.load(Ordering::Relaxed) {
                reasoning.insert("summary".into(), json!("auto"));
            }
            if !reasoning.is_empty() {
                body.insert("reasoning".into(), Value::Object(reasoning));
            }
        }
        if let Some(key) = request
            .observability
            .as_ref()
            .and_then(|context| context.routing_key())
        {
            body.insert("prompt_cache_key".into(), json!(key));
        }
        let tools: Vec<Value> = tools_to_wire(&request.tools, &ProviderCapabilities::default())
            .into_iter()
            .map(|tool| {
                let function = &tool["function"];
                json!({
                    "type": "function",
                    "name": function["name"],
                    "description": function["description"],
                    "parameters": function["parameters"],
                    // Left out it means true, and then every optional parameter is a refusal.
                    "strict": false,
                })
            })
            .collect();
        let tools = match &self.capabilities.tool_namespace {
            Some(name) if !tools.is_empty() => vec![json!({
                "type": "namespace",
                "name": name,
                "description": "Everything this agent can do on the machine it runs on.",
                "tools": tools,
            })],
            _ => tools,
        };
        if !tools.is_empty() {
            body.insert("tools".into(), Value::Array(tools));
            body.insert("parallel_tool_calls".into(), json!(true));
            let forced = extra
                .get("forced_tool_choice")
                .and_then(Value::as_str)
                .filter(|_| self.capabilities.forced_tool_choice);
            if let Some(name) = forced {
                let choice = json!({"type": "function", "name": name});
                body.insert("tool_choice".into(), choice);
            } else if extra.get("tool_choice_required").is_some_and(truthy) {
                body.insert("tool_choice".into(), json!("required"));
            }
        }
        body
    }

    fn constrain(&self, body: &mut Map<String, Value>, schema: &Map<String, Value>) {
        let format = json!({
            "type": "json_schema", "name": "response", "schema": schema, "strict": false,
        });
        body.insert("text".into(), json!({ "format": format }));
    }

    fn reader(&self, request: &LLMRequest) -> Box<dyn Reader> {
        Box::new(ResponseReader {
            provider: self.provider.clone(),
            model: request.model.clone(),
            items: BTreeMap::new(),
            layout: BTreeMap::new(),
            usage: None,
            finish: FinishReason::Stop,
            finished: false,
        })
    }

    fn relent(&self, body: &mut Map<String, Value>, refusal: &str) -> bool {
        if refusal.contains("prompt_cache_breakpoint") {
            self.breakpoint_refused.store(true, Ordering::Relaxed);
            return body.get_mut("input").is_some_and(unmark);
        }
        if !refusal.contains("reasoning.summary") {
            return false;
        }
        self.summary_refused.store(true, Ordering::Relaxed);
        match body.get_mut("reasoning") {
            Some(Value::Object(reasoning)) => reasoning.remove("summary").is_some(),
            _ => false,
        }
    }
}

/// Whether the model takes `prompt_cache_breakpoint`, which came with GPT-5.6; before it the field
/// is an error.
fn takes_breakpoints(model: &str) -> bool {
    let Some((_, version)) = model.rsplit_once("gpt-") else {
        return false;
    };
    let version = version.split('-').next().unwrap_or_default();
    let mut numbers = version
        .split('.')
        .map(|number| number.parse::<u32>().unwrap_or(0));
    (numbers.next().unwrap_or(0), numbers.next().unwrap_or(0)) >= (5, 6)
}

/// Marks the last text of the last user message or tool output.
fn mark_last(items: &mut [Value]) {
    for item in items.iter_mut().rev() {
        let key = if item["type"] == "function_call_output" {
            "output"
        } else {
            "content"
        };
        let Some(Value::Array(parts)) = item.get_mut(key) else {
            continue;
        };
        if let Some(part) = parts.last_mut()
            && matches!(part["type"].as_str(), Some("input_text" | "input_image"))
        {
            part["prompt_cache_breakpoint"] = json!({"mode": "explicit"});
            return;
        }
    }
}

/// Takes the marks of [`mark_last`] away, and tells whether there were any.
fn unmark(items: &mut Value) -> bool {
    let mut any = false;
    for item in items.as_array_mut().into_iter().flatten() {
        for key in ["output", "content"] {
            let parts = item.get_mut(key).and_then(Value::as_array_mut);
            for part in parts.into_iter().flatten().filter_map(Value::as_object_mut) {
                any |= part.remove("prompt_cache_breakpoint").is_some();
            }
        }
    }
    any
}

fn user_items(message: &Message, images: &Images, marks: bool) -> Vec<Value> {
    let mut items = Vec::new();
    let mut content = Vec::new();
    for block in &message.content_blocks {
        match block {
            ContentBlock::Text(text) if !text.text.is_empty() => {
                content.push(json!({"type": "input_text", "text": text.text}));
            }
            ContentBlock::ToolResult(result) => items.push(tool_output(result, images, marks)),
            _ => {}
        }
    }
    content.extend(
        message_image_refs(message)
            .iter()
            .map(|image| image_part(Some(&image.blob_ref), images)),
    );
    if !content.is_empty() {
        items.push(json!({"type": "message", "role": "user", "content": content}));
    }
    items
}

fn image_part(reference: Option<&str>, images: &Images) -> Value {
    match reference.and_then(|reference| images.get(reference)) {
        Some((media_type, data)) => image_url(media_type, data),
        None => json!({"type": "input_text", "text": "[an image that could not be loaded]"}),
    }
}

fn image_url(media_type: &str, data: &str) -> Value {
    json!({
        "type": "input_image",
        "detail": "auto",
        "image_url": format!("data:{media_type};base64,{data}"),
    })
}

/// `parts` writes the output as a list even when it is one text. Only a list can hold a breakpoint,
/// and an output that is a list in one request must not be a string in the next.
fn tool_output(result: &ToolResultBlock, images: &Images, parts: bool) -> Value {
    let output = if result.images.is_empty() && !parts {
        json!(result.content)
    } else {
        let mut content = Vec::new();
        if !result.content.is_empty() || result.images.is_empty() {
            content.push(json!({"type": "input_text", "text": result.content}));
        }
        for image in &result.images {
            content.push(match &image.data {
                Some(data) => image_url(&image.mime_type, &encode(data)),
                None => image_part(image.blob_ref.as_deref(), images),
            });
        }
        Value::Array(content)
    };
    json!({"type": "function_call_output", "call_id": result.tool_call_id, "output": output})
}

/// An assistant message as the items of the reply it was: the reasoning beside what it led to.
///
/// Items go back without their ids, all but the reasoning's: an id without the stored response it
/// points at is only something to be refused for. Reasoning of another model is left out, since
/// nobody else can decrypt it.
fn assistant_items(message: &Message, provider: &str, model: &str) -> Vec<Value> {
    let text = message.text();
    let says = |text: &str, phase: Option<&str>| {
        let mut item = json!({
            "type": "message",
            "role": "assistant",
            "content": [{"type": "output_text", "text": text}],
        });
        if let Some(phase) = phase {
            item["phase"] = json!(phase);
        }
        item
    };
    let mut calls = message
        .content_blocks
        .iter()
        .filter_map(|block| match block {
            ContentBlock::ToolUse(call) => Some(json!({
                "type": "function_call",
                "call_id": call.tool_call_id,
                "name": call.name,
                "arguments": if call.arguments_json.is_empty() { "{}" } else { &call.arguments_json },
            })),
            _ => None,
        })
        .collect::<Vec<_>>()
        .into_iter();
    let layout: Vec<&Value> = message
        .reasoning_items
        .iter()
        .flatten()
        .filter(|item| {
            let is = |key: &str, value: &str| item.get(key).and_then(Value::as_str) == Some(value);
            is("format", REPLAY_FORMAT) && is("provider", provider) && is("model", model)
        })
        .filter_map(|item| item.get("items").and_then(Value::as_array))
        .flatten()
        .collect();
    let of_type = |kind: &str| layout.iter().filter(|item| item["type"] == kind).count();
    let chars: u64 = layout
        .iter()
        .filter_map(|item| item["chars"].as_u64())
        .sum();
    let unchanged = chars == text.chars().count() as u64 && of_type("function_call") == calls.len();

    let mut items = Vec::new();
    if !unchanged {
        items.extend(
            layout
                .into_iter()
                .filter(|item| item["type"] == "reasoning")
                .cloned(),
        );
        if !text.is_empty() {
            items.push(says(&text, None));
        }
        items.extend(calls);
        return items;
    }
    let mut rest = text.chars();
    for item in layout {
        match item["type"].as_str() {
            Some("message") => {
                let length = item["chars"].as_u64().unwrap_or(0) as usize;
                let piece: String = rest.by_ref().take(length).collect();
                if !piece.is_empty() {
                    items.push(says(&piece, item["phase"].as_str()));
                }
            }
            Some("function_call") => items.extend(calls.next()),
            _ => items.push(item.clone()),
        }
    }
    items
}

enum OpenItem {
    Message { chars: u64 },
    Call(OpenCall),
    Reasoning,
}

struct ResponseReader {
    provider: String,
    model: String,
    /// Items not finished yet, by their place in the reply.
    items: BTreeMap<u64, OpenItem>,
    /// The finished ones, as [`assistant_items`] reads them.
    layout: BTreeMap<u64, Value>,
    usage: Option<Map<String, Value>>,
    finish: FinishReason,
    finished: bool,
}

impl Reader for ResponseReader {
    fn event(&mut self, event: &Map<String, Value>) -> Result<Vec<ProviderDelta>, StreamError> {
        let index = event
            .get("output_index")
            .and_then(Value::as_u64)
            .unwrap_or(0);
        let empty = Map::new();
        let object = |key: &str| event.get(key).and_then(Value::as_object).unwrap_or(&empty);
        let piece = event
            .get("delta")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let deltas: Vec<ProviderDelta> = match event.get("type").and_then(Value::as_str) {
            Some("response.output_item.added") => {
                self.start(index, object("item")).into_iter().collect()
            }
            Some("response.output_text.delta" | "response.refusal.delta") => {
                if let Some(OpenItem::Message { chars }) = self.items.get_mut(&index) {
                    *chars += piece.chars().count() as u64;
                }
                content_delta(Kind::Text, piece).into_iter().collect()
            }
            Some("response.reasoning_summary_text.delta" | "response.reasoning_text.delta") => {
                content_delta(Kind::Thinking, piece).into_iter().collect()
            }
            // Each part of a summary is a paragraph with a heading of its own.
            Some("response.reasoning_summary_part.added")
                if event.get("summary_index").and_then(Value::as_u64) > Some(0) =>
            {
                content_delta(Kind::Thinking, "\n\n").into_iter().collect()
            }
            Some("response.function_call_arguments.delta") => match self.items.get_mut(&index) {
                Some(OpenItem::Call(call)) => call.push(piece).into_iter().collect(),
                _ => Vec::new(),
            },
            Some("response.output_item.done") => self.stop(index, object("item")),
            Some("response.completed") => {
                self.end(object("response"));
                Vec::new()
            }
            Some("response.incomplete") => {
                let response = object("response");
                let reason = response
                    .get("incomplete_details")
                    .and_then(|details| details["reason"].as_str())
                    .unwrap_or_default();
                if reason == "content_filter" {
                    return Err(StreamError::Refused(declined(
                        &self.provider,
                        " (content filter)",
                    )));
                }
                self.finish = FinishReason::Length;
                self.end(response);
                Vec::new()
            }
            Some("response.failed") => {
                let error = object("response").get("error").cloned().unwrap_or_default();
                return Err(reported(error));
            }
            Some("error") => {
                let error = event.get("error").cloned().unwrap_or_else(
                    || json!({"code": event.get("code"), "message": event.get("message")}),
                );
                return Err(reported(error));
            }
            _ => Vec::new(),
        };
        Ok(if deltas.is_empty() && !self.finished {
            vec![ProviderDelta::new(Kind::Progress)]
        } else {
            deltas
        })
    }

    fn finished(&self) -> bool {
        self.finished
    }

    fn finish(&mut self) -> Vec<ProviderDelta> {
        let capped = self.finish == FinishReason::Length;
        let mut deltas = Vec::new();
        for (index, item) in std::mem::take(&mut self.items) {
            match item {
                OpenItem::Call(call) => {
                    deltas.push(call.stop(capped));
                    self.layout.insert(index, json!({"type": "function_call"}));
                }
                OpenItem::Message { chars } => {
                    self.layout
                        .insert(index, json!({"type": "message", "chars": chars}));
                }
                OpenItem::Reasoning => {}
            }
        }
        let called = self
            .layout
            .values()
            .any(|item| item["type"] == "function_call");
        if called && !capped {
            self.finish = FinishReason::ToolUse;
        }
        let usage = self.usage.take().unwrap_or_default();
        let reasoning = usage
            .get("reasoning_tokens")
            .and_then(Value::as_i64)
            .unwrap_or(0);
        deltas.extend(closing(usage, self.finish, self.replay(reasoning)));
        deltas
    }

    fn usage(&self) -> Option<Map<String, Value>> {
        self.usage.clone()
    }
}

/// The API names what went wrong inside a stream by a code; the status is the one the same failure
/// has when it comes before the stream.
fn reported(error: Value) -> StreamError {
    let code = error["code"].as_str().unwrap_or_default();
    let status = match code {
        "rate_limit_exceeded" | "slow_down" | PLAN_USED_UP => 429,
        "server_is_overloaded"
        | "subscription_sharing_usage_unavailable"
        | "subscription_sharing_user_unavailable" => 503,
        "subscription_sharing_user_not_eligible" => 403,
        "subscription_sharing_invalid_user" => 401,
        "model_not_found" => 404,
        "" | "server_error" | "internal_error" => 500,
        _ => 400,
    };
    StreamError::Reported { status, error }
}

impl ResponseReader {
    fn start(&mut self, index: u64, item: &Map<String, Value>) -> Option<ProviderDelta> {
        let text = |key: &str| item.get(key).and_then(Value::as_str).unwrap_or_default();
        let (open, delta) = match text("type") {
            "message" => (OpenItem::Message { chars: 0 }, None),
            "function_call" => {
                let call = OpenCall {
                    id: text("call_id").to_owned(),
                    name: text("name").to_owned(),
                    arguments: String::new(),
                };
                let start = call.start();
                (OpenItem::Call(call), Some(start))
            }
            "reasoning" => (OpenItem::Reasoning, None),
            _ => return None,
        };
        self.items.insert(index, open);
        delta
    }

    /// The finished item, whole. A server may stream less than the item holds, or nothing of it
    /// but this event; what is missing comes out here.
    fn stop(&mut self, index: u64, item: &Map<String, Value>) -> Vec<ProviderDelta> {
        let mut deltas = Vec::new();
        if !self.items.contains_key(&index) {
            deltas.extend(self.start(index, item));
        }
        let kept = match self.items.remove(&index) {
            Some(OpenItem::Message { mut chars }) => {
                if chars == 0 {
                    let parts = item.get("content").and_then(Value::as_array);
                    for part in parts.into_iter().flatten() {
                        let text = part["text"].as_str().or(part["refusal"].as_str());
                        chars += text.unwrap_or_default().chars().count() as u64;
                        deltas.extend(content_delta(Kind::Text, text.unwrap_or_default()));
                    }
                }
                json!({"type": "message", "chars": chars, "phase": item.get("phase")})
            }
            Some(OpenItem::Call(mut call)) => {
                if call.arguments.is_empty() {
                    let whole = item.get("arguments").and_then(Value::as_str);
                    deltas.extend(call.push(whole.unwrap_or_default()));
                }
                // Cut by the output limit, the item still comes as done.
                let capped = item.get("status").and_then(Value::as_str) == Some("incomplete");
                deltas.push(call.stop(capped));
                json!({"type": "function_call"})
            }
            Some(OpenItem::Reasoning) if has_content(item) => Value::Object(item.clone()),
            _ => return deltas,
        };
        self.layout.insert(index, kept);
        deltas
    }

    fn end(&mut self, response: &Map<String, Value>) {
        if let Some(Value::Object(usage)) = response.get("usage") {
            let count = |key: &str| usage.get(key).and_then(Value::as_i64).unwrap_or(0).max(0);
            let detail = |key: &str, inner: &str| {
                usage
                    .get(key)
                    .and_then(|details| details[inner].as_i64())
                    .unwrap_or(0)
                    .max(0)
            };
            let mut counted = usage_map(
                count("input_tokens"),
                count("output_tokens"),
                detail("input_tokens_details", "cached_tokens"),
                detail("input_tokens_details", "cache_write_tokens"),
                detail("output_tokens_details", "reasoning_tokens"),
            );
            if let Some(cost) = usage.get("cost").and_then(Value::as_f64) {
                counted.insert("cost_usd".into(), json!(cost));
            }
            self.usage = Some(counted);
        }
        self.finished = true;
    }

    fn replay(&mut self, tokens: i64) -> Option<Vec<Map<String, Value>>> {
        let items: Vec<Value> = std::mem::take(&mut self.layout).into_values().collect();
        let worth = |item: &Value| item["type"] == "reasoning" || item["phase"].is_string();
        if !items.iter().any(worth) {
            return None;
        }
        match json!({
            "format": REPLAY_FORMAT,
            "provider": self.provider,
            "model": self.model,
            "items": items,
            "tokens": tokens,
        }) {
            Value::Object(item) => Some(vec![item]),
            _ => None,
        }
    }
}

/// Reasoning that came without its encrypted content names an item the provider did not keep.
fn has_content(item: &Map<String, Value>) -> bool {
    item.get("encrypted_content")
        .and_then(Value::as_str)
        .is_some_and(|content| !content.is_empty())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_new_models_take_breakpoints() {
        for model in [
            "gpt-5.6",
            "gpt-6-luna",
            "gpt-6.3-astra",
            "openai/gpt-5.10-x",
        ] {
            assert!(takes_breakpoints(model), "{model}");
        }
        for model in ["gpt-5.5", "gpt-5", "gpt-4o", "grok-4.7", "o3"] {
            assert!(!takes_breakpoints(model), "{model}");
        }
    }
}
