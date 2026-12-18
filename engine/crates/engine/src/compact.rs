//! Making room in a conversation.
//!
//! Old tool results go first, many at once and seldom. When that is not enough the model that did the
//! work writes a summary: the request is the last one with one more message at its end, so nearly all
//! of it comes from the provider's cache. If that request cannot be made, the core's own summariser
//! reads the conversation in pieces.

use std::sync::Arc;

use protocore::contracts::llm::LLMRequest;
use protocore::contracts::types::{Message, MessageRole, ToolDefinition};
use protocore::exec::clock::TokioTimer;
use protocore::ports::llm::Summariser;
use protocore::runtime::context::session_compaction::{CompactArgs, compact_session};
use serde_json::{Value, json};

use crate::agent::{Agent, Memory};
use crate::host;
use crate::models::{self, Model, Opened, problem_of};
use crate::prompt;
use crate::protocol::{Problem, Reason, Todo, now_ms};
use crate::side;
use crate::tools::{Toolbox, save, todo};
use crate::transcript::{Record, arguments, calls, results, user_message};
use crate::tuning;
use crate::weight;

/// The person's own words in a message, without what was attached to them.
pub const WORDS: &str = "dae.words";
const FILES: &str = "dae.files";
const GONE: &str = "[This old result was removed to save room.";

/// Whether room must be made before `history` is sent.
pub fn wanted(
    agent: &Agent,
    model: &Model,
    tools: &[ToolDefinition],
    history: &[Arc<Message>],
) -> bool {
    let memory = agent.memory.lock().unwrap();
    if memory.roomy || !agent.session.makes_room() {
        return false;
    }
    let used = weight::used(&memory, &agent.system, tools, history);
    let window = model.context_window;
    let half = used > (window as f64 * tuning::EVICT_ABOVE_SHARE) as i64;
    used > agent.session.compact_at(window) || half && evictable(history, window).is_some()
}

pub async fn make_room(agent: &Arc<Agent>, model: &Model) -> Result<(), Problem> {
    let history = agent.stage.history();
    if let Some(batch) = evictable(&history, model.context_window) {
        evict(agent, &history, &batch);
        let offered = definitions(&agent.toolbox, model);
        let history = agent.stage.history();
        let used = weight::used(
            &agent.memory.lock().unwrap(),
            &agent.system,
            &offered,
            &history,
        );
        if used <= agent.session.compact_at(model.context_window) {
            return Ok(());
        }
    }
    summarise(agent, model, "", "auto", None).await
}

pub fn definitions(toolbox: &Toolbox, model: &Model) -> Vec<ToolDefinition> {
    let offered = toolbox.offered(model);
    offered.map(|hand| hand.definition().clone()).collect()
}

/// The calls whose results are old and large, when putting them out is worth a broken cache.
pub fn evictable(history: &[Arc<Message>], window: i64) -> Option<Vec<String>> {
    let all: Vec<(String, i64)> = history
        .iter()
        .flat_map(|message| results(message))
        .map(|result| {
            let gone = result.content.starts_with(GONE);
            let tokens = if gone {
                0
            } else {
                weight::text(&result.content)
            };
            (result.tool_call_id.clone(), tokens)
        })
        .collect();
    let old = &all[..all.len().saturating_sub(tuning::EVICT_KEEP_RECENT)];
    let large = old
        .iter()
        .filter(|(_, tokens)| *tokens >= tuning::EVICT_MIN_TOKENS);
    let batch: Vec<&(String, i64)> = large.collect();
    let gain: i64 = batch.iter().map(|(_, tokens)| tokens).sum();
    let worth = (window as f64 * tuning::EVICT_WORTH_SHARE) as i64;
    (batch.len() >= tuning::EVICT_AT_LEAST && gain >= worth)
        .then(|| batch.into_iter().map(|(id, _)| id.clone()).collect())
}

fn evict(agent: &Agent, history: &[Arc<Message>], batch: &[String]) {
    let dir = agent.session.outputs();
    let name_of = |id: &str| {
        let mut asked = history.iter().flat_map(|message| calls(message));
        asked
            .find(|call| call.tool_call_id == id)
            .map(|call| call.name.as_str())
    };
    let mut replaced = Vec::new();
    for result in history.iter().flat_map(|message| results(message)) {
        let id = &result.tool_call_id;
        if !batch.contains(id) {
            continue;
        }
        let hand = name_of(id).and_then(|name| agent.toolbox.get(name));
        let again = hand.is_some_and(|hand| hand.read_only());
        let way = if again {
            "Make the call again if you need it.".to_owned()
        } else {
            // What a command printed may not be had a second time.
            let saved = dir
                .as_deref()
                .and_then(|dir| save(dir, id, &result.content));
            match saved {
                Some(path) => format!("The whole of it is in {path}."),
                None => "It was not kept.".to_owned(),
            }
        };
        let start: String = result.content.chars().take(120).collect();
        let start = start.lines().next().unwrap_or_default();
        replaced.push((id.clone(), format!("{GONE} It began: {start:?}. {way}]")));
    }
    agent.stage.record(Record::Evicted { results: replaced });
    agent.memory.lock().unwrap().changed("eviction");
}

