//! One open conversation with the person: what they sent and what waits, the turn that runs, the
//! session file, and the events the client draws from.

use std::collections::{BTreeSet, HashMap, HashSet, VecDeque};
use std::path::PathBuf;
use std::sync::{Arc, Mutex, MutexGuard, Weak};
use std::time::Instant;

use async_trait::async_trait;
use protocore::contracts::types::{IMAGE_REFS_METADATA_KEY, ImageRefBlock, Message, MessageRole};
use serde_json::{Value, json};
use tokio::sync::Notify;
use tokio_util::sync::CancellationToken;

use crate::agent::{Agent, Choice, End, Finished, Memory, Stage};
use crate::check::Check;
use crate::compact;
use crate::extensions::Extensions;
use crate::journal::Journal;
use crate::leg::Cut;
use crate::limits::Limits;
use crate::prompt::{self, SystemPrompt};
use crate::protocol::{
    Attachment, Event, Image, OpenParams, Problem, Reason, SendMode, SendParams, SessionInfo, Todo,
    TodoStatus, now_ms,
};
use crate::server::Engine;
use crate::side;
use crate::tools::ask::AskUser;
use crate::tools::call_tool::CallTool;
use crate::tools::task::Task;
use crate::tools::todo::{self, TodoWrite};
use crate::tools::{ExtensionTool, Hand, Toolbox};
use crate::transcript::{
    Header, ImageName, Messages, Prompt, Record, Transcript, interrupted, result_message,
    unanswered, user_message,
};
use crate::tuning;
use crate::usage::{Spent, Usage};
use crate::weight;
use crate::{host, models};

/// A message of the person on its way to the model.
#[derive(Clone, Debug)]
struct Queued {
    id: String,
    client_id: String,
    text: String,
    display: Option<String>,
    images: Vec<Image>,
    context: Vec<Attachment>,
    mode: SendMode,
}

/// A fact for the model that nobody typed, and the event that says it was told.
struct Note {
    text: String,
    event: Option<(&'static str, Value)>,
}

/// The reply that is being written.
struct Live {
    id: String,
    text: String,
    thinking: String,
}

struct State {
    transcript: Transcript,
    journal: Journal,
    /// The running turn's end, to be called by an interruption.
    running: Option<CancellationToken>,
    /// The prompt the running turn begins with, until it is placed.
    first: Option<Queued>,
    queue: VecDeque<Queued>,
    notes: Vec<Note>,
    live: Option<Live>,
    /// Replies thrown away, so that the next attempt has a name of its own.
    discarded: usize,
    /// Results the client already has, whose message is still to come.
    finished: HashSet<String>,
    /// What this turn used.
    turn: Usage,
    choice: Choice,
    guard: String,
    guard_told: String,
    date_told: String,
    announced: BTreeSet<String>,
    limits: Limits,
    /// Set when the last answer was asked for: the count of answers at that moment.
    closing: Option<u64>,
    summary_wanted: Option<String>,
    background: HashMap<String, CancellationToken>,
}

pub struct Session {
    pub id: String,
    pub cwd: String,
    pub engine: Arc<Engine>,
    pub extensions: Arc<dyn Extensions>,
    pub environment: String,
    asked: OpenParams,
    headless: bool,
    ephemeral: bool,
    system: SystemPrompt,
    toolbox: Toolbox,
    memory: Arc<Mutex<Memory>>,
    state: Mutex<State>,
    seq: Mutex<u64>,
    closed: CancellationToken,
    /// A background helper came to its end.
    returned: Notify,
    me: Weak<Session>,
}

impl Session {
    pub async fn open(engine: Arc<Engine>, params: OpenParams) -> Result<Arc<Self>, Problem> {
        let from = match (&params.resume, params.continue_last) {
            (Some(id), _) => Some(id.clone()),
            (None, true) => {
                let last = crate::journal::list(&engine.data_dir, Some(&params.cwd), "", 1);
                last.into_iter().next().map(|entry| entry.id)
            }
            (None, false) => None,
        };
        let from = match from {
            Some(id) if params.fork => {
                let copy = new_id();
                Journal::fork(&engine.data_dir, &id, &copy)?;
                Some(copy)
            }
            from => from,
        };
        let extensions = engine.extensions(&params).await;
        let hands = Toolbox::client(params.tools.clone())?;
        let toolbox = toolbox(hands, extensions.as_ref(), params.headless)?;

        let (journal, transcript) = match from {
            Some(id) => Journal::resume(&engine.data_dir, &id)?,
            None => {
                let branch = branch(&params.cwd);
                let header = Header {
                    id: new_id(),
                    cwd: params.cwd.clone(),
                    environment: prompt::environment(&params.cwd, &branch),
                    branch,
                    created_at: now_ms(),
                };
                let journal = Journal::new(&engine.data_dir, &header);
                let mut transcript = Transcript::default();
                transcript.apply(&Record::Session(header));
                (journal, transcript)
            }
        };
        let header = transcript.header.clone().expect("a session has a header");
        let find = || {
            let before = Some(transcript.model.as_str()).filter(|id| !id.is_empty());
            let before = before.and_then(|id| engine.catalogue.model(id));
            match params.model.as_ref().or(engine.config.model.as_ref()) {
                Some(id) if params.model.is_some() || before.is_none() => {
                    engine.catalogue.model(id).ok_or_else(|| {
                        let message = format!("there is no model {id}");
                        Problem::new(Reason::UnknownModel, message)
                    })
                }
                _ => before
                    .or_else(|| engine.catalogue.default_model())
                    .ok_or_else(|| {
                        Problem::new(Reason::Unauthorized, "no model provider is configured yet")
                    }),
            }
        };
        let mut described = find();
        if described.is_err() {
            // It may be one only the provider itself knows of, a local server above all.
            models::refresh(&engine.catalogue).await;
            described = find();
        }
        let described = described?;
        let model = described.id.clone();
        let effort = params.effort.clone().or_else(|| {
            let same = transcript.model == model;
            same.then(|| transcript.effort.clone()).flatten()
        });
        let effort = effort
            .or_else(|| {
                engine
                    .config
                    .effort
                    .clone()
                    .filter(|e| described.efforts.contains(e))
            })
            .or_else(|| described.default_effort.clone());

        let append = params.append_system_prompt.as_deref();
        let system = SystemPrompt::main(
            &header.environment,
            extensions.as_ref(),
            append,
            params.headless,
        );
        let said = transcript.history.iter();
        let said = said.filter(|message| message.role == MessageRole::User);
        let guard_told = prompt::guard_told(said.map(|message| message.text())).to_owned();
        let choice = Choice { model, effort };
        let changed = transcript.model != choice.model || transcript.effort != choice.effort;
        let date = jiff::Timestamp::from_millisecond(header.created_at).unwrap_or_default();
        let date = date
            .to_zoned(jiff::tz::TimeZone::system())
            .date()
            .to_string();
        let session = Arc::new_cyclic(|me| Self {
            id: header.id.clone(),
            cwd: header.cwd.clone(),
            extensions,
            environment: header.environment.clone(),
            headless: params.headless,
            ephemeral: params.ephemeral,
            asked: params.clone(),
            system,
            toolbox,
            memory: Arc::default(),
            state: Mutex::new(State {
                transcript,
                journal,
                running: None,
                first: None,
                queue: VecDeque::new(),
                notes: Vec::new(),
                live: None,
                discarded: 0,
                finished: HashSet::new(),
                turn: Usage::default(),
                choice: choice.clone(),
                guard: String::new(),
                guard_told,
                date_told: date,
                announced: BTreeSet::new(),
                limits: Limits::new(&params),
                closing: None,
                summary_wanted: None,
                background: HashMap::new(),
            }),
            seq: Mutex::default(),
            closed: CancellationToken::new(),
            returned: Notify::new(),
            me: me.clone(),
            engine,
        });
        {
            let mut state = session.state.lock().unwrap();
            if changed {
                session.keep(&mut state, model_record(&choice));
            }
            // What a crash left open is closed before anything is added after it.
            for call in unanswered(&state.transcript.history) {
                let result = interrupted(&call.tool_call_id, crate::transcript::INTERRUPTED);
                let record = Record::Message {
                    at: now_ms(),
                    prompt: None,
                    message: result_message(result),
                };
                session.keep(&mut state, record);
            }
        }
        Ok(session)
    }

