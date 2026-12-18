//! The methods of `docs/engine-protocol.md`, each answered by whoever owns it.

use std::collections::{BTreeMap, HashMap};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, OnceLock};

use async_trait::async_trait;
use dae_extend::{
    CommandLine, Compaction, Config, Env, Extensions, GoalLimits, Host, Keys, Own, Roots, Search,
    Searcher,
};
use futures::FutureExt as _;
use futures::future::BoxFuture;
use protocore::ports::tools::Tool;
use serde::Deserialize;
use serde_json::{Map, Value, json};
use tokio_util::sync::CancellationToken;

use crate::history::{self, Words};
use crate::import::{Import, import};
use crate::journal::{self, Journal};
use crate::lender;
use crate::models::{self, Catalogue};
use crate::protocol::{OpenParams, PROTOCOL, Problem, Reason, SendParams, ToolSpec, params};
use crate::questions::Answer as Answered;
use crate::rpc::{Answer, Peer, Service};
use crate::script::Scripted;
use crate::session::Session;
use crate::transcript::Record;

/// What all sessions share.
pub struct Engine {
    pub peer: Arc<Peer>,
    pub catalogue: Arc<dyn Catalogue>,
    /// The person's own configuration, for what is asked without a session.
    pub config: Config,
    pub data_dir: PathBuf,
    config_dir: PathBuf,
    credentials: Keys,
    searcher: Searcher,
    script: Option<Arc<Scripted>>,
}

impl Engine {
    /// The keys this program knows of, which nothing brought back from a past conversation may show.
    pub fn keys(&self) -> Vec<String> {
        self.credentials.all().into_values().collect()
    }

    /// Everything the person and the project add for the folder of a session.
    pub fn extensions(&self, asked: &OpenParams) -> Arc<Extensions> {
        let roots = Roots {
            cwd: PathBuf::from(&asked.cwd),
            command_line: CommandLine {
                settings: asked.settings.clone(),
                mcp_servers: asked.mcp_servers.clone(),
            },
            credentials: self.credentials.clone(),
            ..roots(&self.config_dir, &self.data_dir)
        };
        Extensions::load(roots, asked.trusted)
    }

    /// The models of a session: the shared ones, unless its folder configures other providers.
    pub fn catalogue_for(&self, providers: &Map<String, Value>) -> Arc<dyn Catalogue> {
        if self.script.is_some() || *providers == self.config.providers {
            return Arc::clone(&self.catalogue);
        }
        let credentials = self.credentials.all();
        let own = dae_providers::Catalogue::new(providers, credentials, &self.data_dir);
        Arc::new(own)
    }

    pub fn scripted_tools(&self) -> impl Iterator<Item = Arc<dyn Tool>> {
        self.script.iter().flat_map(|script| script.tools())
    }
}

/// Where things lie on this machine. Read when a session opens: the variables of the process do not
/// change, but the person's files do.
fn roots(config_dir: &Path, data_dir: &Path) -> Roots {
    Roots {
        cwd: config_dir.to_owned(),
        config_dir: config_dir.to_owned(),
        data_dir: data_dir.to_owned(),
        home: std::env::home_dir(),
        env: Env::of_process(),
        credentials: Keys::default(),
        command_line: CommandLine::default(),
    }
}

pub struct Server {
    peer: Arc<Peer>,
    /// Models from a script instead of the configured ones.
    script: Option<Arc<Scripted>>,
    engine: OnceLock<Arc<Engine>>,
    sessions: Mutex<HashMap<String, Arc<Session>>>,
    over: CancellationToken,
}

#[derive(Deserialize)]
struct Initialize {
    protocol: u32,
    #[serde(default)]
    client: journal::Client,
    config_dir: PathBuf,
    data_dir: PathBuf,
    #[serde(default)]
    log_file: Option<PathBuf>,
    #[serde(default)]
    credentials: BTreeMap<String, String>,
}

/// Whose extensions are meant: an open session's, or those a session in the folder would have.
#[derive(Deserialize)]
struct Placed {
    #[serde(default)]
    session_id: String,
    cwd: Option<String>,
    #[serde(default)]
    trusted: bool,
}

