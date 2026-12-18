//! The methods of `docs/engine-protocol.md`, each answered by whoever owns it.

use std::collections::{BTreeMap, HashMap};
use std::path::PathBuf;
use std::sync::{Arc, Mutex, OnceLock};

use futures::FutureExt as _;
use futures::future::BoxFuture;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio_util::sync::CancellationToken;

use crate::config::Config;
use crate::extensions::{Bare, Extensions};
use crate::journal::{self, Journal};
use crate::models::{self, Catalogue};
use crate::protocol::{OpenParams, PROTOCOL, Problem, Reason, SendMode, SendParams, params};
use crate::rpc::{Answer, Peer, Service};
use crate::script::Scripted;
use crate::session::Session;
use crate::transcript::Record;

/// What all sessions share.
pub struct Engine {
    pub peer: Arc<Peer>,
    pub catalogue: Arc<dyn Catalogue>,
    pub config: Config,
    pub data_dir: PathBuf,
    script: Option<Arc<Scripted>>,
}

impl Engine {
    pub async fn extensions(&self, _: &OpenParams) -> Arc<dyn Extensions> {
        match &self.script {
            Some(script) => Arc::clone(script) as Arc<dyn Extensions>,
            None => Arc::new(Bare),
        }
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
    config_dir: PathBuf,
    data_dir: PathBuf,
    #[serde(default)]
    log_file: Option<PathBuf>,
    #[serde(default)]
    credentials: BTreeMap<String, String>,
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
    model: String,
    #[serde(default)]
    effort: Option<String>,
    #[serde(default)]
    focus: Option<String>,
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
        let config = Config::read(&asked.config_dir)?;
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

    async fn open(&self, asked: OpenParams) -> Answer {
        if asked.cwd.is_empty() {
            return Err(Problem::invalid("a session needs a `cwd`"));
        }
        let session = Session::open(Arc::clone(self.engine()?), asked).await?;
        let mut opened = session.opened();
        let notices = self.engine()?.catalogue.warnings().iter();
        let notices = notices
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

    async fn models(&self) -> Answer {
        let engine = self.engine()?;
        let catalogue = &engine.catalogue;
        models::refresh(catalogue).await;
        let id = |model: models::Model| model.id;
        let config = &engine.config;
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

    /// What can be answered without waiting: done in the order it was asked.
    fn at_once(&self, method: &str, value: &Value) -> Option<Answer> {
        let answer = match method {
            "initialize" => params(value.clone()).and_then(|asked| self.initialize(asked)),
            "providers.list" => self
                .engine()
                .map(|engine| json!({"providers": engine.catalogue.providers()})),
            "credentials.set" => self.engine().map(|engine| {
                let key = value["key"].as_str().map(str::to_owned);
                let provider = value["provider"].as_str().unwrap_or_default();
                engine.catalogue.set_credential(provider, key);
                json!({})
            }),
            "session.list" => self.list(value),
            "turn.send" => params::<SendParams>(value.clone()).and_then(|sent| {
                let session = self.session(&sent.session_id)?;
                Ok(json!({"queued": session.send(sent, None)?}))
            }),
            "turn.interrupt" | "queue.withdraw" | "session.set_model" | "session.set_guard"
            | "session.usage" | "session.context" | "session.messages" | "session.prompts"
            | "session.compact" | "session.rename" | "session.delete" | "job.changed" => {
                params::<Named>(value.clone())
                    .and_then(|asked| self.of_session(method, asked, value))
            }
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
            "session.usage" => return Ok(json!(session.usage())),
            "session.context" => return Ok(session.context()),
            "session.messages" => return Ok(session.messages(asked.after)),
            "session.prompts" => return Ok(session.prompts()),
            "session.compact" => session.compact(asked.focus.unwrap_or_default())?,
            "session.rename" => session.rename(asked.title),
            "session.delete" => {
                return Err(Problem::new(
                    Reason::Busy,
                    "the session is open: close it first",
                ));
            }
            "job.changed" => session.job_changed(value),
            _ => unreachable!("every method listed in `at_once` is answered here"),
        }
        Ok(json!({}))
    }

    async fn later(&self, method: &str, value: Value) -> Answer {
        match method {
            "models.list" => self.models().await,
            "session.open" => self.open(params(value)?).await,
            "session.history" => {
                let asked: Named = params(value)?;
                let found = Journal::look(&self.engine()?.data_dir, &asked.session_id)?;
                Ok(json!({"history": found.screen}))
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
                let cleared = self.open(session.another()).await?;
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
            "command.run" => {
                let asked: Named = params(value)?;
                let session = self.session(&asked.session_id)?;
                let text = session.extensions.expand(&asked.name, &asked.args).await?;
                let display = format!("/{} {}", asked.name, asked.args)
                    .trim_end()
                    .to_owned();
                let sent = SendParams {
                    session_id: asked.session_id,
                    text,
                    images: Vec::new(),
                    client_id: asked.client_id,
                    mode: SendMode::Auto,
                    context: Vec::new(),
                };
                session.send(sent, Some(display))?;
                Ok(json!({}))
            }
            "commands.list" | "agents.list" | "hooks.list" | "memory.files" | "mcp.list"
            | "mcp.restart" | "mcp.set_enabled" | "mcp.login" => {
                let asked: Named = params(value.clone())?;
                self.session(&asked.session_id)?
                    .extensions
                    .call(method, value)
                    .await
            }
            "shutdown" => {
                self.close_all().await;
                self.over.cancel();
                Ok(json!({}))
            }
            _ => Err(Problem::invalid(format!("there is no method {method}")).with_code(-32601)),
        }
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

fn log_to(path: &std::path::Path) {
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
