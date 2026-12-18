//! `Task`: a second agent with an empty memory, whose last message is the result.
//!
//! An agent that has answered is kept, and a further message goes on with its whole conversation: the
//! same bytes, so the provider still has nearly all of it in its cache. That is the `agent_id` of the
//! same tool and not a tool of its own. To a model both are one thing, to give an agent work and get a
//! report, with the same choice of waiting for it or not; a second tool would stand in every request
//! and leave the model to find out which of the two it needs.

use std::collections::VecDeque;
use std::path::Path;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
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
    INTERRUPTED, Messages, Record, Transcript, arguments, calls, interrupted, last_answer,
    result_message, unanswered, user_message,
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
        let mut description = "Give a self-contained piece of work to a second agent. It starts with an empty memory, has the same tools for files and commands, and ends with a report only you read. Ask further, or correct it, with `agent_id`: that agent goes on with all it knows, where a new one would have to find everything again. Several calls in one reply work side by side; do not let two of them change the same files.\n\nThe agents, by `subagent_type`:".to_owned();
        for agent in agents {
            description.push_str(&listed(agent));
        }
        let names: Vec<&str> = agents.iter().map(|agent| agent.name.as_str()).collect();
        let schema = json!({
            "properties": {
                "description": {"type": "string", "description": "The task in three to six words, for the person."},
                "prompt": {"type": "string", "description": "Everything the agent must know: the goal, where to look, what is already known, whether it may change files, and what the report must contain."},
                "agent_id": {"type": "string", "description": "Send `prompt` to an agent you already have, by the id at the end of its report. While it still works it reads the message before its next step. Its type and model stay what they were."},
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
        let description = get("description").unwrap_or("helper").to_owned();
        let background = match call.input.get("background") {
            Some(Value::Bool(background)) => Some(*background),
            _ => None,
        };
        let by = &call.agent;
        if let Some(id) = get("agent_id").map(str::trim).filter(|id| !id.is_empty()) {
            let helper = match by.session.helpers.get(id) {
                Ok(helper) => helper,
                Err(why) => return Outcome::error(why),
            };
            if let Some(told) = helper.hand_over(prompt) {
                return Outcome::text(told);
            }
            let errand = Errand {
                id: call.id.clone(),
                description,
                prompt: prompt.to_owned(),
                background: background.unwrap_or(helper.definition.background),
            };
            return send_out(by, helper, errand).await;
        }
        let name = get("subagent_type").filter(|name| !name.is_empty());
        let extensions = &by.session.extensions;
        let Some(agent) = extensions.agent(name.unwrap_or(GENERAL)) else {
            return Outcome::error(format!(
                "there is no agent called {}",
                name.unwrap_or(GENERAL)
            ));
        };
        let errand = Errand {
            id: call.id.clone(),
            description,
            prompt: prompt.to_owned(),
            background: background.unwrap_or(agent.background),
        };
        let model = get("model").map(str::to_owned).or(agent.model.clone());
        let effort = agent.effort.clone();
        let helper = Arc::new(Helper::new(by, agent, model, effort, Vec::new()));
        by.session.helpers.keep(&helper);
        send_out(by, helper, errand).await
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
        background: false,
    };
    let model = fork.model.or(agent.model.clone());
    let effort = fork.effort.or(agent.effort.clone());
    // The model sees a skill here and no agent, so there is nobody it could write to.
    let helper = Helper::new(by, agent, model, effort, fork.allowed_tools);
    send_out(by, Arc::new(helper), errand).await
}

/// One piece of work for an agent.
struct Errand {
    /// The call that brings it.
    id: String,
    description: String,
    prompt: String,
    background: bool,
}

/// A second agent: what stays of it from one errand to the next. What its requests begin with is
/// fixed here once, so that a further message finds them in the provider's cache.
pub struct Helper {
    id: String,
    definition: AgentDefinition,
    choice: Choice,
    system: String,
    session_key: String,
    /// It came out of `Task`, and can be written to.
    named: AtomicBool,
    /// What came with the files it touched; nothing for an agent that goes without instructions.
    beside: Option<Mutex<Beside>>,
    brought: Arc<Mutex<Brought>>,
    memory: Arc<Mutex<Memory>>,
    transcript: Mutex<Transcript>,
    door: Mutex<Door>,
}

/// Whether it works, and what was sent to it meanwhile. Both are behind one lock: a message must
/// either reach the run that goes on or begin a new one.
#[derive(Default)]
struct Door {
    working: bool,
    background: bool,
    letters: Vec<String>,
}

impl Helper {
    /// `model` is as a person writes it: an id, `small`, or a family's name.
    fn new(
        by: &Agent,
        definition: AgentDefinition,
        model: Option<String>,
        effort: Option<String>,
        granted: Vec<String>,
    ) -> Self {
        let session = &by.session;
        let choice = session.choice_of(&by.choice(), model.as_deref(), effort.as_deref());
        let extensions = &session.extensions;
        let system = SystemPrompt::task(&session.environment, extensions, &definition);
        let id = new_id();
        let beside = (!definition.omit_instructions).then(|| Mutex::new(extensions.beside()));
        Self {
            // Ids are ordered by time, so it is the end that tells two of them apart.
            id: id[id.len() - 6..].to_owned(),
            session_key: format!("{}-{id}", session.id),
            choice,
            system: system.text(),
            named: AtomicBool::new(false),
            beside,
            brought: Arc::new(Mutex::new(Brought {
                granted,
                ..Brought::default()
            })),
            memory: Arc::default(),
            transcript: Mutex::default(),
            door: Mutex::default(),
            definition,
        }
    }

    /// Give a message to a helper that works; nothing when it rests and has to be sent out again.
    fn hand_over(&self, prompt: &str) -> Option<String> {
        let mut door = self.door.lock().unwrap();
        if !door.working {
            return None;
        }
        door.letters.push(prompt.to_owned());
        let report = if door.background {
            "Its report will come as a note."
        } else {
            "Its answer is in the report of the call it works on."
        };
        Some(format!(
            "Agent {} is still working and reads this before its next step. {report}",
            self.id
        ))
    }
}

/// The agents that can be written to. They live as long as the program: the session file has what the
/// screen shows of them, not what they read.
#[derive(Default)]
pub struct Helpers(Mutex<VecDeque<Arc<Helper>>>);

impl Helpers {
    fn get(&self, id: &str) -> Result<Arc<Helper>, String> {
        let mut kept = self.0.lock().unwrap();
        if let Some(at) = kept.iter().position(|helper| helper.id == id) {
            let helper = kept.remove(at).expect("it was just found");
            kept.push_back(Arc::clone(&helper));
            return Ok(helper);
        }
        let known: Vec<&str> = kept.iter().map(|helper| helper.id.as_str()).collect();
        let known = match known.as_slice() {
            [] => "There is none now".to_owned(),
            known => format!("There are {}", known.join(", ")),
        };
        Err(format!(
            "there is no agent {id}. The last {} are kept, until the program ends. {known}; otherwise start a new one and tell it everything it needs",
            tuning::KEPT_HELPERS
        ))
    }

    fn keep(&self, helper: &Arc<Helper>) {
        helper.named.store(true, Ordering::Relaxed);
        let mut kept = self.0.lock().unwrap();
        kept.push_back(Arc::clone(helper));
        while kept.len() > tuning::KEPT_HELPERS {
            let resting = |helper: &Arc<Helper>| !helper.door.lock().unwrap().working;
            // The one just added does not work yet either, and is the last to go.
            match kept.iter().position(resting) {
                Some(at) if at + 1 < kept.len() => kept.remove(at),
                _ => break,
            };
        }
    }
}

async fn send_out(by: &Arc<Agent>, helper: Arc<Helper>, errand: Errand) -> Outcome {
    let session = &by.session;
    {
        let mut door = helper.door.lock().unwrap();
        // Two calls of one reply may have found it at rest.
        if door.working {
            drop(door);
            let told = helper.hand_over(&errand.prompt);
            return Outcome::text(told.unwrap_or_default());
        }
        door.working = true;
        door.background = errand.background;
    }
    // A helper in the background outlives the call; otherwise it ends when the call is dropped.
    let cancel = CancellationToken::new();
    let guard = cancel.clone().drop_guard();
    let definition = &helper.definition;
    let answered = helper.memory.lock().unwrap().answered;
    let again = !helper.transcript.lock().unwrap().history.is_empty();
    let child = Arc::new(Child {
        call: errand.id.clone(),
        description: errand.description,
        session: Arc::clone(session),
        background: errand.background,
        again,
        last: definition.max_turns.map(|most| answered + most.max(1)),
        helper: Arc::clone(&helper),
        inner: Mutex::new(Inner {
            state: "running",
            ..Inner::default()
        }),
    });
    let hooks = session.extensions.hooks();
    let agent = Arc::new(Agent {
        session: Arc::clone(session),
        stage: child.clone(),
        system: helper.system.clone(),
        toolbox: session.toolbox().for_task(definition),
        memory: Arc::clone(&helper.memory),
        check: Mutex::new(Check::new(false)),
        cancel: cancel.clone(),
        run_id: new_id(),
        session_key: helper.session_key.clone(),
        hooks: if definition.hooks.is_empty() {
            hooks
        } else {
            hooks.with(&definition.hooks)
        },
        who: Some((errand.id.clone(), definition.name.clone())),
        brought: Arc::clone(&helper.brought),
        mode: [by.mode, definition.permission_mode]
            .into_iter()
            .flatten()
            .min(),
        halted: OnceLock::new(),
        stopped: AtomicUsize::new(0),
        corrected: AtomicUsize::new(0),
        latest: Latest::default(),
        definition: Some(definition.clone()),
    });
    child.changed("");
    let prompt = errand.prompt;
    let work = async move {
        // What its last errand left open when it was stopped.
        for call in unanswered(&agent.stage.history()) {
            let result = interrupted(&call.tool_call_id, INTERRUPTED);
            agent.stage.append(result_message(result));
        }
        // Both are slow only where somebody configured something slow, and both end with the call.
        let begun = begin(&agent, &prompt, again);
        tokio::select! {
            message = begun => agent.stage.append(Arc::new(message)),
            () = agent.cancel.cancelled() => agent.stage.append(Arc::new(told(&prompt, &[]))),
        }
        loop {
            let end = agent.run().await;
            if let Some(outcome) = child.report(end) {
                return (outcome, child, agent);
            }
        }
    };
    if !errand.background {
        let (outcome, _, agent) = work.await;
        drop(guard);
        // A hook that ends the turn ends all of it.
        if let Some(why) = agent.halted.get() {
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
    Outcome::text(format!(
        "Started (agent_id: {}). Its report will come as a note; go on with something else, or finish your answer if there is nothing.",
        helper.id
    ))
}

/// The message that begins an errand, with everything its definition and the hooks put before the
/// first one. What was said then is still in its conversation when it is sent out `again`.
async fn begin(helper: &Arc<Agent>, prompt: &str, again: bool) -> Message {
    let mut notes = Vec::new();
    let definition = helper.definition.iter().filter(|_| !again);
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
    if !again {
        notes.extend(announced(&helper.deferred()));
    }
    if let Some((id, agent)) = helper.who.clone() {
        let outcome = helper.hook(HookEvent::SubagentStart { id, agent }).await;
        notes.extend(outcome.context);
    }
    told(prompt, &notes)
}

/// How a tool is called, as `Name(needed, other?)`. A model that sees a name alone guesses the
/// arguments, and its first call comes back with what was missing.
fn signature(definition: &ToolDefinition) -> String {
    let form = &definition.parameters;
    let others = form.properties.keys();
    let others = others.filter(|name| !form.required.contains(name));
    let names = form.required.iter().cloned();
    let names: Vec<String> = names.chain(others.map(|name| format!("{name}?"))).collect();
    format!("{}({})", definition.name, names.join(", "))
}

/// The tools that are not in the list, by name; with their arguments and a line on each while they
/// are few.
pub fn announced(tools: &[Arc<dyn Hand>]) -> Option<String> {
    if tools.is_empty() {
        return None;
    }
    let mut text = "More tools can be reached through CallTool:".to_owned();
    for tool in tools {
        let definition = tool.definition();
        // `ToolSearch` knows the tools of servers only, so any other has to say here what it does.
        if tools.len() <= tuning::DESCRIBED_TOOLS || !definition.name.starts_with("mcp__") {
            let about = definition.description.lines().next().unwrap_or_default();
            let about: String = about.chars().take(120).collect();
            text.push_str(&format!("\n- {}: {about}", signature(definition)));
        } else {
            text.push_str(&format!("\n- {}", definition.name));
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

/// A helper at work on one errand, as the screen shows it under the call that brought it. The
/// conversation itself is the helper's; the session file gets what the screen shows.
struct Child {
    call: String,
    description: String,
    session: Arc<Session>,
    background: bool,
    /// It worked before, and goes on.
    again: bool,
    /// The count of answers at which its definition ends this errand.
    last: Option<u64>,
    helper: Arc<Helper>,
    inner: Mutex<Inner>,
}

impl Child {
    fn changed(&self, activity: &str) {
        let inner = self.inner.lock().unwrap();
        let mut payload = json!({
            "id": self.call, "name": self.helper.definition.name, "description": self.description,
            "state": inner.state, "tool_calls": inner.tool_calls, "tokens": inner.tokens,
            "activity": activity, "background": self.background,
        });
        drop(inner);
        if self.helper.named.load(Ordering::Relaxed) {
            payload["agent_id"] = json!(self.helper.id);
        }
        if self.again {
            payload["again"] = json!(true);
        }
        self.session.emit("subagent.changed", payload);
    }

    /// The end of the errand; nothing when a message came in the last moment and it has to go on.
    fn report(&self, end: End) -> Option<Outcome> {
        let unread = {
            let mut door = self.helper.door.lock().unwrap();
            if end == End::Completed && !door.letters.is_empty() {
                return None;
            }
            door.working = false;
            std::mem::take(&mut door.letters).len()
        };
        let answer = last_answer(&self.history());
        let so_far = |why: &str| {
            let answer = answer.as_deref().unwrap_or("(nothing was said)");
            Outcome::error(format!("{why} Its last words:\n\n{answer}"))
        };
        let (state, mut outcome) = match end {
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
        if unread > 0 {
            outcome
                .text
                .push_str("\n\nIt ended before it read your last message.");
        }
        if self.helper.named.load(Ordering::Relaxed) {
            let id = &self.helper.id;
            outcome.text.push_str(&format!("\n\n(agent_id: {id})"));
        }
        self.inner.lock().unwrap().state = state;
        self.changed("");
        Some(outcome)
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
        if self.helper.named.load(Ordering::Relaxed) {
            // The call itself has no result that could say so.
            self.session.remark(format!(
                "Your agent {:?} was stopped. It can go on with what it knows (agent_id: {}).",
                self.description, self.helper.id
            ));
        }
        inner.state = "stopped";
        // What was sent to it belonged to the turn that was stopped.
        *self.helper.door.lock().unwrap() = Door::default();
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
        self.helper.choice.clone()
    }

    fn history(&self) -> Messages {
        self.helper.transcript.lock().unwrap().history.clone()
    }

    fn record(&self, record: Record) {
        self.helper.transcript.lock().unwrap().apply(&record);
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
            for mut event in self.helper.transcript.lock().unwrap().apply(&record) {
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
        let answered = self.helper.memory.lock().unwrap().answered;
        // The session's money is the helper's too; its other limits reach it through the main turn.
        if self.session.spent_out() || self.last.is_some_and(|last| answered >= last) {
            return Some(Cut::Limit);
        }
        let last = self.last.is_some_and(|last| answered + 1 == last);
        let inner = self.inner.lock().unwrap();
        (last && !inner.closing || !inner.notes.is_empty() || self.more()).then_some(Cut::Place)
    }

    fn more(&self) -> bool {
        !self.helper.door.lock().unwrap().letters.is_empty()
    }

    fn place(&self) {
        let answered = self.helper.memory.lock().unwrap().answered;
        let mut notes = {
            let mut inner = self.inner.lock().unwrap();
            std::mem::take(&mut inner.notes)
        };
        if self.last.is_some_and(|last| answered + 1 == last) && !self.closing() {
            self.inner.lock().unwrap().closing = true;
            let limit = "The limit on the number of steps is reached";
            notes.push(prompt::LAST_ANSWER.trim().replace("{limit}", limit));
        }
        let letters = std::mem::take(&mut self.helper.door.lock().unwrap().letters);
        if !letters.is_empty() {
            let message = told(&letters.join("\n\n"), &notes);
            self.append(Arc::new(message));
        } else if !notes.is_empty() {
            let note = prompt::note(&notes.join("\n\n"));
            self.append(Arc::new(user_message(note)));
        }
    }

    fn note(&self, text: String) {
        self.inner.lock().unwrap().notes.push(text);
    }

    fn touched(&self, path: &Path) {
        let beside = self.helper.beside.as_ref();
        let text = beside.and_then(|beside| beside.lock().unwrap().touched(path));
        if let Some(text) = text {
            self.note(text);
        }
    }

    fn closing(&self) -> bool {
        self.inner.lock().unwrap().closing
    }
}
