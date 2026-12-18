//! `Task`: a second agent with an empty memory, whose last message is the result.

use std::path::Path;
use std::sync::atomic::AtomicUsize;
use std::sync::{Arc, Mutex, OnceLock};

use async_trait::async_trait;
use protocore::contracts::types::{Message, MessageRole, ToolDefinition};
use serde_json::{Value, json};
use tokio_util::sync::CancellationToken;

use dae_extend::{AgentDefinition, Beside, Expand, Fork, HookEvent};

use super::{Call, Hand, Outcome, call_tool, definition};
use crate::agent::{Agent, Brought, Choice, End, Finished, Memory, Stage};
use crate::check::Check;
use crate::compact;
use crate::leg::Cut;
use crate::prompt::{self, SystemPrompt};
use crate::protocol::{Event, now_ms};
use crate::session::{Session, finished_event, new_id};
use crate::transcript::{
    INTERRUPTED, Messages, Record, Transcript, arguments, calls, last_answer, user_message,
};
use crate::tuning;
use crate::usage::Spent;
use crate::warm::Latest;

pub const NAME: &str = "Task";
/// What works when no agent is named. The person may have put one of their own in its place.
const GENERAL: &str = "general-purpose";

pub struct Task(ToolDefinition);

/// An agent in the list the model chooses from. People write whole dialogues into a description.
pub fn listed(agent: &AgentDefinition) -> String {
    let about = agent.description.trim().replace('\n', " ");
    let short: String = about.chars().take(tuning::AGENT_CHARS).collect();
    let more = if short.len() < about.len() { "…" } else { "" };
    format!("\n- {}: {short}{more}", agent.name)
}

impl Task {
    pub fn new(agents: &[AgentDefinition]) -> Self {
        let mut description = "Give a self-contained piece of work to a second agent. It starts with an empty memory, has the same tools for files and commands, and answers once, with a report only you read. Several calls in one reply work side by side; do not let two of them change the same files.\n\nThe agents, by `subagent_type`:".to_owned();
        for agent in agents {
            description.push_str(&listed(agent));
        }
        let names: Vec<&str> = agents.iter().map(|agent| agent.name.as_str()).collect();
        let schema = json!({
            "properties": {
                "description": {"type": "string", "description": "The task in three to six words, for the person."},
                "prompt": {"type": "string", "description": "Everything the agent must know: the goal, where to look, what is already known, whether it may change files, and what the report must contain."},
                "subagent_type": {"type": "string", "enum": names, "description": format!("Default: {GENERAL}.")},
                "model": {"type": "string", "enum": ["same", "small"], "description": "`small` is cheaper and good enough for searching and summing up. Default: the agent's own, or same."},
                "background": {"type": "boolean", "description": "Go on without waiting; the report comes to you as a note when it is done."},
            },
            "required": ["description", "prompt"],
        });
        Self(definition(NAME, &description, &schema).expect("a valid schema"))
    }
}

#[async_trait]
impl Hand for Task {
    fn definition(&self) -> &ToolDefinition {
        &self.0
    }
    fn parallel(&self) -> bool {
        true
    }

    async fn call(&self, call: Call) -> Outcome {
        let get = |name: &str| call.input.get(name).and_then(Value::as_str);
        let Some(prompt) = get("prompt").filter(|prompt| !prompt.trim().is_empty()) else {
            return Outcome::error("a task needs a `prompt`");
        };
        let name = get("subagent_type").filter(|name| !name.is_empty());
        let extensions = &call.agent.session.extensions;
        let Some(agent) = extensions.agent(name.unwrap_or(GENERAL)) else {
            return Outcome::error(format!(
                "there is no agent called {}",
                name.unwrap_or(GENERAL)
            ));
        };
        let background = match call.input.get("background") {
            Some(Value::Bool(background)) => *background,
            _ => agent.background,
        };
        let errand = Errand {
            id: call.id.clone(),
            description: get("description").unwrap_or("helper").to_owned(),
            prompt: prompt.to_owned(),
            model: get("model").map(str::to_owned).or(agent.model.clone()),
            effort: agent.effort.clone(),
            granted: Vec::new(),
            background,
            agent,
        };
        send_out(&call.agent, errand).await
    }
}