#[derive(Deserialize)]
struct Named {
    session_id: String,
    #[serde(default)]
    id: String,
    #[serde(default)]
    title: String,
    #[serde(default)]
    text: String,
    #[serde(default)]
    prompt_id: String,
    #[serde(default)]
    summarize: bool,
    #[serde(default)]
    after: usize,
    #[serde(default)]
    guard: String,
    #[serde(default)]
    tools: Vec<ToolSpec>,
    #[serde(default)]
    model: String,
    #[serde(default)]
    effort: Option<String>,
    #[serde(default)]
    focus: Option<String>,
    #[serde(default)]
    compaction: Option<Compaction>,
    #[serde(default)]
    limits: GoalLimits,
    #[serde(default)]
    name: String,
    #[serde(default)]
    args: String,
    #[serde(default)]
    client_id: String,
}

impl Server {
    pub fn new(peer: Arc<Peer>, script: Option<Arc<Scripted>>, over: CancellationToken) -> Self {
        Self {
            peer,
            script,
            engine: OnceLock::new(),
            sessions: Mutex::default(),
            over,
        }
    }

    fn engine(&self) -> Result<&Arc<Engine>, Problem> {
        self.engine
            .get()
            .ok_or_else(|| Problem::invalid("`initialize` comes first"))
    }

    fn initialize(&self, asked: Initialize) -> Answer {
        if asked.protocol != PROTOCOL {
            let message = format!(
                "the client speaks protocol {}, this engine {PROTOCOL}: install both from one archive",
                asked.protocol
            );
            return Err(Problem::invalid(message));
        }
        if let Some(path) = &asked.log_file {
            log_to(path);
        }
        journal::introduce(asked.client);
        let roots = Roots {
            credentials: asked.credentials.clone().into(),
            ..roots(&asked.config_dir, &asked.data_dir)
        };
        let config = Config::personal(&roots);
        let searcher = Searcher::new(&roots, &config.env);
        let catalogue: Arc<dyn Catalogue> = match &self.script {
            Some(script) => script.clone(),
            None => Arc::new(dae_providers::Catalogue::new(
                &config.providers,
                asked.credentials,
                &asked.data_dir,
            )),
        };
        tokio::spawn({
            let catalogue = Arc::clone(&catalogue);
            async move { catalogue.refresh().await }
        });
        let engine = Engine {
            peer: Arc::clone(&self.peer),
            catalogue,
            config,
            data_dir: asked.data_dir,
            config_dir: asked.config_dir,
            credentials: roots.credentials,
            searcher,
            script: self.script.clone(),
        };
        if self.engine.set(Arc::new(engine)).is_err() {
            return Err(Problem::invalid("already initialized"));
        }
        Ok(json!({"protocol": PROTOCOL, "engine": {
            "version": env!("CARGO_PKG_VERSION"), "core_version": protocore::VERSION,
        }}))
    }

    fn session(&self, id: &str) -> Result<Arc<Session>, Problem> {
        let sessions = self.sessions.lock().unwrap();
        sessions.get(id).cloned().ok_or_else(|| {
            Problem::new(
                Reason::UnknownSession,
                format!("the session {id} is not open"),
            )
        })
    }

    fn session_of(&self, asked: &Value) -> Result<Arc<Session>, Problem> {
        self.session(asked["session_id"].as_str().unwrap_or_default())
    }

    async fn open(&self, asked: OpenParams, cleared: bool) -> Answer {
        if asked.cwd.is_empty() {
            return Err(Problem::invalid("a session needs a `cwd`"));
        }
        let session = Session::open(Arc::clone(self.engine()?), asked, cleared).await?;
        let mut opened = session.opened();
        let wrong = session.extensions.notices().into_iter();
        let wrong = wrong.map(|notice| notice.to_string());
        let notices = wrong
            .chain(session.doubt.clone())
            .chain(session.catalogue.warnings().iter().cloned())
            .map(|text| json!({"kind": "notice", "payload": {"level": "warning", "text": text}}));
        if let Some(history) = opened["history"].as_array_mut() {
            history.extend(notices);
        }
        self.sessions
            .lock()
            .unwrap()
            .insert(session.id.clone(), session);
        Ok(opened)
    }

    /// The models of a session's folder, or of the person's own configuration.
    async fn models(&self, asked: &Value) -> Answer {
        let engine = self.engine()?;
        let session = match asked["session_id"].as_str() {
            Some(id) => Some(self.session(id)?),
            None => None,
        };
        let (catalogue, config) = match &session {
            Some(session) => (&session.catalogue, session.extensions.config()),
            None => (&engine.catalogue, &engine.config),
        };
        models::refresh(catalogue).await;
        let id = |model: models::Model| model.id;
        let default = config.model.clone();
        let default = default.or_else(|| catalogue.default_model().map(id));
        let small = config.small_model.clone();
        let small = small.or_else(|| catalogue.small_model(default.as_ref()?).map(id));
        Ok(json!({"default": default, "small": small, "models": catalogue.models()}))
    }

