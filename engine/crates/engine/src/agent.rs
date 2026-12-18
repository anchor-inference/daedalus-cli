//! One agent working on one conversation until it has nothing more to do.
//!
//! The core's `QueryEngine` drives the rounds of model request and tool calls. Whatever changes the
//! conversation from outside (a message while the agent works, a summary in place of old messages,
//! another model, a failed request) happens between two of these drives, never inside one: the drive
//! is stopped at the point where the next request would go out, the history is changed, and a new
//! drive goes on from it. That keeps one rule for all of them, and the requests append-only.

use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
use protocore::contracts::llm::{LLMRequest, LlmError};
use protocore::contracts::types::Message;
use serde_json::Value;
use tokio_util::sync::CancellationToken;

use crate::check::Check;
use crate::compact;
use crate::leg::{self, Cut};
use crate::models::{self, Opened, Retry, problem_of, retry_event};
use crate::protocol::{Problem, Reason};
use crate::session::Session;
use crate::tools::{Outcome, Toolbox};
use crate::trace::Trace;
use crate::transcript::{Messages, Record};
use crate::tuning;
use crate::usage::Spent;

#[derive(Clone, Debug, PartialEq)]
pub struct Choice {
    pub model: String,
    pub effort: Option<String>,
}

/// How an agent stopped.
#[derive(Clone, Debug, PartialEq)]
pub enum End {
    Completed,
    Interrupted,
    Failed(Problem),
    Limit,
}

/// A tool call that came to its end.
pub struct Finished<'a> {
    pub id: &'a str,
    pub name: &'a str,
    pub outcome: &'a Outcome,
    pub duration_ms: i64,
    /// The arguments, when they had to be put right.
    pub input: Option<Value>,
}

/// Where an agent's conversation lives and who watches it: the session, or the call of a subagent.
#[async_trait]
pub trait Stage: Send + Sync {
    /// The `Task` call this conversation belongs to.
    fn parent(&self) -> Option<&str>;
    fn choice(&self) -> Choice;
    fn history(&self) -> Messages;
    fn record(&self, record: Record);
    fn append(&self, message: Arc<Message>);
    /// More of the reply that is being written…
    fn say(&self, channel: &str, text: &str);
    /// …which counts for nothing: the request failed and will be made again.
    fn unsay(&self);
    /// The text written so far, when the reply will not be finished.
    fn cut_short(&self) -> Option<String>;
    fn finished(&self, finished: Finished<'_>);
    fn spent(&self, spent: &Spent, used: i64, window: i64, miss: Option<Value>);
    fn event(&self, kind: &str, payload: Value);
    /// Whether the next request must wait for a change, or must not be made at all.
    fn waiting(&self) -> Option<Cut> {
        None
    }
    /// Whether there is something to answer although the model has finished.
    fn more(&self) -> bool {
        false
    }
    /// Put what waits into the conversation.
    fn place(&self) {}
    /// Tool calls are refused: the last answer is being asked for.
    fn closing(&self) -> bool {
        false
    }
    /// When what runs must be cut for the last answer, and when everything must end.
    fn deadlines(&self) -> Option<(i64, i64)> {
        None
    }
    /// Wait for work in the background that must not outlive the turn; true when it left something to
    /// say.
    async fn linger(&self) -> bool {
        false
    }
}

/// What an agent remembers of its requests beside the conversation.
#[derive(Default)]
pub struct Memory {
    /// The last request without the conversation: the model's name, the system prompt, the tools. A
    /// request beside the conversation is built on it, so that it begins with the same bytes.
    pub template: Option<LLMRequest>,
    pub trace: Option<Trace>,
    /// Tokens the conversation had at its first `.1` messages, as the provider counted them.
    pub measured: Option<(i64, usize)>,
    /// Why the next request will differ from the last one.
    pub cause: Option<&'static str>,
    pub answered: u64,
    /// Room was just made: do not try again before a request got through.
    pub roomy: bool,
    repeated: (String, usize),
}

impl Memory {
    /// Forget what was measured of a history that is no longer the same.
    pub fn changed(&mut self, cause: &'static str) {
        self.measured = None;
        self.cause = Some(cause);
    }

