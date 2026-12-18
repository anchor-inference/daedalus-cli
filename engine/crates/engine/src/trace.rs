//! Whether a request began with the bytes of the one before it.
//!
//! A provider reads a repeated beginning from its cache for a tenth of the price, so a difference
//! anywhere but at the end is either meant or a mistake; either way it is reported.

use std::sync::Arc;

use dae_providers::TokenUsage;
use protocore::contracts::llm::LLMRequest;
use protocore::contracts::types::MessageRole;
use protocore::runtime::request_budget::message_digest;
use serde_json::{Value, json};

use crate::tuning::CACHE_FLOOR_TOKENS;

#[derive(Clone, Debug, Default)]
pub struct Trace {
    model: String,
    tools: String,
    system: Vec<Arc<str>>,
    messages: Vec<Arc<str>>,
    /// The prompt's size, once the provider told it.
    prompt: i64,
    /// Whether the provider ever spoke of a cache.
    caches: bool,
}

impl Trace {
    pub fn of(request: &LLMRequest) -> Self {
        let (system, messages): (Vec<_>, Vec<_>) = request
            .messages
            .iter()
            .partition(|message| message.role == MessageRole::System);
        Self {
            model: request.model.clone(),
            tools: serde_json::to_string(&request.tools).unwrap_or_default(),
            system: system.into_iter().map(message_digest).collect(),
            messages: messages.into_iter().map(message_digest).collect(),
            ..Self::default()
        }
    }

    /// The first thing in which this request does not repeat `before`.
    pub fn difference(&self, before: &Self, cause: Option<&str>) -> Option<Value> {
        if self.model != before.model {
            return Some(json!({"part": "model"}));
        }
        if self.tools != before.tools {
            return Some(json!({"part": "tools"}));
        }
        if self.system != before.system {
            return Some(json!({"part": "system"}));
        }
        let index = (0..before.messages.len())
            .find(|&index| self.messages.get(index) != Some(&before.messages[index]))?;
        let mut miss = json!({"part": "message", "index": index});
        if let Some(cause) = cause {
            miss["cause"] = json!(cause);
        }
        Some(miss)
    }

    /// Take in what the provider counted; `miss` is the difference found when the request was made.
    pub fn counted(
        &mut self,
        tokens: &TokenUsage,
        before: Option<&Self>,
        miss: Option<Value>,
    ) -> Option<Value> {
        self.prompt = tokens.prompt();
        self.caches = tokens.cache_read + tokens.cache_write > 0
            || before.is_some_and(|before| before.caches);
        let before = before?;
        let lost = before.caches
            && before.prompt > CACHE_FLOOR_TOKENS
            && tokens.cache_read < before.prompt / 2;
        miss.or_else(|| lost.then(|| json!({"part": "expired"})))
    }
}