    fn arc(&self) -> Arc<Self> {
        self.me.upgrade().expect("a session in use is alive")
    }

    /// Change the conversation and write the change down; gives back what the screen gains.
    fn keep(&self, state: &mut State, record: Record) -> Vec<Event> {
        if let Err(problem) = state.journal.write(&record) {
            tracing::error!(%problem, "the session file cannot be written");
            self.emit("notice", json!({"level": "error", "text": problem.message}));
        }
        state.transcript.apply(&record)
    }

    /// The file begins with the first prompt: a session nobody wrote in leaves nothing behind.
    fn begin_file(&self, state: &mut State) {
        if self.ephemeral || state.journal.started() {
            return;
        }
        let header = state
            .transcript
            .header
            .clone()
            .expect("a session has a header");
        let first = [Record::Session(header), model_record(&state.choice)];
        let begun = state.journal.start().and_then(|()| {
            first
                .iter()
                .try_for_each(|record| state.journal.write(record))
        });
        if let Err(problem) = begun {
            let text = format!("this session is not being saved: {}", problem.message);
            self.emit("notice", json!({"level": "error", "text": text}));
        }
    }

    pub fn emit(&self, kind: &str, payload: Value) {
        // Held while sending, so that the numbers arrive in order.
        let mut seq = self.seq.lock().unwrap();
        *seq += 1;
        let params = json!({
            "session_id": self.id, "seq": *seq, "kind": kind, "payload": payload,
        });
        self.engine.peer.notify("event", params);
    }

    fn info_of(&self, state: &State) -> SessionInfo {
        let header = state
            .transcript
            .header
            .as_ref()
            .expect("a session has a header");
        SessionInfo {
            id: self.id.clone(),
            title: state.transcript.title.clone(),
            cwd: self.cwd.clone(),
            branch: header.branch.clone(),
            model: state.choice.model.clone(),
            effort: state.choice.effort.clone(),
            created_at: header.created_at,
        }
    }

    fn updated(&self, state: &State) {
        self.emit("session.updated", json!({"session": self.info_of(state)}));
    }

    /// The answer to `session.open`.
    pub fn opened(&self) -> Value {
        let context = self.context();
        let state = self.state.lock().unwrap();
        json!({
            "session": self.info_of(&state),
            "history": state.transcript.screen,
            "queue": queue_of(&state),
            "todos": state.transcript.todos,
            "usage": state.transcript.usage,
            "context": context,
        })
    }

