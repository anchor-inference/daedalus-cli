//! `Task`: a second agent with an empty memory, whose last message is the result.

use std::sync::{Arc, Mutex};

use async_trait::async_trait;
use protocore::contracts::types::{Message, MessageRole, ToolDefinition};
use serde_json::{Value, json};
use tokio_util::sync::CancellationToken;

use super::{Call, Hand, Outcome, call_tool, definition};
use crate::agent::{Agent, Choice, End, Finished, Memory, Stage};
use crate::check::Check;
use crate::compact;
use crate::extensions::AgentDefinition;
use crate::leg::Cut;
use crate::prompt::SystemPrompt;
use crate::protocol::{Event, now_ms};
use crate::session::{Session, finished_event, new_id};
use crate::transcript::{
    INTERRUPTED, Messages, Record, Transcript, arguments, calls, last_answer, user_message,
};
use crate::tuning;
use crate::usage::Spent;

pub const NAME: &str = "Task";

pub struct Task {
    definition: ToolDefinition,
    agents: Vec<AgentDefinition>,
}

pub fn listed(agent: &AgentDefinition) -> String {
    format!("\n- {}: {}", agent.name, agent.description.trim())
}

impl Task {
    pub fn new(agents: &[AgentDefinition]) -> Self {
        let mut description = "Give a self-contained piece of work to a second agent. It starts with an empty memory, has the same tools for files and commands, and answers once, with a report only you read. Several calls in one reply work side by side; do not let two of them change the same files.".to_owned();
        let mut properties = json!({
            "description": {"type": "string", "description": "The task in three to six words, for the person."},
            "prompt": {"type": "string", "description": "Everything the agent must know: the goal, where to look, what is already known, whether it may change files, and what the report must contain."},
            "model": {"type": "string", "enum": ["same", "small"], "description": "`small` is cheaper and good enough for searching and summing up. Default: same."},
            "background": {"type": "boolean", "description": "Go on without waiting; the report comes to you as a note when it is done."},
        });
        if !agents.is_empty() {
            description.push_str("\n\nSpecial agents, by `agent`:");
            agents
                .iter()
                .for_each(|agent| description.push_str(&listed(agent)));
            let names: Vec<&str> = agents.iter().map(|agent| agent.name.as_str()).collect();
            properties["agent"] = json!({"type": "string", "enum": names, "description": "Leave it out for a general agent."});
        }
        let schema = json!({"properties": properties, "required": ["description", "prompt"]});
        Self {
            definition: definition(NAME, &description, &schema).expect("a valid schema"),
            agents: agents.to_vec(),
        }
    }
}

#[async_trait]
impl Hand for Task {
    fn definition(&self) -> &ToolDefinition {
        &self.definition
    }
    fn parallel(&self) -> bool {
        true
    }

