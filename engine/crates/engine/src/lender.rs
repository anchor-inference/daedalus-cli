//! What the engine lends to the tools of `dae-extend`: the client's question to the person, its shell
//! and its way to read files, the small model, a search, a subagent.

use std::collections::HashMap;
use std::path::Path;
use std::sync::{Arc, Mutex, OnceLock, Weak};
use std::time::Instant;

use async_trait::async_trait;
use dae_extend::{Ask, Fork, Gate, Host, Permission, Search, Verdict};
use dae_providers::{SearchReport, SearchRequest};
use protocore::contracts::llm::LLMRequest;
use protocore::ports::contract::ToolContext;
use serde_json::{Map, Value, json};

use crate::agent::Agent;
use crate::host;
use crate::models::{self, Catalogue, Model};
use crate::prompt;
use crate::session::{Session, new_id};
use crate::side;
use crate::tools::{Call, dispatch, task};
use crate::transcript::user_message;
use crate::usage::Spent;

/// A call of an extension's tool that is running: the tool asks with its id alone.
struct Running {
    agent: Arc<Agent>,
    hook: Option<Permission>,
    granted: Vec<String>,
}

#[derive(Default)]
pub struct Lender {
    /// Set when the session is made: its tools are made before it.
    session: OnceLock<Weak<Session>>,
    running: Mutex<HashMap<String, Running>>,
}

/// Holds a call in the list for as long as it runs.
pub struct Held<'a>(&'a Lender, String);

impl Drop for Held<'_> {
    fn drop(&mut self) {
        self.0.running.lock().unwrap().remove(&self.1);
    }
}

impl Lender {
    pub fn belongs_to(&self, session: Weak<Session>) {
        let _ = self.session.set(session);
    }

    pub fn hold(&self, call: &Call) -> Held<'_> {
        let running = Running {
            agent: Arc::clone(&call.agent),
            hook: call.hook,
            granted: call.granted.clone(),
        };
        self.running
            .lock()
            .unwrap()
            .insert(call.id.clone(), running);
        Held(self, call.id.clone())
    }

    fn session(&self) -> Result<Arc<Session>, String> {
        let session = self.session.get().and_then(Weak::upgrade);
        session.ok_or_else(|| "The session is closed".to_owned())
    }

    /// Who asks. The core knows a conversation by its key, and hands that out as the session's id; a
    /// command the person typed is expanded before any agent runs.
    fn agent(&self, key: &str) -> Result<Arc<Agent>, String> {
        let running = self.running.lock().unwrap();
        let mut agents = running.values().map(|running| &running.agent);
        if let Some(agent) = agents.find(|agent| agent.session_key == key) {
            return Ok(Arc::clone(agent));
        }
        drop(running);
        Ok(self.session()?.bystander())
    }

    /// One of the client's tools, with the hooks and the rules it always has.
    async fn hand(
        &self,
        key: &str,
        name: &str,
        input: Map<String, Value>,
        allowed: &[String],
    ) -> Result<String, String> {
        let agent = self.agent(key)?;
        // Not the agent's own list: a skill may look where its reader has no tool to.
        let hand = agent.session.toolbox().get(name).cloned();
        let hand = hand.ok_or_else(|| format!("there is no {name} here"))?;
        let call = Call {
            id: new_id(),
            input,
            cx: host::outside(),
            context: ToolContext::new("local", &agent.run_id, &agent.session_key),
            agent,
            hook: None,
            asked: None,
            granted: allowed.to_vec(),
        };
        let outcome = dispatch::run(&hand, call).await;
        if outcome.is_error {
            Err(outcome.text)
        } else {
            Ok(outcome.text)
        }
    }
}

fn object(value: Value) -> Map<String, Value> {
    match value {
        Value::Object(map) => map,
        _ => Map::new(),
    }
}