    /// How to open another session like this one, with nothing in it.
    pub fn another(&self) -> OpenParams {
        let choice = self.state.lock().unwrap().choice.clone();
        OpenParams {
            resume: None,
            continue_last: false,
            fork: false,
            model: Some(choice.model),
            effort: choice.effort,
            ..self.asked.clone()
        }
    }

    pub fn usage(&self) -> Usage {
        self.state.lock().unwrap().transcript.usage.clone()
    }

    pub fn todos(&self) -> Vec<Todo> {
        self.state.lock().unwrap().transcript.todos.clone()
    }

    pub fn set_todos(&self, items: Vec<Todo>) {
        let mut state = self.state.lock().unwrap();
        self.emit("todos.changed", json!({"items": items}));
        self.keep(&mut state, Record::Todos { items });
    }

    /// Where long outputs are kept; nowhere for a session that leaves no trace.
    pub fn outputs(&self) -> Option<PathBuf> {
        (!self.ephemeral).then(|| self.state.lock().unwrap().journal.outputs())
    }

    /// The tools there are beside the model's list.
    pub fn deferred(&self) -> Vec<Arc<dyn Hand>> {
        let tools = self.extensions.tools().into_iter();
        let cx = host::outside();
        tools
            .filter(|tool| !tool.always_load())
            .filter_map(|tool| ExtensionTool::new(tool, &cx).ok())
            .map(|tool| Arc::new(tool) as Arc<dyn Hand>)
            .collect()
    }

    // What the person does.

    pub fn send(&self, params: SendParams, display: Option<String>) -> Result<bool, Problem> {
        for image in &params.images {
            if !image.mime.starts_with("image/") {
                return Err(Problem::invalid(format!("{} is not an image", image.mime)));
            }
        }
        let sent = Queued {
            id: new_id(),
            client_id: params.client_id,
            text: params.text,
            display,
            images: params.images,
            context: params.context,
            mode: params.mode,
        };
        let mut state = self.state.lock().unwrap();
        if self.closed.is_cancelled() {
            return Err(Problem::new(
                Reason::UnknownSession,
                "the session is closed",
            ));
        }
        if state.running.is_none() && state.queue.is_empty() {
            self.start(&mut state, Some(sent));
            return Ok(false);
        }
        state.queue.push_back(sent);
        if state.running.is_none() {
            // What waited since a turn failed goes first.
            let first = state.queue.pop_front();
            self.start(&mut state, first);
        }
        self.emit("queue.changed", json!({"items": queue_of(&state)}));
        Ok(true)
    }

    pub fn interrupt(&self) -> Result<(), Problem> {
        let state = self.state.lock().unwrap();
        match &state.running {
            Some(cancel) => cancel.cancel(),
            None => return Err(Problem::new(Reason::NotRunning, "nothing is running")),
        }
        Ok(())
    }

    pub fn withdraw(&self, id: &str) -> Result<String, Problem> {
        let mut state = self.state.lock().unwrap();
        let at = state.queue.iter().position(|queued| queued.id == id);
        let at = at.ok_or_else(|| Problem::invalid("that message is no longer waiting"))?;
        let queued = state.queue.remove(at).expect("the place was just found");
        self.emit("queue.changed", json!({"items": queue_of(&state)}));
        Ok(queued.display.unwrap_or(queued.text))
    }

    pub fn set_model(&self, id: &str, effort: Option<String>) -> Result<Choice, Problem> {
        let model = self.engine.catalogue.model(id);
        let model = model
            .ok_or_else(|| Problem::new(Reason::UnknownModel, format!("there is no model {id}")))?;
        let choice = Choice {
            model: model.id,
            effort: effort.or(model.default_effort),
        };
        let mut state = self.state.lock().unwrap();
        if state.choice != choice {
            self.keep(&mut state, model_record(&choice));
            state.choice = choice.clone();
            self.updated(&state);
        }
        Ok(choice)
    }

    pub fn set_guard(&self, guard: String) {
        self.state.lock().unwrap().guard = guard;
    }

    pub fn rename(&self, title: String) {
        let mut state = self.state.lock().unwrap();
        self.keep(&mut state, Record::Title { title });
        self.updated(&state);
    }

    pub fn messages(&self, after: usize) -> Value {
        let state = self.state.lock().unwrap();
        let log = &state.transcript.log;
        json!({"messages": log[after.min(log.len())..], "next": log.len()})
    }

    pub fn prompts(&self) -> Value {
        let state = self.state.lock().unwrap();
        let prompts = state.transcript.prompts.iter();
        let prompts: Vec<Value> = prompts
            .map(|prompt| json!({"id": prompt.id, "text": prompt.text, "at": prompt.at}))
            .collect();
        json!({"prompts": prompts})
    }

    pub fn compact(&self, focus: String) -> Result<(), Problem> {
        let mut state = self.state.lock().unwrap();
        if state.running.is_some() {
            state.summary_wanted = Some(focus);
            return Ok(());
        }
        if state.transcript.history.len() < 2 {
            return Err(Problem::invalid("there is nothing to summarise yet"));
        }
        let model = self.engine.catalogue.model(&state.choice.model);
        let model = model.ok_or_else(|| {
            Problem::new(Reason::UnknownModel, "the model of this session is gone")
        })?;
        let cancel = self.closed.child_token();
        state.running = Some(cancel.clone());
        let session = self.arc();
        let agent = session.agent(new_id(), cancel);
        tokio::spawn(async move {
            // How it went is told as an event.
            let _ = compact::summarise(&agent, &model, &focus, "manual").await;
            session.next_turn(true);
        });
        Ok(())
    }