    fn list(&self, asked: &Value) -> Answer {
        let engine = self.engine()?;
        let limit = asked["limit"].as_u64().unwrap_or(100) as usize;
        let query = asked["query"].as_str().unwrap_or_default();
        let cwd = asked["cwd"].as_str();
        Ok(json!({"sessions": journal::list(&engine.data_dir, cwd, query, limit)}))
    }

    /// Past conversations by what was said in them, for the person.
    async fn search_history(&self, asked: Value) -> Answer {
        let engine = Arc::clone(self.engine()?);
        let search = history::Search {
            words: Words::new(asked["query"].as_str().unwrap_or_default()),
            folder: asked["cwd"].as_str().map(str::to_owned),
            limit: asked["limit"].as_u64().unwrap_or(100) as usize,
            keys: engine.keys(),
            ..history::Search::default()
        };
        let work = move || history::search(&engine.data_dir, &search);
        let found = tokio::task::spawn_blocking(work).await;
        let found = found.map_err(|error| Problem::internal(error.to_string()))?;
        Ok(json!({"sessions": found}))
    }

    fn set_credential(&self, engine: &Engine, provider: &str, key: Option<String>) {
        engine.credentials.set(provider, key.clone());
        if let Some(service) = provider.strip_prefix("search:") {
            engine.searcher.forget_fault(service);
            return;
        }
        engine.catalogue.set_credential(provider, key.clone());
        for session in self.sessions.lock().unwrap().values() {
            session.catalogue.set_credential(provider, key.clone());
        }
    }

    /// What can be answered without waiting: done in the order it was asked.
    fn at_once(&self, method: &str, value: &Value) -> Option<Answer> {
        let answer = match method {
            "initialize" => params(value.clone()).and_then(|asked| self.initialize(asked)),
            "credentials.set" => self.engine().map(|engine| {
                let key = value["key"].as_str().map(str::to_owned);
                let provider = value["provider"].as_str().unwrap_or_default();
                self.set_credential(engine, provider, key);
                json!({})
            }),
            "session.list" => self.list(value),
            "turn.send" => params::<SendParams>(value.clone()).and_then(|sent| {
                let session = self.session(&sent.session_id)?;
                Ok(json!({"queued": session.send(sent, None)?}))
            }),
            "questions.answer" => self.session_of(value).and_then(|session| {
                let answers: Vec<Answered> = params(value["answers"].clone())?;
                session.answer_questions(&answers)
            }),
            "turn.interrupt"
            | "queue.withdraw"
            | "session.set_model"
            | "session.set_guard"
            | "session.set_tools"
            | "session.set_notes"
            | "session.tell"
            | "session.set_compaction"
            | "session.usage"
            | "session.context"
            | "session.messages"
            | "session.prompts"
            | "session.compact"
            | "session.rename"
            | "session.delete"
            | "goal.set"
            | "goal.pause"
            | "goal.resume"
            | "goal.clear"
            | "job.changed" => params::<Named>(value.clone())
                .and_then(|asked| self.of_session(method, asked, value)),
            _ => return None,
        };
        Some(answer)
    }

    fn of_session(&self, method: &str, asked: Named, value: &Value) -> Answer {
        let data_dir = &self.engine()?.data_dir;
        let session = match self.session(&asked.session_id) {
            Ok(session) => session,
            // These two are for the list of all sessions, open or not.
            Err(_) if method == "session.rename" => {
                let record = Record::Title { title: asked.title };
                Journal::amend(data_dir, &asked.session_id, &record)?;
                return Ok(json!({}));
            }
            Err(_) if method == "session.delete" => {
                Journal::delete(data_dir, &asked.session_id)?;
                return Ok(json!({}));
            }
            Err(problem) => return Err(problem),
        };
        match method {
            "turn.interrupt" => session.interrupt()?,
            "queue.withdraw" => return Ok(json!({"text": session.withdraw(&asked.id)?})),
            "session.set_model" => {
                let choice = session.set_model(&asked.model, asked.effort)?;
                return Ok(json!({"model": choice.model, "effort": choice.effort}));
            }
            "session.set_guard" => session.set_guard(asked.guard),
            "session.set_tools" => session.set_tools(asked.tools)?,
            "session.set_notes" => session.set_notes(asked.text),
            "session.tell" => session.tell(asked.text, None),
            "session.set_compaction" => {
                session.set_compaction(asked.compaction)?;
                return Ok(session.context());
            }
            "session.usage" => return Ok(json!(session.usage())),
            "session.context" => return Ok(session.context()),
            "session.messages" => return Ok(session.messages(asked.after)),
            "session.prompts" => return Ok(session.prompts()),
            "session.compact" => {
                let until = Some(asked.prompt_id.as_str()).filter(|id| !id.is_empty());
                session.compact(asked.focus.unwrap_or_default(), until)?;
            }
            "session.rename" => session.rename(asked.title),
            "session.delete" => {
                return Err(Problem::new(
                    Reason::Busy,
                    "the session is open: close it first",
                ));
            }
            "goal.set" if asked.text.trim().is_empty() => return session.limit_goal(&asked.limits),
            "goal.set" => return session.set_goal(&asked.limits, params(value.clone())?),
            "goal.pause" => return session.pause_goal(),
            "goal.resume" => return session.resume_goal(),
            "goal.clear" => return Ok(session.clear_goal()),
            "job.changed" => session.job_changed(value),
            _ => unreachable!("every method listed in `at_once` is answered here"),
        }
        Ok(json!({}))
    }