    async fn call(&self, call: Call) -> Outcome {
        let get = |name: &str| call.input.get(name).and_then(Value::as_str);
        let Some(prompt) = get("prompt").filter(|prompt| !prompt.trim().is_empty()) else {
            return Outcome::error("a task needs a `prompt`");
        };
        let agent = match get("agent").filter(|name| !name.is_empty()) {
            None => None,
            Some(name) => match self.agents.iter().find(|agent| agent.name == name) {
                Some(agent) => Some(agent),
                None => return Outcome::error(format!("there is no agent called {name}")),
            },
        };
        let session = &call.session;
        let current = Stage::choice(session.as_ref());
        let wanted = match get("model") {
            Some("small") => Some("small"),
            _ => agent.and_then(|agent| agent.model.as_deref()),
        };
        let model = match wanted {
            Some("small") => session.engine.config.small_model.clone(),
            Some("same") | None => None,
            Some(id) => Some(id.to_owned()),
        };
        let choice = match model.filter(|id| session.engine.catalogue.model(id).is_some()) {
            Some(model) if model != current.model => Choice {
                model,
                effort: None,
            },
            _ => current,
        };
        let background = call.input.get("background") == Some(&Value::Bool(true));
        // A helper in the background outlives the call; otherwise it ends when the call is dropped.
        let cancel = CancellationToken::new();
        let guard = cancel.clone().drop_guard();
        let child = Arc::new(Child {
            call: call.id.clone(),
            name: agent.map_or_else(|| "general".to_owned(), |agent| agent.name.clone()),
            description: get("description").unwrap_or("helper").to_owned(),
            session: Arc::clone(session),
            choice,
            background,
            memory: Arc::default(),
            inner: Mutex::new(Inner {
                state: "running",
                ..Inner::default()
            }),
        });
        child.append(Arc::new(told(prompt)));
        child.changed("");
        let system = SystemPrompt::task(&session.environment, session.extensions.as_ref(), agent);
        let helper = Arc::new(Agent {
            session: Arc::clone(session),
            stage: child.clone(),
            system: system.text(),
            toolbox: session
                .toolbox()
                .for_task(agent.and_then(|agent| agent.tools.as_deref())),
            memory: Arc::clone(&child.memory),
            check: Mutex::new(Check::new(false)),
            cancel: cancel.clone(),
            run_id: new_id(),
            session_key: format!("{}-{}", session.id, new_id()),
        });
        if !background {
            let outcome = child.report(helper.run().await);
            drop(guard);
            return outcome;
        }
        let token = guard.disarm();
        session.background(&call.id, token);
        let (session, id) = (Arc::clone(session), call.id.clone());
        tokio::spawn(async move {
            let outcome = child.report(helper.run().await);
            let verb = if outcome.is_error {
                "failed"
            } else {
                "is done"
            };
            let told = format!(
                "The background task {:?} {verb}. Its report:\n\n{}",
                child.description, outcome.text
            );
            session.background_ended(&id, told);
        });
        Outcome::text(
            "Started. Its report will come as a note; go on with something else, or finish your answer if there is nothing.",
        )
    }
}

/// The task as the helper reads it.
fn told(prompt: &str) -> Message {
    let mut message = user_message(prompt);
    message
        .metadata
        .insert(compact::WORDS.into(), json!(prompt));
    message
}

#[derive(Default)]
struct Inner {
    transcript: Transcript,
    state: &'static str,
    tool_calls: usize,
    tokens: i64,
    said: String,
    /// Calls the client saw begin and not end.
    open: Vec<(String, String)>,
}

/// The conversation of a helper. It is not kept: the session file gets what the screen shows of it.
struct Child {
    call: String,
    name: String,
    description: String,
    session: Arc<Session>,
    choice: Choice,
    background: bool,
    memory: Arc<Mutex<Memory>>,
    inner: Mutex<Inner>,
}

impl Child {
    fn changed(&self, activity: &str) {
        let inner = self.inner.lock().unwrap();
        let payload = json!({
            "id": self.call, "name": self.name, "description": self.description,
            "state": inner.state, "tool_calls": inner.tool_calls, "tokens": inner.tokens,
            "activity": activity, "background": self.background,
        });
        drop(inner);
        self.session.emit("subagent.changed", payload);
    }

    fn report(&self, end: End) -> Outcome {
        let answer = last_answer(&self.inner.lock().unwrap().transcript.history);
        let so_far = |why: &str| {
            let answer = answer.as_deref().unwrap_or("(nothing was said)");
            Outcome::error(format!("{why} Its last words:\n\n{answer}"))
        };
        let (state, outcome) = match end {
            End::Completed => match &answer {
                Some(answer) => ("done", Outcome::text(answer.clone())),
                None => (
                    "failed",
                    Outcome::error("The helper ended without an answer."),
                ),
            },
            End::Interrupted => ("stopped", so_far("The helper was stopped.")),
            End::Limit => (
                "stopped",
                so_far("The helper was stopped: the limit is reached."),
            ),
            End::Failed(problem) => ("failed", so_far(&format!("The helper failed: {problem}."))),
        };
        self.inner.lock().unwrap().state = state;
        self.changed("");
        outcome
    }

    fn show(&self, event: Event, kept: Event) {
        self.session.emit(&event.kind, event.payload);
        self.session.keep_child(kept);
    }
}