    /// Back to before a prompt, with a summary in place of what is cut when one is wanted.
    pub async fn rewind(&self, prompt_id: &str, summarize: bool) -> Result<Value, Problem> {
        let idle = |state: &State| match state.running {
            Some(_) => Err(Problem::new(Reason::Busy, "a turn is running")),
            None => Ok(()),
        };
        let (cut, choice) = {
            let state = self.state.lock().unwrap();
            idle(&state)?;
            let cut = state.transcript.after(prompt_id);
            let cut = cut.ok_or_else(|| Problem::invalid("there is no such prompt"))?;
            (cut, state.choice.clone())
        };
        let mut head = Messages::new();
        if summarize {
            let agent = self.arc().agent(new_id(), self.closed.child_token());
            let opened = agent.open(&choice.model)?;
            let summary = compact::in_pieces(&agent, &opened, "", &cut).await?;
            let text = format!(
                "The person took the conversation back to this point. What happened after it, and was cut, in short (files may have been put back as well, so look before you rely on it):\n\n{summary}"
            );
            head.push(Arc::new(user_message(prompt::note(&text))));
        }
        let mut state = self.state.lock().unwrap();
        idle(&state)?;
        let record = Record::Rewound {
            at: now_ms(),
            prompt_id: prompt_id.to_owned(),
            head,
        };
        self.keep(&mut state, record);
        self.history_changed(&mut state, "rewind");
        self.emit("todos.changed", json!({"items": state.transcript.todos}));
        Ok(json!({"session": self.info_of(&state), "history": state.transcript.screen}))
    }

    /// What was told in messages that are gone must be told again.
    fn history_changed(&self, state: &mut State, cause: &'static str) {
        state.guard_told.clear();
        state.announced.clear();
        self.memory.lock().unwrap().changed(cause);
    }

    /// Answer a question from the conversation without adding to it.
    pub async fn aside(&self, text: &str) -> Result<String, Problem> {
        let (mut history, choice) = {
            let state = self.state.lock().unwrap();
            (state.transcript.history.clone(), state.choice.clone())
        };
        if !unanswered(&history).is_empty() {
            let asked = history
                .iter()
                .rposition(|m| m.role == MessageRole::Assistant);
            history.truncate(asked.unwrap_or(0));
        }
        let agent = self.arc().agent(new_id(), self.closed.child_token());
        let engine = self.engine.catalogue.as_ref();
        let opened = models::open(engine, &choice.model, &self.id, None)?;
        let mut request = compact::beside(&agent, &opened, &history);
        let question = format!("{}{text}", prompt::SIDE);
        request.messages.push(Arc::new(user_message(question)));
        request.max_tokens = request
            .max_tokens
            .max(opened.model.max_output_tokens.min(8_000));
        side::once(self, &opened, request, "side")
            .await
            .map_err(|failure| models::problem_of(&failure, &opened.model.provider))
    }

    /// A background job of the client changed.
    pub fn job_changed(&self, job: &Value) {
        let state = job["state"].as_str().unwrap_or_default();
        if state == "running" {
            return;
        }
        let id = job["job_id"].as_str().unwrap_or_default();
        let mut text = format!("The background job {id} ended: {state}");
        if let Some(code) = job["exit_code"].as_i64() {
            text.push_str(&format!(", exit status {code}"));
        }
        text.push('.');
        if let Some(command) = job["command"].as_str() {
            text.push_str(&format!(" It ran: {command}"));
        }
        let tail = job["tail"].as_str().unwrap_or_default().trim();
        if !tail.is_empty() {
            let tail = crate::tools::cut(tail.to_owned(), tuning::CHILD_OUTPUT_CHARS, None, id);
            text.push_str(&format!("\nThe end of its output:\n{tail}"));
        }
        let mut event = json!({"id": id, "state": state});
        if let Some(code) = job["exit_code"].as_i64() {
            event["exit_code"] = json!(code);
        }
        self.tell(text, Some(("jobs.changed", event)));
    }