    async fn later(&self, method: &str, value: Value) -> Answer {
        match method {
            "models.list" => self.models(&value).await,
            "providers.list" => {
                let engine = self.engine()?;
                // A local server is ready when it answers, and nobody may have asked it yet.
                models::refresh(&engine.catalogue).await;
                Ok(json!({"providers": engine.catalogue.providers()}))
            }
            "session.open" => self.open(params(value)?, false).await,
            "session.search" => self.search_history(value).await,
            "session.history" => {
                let asked: Named = params(value)?;
                let found = Journal::look(&self.engine()?.data_dir, &asked.session_id)?;
                Ok(json!({"history": found.screen}))
            }
            "session.import" => {
                let asked: Import = params(value)?;
                let engine = Arc::clone(self.engine()?);
                let writing = tokio::task::spawn_blocking(move || {
                    import(&engine.data_dir, engine.catalogue.as_ref(), &asked)
                });
                let id = writing
                    .await
                    .map_err(|error| Problem::internal(error.to_string()))??;
                Ok(json!({"session_id": id}))
            }
            "session.close" => {
                let asked: Named = params(value)?;
                let session = self.session(&asked.session_id)?;
                session.close().await;
                self.sessions.lock().unwrap().remove(&asked.session_id);
                Ok(json!({}))
            }
            "session.clear" => {
                let asked: Named = params(value)?;
                let session = self.session(&asked.session_id)?;
                // Its last hooks before the first ones of the next: what the one leaves the other may
                // read.
                session.leave("clear").await;
                let cleared = self.open(session.another(), true).await?;
                session.close().await;
                self.sessions.lock().unwrap().remove(&asked.session_id);
                Ok(json!({"session": cleared["session"], "history": []}))
            }
            "session.rewind" => {
                let asked: Named = params(value)?;
                let session = self.session(&asked.session_id)?;
                session.rewind(&asked.prompt_id, asked.summarize).await
            }
            "btw.ask" => {
                let asked: Named = params(value)?;
                let text = self.session(&asked.session_id)?.aside(&asked.text).await?;
                Ok(json!({"text": text}))
            }
            "prompt.suggest" => {
                let asked: Named = params(value)?;
                let text = self.session(&asked.session_id)?.suggest().await;
                Ok(json!({"text": text.unwrap_or_default()}))
            }
            "providers.check" => {
                let provider = value["provider"].as_str().unwrap_or_default();
                let key = value["key"].as_str();
                Ok(match self.engine()?.catalogue.check(provider, key).await {
                    Ok(Some(models)) => json!({"ok": true, "models": models}),
                    Ok(None) => json!({"ok": true}),
                    Err(problem) => {
                        json!({"ok": false, "error": Problem::from(problem).to_event()})
                    }
                })
            }
            "web.services" => Ok(json!(self.engine()?.searcher.list())),
            "web.search" => self.search_web(params(value)?).await,
            "command.run" => {
                let asked: Named = params(value)?;
                let session = self.session(&asked.session_id)?;
                session
                    .command(&asked.name, &asked.args, asked.client_id)
                    .await?;
                Ok(json!({}))
            }
            "commands.list" | "agents.list" | "hooks.list" | "memory.files" | "skills.list"
            | "skills.set_enabled" | "mcp.list" | "mcp.restart" | "mcp.set_enabled"
            | "mcp.login" => {
                let asked: Placed = params(value.clone())?;
                // `dae skills` asks without a conversation, which would need a provider first.
                let extensions = match &asked.cwd {
                    Some(cwd) => self.engine()?.extensions(&OpenParams {
                        cwd: cwd.clone(),
                        trusted: asked.trusted,
                        ..OpenParams::default()
                    }),
                    None => Arc::clone(&self.session(&asked.session_id)?.extensions),
                };
                let answer = extensions.call(method, &value).await;
                let answer = answer.expect("every method listed here is the extensions'");
                answer.map_err(Problem::invalid)
            }
            // It asks nothing of this machine but the files it names, so it needs no folder either.
            "extensions.inspect" => {
                let found = dae_extend::inspect(&value["package"]);
                found.map_err(Problem::invalid)
            }
            "extensions.reload" => {
                let asked: Named = params(value)?;
                self.session(&asked.session_id)?.reload_extensions();
                Ok(json!({}))
            }
            "hook.run" => {
                let asked: Named = params(value.clone())?;
                let session = self.session(&asked.session_id)?;
                let answer = session.hook_of_client(&value).await;
                answer.map_err(Problem::invalid)
            }
            "shutdown" => {
                self.close_all().await;
                self.over.cancel();
                Ok(json!({}))
            }
            _ => Err(Problem::invalid(format!("there is no method {method}")).with_code(-32601)),
        }
    }

