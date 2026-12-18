//! One open conversation with the person: what they sent and what waits, the turn that runs, the
//! session file, and the events the client draws from.

use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet, VecDeque};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, MutexGuard, Once, OnceLock, Weak};
use std::time::Instant;

use async_trait::async_trait;
use dae_extend::{Compaction, Expand, Extensions, Fork, HookEvent, Skill};
use dae_providers::TokenUsage;
use protocore::contracts::types::{Message, MessageRole};
use serde_json::{Value, json};
use tokio::sync::Notify;
use tokio_util::sync::CancellationToken;

use crate::agent::{Agent, Brought, Choice, End, Finished, Memory, Stage};
use crate::check::Check;
use crate::compact;
use crate::journal::Journal;
use crate::leg::Cut;
use crate::lender::Lender;
use crate::limits::Limits;
use crate::models::Catalogue;
use crate::prompt::{self, SystemPrompt};
use crate::protocol::{
    Attachment, Event, Image, OpenParams, Problem, Reason, SendMode, SendParams, SessionInfo, Todo,
    TodoStatus, ToolSpec, now_ms,
};
use crate::questions::{self, Questions};
use crate::server::Engine;
use crate::shape::Shape;
use crate::side;
use crate::tools::ask::AskUser;
use crate::tools::call_tool::CallTool;
use crate::tools::history::{HistoryRead, HistorySearch};
use crate::tools::questions::{DropSideQuestion, SideQuestion};
use crate::tools::task::{self, Task};
use crate::tools::todo::{self, TodoWrite};
use crate::tools::{ExtensionTool, Hand, Toolbox};
use crate::transcript::{
    Header, ImageName, Messages, Prompt, Record, Transcript, interrupted, last_answer,
    result_message, show, unanswered, user_message,
};
use crate::tuning;
use crate::usage::{Spent, Usage};
use crate::warm::Latest;
use crate::weight;
use crate::{host, models};

mod goal;

/// A message of the person on its way to the model.
#[derive(Clone)]
struct Queued {
    id: String,
    client_id: String,
    text: String,
    display: Option<String>,
    images: Vec<Image>,
    context: Vec<Attachment>,
    mode: SendMode,
    /// What it was expanded from.
    skill: Option<Skill>,
    /// The hooks were asked about it: it may go into the conversation.
    heard: bool,
    /// What they added to it.
    added: Vec<String>,
}

/// What a prompt was made of when the person typed a command.
pub struct Typed {
    pub line: String,
    pub skill: Option<Skill>,
}

/// A fact for the model that nobody typed, and the event that says it was told.
struct Note {
    text: String,
    event: Option<(&'static str, Value)>,
    /// Worth a turn of its own when nothing runs.
    wakes: bool,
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
    run_id: String,
    /// The prompt the running turn begins with, until it is placed.
    first: Option<Queued>,
    queue: VecDeque<Queued>,
    notes: Vec<Note>,
    /// The prompt that was read last.
    prompt_id: Option<String>,
    /// What the skills in use bring to the running turn.
    brought: Arc<Mutex<Brought>>,
    live: Option<Live>,
    /// Replies thrown away, so that the next attempt has a name of its own.
    discarded: usize,
    /// Results the client already has, whose message is still to come.
    finished: HashSet<String>,
    /// What this turn used.
    turn: Usage,
    /// What the last predicted prompt cost.
    suggestion_cost: f64,
    choice: Choice,
    guard: String,
    guard_told: String,
    date_told: String,
    announced: BTreeSet<String>,
    /// The model knows which of its side questions wait.
    questions_told: bool,
    /// The model knows what its answer must look like.
    shape_told: bool,
    limits: Limits,
    /// Set when the last answer was asked for: the count of answers at that moment.
    closing: Option<u64>,
    summary_wanted: Option<String>,
    background: HashMap<String, CancellationToken>,
    pursuit: goal::Pursuit,
}

/// The client's tools outside the list. They may change while the conversation goes on.
struct Aside {
    specs: Vec<ToolSpec>,
    hands: Vec<Arc<dyn Hand>>,
}

impl Aside {
    fn new(specs: Vec<ToolSpec>) -> Result<Self, Problem> {
        let hands = Toolbox::client(specs.clone())?;
        Ok(Self { specs, hands })
    }
}

pub struct Session {
    pub id: String,
    pub cwd: String,
    pub engine: Arc<Engine>,
    /// The models of this session: the folder's configuration may name providers of its own.
    pub catalogue: Arc<dyn Catalogue>,
    pub extensions: Arc<Extensions>,
    /// The tools of the extensions, those of MCP servers among them.
    offered: Arc<dae_extend::Toolbox>,
    pub lender: Arc<Lender>,
    pub environment: String,
    asked: OpenParams,
    /// What is wrong with the model the settings name, when another one is used.
    pub doubt: Option<String>,
    headless: bool,
    ephemeral: bool,
    system: Mutex<SystemPrompt>,
    /// What an answer must look like when a program reads it.
    pub shape: Option<Shape>,
    /// The client's tools and the engine's own: the list without the extensions'.
    hands: Vec<Arc<dyn Hand>>,
    /// The agents `Task` has made.
    pub helpers: task::Helpers,
    /// The engine's own tools outside the list.
    own_aside: Vec<Arc<dyn Hand>>,
    /// The client's tools outside the list.
    aside: Mutex<Aside>,
    toolbox: Mutex<Toolbox>,
    /// The list is settled before the first request and holds still from then on.
    settled: Once,
    memory: Arc<Mutex<Memory>>,
    state: Mutex<State>,
    seq: Mutex<u64>,
    closed: CancellationToken,
    /// The hooks of the beginning have run: what they say belongs before the first prompt.
    begun: CancellationToken,
    /// The hooks of the end have run.
    left: AtomicBool,
    /// A background helper came to its end.
    returned: Notify,
    me: Weak<Session>,
}

impl Session {
    /// `cleared` says that it takes the place of one the person put away.
    pub async fn open(
        engine: Arc<Engine>,
        params: OpenParams,
        cleared: bool,
    ) -> Result<Arc<Self>, Problem> {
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
        let shape = params.answer_schema.as_ref().map(Shape::new).transpose()?;
        let extensions = engine.extensions(&params);
        let config = extensions.config();
        let catalogue = engine.catalogue_for(&config.providers);
        let lender = Arc::<Lender>::default();
        let offered = extensions.toolbox(lender.clone());
        let (aside, listed): (Vec<ToolSpec>, Vec<ToolSpec>) =
            params.tools.iter().cloned().partition(|spec| spec.deferred);
        let aside = Aside::new(aside)?;
        let mut hands = Toolbox::client(listed)?;
        hands.push(Arc::new(TodoWrite::new()));
        if !params.headless {
            hands.push(Arc::new(AskUser::new()));
        }
        hands.push(Arc::new(Task::new(&extensions.agents())));
        hands.push(Arc::new(CallTool::new()));
        let mut own_aside: Vec<Arc<dyn Hand>> =
            vec![Arc::new(HistorySearch::new()), Arc::new(HistoryRead::new())];
        if !params.headless {
            own_aside.push(Arc::new(SideQuestion::new()));
            own_aside.push(Arc::new(DropSideQuestion::new()));
        }
        let source = match (&from, cleared) {
            (_, true) => "clear",
            (Some(_), _) => "resume",
            (None, _) => "startup",
        };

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
            let before = before.and_then(|id| catalogue.model(id));
            match params.model.as_ref().or(config.model.as_ref()) {
                Some(id) if params.model.is_some() || before.is_none() => {
                    let found = catalogue.model(id);
                    found.ok_or_else(|| models::unknown(catalogue.as_ref(), id))
                }
                _ => before.or_else(|| catalogue.default_model()).ok_or_else(|| {
                    Problem::new(Reason::Unauthorized, "no model provider is configured yet")
                }),
            }
        };
        let mut described = find();
        if described.is_err() {
            // It may be one only the provider itself knows of, a local server above all.
            models::refresh(&catalogue).await;
            described = find();
        }
        // A wrong name in the settings must not shut the person out of the program they would put it
        // right with. Where nobody looks it stays an error: another model has another price.
        let mut doubt = None;
        if let Err(problem) = &described
            && params.model.is_none()
            && !params.headless
            && let Some(other) = catalogue.default_model()
        {
            let said = &problem.message;
            doubt = Some(format!("{said}: {} is used instead", other.id));
            described = Ok(other);
        }
        let described = described?;
        let model = described.id.clone();
        let effort = params.effort.clone().or_else(|| {
            let same = transcript.model == model;
            same.then(|| transcript.effort.clone()).flatten()
        });
        let effort = effort
            .or_else(|| {
                config
                    .effort
                    .clone()
                    .filter(|e| described.efforts.contains(e))
            })
            .or_else(|| described.default_effort.clone());