#[async_trait]
impl Gate for Lender {
    async fn permit(&self, ask: Ask) -> Verdict {
        let Ok(session) = self.session() else {
            return Verdict::Deny(None);
        };
        let mut params = json!({
            "session_id": session.id,
            "call_id": ask.call_id,
            "name": ask.name,
            "input": ask.input,
            "read_only": ask.read_only,
            "title": ask.title,
        });
        if let Some(running) = self.running.lock().unwrap().get(&ask.call_id) {
            rights(&mut params, &running.agent, running.hook, &running.granted);
        }
        let peer = &session.engine.peer;
        match peer.request("permission.request", params).await {
            Ok(answer) if answer["decision"] == "allow" => Verdict::Allow,
            Ok(answer) => Verdict::Deny(answer["message"].as_str().map(str::to_owned)),
            Err(problem) => Verdict::Deny(Some(problem.message)),
        }
    }
}

/// What a hook and the skills in use said of a call, for the client's guard.
pub fn rights(params: &mut Value, by: &Agent, hook: Option<Permission>, granted: &[String]) {
    if let Some(mode) = by.mode {
        params["mode"] = json!(mode.name());
    }
    if let Some(hook) = hook {
        params["hook"] = json!(hook);
    }
    if !granted.is_empty() {
        params["granted"] = json!(granted);
    }
}

/// The first of these models whose provider searches, and what it found; `None` when none does.
pub async fn by_model(
    catalogue: &dyn Catalogue,
    ids: impl IntoIterator<Item = String>,
    search: Search,
) -> Result<Option<(Model, SearchReport)>, String> {
    let mut models = ids.into_iter().filter_map(|id| catalogue.model(&id));
    let Some(model) = models.find(|model| model.search) else {
        return Ok(None);
    };
    let request = SearchRequest {
        prompt: prompt::search(&search.query, search.time_range),
        allowed_domains: search.allowed_domains,
        blocked_domains: search.blocked_domains,
    };
    let report = catalogue.search(&model.id, &request).await;
    let report = report.map_err(|problem| problem.message)?;
    Ok(Some((model, report)))
}

#[async_trait]
impl Host for Lender {
    async fn ask_small(&self, key: &str, prompt: String) -> Result<String, String> {
        let agent = self.agent(key)?;
        let session = &agent.session;
        let current = agent.choice().model;
        let model = session.small_model(&current).unwrap_or(current);
        let cache = format!("{}-ask", session.id);
        let opened = models::open(session.catalogue.as_ref(), &model, &cache, None)
            .map_err(|problem| problem.message)?;
        let name = models::wire_name(&opened.model.id);
        let mut request = LLMRequest::new(name, vec![user_message(prompt)]);
        request.max_tokens = opened.model.max_output_tokens.min(8_000);
        let asked = side::ask(&agent, &opened, request, "ask").await;
        asked.map_err(|failure| models::problem_of(&failure, &opened.model.provider).message)
    }

    async fn shell(&self, key: &str, command: &str, allowed: &[String]) -> Result<String, String> {
        let input = object(json!({"command": command, "description": "Gather what a skill needs"}));
        self.hand(key, "Bash", input, allowed).await
    }

    async fn read(&self, key: &str, path: &Path) -> Result<String, String> {
        let input = object(json!({"file_path": path}));
        self.hand(key, "Read", input, &[]).await
    }

    async fn search(&self, key: &str, search: Search) -> Result<Option<String>, String> {
        let agent = self.agent(key)?;
        let session = &agent.session;
        let current = agent.choice().model;
        // The small model reads what it finds well enough, where its provider can search.
        let ids = session.small_model(&current).into_iter().chain([current]);
        let began = Instant::now();
        let found = by_model(session.catalogue.as_ref(), ids, search).await?;
        Ok(found.map(|(model, report)| {
            let took = began.elapsed().as_millis() as i64;
            session.spend(&Spent::new(&model, &report.usage, took, false));
            report.text
        }))
    }

    fn notice(&self, text: &str) {
        if let Ok(session) = self.session() {
            session.emit("notice", json!({"level": "warning", "text": text}));
        }
    }

    async fn fork(&self, fork: Fork) -> Result<String, String> {
        let agent = self.agent(&fork.session_id)?;
        if agent.stage.parent().is_some() {
            return Err("A helper cannot start another helper: do it yourself.".to_owned());
        }
        let outcome = task::fork(&agent, fork).await;
        if outcome.is_error {
            Err(outcome.text)
        } else {
            Ok(outcome.text)
        }
    }
}