    /// A search the person asked for themselves, with what the agent would use.
    async fn search_web(&self, asked: SearchParams) -> Answer {
        let engine = self.engine()?;
        let session = asked.session_id.map(|id| self.session(&id)).transpose()?;
        if session.is_none() && asked.service.as_deref().is_none_or(|id| id == "model") {
            models::refresh(&engine.catalogue).await;
        }
        let own = OfModel { engine, session };
        let searcher = &engine.searcher;
        let answered = match &asked.service {
            Some(id) => searcher.try_one(id, asked.key, &asked.ask, &own).await,
            None => searcher.search(&asked.ask, &own).await,
        };
        Ok(json!(answered.map_err(Problem::invalid)?))
    }

    /// Interrupt what runs, so that the session files end as a person's interruption would end them.
    pub async fn close_all(&self) {
        let sessions: Vec<Arc<Session>> = self
            .sessions
            .lock()
            .unwrap()
            .drain()
            .map(|(_, session)| session)
            .collect();
        futures::future::join_all(sessions.iter().map(|session| session.close())).await;
    }
}

#[derive(Deserialize)]
struct SearchParams {
    #[serde(flatten)]
    ask: Search,
    /// Only this one, whatever is known of it.
    #[serde(default)]
    service: Option<String>,
    /// Tried in place of the key it has.
    #[serde(default)]
    key: Option<String>,
    #[serde(default)]
    session_id: Option<String>,
}

/// The own search of a session's model, or of the model a new session would have.
struct OfModel<'a> {
    engine: &'a Engine,
    session: Option<Arc<Session>>,
}

#[async_trait]
impl Own for OfModel<'_> {
    async fn search(&self, ask: &Search) -> Result<Option<String>, String> {
        if let Some(session) = &self.session {
            return session.lender.search(&session.id, ask.clone()).await;
        }
        let Engine {
            catalogue, config, ..
        } = self.engine;
        let model = config.model.clone();
        let Some(model) = model.or_else(|| Some(catalogue.default_model()?.id)) else {
            return Ok(None);
        };
        let small = config.small_model.clone();
        let small = small.or_else(|| Some(catalogue.small_model(&model)?.id));
        let ids = small.into_iter().chain([model]);
        let found = lender::by_model(catalogue.as_ref(), ids, ask.clone()).await?;
        Ok(found.map(|(_, report)| report.text))
    }
}

impl Service for Server {
    fn call(self: Arc<Self>, method: String, value: Value) -> BoxFuture<'static, Answer> {
        async move {
            match self.at_once(&method, &value) {
                Some(answer) => answer,
                None => self.later(&method, value).await,
            }
        }
        .boxed()
    }
}

fn log_to(path: &Path) {
    if let Some(dir) = path.parent() {
        let _ = journal::private_dir(dir);
    }
    let mut options = std::fs::OpenOptions::new();
    options.create(true).append(true);
    journal::private(&mut options);
    let Ok(file) = options.open(path) else { return };
    let filter = tracing_subscriber::EnvFilter::try_from_env("DAE_LOG")
        .unwrap_or_else(|_| tracing_subscriber::EnvFilter::new("warn"));
    let _ = tracing_subscriber::fmt()
        .with_env_filter(filter)
        .with_ansi(false)
        .with_writer(Mutex::new(file))
        .try_init();
}