/// Replace all but the latest messages by a summary, or those before `until` when the person says
/// where to stop.
pub async fn summarise(
    agent: &Arc<Agent>,
    model: &Model,
    focus: &str,
    reason: &str,
    until: Option<usize>,
) -> Result<(), Problem> {
    let history = agent.stage.history();
    let unanswered = history
        .iter()
        .rposition(|message| message.role != MessageRole::User)
        .map_or(0, |last| last + 1);
    if until.unwrap_or(unanswered) == 0 {
        // All there is has just been said. Nothing can be left out of it.
        return Err(if reason == "auto" {
            Problem::new(Reason::ContextTooLong, "the message is too long")
        } else {
            Problem::invalid("there is nothing to summarise yet")
        });
    }
    let focus = match agent.before_summary(reason, focus).await {
        Ok(focus) => focus,
        Err(why) => {
            let text = format!("A hook does not allow a summary: {why}");
            let failed = json!({"state": "failed", "reason": reason, "error": text});
            agent.stage.event("compaction", failed);
            // The provider will say when there is no room at all.
            agent.memory.lock().unwrap().roomy = true;
            return Ok(());
        }
    };
    let offered = definitions(&agent.toolbox, model);
    let before = weight::used(
        &agent.memory.lock().unwrap(),
        &agent.system,
        &offered,
        &history,
    );
    let started = json!({"state": "started", "reason": reason, "before": before});
    agent.stage.event("compaction", started);
    let read = &history[..until.unwrap_or(history.len())];
    let summary = match write(agent, model, &focus, read, before).await {
        Ok(summary) => summary,
        Err(problem) => {
            let failed = json!({"state": "failed", "reason": reason, "error": problem.message});
            agent.stage.event("compaction", failed);
            return Err(problem);
        }
    };
    let from = until.unwrap_or_else(|| {
        let share = weight::messages(&history) / 4;
        let budget = tuning::tail_tokens(model.context_window).min(share);
        tail(&history, budget).min(unanswered)
    });
    let todos = if agent.stage.parent().is_none() {
        agent.session.todos()
    } else {
        Vec::new()
    };
    let head = Arc::new(head(&history[..from], &todos, &summary));
    let fixed = weight::text(&agent.system) + weight::tools(&offered);
    let after = fixed + weight::message(&head) + weight::messages(&history[from..]);
    agent.stage.record(Record::Compacted {
        at: now_ms(),
        head: vec![head],
        keep: history.len() - from,
        event: json!({
            "state": "finished", "reason": reason, "before": before, "after": after,
            "summary": summary,
        }),
    });
    {
        let mut memory = agent.memory.lock().unwrap();
        memory.changed("compaction");
        memory.roomy = true;
    }
    if agent.stage.parent().is_none() {
        agent.session.began("compact").await;
    }
    Ok(())
}

async fn write(
    agent: &Arc<Agent>,
    model: &Model,
    focus: &str,
    history: &[Arc<Message>],
    used: i64,
) -> Result<String, Problem> {
    let opened = agent.open(&model.id)?;
    // Another program or a larger model may have left more than one request can hold. Some servers
    // would cut it without a word instead of refusing it.
    if used > model.context_window {
        return in_pieces(agent, &opened, focus, history).await;
    }
    let mut ask = prompt::COMPACT.trim().to_owned();
    if !focus.trim().is_empty() {
        ask.push_str(&format!(
            "\n\nThe person asks you to mind this above all: {}",
            focus.trim()
        ));
    }
    let mut request = beside(agent, &opened, history);
    request.messages.push(Arc::new(user_message(ask)));
    let room = model.context_window - used - 2_000;
    request.max_tokens = model.max_output_tokens.min(room).max(1_000);
    tokio::select! {
        () = agent.cancel.cancelled() => Err(Problem::new(Reason::Cancelled, "interrupted")),
        told = side::ask(agent, &opened, request, "compact") => match told {
            Ok(text) if !text.trim().is_empty() => Ok(text.trim().to_owned()),
            Err(failure) if problem_of(&failure, &model.provider).reason == Reason::Unauthorized => {
                Err(problem_of(&failure, &model.provider))
            }
            // It answered with a tool call, or the conversation no longer fits into a request.
            _ => in_pieces(agent, &opened, focus, history).await,
        }
    }
}