/// A skill that works in a conversation of its own.
pub async fn fork(by: &Arc<Agent>, fork: Fork) -> Outcome {
    let extensions = &by.session.extensions;
    let agent = extensions
        .agent(&fork.agent)
        .or_else(|| extensions.agent(GENERAL));
    let Some(agent) = agent else {
        return Outcome::error(format!("there is no agent called {}", fork.agent));
    };
    let errand = Errand {
        id: fork.call_id,
        description: fork.description,
        prompt: fork.prompt,
        model: fork.model.or(agent.model.clone()),
        effort: fork.effort.or(agent.effort.clone()),
        granted: fork.allowed_tools,
        background: false,
        agent,
    };
    send_out(by, errand).await
}

struct Errand {
    id: String,
    agent: AgentDefinition,
    description: String,
    prompt: String,
    /// As a person writes it: an id, `small`, or a family's name.
    model: Option<String>,
    effort: Option<String>,
    granted: Vec<String>,
    background: bool,
}

async fn send_out(by: &Arc<Agent>, errand: Errand) -> Outcome {
    let session = &by.session;
    let agent = errand.agent;
    let choice = session.choice_of(
        &by.choice(),
        errand.model.as_deref(),
        errand.effort.as_deref(),
    );
    // A helper in the background outlives the call; otherwise it ends when the call is dropped.
    let cancel = CancellationToken::new();
    let guard = cancel.clone().drop_guard();
    let beside = (!agent.omit_instructions).then(|| Mutex::new(session.extensions.beside()));
    let child = Arc::new(Child {
        call: errand.id.clone(),
        name: agent.name.clone(),
        description: errand.description,
        session: Arc::clone(session),
        choice,
        background: errand.background,
        steps: agent.max_turns.map(|most| most.max(1)),
        beside,
        memory: Arc::default(),
        inner: Mutex::new(Inner {
            state: "running",
            ..Inner::default()
        }),
    });
    let system = SystemPrompt::task(&session.environment, &session.extensions, &agent);
    let brought = Brought {
        granted: errand.granted,
        ..Brought::default()
    };
    let hooks = session.extensions.hooks();
    let helper = Arc::new(Agent {
        session: Arc::clone(session),
        stage: child.clone(),
        system: system.text(),
        toolbox: session.toolbox().for_task(&agent),
        memory: Arc::clone(&child.memory),
        check: Mutex::new(Check::new(false)),
        cancel: cancel.clone(),
        run_id: new_id(),
        session_key: format!("{}-{}", session.id, new_id()),
        hooks: if agent.hooks.is_empty() {
            hooks
        } else {
            hooks.with(&agent.hooks)
        },
        who: Some((errand.id.clone(), agent.name.clone())),
        brought: Arc::new(Mutex::new(brought)),
        mode: [by.mode, agent.permission_mode].into_iter().flatten().min(),
        halted: OnceLock::new(),
        stopped: AtomicUsize::new(0),
        corrected: AtomicUsize::new(0),
        latest: Latest::default(),
        definition: Some(agent),
    });
    child.changed("");
    let prompt = errand.prompt;
    let work = async move {
        // Both are slow only where somebody configured something slow, and both end with the call.
        let begun = begin(&helper, &prompt);
        tokio::select! {
            message = begun => helper.stage.append(Arc::new(message)),
            () = helper.cancel.cancelled() => helper.stage.append(Arc::new(told(&prompt, &[]))),
        }
        let end = helper.run().await;
        (child.report(end), child, helper)
    };
    if !errand.background {
        let (outcome, _, helper) = work.await;
        drop(guard);
        // A hook that ends the turn ends all of it.
        if let Some(why) = helper.halted.get() {
            by.halt(why);
        }
        return outcome;
    }
    session.background(&errand.id, guard.disarm());
    let (session, id) = (Arc::clone(session), errand.id);
    tokio::spawn(async move {
        let (outcome, child, _) = work.await;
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

/// The first message of a helper, with everything its definition and the hooks put before the task.
async fn begin(helper: &Arc<Agent>, prompt: &str) -> Message {
    let mut notes = Vec::new();
    let definition = helper.definition.iter();
    for name in definition.flat_map(|definition| &definition.skills) {
        let request = Expand {
            session_id: &helper.session_key,
            name,
            args: "",
            effort: "",
            host: helper.session.lender.as_ref(),
        };
        match helper.session.extensions.skill_text(request).await {
            Ok(text) => notes.push(format!("The skill {name}:\n\n{text}")),
            Err(why) => {
                let notice = json!({"level": "warning", "text": why});
                helper.session.emit("notice", notice);
            }
        }
    }
    if helper.guard() == "plan" {
        notes.push(prompt::PLANS.to_owned());
    }
    notes.extend(announced(&helper.deferred()));
    if let Some((id, agent)) = helper.who.clone() {
        let outcome = helper.hook(HookEvent::SubagentStart { id, agent }).await;
        notes.extend(outcome.context);
    }
    told(prompt, &notes)
}

/// The tools that are not in the list, by name; with a line on each while they are few.
pub fn announced(tools: &[Arc<dyn Hand>]) -> Option<String> {
    if tools.is_empty() {
        return None;
    }
    let mut text = "More tools can be reached through CallTool:".to_owned();
    for tool in tools {
        let definition = tool.definition();
        text.push_str(&format!("\n- {}", definition.name));
        // `ToolSearch` knows the tools of servers only, so any other has to say here what it does.
        if tools.len() <= tuning::DESCRIBED_TOOLS || !definition.name.starts_with("mcp__") {
            let about = definition.description.lines().next().unwrap_or_default();
            let about: String = about.chars().take(120).collect();
            text.push_str(&format!(": {about}"));
        }
    }
    Some(text)
}

/// The task as the helper reads it.
fn told(prompt: &str, notes: &[String]) -> Message {
    let text = match notes {
        [] => prompt.to_owned(),
        notes => format!("{}\n\n{prompt}", prompt::note(&notes.join("\n\n"))),
    };
    let mut message = user_message(text);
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
    /// What waits to be told to it.
    notes: Vec<String>,
    /// The last answer its definition allows was asked for.
    closing: bool,
}

/// The conversation of a helper. It is not kept: the session file gets what the screen shows of it.
struct Child {
    call: String,
    name: String,
    description: String,
    session: Arc<Session>,
    choice: Choice,
    background: bool,
    /// The most model requests its definition allows.
    steps: Option<u64>,
    /// What came with the files it touched; nothing for an agent that goes without instructions.
    beside: Option<Mutex<Beside>>,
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
            // Asked for its last answer in time, it gave one.
            End::Limit if self.closing() && answer.is_some() => {
                let answer = answer.as_deref().unwrap_or_default();
                let why = "The helper used all the steps its definition allows. Its report:";
                ("done", Outcome::text(format!("{why}\n\n{answer}")))
            }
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
        let answered = self.memory.lock().unwrap().answered;
        // The session's money is the helper's too; its other limits reach it through the main turn.
        if self.session.spent_out() || self.steps.is_some_and(|most| answered >= most) {
            return Some(Cut::Limit);
        }
        let last = self.steps.is_some_and(|most| answered + 1 == most);
        let inner = self.inner.lock().unwrap();
        (last && !inner.closing || !inner.notes.is_empty()).then_some(Cut::Place)
    }

    fn place(&self) {
        let answered = self.memory.lock().unwrap().answered;
        let mut notes = {
            let mut inner = self.inner.lock().unwrap();
            std::mem::take(&mut inner.notes)
        };
        if self.steps.is_some_and(|most| answered + 1 == most) && !self.closing() {
            self.inner.lock().unwrap().closing = true;
            let limit = "The limit on the number of steps is reached";
            notes.push(prompt::LAST_ANSWER.trim().replace("{limit}", limit));
        }
        if !notes.is_empty() {
            let note = prompt::note(&notes.join("\n\n"));
            self.append(Arc::new(user_message(note)));
        }
    }

    fn note(&self, text: String) {
        self.inner.lock().unwrap().notes.push(text);
    }

    fn touched(&self, path: &Path) {
        let beside = self.beside.as_ref();
        let text = beside.and_then(|beside| beside.lock().unwrap().touched(path));
        if let Some(text) = text {
            self.note(text);
        }
    }

    fn closing(&self) -> bool {
        self.inner.lock().unwrap().closing
    }
}