    /// Tell the model something at its next request, or now when nothing is running.
    pub fn tell(&self, text: String, event: Option<(&'static str, Value)>) {
        let mut state = self.state.lock().unwrap();
        state.notes.push(Note { text, event });
        if state.running.is_none() && !self.closed.is_cancelled() {
            self.start(&mut state, None);
        }
    }

    /// A helper works on while the conversation goes on.
    pub fn background(&self, id: &str, cancel: CancellationToken) {
        let mut state = self.state.lock().unwrap();
        state.background.insert(id.to_owned(), cancel);
    }

    pub fn background_ended(&self, id: &str, told: String) {
        self.state.lock().unwrap().background.remove(id);
        self.tell(told, None);
        self.returned.notify_waiters();
    }

    pub async fn close(&self) {
        self.closed.cancel();
        // The turn writes down how it was interrupted before the file is let go.
        for _ in 0..100 {
            if self.state.lock().unwrap().running.is_none() {
                return;
            }
            tokio::time::sleep(std::time::Duration::from_millis(20)).await;
        }
    }

    // Turns.

    fn start(&self, state: &mut State, first: Option<Queued>) {
        let run_id = new_id();
        let cancel = self.closed.child_token();
        state.running = Some(cancel.clone());
        state.first = first;
        state.turn = Usage::default();
        state.closing = None;
        state.discarded = 0;
        self.emit("turn.started", json!({"run_id": run_id, "at": now_ms()}));
        let session = self.arc();
        tokio::spawn(async move {
            let began = Instant::now();
            let agent = session.agent(run_id.clone(), cancel);
            let end = agent.run().await;
            session.ended(&run_id, end, began);
        });
    }

    fn agent(self: &Arc<Self>, run_id: String, cancel: CancellationToken) -> Arc<Agent> {
        Arc::new(Agent {
            session: Arc::clone(self),
            stage: Arc::clone(self) as Arc<dyn Stage>,
            system: self.system.text(),
            toolbox: self.toolbox.clone(),
            memory: Arc::clone(&self.memory),
            check: Mutex::new(Check::new(self.engine.config.finish_check.unwrap_or(true))),
            cancel,
            run_id,
            session_key: self.id.clone(),
        })
    }

    fn ended(&self, run_id: &str, end: End, began: Instant) {
        let ms = began.elapsed().as_millis() as i64;
        let mut state = self.state.lock().unwrap();
        self.keep(&mut state, Record::Worked { ms });
        state.turn.duration_ms = ms;
        let (outcome, error) = match &end {
            End::Completed => ("completed", None),
            End::Interrupted => ("interrupted", None),
            End::Limit => ("limit", None),
            End::Failed(problem) => ("failed", Some(problem.to_event())),
        };
        let mut payload = json!({
            "run_id": run_id, "outcome": outcome, "at": now_ms(), "duration_ms": ms,
            "usage": state.turn,
        });
        if let Some(error) = error {
            payload["error"] = error;
        }
        self.emit("turn.ended", payload);
        drop(state);
        // After a failure the same would happen to the next message: it waits for the person.
        self.next_turn(matches!(end, End::Completed | End::Interrupted));
    }

    /// The turn is over: begin the next one, if something waits for it.
    fn next_turn(&self, go_on: bool) {
        let mut state = self.state.lock().unwrap();
        state.running = None;
        state.live = None;
        if self.closed.is_cancelled() {
            return;
        }
        if let Some(focus) = state.summary_wanted.take() {
            drop(state);
            let _ = self.compact(focus);
            return;
        }
        if !go_on {
            return;
        }
        if let Some(next) = state.queue.pop_front() {
            self.start(&mut state, Some(next));
            self.emit("queue.changed", json!({"items": queue_of(&state)}));
        } else if !state.notes.is_empty() {
            self.start(&mut state, None);
        }
    }

    /// Facts that wait to be told, each marked as told.
    fn facts(&self, state: &mut State, begins: bool) -> Vec<String> {
        let mut facts = Vec::new();
        let today = prompt::today();
        if state.date_told != today {
            facts.push(format!("Today is {today}."));
            state.date_told = today;
        }
        if let Some(note) = prompt::guard_note(&state.guard, &state.guard_told) {
            facts.push(note.to_owned());
        }
        state.guard_told.clone_from(&state.guard);
        let new: Vec<Arc<dyn Hand>> = self
            .deferred()
            .into_iter()
            .filter(|tool| state.announced.insert(tool.definition().name.clone()))
            .collect();
        if !new.is_empty() {
            let mut text = "More tools can be reached through CallTool:".to_owned();
            for tool in &new {
                let definition = tool.definition();
                let about = definition.description.lines().next().unwrap_or_default();
                let about: String = about.chars().take(120).collect();
                text.push_str(&format!("\n- {}: {about}", definition.name));
            }
            facts.push(text);
        }
        for note in std::mem::take(&mut state.notes) {
            facts.push(note.text);
            if let Some((kind, payload)) = note.event {
                self.emit(kind, payload);
            }
        }
        let open = state
            .transcript
            .todos
            .iter()
            .any(|todo| todo.status != TodoStatus::Done);
        if begins && open {
            let plan = todo::told(&state.transcript.todos);
            facts.push(format!("Your plan has open items. Keep it up to date, or clear it if it no longer applies.\n{plan}"));
        }
        let cost = state.transcript.usage.cost_usd;
        if state.closing.is_none() {
            if let Some(text) = state.limits.last_answer(state.turn.steps, cost) {
                facts.push(text);
                state.closing = Some(self.memory.lock().unwrap().answered);
            } else if let Some(text) = state.limits.notice(cost) {
                facts.push(text);
            }
        }
        facts
    }

    fn place_prompt(&self, state: &mut State, queued: Queued, facts: &[String]) {
        self.begin_file(state);
        let mut text = String::new();
        if !facts.is_empty() {
            text.push_str(&prompt::note(&facts.join("\n\n")));
            text.push_str("\n\n");
        }
        for attached in &queued.context {
            let (title, body) = (&attached.title, &attached.text);
            let body = body.trim_end();
            text.push_str(&format!(
                "<attached title={title:?}>\n{body}\n</attached>\n\n"
            ));
        }
        text.push_str(&queued.text);
        let mut message = user_message(text);
        message
            .metadata
            .insert(compact::WORDS.into(), json!(queued.text));
        if !queued.images.is_empty() {
            let images = queued.images.iter().map(|image| ImageRefBlock {
                blob_ref: format!("data:{};base64,{}", image.mime, image.data_b64),
                mime_type: image.mime.clone(),
            });
            let images: Vec<ImageRefBlock> = images.collect();
            message
                .metadata
                .insert(IMAGE_REFS_METADATA_KEY.into(), json!(images));
        }
        let names = queued.images.iter().map(|image| ImageName {
            mime: image.mime.clone(),
            name: image.name.clone(),
        });
        let prompt = Prompt {
            id: queued.id,
            client_id: queued.client_id,
            text: queued.text,
            display: queued.display,
            images: names.collect(),
        };
        self.entitle(state, prompt.display.as_ref().unwrap_or(&prompt.text));
        let record = Record::Message {
            at: now_ms(),
            prompt: Some(prompt),
            message: Arc::new(message),
        };
        for event in self.keep(state, record) {
            self.emit(&event.kind, event.payload);
        }
    }

    /// Name the session after its first prompt: at once by its beginning, then by the small model.
    fn entitle(&self, state: &mut State, prompt: &str) {
        if !state.transcript.title.is_empty() {
            return;
        }
        let title = shortened(prompt);
        if title.is_empty() {
            return;
        }
        self.keep(
            state,
            Record::Title {
                title: title.clone(),
            },
        );
        self.updated(state);
        let Some(small) = self.small_model(&state.choice.model) else {
            return;
        };
        if self.headless || self.ephemeral {
            return;
        }
        let (session, prompt) = (self.arc(), prompt.chars().take(4_000).collect::<String>());
        tokio::spawn(async move {
            let Some(better) = session.make_title(&small, &prompt).await else {
                return;
            };
            let mut state = session.state.lock().unwrap();
            // The person may have named it in the meantime.
            if state.transcript.title == title && !session.closed.is_cancelled() {
                session.keep(&mut state, Record::Title { title: better });
                session.updated(&state);
            }
        });
    }

    /// The cheap model for work beside `model`, when there is another one than that.
    pub fn small_model(&self, model: &str) -> Option<String> {
        let catalogue = &self.engine.catalogue;
        let set = self.engine.config.small_model.as_ref();
        let set = set.and_then(|id| catalogue.model(id));
        let small = set.or_else(|| catalogue.small_model(model))?;
        (small.id != model).then_some(small.id)
    }

    async fn make_title(&self, small: &str, prompt: &str) -> Option<String> {
        let key = format!("{}-title", self.id);
        let opened = models::open(self.engine.catalogue.as_ref(), small, &key, None).ok()?;
        let system = Message::text_message(MessageRole::System, prompt::TITLE.trim());
        let messages = vec![system, user_message(prompt)];
        let name = models::wire_name(&opened.model.id);
        let mut request = protocore::contracts::llm::LLMRequest::new(name, messages);
        request.max_tokens = opened.model.max_output_tokens.min(2_000);
        let title = side::once(self, &opened, request, "title").await.ok()?;
        let title = title
            .trim()
            .trim_matches(['"', '\'', '«', '»', '“', '”', '.'])
            .trim();
        Some(shortened(title)).filter(|title| !title.is_empty())
    }

    /// Count a request of this session that the main conversation did not make.
    pub fn spend(&self, spent: &Spent) {
        let mut state = self.state.lock().unwrap();
        self.count(&mut state, spent);
        let usage = json!({"usage": state.transcript.usage, "cache_miss": null});
        drop(state);
        self.emit("usage.changed", with_fill(usage, self.fill()));
    }

    fn count(&self, state: &mut State, spent: &Spent) {
        self.keep(state, Record::Spent(spent.clone()));
        state.turn.add(spent);
        if spent.step {
            state.limits.paid(spent.cost_usd.unwrap_or(0.0));
        }
    }

    /// How full the window is, and how large it is.
    fn fill(&self) -> (i64, i64) {
        let (history, choice) = {
            let state = self.state.lock().unwrap();
            (state.transcript.history.clone(), state.choice.clone())
        };
        let window = self
            .engine
            .catalogue
            .model(&choice.model)
            .map_or(0, |m| m.context_window);
        let offered = compact::definitions(&self.toolbox, &choice.model);
        let memory = self.memory.lock().unwrap();
        (
            weight::used(&memory, &self.system.text(), &offered, &history),
            window,
        )
    }

    pub fn context(&self) -> Value {
        let (used, window) = self.fill();
        let model = self.state.lock().unwrap().choice.model.clone();
        let offered = compact::definitions(&self.toolbox, &model);
        let compact_at = tuning::compact_at(window);
        let agents: String = self
            .extensions
            .agents()
            .iter()
            .map(crate::tools::task::listed)
            .collect();
        let (core, agents) = (weight::text(&self.system.core), weight::text(&agents));
        let tools = (weight::tools(&offered) - agents).max(0);
        let instructions = weight::text(&self.system.instructions);
        let skills = weight::text(&self.system.skills);
        let messages = (used - core - tools - agents - instructions - skills).max(0);
        let reserved = window - compact_at;
        let part = |name: &str, label: &str, tokens: i64| json!({"name": name, "label": label, "tokens": tokens});
        json!({
            "used": used,
            "window": window,
            "compact_at": compact_at,
            "parts": [
                part("system", "System prompt", core),
                part("tools", "Tools", tools),
                // Their schemas are told on request, as messages.
                part("mcp", "MCP tools", 0),
                part("instructions", "Instructions", instructions),
                part("skills", "Skills", skills),
                part("agents", "Agents", agents),
                part("messages", "Messages", messages),
                part("reserved", "Kept free", reserved),
                part("free", "Free", (window - used - reserved).max(0)),
            ],
        })
    }

    pub fn toolbox(&self) -> &Toolbox {
        &self.toolbox
    }

    /// Keep what the screen shows of a helper.
    pub fn keep_child(&self, event: Event) {
        self.keep(&mut self.open_turn(), Record::Child { event });
    }

    /// Whether the money is gone.
    pub fn spent_out(&self) -> bool {
        let state = self.open_turn();
        state.limits.passed(0, state.transcript.usage.cost_usd)
    }

    fn open_turn(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap()
    }
}

#[async_trait]
impl Stage for Session {
    fn parent(&self) -> Option<&str> {
        None
    }