        let append = params.append_system_prompt.as_deref();
        let system = SystemPrompt::main(&header.environment, &extensions, append, params.headless);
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
            catalogue,
            extensions,
            offered,
            lender,
            environment: header.environment.clone(),
            doubt,
            headless: params.headless,
            ephemeral: params.ephemeral,
            asked: params.clone(),
            system: Mutex::new(system),
            shape,
            hands,
            helpers: task::Helpers::default(),
            own_aside,
            aside: Mutex::new(aside),
            toolbox: Mutex::default(),
            settled: Once::new(),
            memory: Arc::default(),
            state: Mutex::new(State {
                transcript,
                journal,
                running: None,
                run_id: String::new(),
                first: None,
                queue: VecDeque::new(),
                notes: Vec::new(),
                prompt_id: None,
                brought: Arc::default(),
                live: None,
                discarded: 0,
                finished: HashSet::new(),
                turn: Usage::default(),
                suggestion_cost: 0.0,
                choice: choice.clone(),
                guard: String::new(),
                guard_told,
                date_told: date,
                announced: BTreeSet::new(),
                questions_told: false,
                shape_told: false,
                limits: Limits::new(&params),
                closing: None,
                summary_wanted: None,
                background: HashMap::new(),
                pursuit: goal::Pursuit::default(),
            }),
            seq: Mutex::default(),
            closed: CancellationToken::new(),
            begun: CancellationToken::new(),
            left: AtomicBool::new(false),
            returned: Notify::new(),
            me: me.clone(),
            engine,
        });
        session.lender.belongs_to(session.me.clone());
        *session.toolbox.lock().unwrap() = session.list_tools();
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
            // Once told, it is a message of the conversation like any other.
            if let Some(imported) = &state.transcript.imported
                && imported.untouched
            {
                let text = prompt::imported(&imported.origin.name);
                state.notes.push(Note {
                    text,
                    event: None,
                    wakes: false,
                });
            }
            // The program ended between an answer and the agent's next request. It goes with the next
            // message: somebody who opens a conversation has not asked for a turn yet.
            let replied = state.transcript.questions.items.iter();
            let replied = replied.filter(|it| it.reply.is_some()).cloned();
            let replied: Vec<_> = replied.collect();
            if !replied.is_empty() {
                state.notes.push(Note {
                    text: questions::answers_told(&replied),
                    event: None,
                    wakes: false,
                });
            }
            session.rest(&mut state);
        }
        session.set_out(source);
        Ok(session)
    }

    /// Start what the person and the project configured: nothing waits for it but the first prompt,
    /// and that only for the hooks.
    fn set_out(&self, source: &'static str) {
        let session = self.arc();
        tokio::spawn(async move {
            tokio::select! {
                () = session.began(source) => {}
                () = session.closed.cancelled() => {}
            }
            session.begun.cancel();
        });
        let session = self.arc();
        let mcp = self.extensions.mcp();
        let mut changes = mcp.changes();
        mcp.start();
        tokio::spawn(async move {
            loop {
                tokio::select! {
                    () = session.closed.cancelled() => return,
                    changed = changes.changed() => if changed.is_err() { return },
                }
                session.emit("mcp.changed", json!({"servers": mcp.list()}));
            }
        });
    }

    /// The model's list as it would be now.
    fn list_tools(&self) -> Toolbox {
        let mut hands = self.hands.clone();
        hands.extend(self.brought_by_extensions(true));
        Toolbox::new(hands)
    }

    /// The extensions' tools that are in the model's list, or those that are not.
    fn brought_by_extensions(&self, listed: bool) -> Vec<Arc<dyn Hand>> {
        let cx = host::outside();
        let tools = self.offered.tools().into_iter();
        tools
            .chain(self.engine.scripted_tools())
            .filter(|tool| tool.always_load() == listed)
            .filter_map(|tool| ExtensionTool::new(tool, &cx).ok())
            .map(|tool| Arc::new(tool) as Arc<dyn Hand>)
            .collect()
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
        let chosen = state.transcript.compaction.clone();
        let compaction = chosen.map(|chosen| Record::Compaction {
            chosen: Some(chosen),
        });
        // Given before the first prompt, as `dae --name` does.
        let title = Some(state.transcript.title.clone()).filter(|title| !title.is_empty());
        let title = title.map(|title| Record::Title { title });
        let goal = state.transcript.goal.clone();
        let goal = goal.map(|goal| Record::Goal {
            goal: Some(goal),
            note: None,
        });
        let first = [Record::Session(header), model_record(&state.choice)];
        let first = first.into_iter().chain(compaction).chain(title);
        let first: Vec<Record> = first.chain(goal).collect();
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
            "questions": open_questions(&state.transcript.questions),
            "usage": state.transcript.usage,
            "context": context,
            "goal": self.goal_of(&state),
            "goal_limits": self.usual_limits(),
        })
    }

    /// How to open another session like this one, with nothing in it.
    pub fn another(&self) -> OpenParams {
        let choice = self.state.lock().unwrap().choice.clone();
        let mut tools = self.asked.tools.clone();
        tools.retain(|spec| !spec.deferred);
        tools.extend(self.aside.lock().unwrap().specs.iter().cloned());
        OpenParams {
            tools,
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

    /// The title and every message of a kept conversation; `this` is the present one, which has more
    /// in it than the model is still sent.
    pub fn log_of(&self, id: &str) -> Result<(String, Messages), Problem> {
        if id == "this" || id == self.id {
            let state = self.state.lock().unwrap();
            return Ok((state.transcript.title.clone(), state.transcript.log.clone()));
        }
        let found = Journal::look(&self.engine.data_dir, id)?;
        Ok((found.title, found.log))
    }

    /// Leave the person a question that does not stop the turn, and give back its name.
    pub fn ask_aside(
        &self,
        question: &str,
        why: &str,
        options: &[String],
    ) -> Result<String, String> {
        let mut state = self.state.lock().unwrap();
        let mut questions = state.transcript.questions.clone();
        let id = questions.ask(question, why, options, &state.run_id, now_ms())?;
        self.keep_questions(&mut state, questions, None);
        Ok(id)
    }

    /// The agent takes questions back.
    pub fn drop_questions(&self, ids: &[String]) -> Result<String, String> {
        let mut state = self.state.lock().unwrap();
        let mut questions = state.transcript.questions.clone();
        let said = questions.withdraw(ids)?;
        self.keep_questions(&mut state, questions, None);
        Ok(said)
    }

    /// The person answers: the agent reads it at its next request, or begins a turn for it.
    pub fn answer_questions(&self, answers: &[questions::Answer]) -> Result<Value, Problem> {
        let mut state = self.state.lock().unwrap();
        let mut questions = state.transcript.questions.clone();
        let answered = questions.answer(answers).map_err(Problem::invalid)?;
        self.keep_questions(&mut state, questions, questions::answers_shown(&answered));
        let open = open_questions(&state.transcript.questions);
        let wakes = questions::wake(&answered);
        self.told(&mut state, questions::answers_told(&answered), None, wakes);
        Ok(json!({"questions": open}))
    }

    /// `shown` are the answers just given, for the screen.
    fn keep_questions(&self, state: &mut State, questions: Questions, shown: Option<Value>) {
        let record = Record::Questions {
            questions,
            event: shown,
        };
        for event in self.keep(state, record) {
            self.emit(&event.kind, event.payload);
        }
        let open = open_questions(&state.transcript.questions);
        self.emit("questions.changed", json!({"items": open}));
    }

    /// Where long outputs are kept; nowhere for a session that leaves no trace.
    pub fn outputs(&self) -> Option<PathBuf> {
        (!self.ephemeral).then(|| self.state.lock().unwrap().journal.outputs())
    }

    /// The tools there are beside the model's list.
    pub fn deferred(&self) -> Vec<Arc<dyn Hand>> {
        let mut tools = self.own_aside.clone();
        tools.extend(self.aside.lock().unwrap().hands.iter().cloned());
        tools.extend(self.brought_by_extensions(false));
        tools
    }

    /// Put other tools in the place of the client's outside the list: one was installed, or
    /// switched off. The next message announces those that are new.
    pub fn set_tools(&self, mut tools: Vec<ToolSpec>) -> Result<(), Problem> {
        tools.retain(|spec| spec.deferred);
        *self.aside.lock().unwrap() = Aside::new(tools)?;
        Ok(())
    }

    /// Take up skills, agents and packages that were installed, changed or removed since.
    pub fn reload_extensions(&self) {
        if let Some(news) = self.extensions.reload() {
            self.note(news);
        }
        for notice in self.extensions.notices() {
            let notice = json!({"level": "warning", "text": notice.to_string()});
            self.emit("notice", notice);
        }
    }

    /// Put other notes at the end of the system prompt. It is asked for when a session opens, where it
    /// costs nothing. Later it makes the provider read the conversation anew, so the client does it
    /// only after a summary, or when the person wants something gone from the prompt.
    pub fn set_notes(&self, text: String) {
        self.system.lock().unwrap().notes = text;
    }

    /// What the client takes out of `value`: the secrets the person gave it. They are never told to
    /// the engine, whose log, session files and hooks they could get into. It sends what came back
    /// from a server or a hook and goes on with the answer. Without one the value is lost, since it
    /// may hold just what must not be seen.
    pub async fn clean<T>(&self, value: T) -> Result<T, Problem>
    where
        T: serde::Serialize + serde::de::DeserializeOwned,
    {
        if !self.asked.clean {
            return Ok(value);
        }
        let asked = json!({"value": value});
        let mut answer = self.engine.peer.request("text.clean", asked).await?;
        serde_json::from_value(answer["value"].take())
            .map_err(|error| Problem::new(Reason::Internal, error.to_string()))
    }

    /// The tool of this name outside the list.
    pub fn reach(&self, name: &str) -> Option<Arc<dyn Hand>> {
        let mut own = self.own_aside.clone();
        own.extend(self.aside.lock().unwrap().hands.iter().cloned());
        if let Some(tool) = own.into_iter().find(|tool| tool.definition().name == name) {
            return Some(tool);
        }
        let mut scripted = self.engine.scripted_tools();
        let cx = host::outside();
        let found = self.offered.find(name);
        let tool = found.or_else(|| {
            scripted.find(|tool| tool.name(&cx).is_ok_and(|its_name| its_name == name))
        })?;
        let tool = ExtensionTool::new(tool, &cx).ok()?;
        Some(Arc::new(tool))
    }

    /// Whether the conversation is made smaller without being asked.
    pub fn makes_room(&self) -> bool {
        self.compaction().auto != Some(false)
    }

    /// The fill at which that happens.
    pub fn compact_at(&self, window: i64) -> i64 {
        tuning::compact_at(window, self.compaction().at)
    }

    /// What the person chose for this conversation, else for all of them.
    fn compaction(&self) -> Compaction {
        let own = self.state.lock().unwrap().transcript.compaction.clone();
        own.unwrap_or_else(|| self.extensions.config().compaction.clone())
    }

    /// Chooses for this conversation; `None` goes back to the configuration.
    pub fn set_compaction(&self, chosen: Option<Compaction>) -> Result<(), Problem> {
        if let Some(at) = chosen.as_ref().and_then(|chosen| chosen.at)
            && !Compaction::fits(at)
        {
            return Err(Problem::new(
                Reason::Invalid,
                "the threshold is a share of the window between 0.1 and 1, or at least 20000 tokens",
            ));
        }
        let mut state = self.state.lock().unwrap();
        if state.transcript.compaction != chosen {
            self.keep(&mut state, Record::Compaction { chosen });
        }
        Ok(())
    }

    // What the person does.

    /// Make a command, a skill or a server's prompt into a message and send it.
    pub async fn command(&self, name: &str, args: &str, client_id: String) -> Result<(), Problem> {
        let effort = self.choice_now().effort.unwrap_or_default();
        let request = Expand {
            session_id: &self.id,
            name,
            args,
            effort: &effort,
            host: self.lender.as_ref(),
        };
        let expanded = self.extensions.expand(request).await;
        let expanded = expanded.map_err(Problem::invalid)?;
        let sent = SendParams {
            session_id: self.id.clone(),
            // A prompt may come from a server.
            text: self.clean(expanded.text).await?,
            images: Vec::new(),
            client_id,
            mode: SendMode::Auto,
            context: Vec::new(),
            display: None,
        };
        let line = format!("/{} {args}", name.trim_start_matches('/'));
        let typed = Typed {
            line: line.trim_end().to_owned(),
            skill: expanded.skill,
        };
        self.send(sent, Some(typed))?;
        Ok(())
    }

    pub fn send(&self, params: SendParams, typed: Option<Typed>) -> Result<bool, Problem> {
        for image in &params.images {
            if !image.mime.starts_with("image/") {
                return Err(Problem::invalid(format!("{} is not an image", image.mime)));
            }
        }
        let (display, skill) = match typed {
            Some(typed) => (Some(typed.line), typed.skill),
            None => (params.display, None),
        };
        let sent = Queued {
            id: new_id(),
            client_id: params.client_id,
            text: params.text,
            display,
            images: params.images,
            context: params.context,
            mode: params.mode,
            skill,
            heard: false,
            added: Vec::new(),
        };
        let mut state = self.state.lock().unwrap();
        if self.closed.is_cancelled() {
            return Err(Problem::new(
                Reason::UnknownSession,
                "the session is closed",
            ));
        }
        self.answered(&mut state);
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
        let mut state = self.state.lock().unwrap();
        // At once and not when the turn has ended: the one that runs may be over by itself already.
        let goal = self.interrupt_goal(&mut state);
        if let Some(cancel) = &state.running {
            cancel.cancel();
        } else if !goal {
            return Err(Problem::new(Reason::NotRunning, "nothing is running"));
        }
        Ok(())
    }

    pub fn withdraw(&self, id: &str) -> Result<String, Problem> {
        let mut state = self.state.lock().unwrap();
        let at = state.queue.iter().position(|queued| queued.id == id);
        let at = at.ok_or_else(|| Problem::invalid("that message is no longer waiting"))?;
        let queued = state.queue.remove(at).expect("the place was just found");
        self.emit("queue.changed", json!({"items": queue_of(&state)}));
        self.goal_withdrawn(&mut state, &queued);
        Ok(queued.display.unwrap_or(queued.text))
    }

    pub fn set_model(&self, id: &str, effort: Option<String>) -> Result<Choice, Problem> {
        let model = self.catalogue.model(id);
        let model = model.ok_or_else(|| models::unknown(self.catalogue.as_ref(), id))?;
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

    /// Replace the conversation by a summary: all but its end, or what came before the prompt `until`.
    pub fn compact(&self, focus: String, until: Option<&str>) -> Result<(), Problem> {
        let mut state = self.state.lock().unwrap();
        if state.running.is_some() {
            if until.is_some() {
                return Err(Problem::new(Reason::Busy, "a turn is running"));
            }
            state.summary_wanted = Some(focus);
            return Ok(());
        }
        let until = match until {
            Some(prompt) => Some(
                state
                    .transcript
                    .place_of(prompt)
                    .map_err(Problem::invalid)?,
            ),
            None => None,
        };
        if state.transcript.history.len() < 2 {
            return Err(Problem::invalid("there is nothing to summarise yet"));
        }
        let model = self.catalogue.model(&state.choice.model);
        let model = model.ok_or_else(|| {
            Problem::new(Reason::UnknownModel, "the model of this session is gone")
        })?;
        let cancel = self.closed.child_token();
        self.call_off_judge(&mut state);
        state.running = Some(cancel.clone());
        let session = self.arc();
        tokio::spawn(async move {
            let agent = session.agent(new_id(), cancel);
            // How it went is told as an event.
            let _ = compact::summarise(&agent, &model, &focus, "manual", until).await;
            session.next_turn(true);
            session.weigh();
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
        let mut event = None;
        if summarize {
            let agent = self.arc().agent(new_id(), self.closed.child_token());
            let opened = agent.open(&choice.model)?;
            let summary = compact::in_pieces(&agent, &opened, "", &cut).await?;
            let text = format!(
                "The person took the conversation back to this point. What happened after it, and was cut, in short (files may have been put back as well, so look before you rely on it):\n\n{summary}"
            );
            head.push(Arc::new(user_message(prompt::note(&text))));
            event = Some(json!({"state": "finished", "reason": "manual", "summary": summary}));
        }
        let mut state = self.state.lock().unwrap();
        idle(&state)?;
        let record = Record::Rewound {
            at: now_ms(),
            prompt_id: prompt_id.to_owned(),
            head,
            event,
        };
        self.keep(&mut state, record);
        self.history_changed(&mut state, "rewind");
        self.goal_rewound(&mut state);
        self.emit("todos.changed", json!({"items": state.transcript.todos}));
        let open = open_questions(&state.transcript.questions);
        self.emit("questions.changed", json!({"items": open}));
        Ok(json!({"session": self.info_of(&state), "history": state.transcript.screen}))
    }

    /// What was told in messages that are gone must be told again.
    fn history_changed(&self, state: &mut State, cause: &'static str) {
        state.guard_told.clear();
        self.forget_told(state);
        self.memory.lock().unwrap().changed(cause);
    }

    fn forget_told(&self, state: &mut State) {
        state.announced.clear();
        state.questions_told = false;
        state.shape_told = false;
        state.pursuit.told = false;
        self.extensions.forget_touched();
        self.offered.forget_instructions();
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
        let opened = models::open(self.catalogue.as_ref(), &choice.model, &self.id, None)?;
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

    /// The prompt the person probably types next, or nothing: when none is likely, and when asking
    /// the small model for it would cost more than a fiftieth of the turn that ended. A model without
    /// a price is never asked.
    pub async fn suggest(&self) -> Option<String> {
        let (asked, answer, model, turn, before) = {
            let state = self.state.lock().unwrap();
            let history = &state.transcript.history;
            let last = history.last()?;
            let over = last.role == MessageRole::Assistant && unanswered(history).is_empty();
            if self.headless || !over || !state.queue.is_empty() || !state.turn.cost_known {
                return None;
            }
            // The judge says what comes next.
            if self.goal_runs(&state) {
                return None;
            }
            let prompt = state.transcript.prompts.last()?;
            (
                prompt.text.clone(),
                last_answer(history)?,
                state.choice.model.clone(),
                state.turn.cost_usd,
                state.suggestion_cost,
            )
        };
        let small = self.small_model(&model).unwrap_or(model);
        let key = format!("{}-suggest", self.id);
        let opened = models::open(self.catalogue.as_ref(), &small, &key, None).ok()?;
        let price = opened.model.price.as_ref()?;
        let asked: String = asked
            .trim()
            .chars()
            .take(tuning::SUGGESTION_PROMPT_CHARS)
            .collect();
        let answer = answer.trim();
        let skip = answer.chars().count();
        let skip = skip.saturating_sub(tuning::SUGGESTION_ANSWER_CHARS);
        let end: String = answer.chars().skip(skip).collect();
        let text = format!("<person>\n{asked}\n</person>\n<agent>\n{end}\n</agent>");
        let thinks = !opened.model.efforts.is_empty();
        let [long, short] = tuning::SUGGESTION_OUTPUT_TOKENS;
        let expected = TokenUsage {
            input: weight::text(prompt::SUGGEST) + weight::text(&text),
            output: if thinks { long } else { short },
            ..TokenUsage::default()
        };
        // What the last one really cost corrects the guess: some models think longer than others.
        let expected = dae_providers::cost(price, &expected).max(before);
        if expected > turn * tuning::SUGGESTION_SHARE {
            return None;
        }
        let system = Message::text_message(MessageRole::System, prompt::SUGGEST.trim());
        let name = models::wire_name(&opened.model.id);
        let messages = vec![system, user_message(text)];
        let mut request = protocore::contracts::llm::LLMRequest::new(name, messages);
        let most = if thinks { 2_000 } else { 100 };
        request.max_tokens = opened.model.max_output_tokens.min(most);
        let answered = tokio::select! {
            answered = side::priced(self, &opened, request, "suggest") => answered.ok()?,
            () = self.closed.cancelled() => return None,
        };
        let (text, cost) = answered;
        self.state.lock().unwrap().suggestion_cost = cost.unwrap_or(0.0);
        predicted(&text)
    }

    /// A background job of the client changed.
    pub fn job_changed(&self, job: &Value) {
        let state = job["state"].as_str().unwrap_or_default();
        let id = job["job_id"].as_str().unwrap_or_default();
        let command = job["command"].as_str().unwrap_or_default();
        let running = (state == "running").then_some(command);
        self.command_changed(id, running);
        if running.is_some() {
            return;
        }
        // The agent that ended it, or saw its end, is not told again.
        if job["known"] == true {
            self.returned.notify_waiters();
            return;
        }
        let mut text = format!("The background job {id} ended: {state}");
        if let Some(code) = job["exit_code"].as_i64() {
            text.push_str(&format!(", exit status {code}"));
        }
        text.push('.');
        if !command.is_empty() {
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

    /// Tell the model something at its next request, whenever that is.
    pub fn note(&self, text: String) {
        self.state.lock().unwrap().notes.push(Note {
            text,
            event: None,
            wakes: false,
        });
    }

    /// Tell the model something at its next request, or now when nothing is running.
    /// A headless session begins no turn by itself unless a goal runs: whoever runs it counts one for
    /// each message, and would take the answer of such a turn for that of the next.
    pub fn tell(&self, text: String, event: Option<(&'static str, Value)>) {
        self.told(&mut self.state.lock().unwrap(), text, event, true);
    }

    /// Tell the model something with the next message, which this is no reason for.
    pub fn remark(&self, text: String) {
        self.told(&mut self.state.lock().unwrap(), text, None, false);
    }

    fn told(
        &self,
        state: &mut State,
        text: String,
        event: Option<(&'static str, Value)>,
        wakes: bool,
    ) {
        state.notes.push(Note { text, event, wakes });
        let begins = wakes && (!self.headless || self.goal_runs(state));
        if state.running.is_none() && begins && !self.closed.is_cancelled() {
            self.start(state, None);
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
                break;
            }
            tokio::time::sleep(std::time::Duration::from_millis(20)).await;
        }
        let reason = if self.headless {
            "other"
        } else {
            "prompt_input_exit"
        };
        self.leave(reason).await;
        self.extensions.mcp().stop().await;
        // What still finishes in the background, a title or the end of the turn, keeps the session
        // itself alive for a moment, and who opens it next would be told that somebody has it.
        self.state.lock().unwrap().journal.release();
    }

    /// The hooks of the end, once.
    pub async fn leave(&self, reason: &str) {
        if !self.left.swap(true, Ordering::Relaxed) {
            let what = HookEvent::SessionEnd {
                reason: reason.to_owned(),
            };
            self.hook(&self.extensions.hooks(), None, None, what).await;
        }
    }

    pub fn choice_now(&self) -> Choice {
        self.state.lock().unwrap().choice.clone()
    }

    /// What a hook is told of the session: the guard, the prompt, the model and the file.
    pub fn at_the_moment(&self) -> (String, Option<String>, Choice, PathBuf) {
        let state = self.state.lock().unwrap();
        let path = match self.ephemeral {
            true => PathBuf::new(),
            false => state.journal.path().to_owned(),
        };
        let guard = state.guard.clone();
        (guard, state.prompt_id.clone(), state.choice.clone(), path)
    }

    /// The model and effort somebody else wants in place of `current`, written as people write them.
    /// What does not exist here changes nothing: most of these files were written for other models.
    pub fn choice_of(&self, current: &Choice, model: Option<&str>, effort: Option<&str>) -> Choice {
        let named = model.and_then(|name| {
            let small = || self.small_model(&current.model);
            models::named(self.catalogue.as_ref(), name, &current.model, small)
        });
        let model = named.unwrap_or_else(|| current.model.clone());
        let described = self.catalogue.model(&model);
        let takes = |effort: &str| {
            let mut efforts = described.iter().flat_map(|model| &model.efforts);
            efforts.any(|one| one == effort)
        };
        let own = (model == current.model).then(|| current.effort.clone());
        let effort = effort.filter(|effort| takes(effort)).map(str::to_owned);
        Choice {
            effort: effort.or(own.flatten()),
            model,
        }
    }

    // Turns.

    fn start(&self, state: &mut State, first: Option<Queued>) {
        let run_id = new_id();
        let cancel = self.closed.child_token();
        state.running = Some(cancel.clone());
        state.run_id.clone_from(&run_id);
        state.first = first;
        state.turn = Usage::default();
        state.brought = Arc::default();
        state.closing = None;
        state.discarded = 0;
        self.emit("turn.started", json!({"run_id": run_id, "at": now_ms()}));
        self.goal_turn(state);
        let session = self.arc();
        tokio::spawn(async move {
            let began = Instant::now();
            tokio::select! {
                () = session.begun.cancelled() => {}
                () = cancel.cancelled() => {}
            }
            let agent = session.agent(run_id.clone(), cancel);
            let end = agent.run().await;
            session.ended(&run_id, end, began);
        });
    }

    /// Nobody is at the terminal.
    pub fn headless(&self) -> bool {
        self.headless
    }

    /// The main agent outside a turn: for what a command needs before there is one.
    pub fn bystander(self: &Arc<Self>) -> Arc<Agent> {
        self.agent(new_id(), self.closed.child_token())
    }

    fn agent(self: &Arc<Self>, run_id: String, cancel: CancellationToken) -> Arc<Agent> {
        self.settled.call_once(|| {
            let model = self.catalogue.model(&self.choice_now().model);
            let window = model.map_or(0, |model| model.context_window);
            self.offered.begin(window.max(0) as u64);
            *self.toolbox.lock().unwrap() = self.list_tools();
        });
        Arc::new(Agent {
            session: Arc::clone(self),
            stage: Arc::clone(self) as Arc<dyn Stage>,
            system: self.system.lock().unwrap().text(),
            toolbox: self.toolbox(),
            memory: Arc::clone(&self.memory),
            check: Mutex::new(Check::new(
                self.extensions.config().finish_check.unwrap_or(true),
            )),
            cancel,
            run_id,
            session_key: self.id.clone(),
            hooks: self.extensions.hooks(),
            who: None,
            definition: None,
            mode: None,
            brought: Arc::clone(&self.state.lock().unwrap().brought),
            halted: OnceLock::new(),
            stopped: AtomicUsize::new(0),
            corrected: AtomicUsize::new(0),
            latest: Latest::default(),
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
        if let (Some(shape), End::Completed | End::Limit) = (&self.shape, &end) {
            let answer = last_answer(&state.transcript.history).unwrap_or_default();
            if let Ok(value) = shape.read(&answer) {
                payload["structured_output"] = value;
            }
        }
        self.emit("turn.ended", payload);
        // The end of the program ends the turn as well, but the questions wait for the person then.
        if end == End::Interrupted && !self.closed.is_cancelled() {
            let mut questions = state.transcript.questions.clone();
            let gone = questions.withdraw_run(run_id);
            if !gone.is_empty() {
                let ids: Vec<String> = gone.iter().map(|it| format!("[{}]", it.id)).collect();
                let text = format!(
                    "The person stopped the turn, so the side questions you asked in it were taken back: {}.",
                    ids.join(", ")
                );
                self.keep_questions(&mut state, questions, None);
                self.told(&mut state, text, None, false);
            }
        }
        self.goal_turn_ended(&mut state, &end);
        drop(state);
        // After a failure the same would happen to the next message: it waits for the person.
        self.next_turn(matches!(end, End::Completed | End::Interrupted));
        self.weigh();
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
            let _ = self.compact(focus, None);
            return;
        }
        if !go_on {
            return;
        }
        if let Some(next) = state.queue.pop_front() {
            self.start(&mut state, Some(next));
            self.emit("queue.changed", json!({"items": queue_of(&state)}));
        } else if (!self.headless || self.goal_runs(&state))
            && state.notes.iter().any(|note| note.wakes)
        {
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
        facts.extend(task::announced(&new));
        facts.extend(self.offered.take_instructions());
        if let Some(shape) = &self.shape
            && !std::mem::replace(&mut state.shape_told, true)
        {
            facts.push(shape.told());
        }
        if let Some(goal) = state.transcript.goal.as_ref().filter(|goal| goal.runs())
            && !std::mem::replace(&mut state.pursuit.told, true)
        {
            facts.push(prompt::goal(&goal.text));
        }
        for note in std::mem::take(&mut state.notes) {
            facts.push(note.text);
            if let Some((kind, payload)) = note.event {
                self.emit(kind, payload);
            }
        }
        if state
            .transcript
            .questions
            .items
            .iter()
            .any(|it| it.reply.is_some())
        {
            // Their answers are among the notes just told.
            let mut questions = state.transcript.questions.clone();
            questions.items.retain(|it| it.reply.is_none());
            let record = Record::Questions {
                questions,
                event: None,
            };
            self.keep(state, record);
        }
        if !std::mem::replace(&mut state.questions_told, true) {
            facts.extend(state.transcript.questions.told());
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
            if let Some(text) = last_answer_due(state) {
                facts.push(text);
                if self.shape.is_some() {
                    let text = "It must be the JSON value that was asked for all the same.";
                    facts.push(text.to_owned());
                }
                state.closing = Some(self.memory.lock().unwrap().answered);
            } else if let Some(text) = state.limits.notice(cost) {
                facts.push(text);
            }
        }
        facts
    }

    fn place_prompt(&self, state: &mut State, queued: Queued, mut facts: Vec<String>) {
        self.begin_file(state);
        facts.extend(queued.added);
        if let Some(skill) = queued.skill {
            state.brought.lock().unwrap().add(Brought {
                granted: skill.allowed_tools,
                refused: skill.disallowed_tools,
                model: skill.model,
                effort: skill.effort,
            });
        }
        state.prompt_id = Some(queued.id.clone());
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
        // Of a command its line: the text it stands for is not what the person said.
        let words = queued.display.as_ref().unwrap_or(&queued.text);
        message.metadata.insert(compact::WORDS.into(), json!(words));
        show(&mut message, &queued.images);
        let prompt = Prompt {
            id: queued.id,
            client_id: queued.client_id,
            text: queued.text,
            display: queued.display,
            images: queued.images.iter().map(ImageName::of).collect(),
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
        let catalogue = &self.catalogue;
        let set = self.extensions.config().small_model.as_ref();
        let set = set.and_then(|id| catalogue.model(id));
        let small = set.or_else(|| catalogue.small_model(model))?;
        (small.id != model).then_some(small.id)
    }

    async fn make_title(&self, small: &str, prompt: &str) -> Option<String> {
        let key = format!("{}-title", self.id);
        let opened = models::open(self.catalogue.as_ref(), small, &key, None).ok()?;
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
        if self.goal_runs(state) {
            self.goal_changed(state);
        }
    }

    /// How full the window is, and how large it is.
    fn fill(&self) -> (i64, i64) {
        let (history, choice) = {
            let state = self.state.lock().unwrap();
            (state.transcript.history.clone(), state.choice.clone())
        };
        let model = self.catalogue.model(&choice.model);
        let window = model.as_ref().map_or(0, |model| model.context_window);
        let toolbox = self.toolbox();
        let offered = model.map(|model| compact::definitions(&toolbox, &model));
        let offered = offered.unwrap_or_default();
        let memory = self.memory.lock().unwrap();
        (
            weight::used(
                &memory,
                &self.system.lock().unwrap().text(),
                &offered,
                &history,
            ),
            window,
        )
    }

    pub fn context(&self) -> Value {
        let (used, window) = self.fill();
        let model = self.catalogue.model(&self.choice_now().model);
        let offered = model.map(|model| compact::definitions(&self.toolbox(), &model));
        let (servers, offered): (Vec<_>, Vec<_>) = offered
            .unwrap_or_default()
            .into_iter()
            .partition(|tool| tool.name.starts_with("mcp__"));
        let servers = weight::tools(&servers);
        let compact_at = match self.makes_room() {
            true => self.compact_at(window),
            false => window,
        };
        let agents: String = self
            .extensions
            .agents()
            .iter()
            .map(crate::tools::task::listed)
            .collect();
        let system = self.system.lock().unwrap().clone();
        let (core, agents) = (weight::text(&system.core), weight::text(&agents));
        let tools = (weight::tools(&offered) - agents).max(0);
        let instructions = weight::text(&system.instructions);
        let skills = weight::text(&system.skills);
        let notes = weight::text(&system.notes);
        let messages =
            (used - core - tools - servers - agents - instructions - skills - notes).max(0);
        let reserved = window - compact_at;
        let part = |name: &str, label: &str, tokens: i64| json!({"name": name, "label": label, "tokens": tokens});
        let mut parts = vec![
            part("system", "System prompt", core),
            part("tools", "Tools", tools),
        ];
        // Those in the list; the schemas of the others are told on request, as messages. Nothing is
        // a fact worth a line only to somebody who set up servers.
        if servers > 0 || !self.extensions.mcp().list().is_empty() {
            parts.push(part("mcp", "MCP tools", servers));
        }
        parts.extend([
            part("instructions", "Instructions", instructions),
            part("skills", "Skills", skills),
        ]);
        if notes > 0 {
            parts.push(part("notes", "Memory and notes", notes));
        }
        parts.extend([
            part("agents", "Agents", agents),
            part("messages", "Messages", messages),
            part("reserved", "Kept free", reserved),
            part("free", "Free", (window - used - reserved).max(0)),
        ]);
        json!({"used": used, "window": window, "compact_at": compact_at, "parts": parts})
    }

    pub fn toolbox(&self) -> Toolbox {
        self.toolbox.lock().unwrap().clone()
    }

    pub fn entitle_by_hook(&self, title: String) {
        let mut state = self.state.lock().unwrap();
        if state.transcript.title.is_empty() {
            self.keep(&mut state, Record::Title { title });
            self.updated(&state);
        }
    }

    /// The next message on its way to the model that no hook was asked about.
    fn unheard(&self) -> Option<Queued> {
        let state = self.state.lock().unwrap();
        let steering = state.queue.iter().filter(|it| it.mode == SendMode::Auto);
        let mut waiting = state.first.iter().chain(steering);
        waiting.find(|it| !it.heard).cloned()
    }

    /// Change the waiting message `id`, or take it away.
    fn rewrite(&self, id: &str, change: impl FnOnce(Queued) -> Option<Queued>) {
        let mut state = self.state.lock().unwrap();
        if state.first.as_ref().is_some_and(|first| first.id == id) {
            state.first = state.first.take().and_then(change);
            return;
        }
        let Some(at) = state.queue.iter().position(|queued| queued.id == id) else {
            return;
        };
        let queued = state.queue.remove(at).expect("the place was just found");
        match change(queued) {
            Some(queued) => state.queue.insert(at, queued),
            None => self.emit("queue.changed", json!({"items": queue_of(&state)})),
        }
    }

    /// A skill the person started that works in a conversation of its own: the report takes the
    /// place of its text.
    async fn forked(&self, agent: &Arc<Agent>, prompt: &Queued) -> Option<String> {
        let skill = prompt.skill.as_ref()?;
        let fork = Fork {
            session_id: self.id.clone(),
            call_id: prompt.id.clone(),
            agent: skill.fork.clone()?,
            description: skill.name.clone(),
            prompt: prompt.text.clone(),
            model: skill.model.clone(),
            effort: skill.effort.clone(),
            allowed_tools: skill.allowed_tools.clone(),
        };
        let outcome = task::fork(agent, fork).await;
        Some(format!(
            "The person started the skill {}. A helper agent has carried it out; they have not seen its report, so tell them what matters in it.\n\n{}",
            skill.name, outcome.text
        ))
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

    /// Whether the session may pay `more` beside what its conversation needs.
    pub fn affords(&self, more: f64) -> bool {
        let state = self.open_turn();
        let cost = state.transcript.usage.cost_usd;
        state.limits.affords(cost, more)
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
            self.forget_told(&mut state);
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
        state.pursuit.acted = true;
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
                && (state.limits.due(cost) || last_answer_due(&state).is_some());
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
        steered || state.notes.iter().any(|note| note.wakes)
    }

    /// Nothing the person wrote goes to a model before the hooks have seen it. A refused message goes
    /// nowhere, and the person is told why.
    async fn prepare(&self, agent: &Arc<Agent>) {
        while let Some(prompt) = self.unheard() {
            let asked = HookEvent::UserPromptSubmit {
                prompt: prompt.text.clone(),
            };
            let said = agent.hook(asked).await;
            if let Some(title) = said.session_title {
                self.entitle_by_hook(title);
            }
            if let Some(why) = said.blocked.or(said.halt) {
                let text = format!("A hook refused the message: {why}");
                self.rewrite(&prompt.id, |_| None);
                self.emit("notice", json!({"level": "warning", "text": text}));
                continue;
            }
            let report = self.forked(agent, &prompt).await;
            self.rewrite(&prompt.id, |mut queued| {
                queued.heard = true;
                queued.added = said.context;
                if let Some(report) = report {
                    queued.text = report;
                    // Its rights were the helper's.
                    queued.skill = None;
                }
                Some(queued)
            });
        }
    }

    fn note(&self, text: String) {
        Session::note(self, text);
    }

    fn touched(&self, path: &Path) {
        if let Some(text) = self.extensions.touched(path) {
            Session::note(self, text);
        }
        for notice in self.extensions.notices() {
            let notice = json!({"level": "warning", "text": notice.to_string()});
            self.emit("notice", notice);
        }
    }

    fn place(&self) {
        let mut state = self.open_turn();
        let mut first = state.first.take();
        let asks = self
            .extensions
            .hooks()
            .any(dae_extend::Event::UserPromptSubmit);
        if first.take_if(|first| asks && !first.heard).is_some() {
            // Kept, it would go to the model with the next message, and no hook would have seen it.
            let text = "Interrupted while a hook looked at the message: it was not sent.";
            self.emit("notice", json!({"level": "warning", "text": text}));
        }
        let begins = first.is_some();
        // One that came after the hooks were asked waits for the next round.
        let steering = |queued: &Queued| queued.mode == SendMode::Auto && queued.heard;
        let mut prompts: Vec<Queued> = first.into_iter().collect();
        let waiting = std::mem::take(&mut state.queue);
        let (now, later): (VecDeque<_>, VecDeque<_>) = waiting.into_iter().partition(steering);
        state.queue = later;
        let steered = !now.is_empty();
        prompts.extend(now);
        let role = state.transcript.history.last().map(|message| message.role);
        let answered = matches!(role, None | Some(MessageRole::Assistant));
        if prompts.is_empty() && answered && !state.notes.iter().any(|note| note.wakes) {
            // The message was refused. The facts wait for the next one: told alone, they would be
            // the question of a turn nobody asked for.
            return;
        }
        let mut facts = self.facts(&mut state, begins);
        for prompt in prompts {
            self.place_prompt(&mut state, prompt, std::mem::take(&mut facts));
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
            let left = {
                let state = self.open_turn();
                if state.notes.iter().any(|note| note.wakes) {
                    return true;
                }
                // In a terminal the helper's end starts a turn of its own.
                if !self.headless || state.background.is_empty() {
                    return false;
                }
                let last_answer = state.limits.deadlines().map(|(last, _)| last);
                last_answer.map(|last| (last - now_ms()).max(0) as u64)
            };
            let time = std::time::Duration::from_millis(left.unwrap_or(0));
            tokio::select! {
                () = returned => {}
                () = tokio::time::sleep(time), if left.is_some() => {
                    let text = "The time is nearly up. The background tasks have not come back, and their reports will not be waited for.";
                    self.tell(text.to_owned(), None);
                }
            }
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
    if let Some(input) = &finished.input {
        payload["input"] = input.clone();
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

/// The questions that wait, as the client reads them.
fn open_questions(questions: &Questions) -> Vec<Value> {
    let open = questions.open();
    open.map(|it| {
        json!({
            "id": it.id, "question": it.question, "why": it.why, "options": it.options, "at": it.at,
        })
    })
    .collect()
}

/// The request for a last answer, when a limit of the run or of the goal is reached.
fn last_answer_due(state: &State) -> Option<String> {
    let cost = state.transcript.usage.cost_usd;
    let own = state.limits.last_answer(state.turn.steps, cost);
    own.or_else(|| {
        let goal = state.transcript.goal.as_ref()?;
        let limit = goal.over(now_ms())?;
        Some(prompt::LAST_ANSWER.trim().replace("{limit}", &limit))
    })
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

pub fn new_id() -> String {
    uuid::Uuid::now_v7().to_string()
}

/// What a model predicted, when it is a prompt: one line of some words.
fn predicted(text: &str) -> Option<String> {
    let text = text
        .trim()
        .trim_matches(['"', '\'', '«', '»', '“', '”', '`'])
        .trim();
    let fits = !text.is_empty()
        && text.trim_end_matches('.') != "NONE"
        && text.chars().count() <= tuning::SUGGESTION_CHARS
        && !text.chars().any(char::is_control);
    fits.then(|| text.to_owned())
}

/// The first line, cut at a word.
pub fn shortened(text: &str) -> String {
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