impl Drop for Child {
    /// Dropped in the middle, when the main turn is interrupted: nothing may look as if it still ran.
    fn drop(&mut self) {
        let inner = self.inner.get_mut().unwrap();
        if inner.state != "running" {
            return;
        }
        inner.state = "stopped";
        for (id, name) in std::mem::take(&mut inner.open) {
            let outcome = Outcome::error(INTERRUPTED);
            let finished = Finished {
                id: &id,
                name: &name,
                outcome: &outcome,
                duration_ms: 0,
                input: None,
            };
            let event = finished_event(&finished, Some(&self.call), INTERRUPTED);
            let event = Event::new("tool.finished", event);
            self.show(event.clone(), event);
        }
        self.changed("");
    }
}

#[async_trait]
impl Stage for Child {
    fn parent(&self) -> Option<&str> {
        Some(&self.call)
    }

    fn choice(&self) -> Choice {
        self.choice.clone()
    }

    fn history(&self) -> Messages {
        self.inner.lock().unwrap().transcript.history.clone()
    }

    fn record(&self, record: Record) {
        self.inner.lock().unwrap().transcript.apply(&record);
    }

    fn append(&self, message: Arc<Message>) {
        let mut activity = None;
        let mut events = Vec::new();
        {
            let mut inner = self.inner.lock().unwrap();
            if message.role == MessageRole::Assistant {
                inner.said.clear();
            }
            for call in calls(&message) {
                let (name, input) = call_tool::shown(&call.name, &arguments(call));
                inner.tool_calls += 1;
                inner.open.push((call.tool_call_id.clone(), name.clone()));
                let payload = json!({
                    "id": call.tool_call_id, "name": name, "input": input,
                    "parent": self.call, "at": now_ms(),
                });
                events.push(Event::new("tool.started", payload));
                activity = Some(name);
            }
            let record = Record::Message {
                at: now_ms(),
                prompt: None,
                message,
            };
            for mut event in inner.transcript.apply(&record) {
                let id = event.payload["id"].as_str().unwrap_or_default().to_owned();
                // A call that was refused before it began has only this.
                if event.kind == "tool.finished"
                    && let Some(at) = inner.open.iter().position(|(open, _)| *open == id)
                {
                    inner.open.remove(at);
                    event.payload["parent"] = json!(self.call);
                    events.push(event);
                }
            }
        }
        for event in events {
            self.show(event.clone(), event);
        }
        if let Some(activity) = activity {
            self.changed(&activity);
        }
    }

    fn say(&self, channel: &str, text: &str) {
        if channel == "text" {
            self.inner.lock().unwrap().said.push_str(text);
        }
    }

    fn unsay(&self) {
        self.inner.lock().unwrap().said.clear();
    }

    fn cut_short(&self) -> Option<String> {
        let said = std::mem::take(&mut self.inner.lock().unwrap().said);
        Some(said).filter(|said| !said.trim().is_empty())
    }

    fn finished(&self, finished: Finished<'_>) {
        self.inner
            .lock()
            .unwrap()
            .open
            .retain(|(id, _)| id != finished.id);
        let text = &finished.outcome.text;
        let whole = finished_event(&finished, Some(&self.call), text);
        // The conversation of a helper is not kept, and neither is all it read.
        let clipped = super::cut(text.clone(), tuning::CHILD_OUTPUT_CHARS, None, finished.id);
        let clipped = finished_event(&finished, Some(&self.call), &clipped);
        self.show(
            Event::new("tool.finished", whole),
            Event::new("tool.finished", clipped),
        );
    }

    fn spent(&self, spent: &Spent, used: i64, _: i64, _: Option<Value>) {
        self.session.spend(spent);
        self.inner.lock().unwrap().tokens = used;
        self.changed("");
    }

    fn event(&self, kind: &str, payload: Value) {
        if kind == "retry" {
            let message = payload["message"].as_str().unwrap_or_default();
            self.changed(&format!("waiting to try again: {message}"));
        }
    }

    fn waiting(&self) -> Option<Cut> {
        // The session's money is the helper's too; its other limits reach it through the main turn.
        self.session.spent_out().then_some(Cut::Limit)
    }
}