    fn choice(&self) -> Choice {
        self.open_turn().choice.clone()
    }

    fn history(&self) -> Messages {
        self.open_turn().transcript.history.clone()
    }

    fn record(&self, record: Record) {
        let mut state = self.open_turn();
        let gone = matches!(record, Record::Compacted { .. });
        for event in self.keep(&mut state, record) {
            self.emit(&event.kind, event.payload);
        }
        if gone {
            state.summary_wanted = None;
            state.guard_told.clear();
            state.announced.clear();
        }
    }

    fn append(&self, message: Arc<Message>) {
        let mut state = self.open_turn();
        let reply = message.role == MessageRole::Assistant;
        let record = Record::Message {
            at: now_ms(),
            prompt: None,
            message,
        };
        let events = self.keep(&mut state, record);
        let live = if reply { state.live.take() } else { None };
        for mut event in events {
            if event.kind == "message.done"
                && let Some(live) = &live
            {
                event.payload["message_id"] = json!(live.id);
            }
            let id = event.payload["id"].as_str().unwrap_or_default();
            if event.kind == "tool.finished" && state.finished.remove(id) {
                continue;
            }
            self.emit(&event.kind, event.payload);
        }
    }

    fn say(&self, channel: &str, text: &str) {
        let mut state = self.open_turn();
        if state.live.is_none() {
            let mut id = state.transcript.next_message_id();
            if state.discarded > 0 {
                id.push_str(&format!(".{}", state.discarded));
            }
            state.live = Some(Live {
                id,
                text: String::new(),
                thinking: String::new(),
            });
        }
        let live = state.live.as_mut().expect("it was just made");
        let said = if channel == "text" {
            &mut live.text
        } else {
            &mut live.thinking
        };
        said.push_str(text);
        let payload = json!({"message_id": live.id, "channel": channel, "text": text});
        self.emit("message.delta", payload);
    }

