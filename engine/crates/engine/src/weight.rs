//! How many tokens a conversation has: what the provider counted, and an estimate for the rest.

use std::sync::{Arc, OnceLock};

use protocore::contracts::runtime_constants::LoopConstants;
use protocore::contracts::types::{Message, ToolDefinition};
use protocore::runtime::context::compaction::estimate::estimate_message_tokens;
use protocore::runtime::request_budget::request_surface_tokens;
use protocore::runtime::token_counting::estimate_tokens;

use crate::agent::Memory;
use crate::transcript::results;

/// About what a picture of ordinary size costs.
const IMAGE_TOKENS: i64 = 1_500;

fn ratios() -> &'static LoopConstants {
    static RATIOS: OnceLock<LoopConstants> = OnceLock::new();
    RATIOS.get_or_init(LoopConstants::default)
}

pub fn text(text: &str) -> i64 {
    estimate_tokens(text, ratios())
}

pub fn tools(tools: &[ToolDefinition]) -> i64 {
    request_surface_tokens(tools, ratios())
}

pub fn message(message: &Arc<Message>) -> i64 {
    let images: usize = results(message).map(|result| result.images.len()).sum();
    estimate_message_tokens(message, ratios()) + images as i64 * IMAGE_TOKENS
}

pub fn messages(history: &[Arc<Message>]) -> i64 {
    history.iter().map(message).sum()
}

/// The tokens of a request over `history`.
pub fn used(
    memory: &Memory,
    system: &str,
    offered: &[ToolDefinition],
    history: &[Arc<Message>],
) -> i64 {
    match memory.measured {
        Some((tokens, count)) if count <= history.len() => tokens + messages(&history[count..]),
        _ => text(system) + tools(offered) + messages(history),
    }
}