pub async fn in_pieces(
    agent: &Agent,
    opened: &Opened,
    focus: &str,
    history: &[Arc<Message>],
) -> Result<String, Problem> {
    let cx = host::outside();
    let summariser = Summariser {
        provider: side::counted(agent, opened),
        model: models::wire_name(&opened.model.id).to_owned(),
        label: String::new(),
    };
    let timer = Arc::new(TokioTimer::new());
    let mut args = CompactArgs::new(vec![summariser], timer, Arc::new(cx.keeper()));
    args.instructions = focus.to_owned();
    args.window = opened.model.context_window;
    let summary = compact_session(&cx, history, args).await;
    summary
        .map(|summary| summary.summary_text)
        .map_err(|error| {
            Problem::internal(format!("the conversation could not be summarised: {error}"))
        })
}

/// A request that begins with the bytes of the last one and goes on over `history`.
pub fn beside(agent: &Agent, opened: &Opened, history: &[Arc<Message>]) -> LLMRequest {
    let memory: std::sync::MutexGuard<'_, Memory> = agent.memory.lock().unwrap();
    let name = models::wire_name(&opened.model.id);
    let mut request = match &memory.template {
        Some(template) if template.model == name => template.clone(),
        _ => {
            let system = Message::text_message(MessageRole::System, agent.system.clone());
            let mut request = LLMRequest::new(name, vec![system]);
            request.tools = definitions(&agent.toolbox, &opened.model);
            request
        }
    };
    request.messages.extend(history.iter().cloned());
    request
}

/// Where the messages that stay begin: at most `budget` tokens, and never between a call and its
/// result.
fn tail(history: &[Arc<Message>], budget: i64) -> usize {
    let mut from = history.len();
    let mut tokens = 0;
    while from > 0 {
        tokens += weight::message(&history[from - 1]);
        if tokens > budget {
            break;
        }
        from -= 1;
    }
    while from < history.len() && history[from].role == MessageRole::Tool {
        from += 1;
    }
    from
}

/// The message that stands for everything before the tail.
pub fn head(cut: &[Arc<Message>], todos: &[Todo], summary: &str) -> Message {
    let mut words = Vec::new();
    let mut files = Vec::new();
    for message in cut {
        let listed = |key: &str| strings(message.metadata.get(key));
        words.extend(listed(WORDS));
        files.extend(listed(FILES));
        for call in calls(message) {
            files.extend(crate::tools::files(&arguments(call), None));
        }
    }
    // What was named last matters most; a name keeps its last place.
    let mut seen = std::collections::HashSet::new();
    let mut recent: Vec<String> = files
        .into_iter()
        .rev()
        .filter(|file| seen.insert(file.clone()))
        .collect();
    recent.truncate(tuning::KEPT_FILES);
    let mut room = tuning::KEPT_PROMPTS_CHARS;
    let mut kept: Vec<String> = Vec::new();
    for said in words.into_iter().rev() {
        let length = said.chars().count();
        if length > room {
            break;
        }
        room -= length;
        kept.push(said);
    }
    kept.reverse();

    let mut text = format!(
        "The conversation up to here was replaced by this summary, which you wrote. Go on from it without mentioning it.\n\n{summary}"
    );
    if !kept.is_empty() {
        let quoted = kept.iter().map(|said| format!("<said>\n{said}\n</said>"));
        let quoted = quoted.collect::<Vec<_>>().join("\n");
        text.push_str(&format!(
            "\n\nThe person's own messages so far, word for word:\n{quoted}"
        ));
    }
    if !recent.is_empty() {
        text.push_str(&format!(
            "\n\nFiles you read or changed, latest first:\n{}",
            recent.join("\n")
        ));
    }
    if !todos.is_empty() {
        text.push_str(&format!("\n\nYour plan:\n{}", todo::told(todos)));
    }
    let mut message = user_message(prompt::note(&text));
    message.metadata.insert(WORDS.into(), json!(kept));
    recent.reverse();
    message.metadata.insert(FILES.into(), json!(recent));
    message
}

fn strings(value: Option<&Value>) -> Vec<String> {
    match value {
        Some(Value::String(text)) => vec![text.clone()],
        Some(Value::Array(items)) => items
            .iter()
            .filter_map(|item| item.as_str().map(str::to_owned))
            .collect(),
        _ => Vec::new(),
    }
}