    fn unsay(&self) {
        let mut state = self.open_turn();
        if let Some(live) = state.live.take() {
            state.discarded += 1;
            self.emit("message.discarded", json!({"message_id": live.id}));
        }
    }

    fn cut_short(&self) -> Option<String> {
        let mut state = self.open_turn();
        let live = state.live.as_mut()?;
        if !live.thinking.is_empty() {
            let payload = json!({
                "message_id": live.id, "channel": "thinking", "text": live.thinking,
            });
            self.emit("message.done", payload);
        }
        let text = std::mem::take(&mut live.text);
        Some(text).filter(|text| !text.trim().is_empty())
    }

    fn finished(&self, finished: Finished<'_>) {
        let mut state = self.open_turn();
        let record = Record::Tool {
            id: finished.id.to_owned(),
            duration_ms: finished.duration_ms,
            meta: finished.outcome.meta.clone(),
            input: finished.input.clone(),
        };
        self.keep(&mut state, record);
        state.finished.insert(finished.id.to_owned());
        self.emit(
            "tool.finished",
            finished_event(&finished, None, &finished.outcome.text),
        );
    }

    fn spent(&self, spent: &Spent, used: i64, window: i64, miss: Option<Value>) {
        let mut state = self.open_turn();
        self.count(&mut state, spent);
        let usage = json!({"usage": state.transcript.usage, "cache_miss": miss});
        self.emit("usage.changed", with_fill(usage, (used, window)));
    }

    fn event(&self, kind: &str, payload: Value) {
        self.emit(kind, payload);
    }

    fn waiting(&self) -> Option<Cut> {
        let answered = self.memory.lock().unwrap().answered;
        let told = {
            let state = self.open_turn();
            let cost = state.transcript.usage.cost_usd;
            if state.closing.is_some_and(|at| answered > at) {
                return Some(Cut::Limit);
            }
            if state.closing.is_none() && state.limits.passed(state.turn.steps, cost) {
                return Some(Cut::Limit);
            }
            if let Some(focus) = &state.summary_wanted {
                return Some(Cut::Summary(focus.clone()));
            }
            let mode = state
                .queue
                .iter()
                .any(|queued| queued.mode == SendMode::Auto);
            let limit = state.closing.is_none()
                && (state.limits.due(cost)
                    || state.limits.last_answer(state.turn.steps, cost).is_some());
            let plan = (state.guard == "plan") != (state.guard_told == "plan");
            if mode || limit || plan || !state.notes.is_empty() {
                return Some(Cut::Place);
            }
            state.announced.clone()
        };
        let news = self
            .deferred()
            .iter()
            .any(|tool| !told.contains(&tool.definition().name));
        news.then_some(Cut::Place)
    }

    fn more(&self) -> bool {
        let state = self.open_turn();
        let steered = state
            .queue
            .iter()
            .any(|queued| queued.mode == SendMode::Auto);
        steered || !state.notes.is_empty()
    }