    /// How many times in a row this very call was made.
    pub fn repeats(&mut self, call: String) -> usize {
        if self.repeated.0 == call {
            self.repeated.1 += 1;
        } else {
            self.repeated = (call, 1);
        }
        self.repeated.1
    }
}

pub struct Agent {
    pub session: Arc<Session>,
    pub stage: Arc<dyn Stage>,
    pub system: String,
    pub toolbox: Toolbox,
    pub memory: Arc<Mutex<Memory>>,
    pub check: Mutex<Check>,
    pub cancel: CancellationToken,
    pub run_id: String,
    /// Keeps the conversation on one cache shard.
    pub session_key: String,
}

impl Agent {
    pub async fn run(self: &Arc<Self>) -> End {
        let mut attempt = 0;
        let mut overflowed = false;
        loop {
            // What the person sent is in the conversation even if they interrupt at once.
            self.stage.place();
            if self.cancel.is_cancelled() {
                return End::Interrupted;
            }
            let choice = self.stage.choice();
            let opened = match self.open(&choice.model) {
                Ok(opened) => opened,
                Err(problem) => return End::Failed(problem),
            };
            let model = opened.model.clone();
            let answered = self.memory.lock().unwrap().answered;
            let ended = leg::run(self, opened, &choice).await;
            if self.memory.lock().unwrap().answered > answered {
                attempt = 0;
                overflowed = false;
            }
            match ended {
                leg::Ended::Done => {
                    if let Some(end) = self.settle().await {
                        return end;
                    }
                }
                leg::Ended::Interrupted => return End::Interrupted,
                leg::Ended::Broken(problem) => return End::Failed(problem),
                leg::Ended::Cut(Cut::Place) => {}
                leg::Ended::Cut(Cut::Limit) => return End::Limit,
                leg::Ended::Cut(Cut::Room) => {
                    if let Err(problem) = compact::make_room(self, &model).await {
                        return self.failed(problem);
                    }
                }
                leg::Ended::Cut(Cut::Summary(focus)) => {
                    // Told as an event; the turn can go on without.
                    let _ = compact::summarise(self, &model, &focus, "manual").await;
                }
                leg::Ended::Cut(Cut::Fault(failure)) => {
                    let problem = problem_of(&failure, &model.provider);
                    if problem.reason == Reason::ContextTooLong && !overflowed {
                        overflowed = true;
                        if let Err(problem) = compact::summarise(self, &model, "", "auto").await {
                            return self.failed(problem);
                        }
                        continue;
                    }
                    attempt += 1;
                    if !self.try_again(&failure, &problem, attempt).await {
                        return self.failed(problem);
                    }
                }
            }
        }
    }

    /// The model for this conversation. A provider waits out a refusal by itself and only tells of
    /// it; what comes back as a failure was tried enough, or was cut in the middle of a reply.
    pub fn open(&self, id: &str) -> Result<Opened, Problem> {
        let stage = Arc::clone(&self.stage);
        let retrying = move |retry: Retry| {
            let event = retry_event(retry.attempt, retry.max, retry.wait, &retry.problem.into());
            stage.event("retry", event);
        };
        let catalogue = self.session.engine.catalogue.as_ref();
        models::open(catalogue, id, &self.session_key, Some(Arc::new(retrying)))
    }

    fn failed(&self, problem: Problem) -> End {
        if self.cancel.is_cancelled() {
            End::Interrupted
        } else {
            End::Failed(problem)
        }
    }

    /// The model has nothing more to do: is there really nothing?
    async fn settle(&self) -> Option<End> {
        if matches!(self.stage.waiting(), Some(Cut::Limit)) {
            return Some(End::Limit);
        }
        if self.stage.more() {
            return None;
        }
        let note = self.check.lock().unwrap().before_the_end();
        if let Some(note) = note {
            self.stage.append(Arc::new(note));
            return None;
        }
        let more = tokio::select! {
            more = self.stage.linger() => more,
            () = self.cancel.cancelled() => return Some(End::Interrupted),
        };
        if more { None } else { Some(End::Completed) }
    }

    /// Wait for the next attempt; false when there is none.
    pub async fn try_again(&self, failure: &LlmError, problem: &Problem, attempt: u32) -> bool {
        if !failure.retryable || attempt > tuning::RETRIES {
            return false;
        }
        let pause = Duration::from_millis(tuning::backoff_ms(attempt, problem.retry_after_ms));
        let event = retry_event(attempt, tuning::RETRIES, pause, problem);
        self.stage.event("retry", event);
        tokio::select! {
            () = tokio::time::sleep(pause) => true,
            () = self.cancel.cancelled() => false,
        }
    }
}