    fn place(&self) {
        let mut state = self.open_turn();
        let first = state.first.take();
        let begins = first.is_some();
        let steering = |queued: &Queued| queued.mode == SendMode::Auto;
        let mut prompts: Vec<Queued> = first.into_iter().collect();
        let waiting = std::mem::take(&mut state.queue);
        let (now, later): (VecDeque<_>, VecDeque<_>) = waiting.into_iter().partition(steering);
        state.queue = later;
        let steered = !now.is_empty();
        prompts.extend(now);
        let mut facts = self.facts(&mut state, begins);
        for prompt in prompts {
            self.place_prompt(&mut state, prompt, &std::mem::take(&mut facts));
        }
        if steered {
            self.emit("queue.changed", json!({"items": queue_of(&state)}));
        }
        if !facts.is_empty() {
            let message = Arc::new(user_message(prompt::note(&facts.join("\n\n"))));
            let record = Record::Message {
                at: now_ms(),
                prompt: None,
                message,
            };
            self.keep(&mut state, record);
        }
    }

    fn closing(&self) -> bool {
        self.open_turn().closing.is_some()
    }

    fn deadlines(&self) -> Option<(i64, i64)> {
        self.open_turn().limits.deadlines()
    }

    async fn linger(&self) -> bool {
        loop {
            let returned = self.returned.notified();
            tokio::pin!(returned);
            returned.as_mut().enable();
            {
                let state = self.open_turn();
                if !state.notes.is_empty() {
                    return true;
                }
                // In a terminal the helper's end starts a turn of its own.
                if !self.headless || state.background.is_empty() {
                    return false;
                }
            }
            returned.await;
        }
    }
}

pub fn finished_event(finished: &Finished<'_>, parent: Option<&str>, output: &str) -> Value {
    let mut payload = json!({
        "id": finished.id,
        "name": finished.name,
        "output": output,
        "is_error": finished.outcome.is_error,
        "at": now_ms(),
        "duration_ms": finished.duration_ms,
    });
    if let Some(meta) = &finished.outcome.meta {
        payload["meta"] = meta.clone();
    }
    if let Some(parent) = parent {
        payload["parent"] = json!(parent);
    }
    payload
}

fn with_fill(mut payload: Value, (used, window): (i64, i64)) -> Value {
    payload["context_used"] = json!(used);
    payload["context_window"] = json!(window);
    payload
}

fn queue_of(state: &State) -> Vec<Value> {
    let item = |queued: &Queued| {
        let mode = if queued.mode == SendMode::Auto {
            "steer"
        } else {
            "queue"
        };
        json!({
            "id": queued.id,
            "client_id": queued.client_id,
            "text": queued.display.as_ref().unwrap_or(&queued.text),
            "mode": mode,
        })
    };
    state.queue.iter().map(item).collect()
}

fn model_record(choice: &Choice) -> Record {
    Record::Model {
        model: choice.model.clone(),
        effort: choice.effort.clone(),
    }
}

/// The model's list: the client's hands, the engine's own, and those of the extensions that are
/// always there.
fn toolbox(
    mut hands: Vec<Arc<dyn Hand>>,
    extensions: &dyn Extensions,
    headless: bool,
) -> Result<Toolbox, Problem> {
    hands.push(Arc::new(TodoWrite::new()));
    if !headless {
        hands.push(Arc::new(AskUser::new()));
    }
    hands.push(Arc::new(Task::new(&extensions.agents())));
    let cx = host::outside();
    for tool in extensions
        .tools()
        .into_iter()
        .filter(|tool| tool.always_load())
    {
        let tool = ExtensionTool::new(tool, &cx);
        let tool = tool.map_err(|error| Problem::internal(error.to_string()))?;
        hands.push(Arc::new(tool));
    }
    hands.push(Arc::new(CallTool::new()));
    Ok(Toolbox::new(hands))
}

pub fn new_id() -> String {
    uuid::Uuid::now_v7().to_string()
}

/// The first line, cut at a word.
fn shortened(text: &str) -> String {
    const MOST: usize = 60;
    let line = text
        .lines()
        .map(str::trim)
        .find(|line| !line.is_empty())
        .unwrap_or_default();
    if line.chars().count() <= MOST {
        return line.to_owned();
    }
    let cut: String = line.chars().take(MOST).collect();
    let cut = cut
        .rsplit_once(' ')
        .map_or(cut.as_str(), |(whole, _)| whole);
    format!("{cut}…")
}

/// The branch checked out in `cwd`, read from git's own files: the engine runs no commands.
fn branch(cwd: &str) -> String {
    let folders = std::path::Path::new(cwd).ancestors();
    let Some(git) = folders
        .map(|folder| folder.join(".git"))
        .find(|git| git.exists())
    else {
        return String::new();
    };
    // In a worktree `.git` is a file that names the real place.
    let dir = match std::fs::read_to_string(&git) {
        Ok(text) => {
            let named = text
                .trim()
                .strip_prefix("gitdir:")
                .unwrap_or_default()
                .trim()
                .to_owned();
            git.parent()
                .map_or_else(|| PathBuf::from(&named), |parent| parent.join(&named))
        }
        Err(_) => git,
    };
    let head = std::fs::read_to_string(dir.join("HEAD")).unwrap_or_default();
    let head = head.trim();
    match head.strip_prefix("ref: refs/heads/") {
        Some(branch) => branch.to_owned(),
        None => head.chars().take(12).collect(),
    }
}
