//! Which models there are and how to reach one: `dae-providers`, or the script of a test.

use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
pub use dae_providers::{Callbacks, Model, Retry};
use dae_providers::{
    PromptCache, ProviderInfo, ProviderProblem, SearchReport, SearchRequest, TokenUsage,
};
use protocore::contracts::llm::LlmError;
use protocore::ports::llm::LlmProvider;
use serde_json::{Value, json};

use crate::protocol::{Problem, Reason};

/// How long somebody who waits for the list of models waits for the providers' own lists.
const REFRESH_PATIENCE: Duration = Duration::from_millis(1_500);

#[async_trait]
pub trait Catalogue: Send + Sync {
    /// The models of the providers that have what they need.
    fn models(&self) -> Vec<Model>;
    fn model(&self, id: &str) -> Option<Model>;
    /// The model to use when the person set none.
    fn default_model(&self) -> Option<Model>;
    /// The cheap model that belongs to `id`; `id` itself when there is none.
    fn small_model(&self, id: &str) -> Option<Model>;
    fn open_with(
        &self,
        id: &str,
        session_key: &str,
        callbacks: Callbacks,
    ) -> Result<dae_providers::Opened, ProviderProblem>;
    /// The answer of the web search that the model's provider has.
    async fn search(
        &self,
        model: &str,
        request: &SearchRequest,
    ) -> Result<SearchReport, ProviderProblem>;
    fn providers(&self) -> Vec<ProviderInfo>;
    async fn check(
        &self,
        provider: &str,
        key: Option<&str>,
    ) -> Result<Option<usize>, ProviderProblem>;
    fn set_credential(&self, provider: &str, key: Option<String>);
    /// What is wrong with the configuration, for the person.
    fn warnings(&self) -> &[String];
    async fn refresh(&self);
}

#[async_trait]
impl Catalogue for dae_providers::Catalogue {
    fn models(&self) -> Vec<Model> {
        self.models()
    }
    fn model(&self, id: &str) -> Option<Model> {
        self.model(id)
    }
    fn default_model(&self) -> Option<Model> {
        self.default_model()
    }
    fn small_model(&self, id: &str) -> Option<Model> {
        self.small_model(id)
    }
    fn open_with(
        &self,
        id: &str,
        session_key: &str,
        callbacks: Callbacks,
    ) -> Result<dae_providers::Opened, ProviderProblem> {
        self.open_with(id, session_key, callbacks)
    }
    async fn search(
        &self,
        model: &str,
        request: &SearchRequest,
    ) -> Result<SearchReport, ProviderProblem> {
        self.search(model, request).await
    }
    fn providers(&self) -> Vec<ProviderInfo> {
        self.providers()
    }
    async fn check(
        &self,
        provider: &str,
        key: Option<&str>,
    ) -> Result<Option<usize>, ProviderProblem> {
        self.check(provider, key).await
    }
    fn set_credential(&self, provider: &str, key: Option<String>) {
        self.set_credential(provider, key);
    }
    fn warnings(&self) -> &[String] {
        self.warnings()
    }
    async fn refresh(&self) {
        self.refresh().await;
    }
}

/// A model ready to be asked.
pub struct Opened {
    pub llm: Arc<dyn LlmProvider>,
    pub model: Model,
    pub counted: Counted,
    /// The provider's prompt cache, where reading an entry keeps it.
    pub cache: Option<Arc<dyn PromptCache>>,
}

/// What the provider said the last request used. The core's own account of it leaves out the price
/// a provider reports and what it keeps in its cache for longer.
#[derive(Clone, Default)]
pub struct Counted(Arc<Mutex<Option<TokenUsage>>>);

impl Counted {
    pub fn take(&self) -> Option<TokenUsage> {
        self.0.lock().unwrap().take()
    }
}

pub type OnRetry = Arc<dyn Fn(Retry) + Send + Sync>;

/// Open a model for one conversation: `session_key` keeps it on one cache where a provider has
/// several. Images are `data:` addresses in the messages, so nothing has to load them.
pub fn open(
    catalogue: &dyn Catalogue,
    id: &str,
    session_key: &str,
    on_retry: Option<OnRetry>,
) -> Result<Opened, Problem> {
    let counted = Counted::default();
    let slot = Arc::clone(&counted.0);
    let callbacks = Callbacks {
        on_retry,
        on_usage: Some(Arc::new(move |usage| *slot.lock().unwrap() = Some(usage))),
        ..Callbacks::default()
    };
    let opened = catalogue.open_with(id, session_key, callbacks)?;
    Ok(Opened {
        llm: opened.llm,
        model: opened.model,
        counted,
        cache: opened.cache,
    })
}

/// Ask the providers for their lists. It goes on alone when the wait is over.
pub async fn refresh(catalogue: &Arc<dyn Catalogue>) {
    let catalogue = Arc::clone(catalogue);
    let asked = tokio::spawn(async move { catalogue.refresh().await });
    let _ = tokio::time::timeout(REFRESH_PATIENCE, asked).await;
}

/// A model nobody here knows, with what is wrong about its provider's entry: a mistake there is the
/// usual reason, and this may be all the person gets to see.
pub fn unknown(catalogue: &dyn Catalogue, id: &str) -> Problem {
    let entry = format!("providers.{}:", id.split('/').next().unwrap_or_default());
    let mut message = format!("there is no model {id}");
    for warning in catalogue.warnings() {
        if warning.starts_with(&entry) {
            message.push_str(&format!(" ({warning})"));
        }
    }
    Problem::new(Reason::UnknownModel, message)
}

/// The `retry` event.
pub fn retry_event(attempt: u32, max: u32, wait: Duration, problem: &Problem) -> Value {
    json!({
        "attempt": attempt,
        "max": max,
        "in_ms": wait.as_millis() as u64,
        "reason": problem.reason,
        "message": problem.message,
    })
}

/// Whose habits a model has, for the tools that are offered to some models only.
pub fn family(model_id: &str) -> &'static str {
    let name = model_id
        .rsplit('/')
        .next()
        .unwrap_or(model_id)
        .to_lowercase();
    let numbered = |prefix: &str| {
        name.strip_prefix(prefix)
            .is_some_and(|rest| rest.starts_with(|c: char| c.is_ascii_digit()))
    };
    if name.contains("claude") {
        "anthropic"
    } else if name.contains("gpt") || name.contains("codex") || numbered("o") {
        "openai"
    } else {
        "other"
    }
}

/// The model meant by a name in a skill or an agent's definition: an id, the provider's own name,
/// `small`, or a family such as `haiku`. Many of these files were written for Claude Code, and its
/// cheap family stands for the cheap model of whoever is used here. `None` is the model there is.
pub fn named(
    catalogue: &dyn Catalogue,
    name: &str,
    current: &str,
    small: impl Fn() -> Option<String>,
) -> Option<String> {
    let name = name.trim();
    if let Some(model) = catalogue.model(name) {
        return Some(model.id);
    }
    if name == "small" {
        return small();
    }
    let provider = current.split('/').next().unwrap_or_default();
    let models = catalogue.models();
    let of_provider = models.iter().filter(|model| model.provider == provider);
    let mut fitting: Vec<&Model> = of_provider
        .filter(|model| {
            wire_name(&model.id)
                .split(['-', '/', ':'])
                .any(|part| part == name)
        })
        .collect();
    if let Some(exact) = models.iter().find(|model| wire_name(&model.id) == name) {
        return Some(exact.id.clone());
    }
    fitting.sort_by_key(|model| version(&model.id));
    match fitting.last() {
        Some(newest) => Some(newest.id.clone()),
        None if name == "haiku" => small(),
        None => None,
    }
}

/// The model another program meant by `name`: the same name, whoever provides it here. Programs write
/// a date, a size of the window or their own separators into it.
pub fn alike(catalogue: &dyn Catalogue, name: &str) -> Option<String> {
    let plain = |name: &str| {
        let name = name.rsplit('/').next().unwrap_or(name);
        let name = name.split('[').next().unwrap_or(name).to_lowercase();
        let mut parts: Vec<&str> = name.split(|c: char| !c.is_alphanumeric()).collect();
        parts.pop_if(|part| part.len() == 8 && part.chars().all(|c| c.is_ascii_digit()));
        parts.join("-")
    };
    let wanted = plain(name);
    if wanted.is_empty() {
        return None;
    }
    let models = catalogue.models();
    let usual = catalogue.default_model().map(|model| model.provider);
    let mut same = models.iter().filter(|model| plain(&model.id) == wanted);
    let first = same.clone().next();
    same.find(|model| Some(&model.provider) == usual.as_ref())
        .or(first)
        .map(|model| model.id.clone())
}

/// The numbers of a name in order, without dates: of one family the greatest is the newest.
fn version(id: &str) -> Vec<u32> {
    id.split(|c: char| !c.is_ascii_digit())
        .filter_map(|part| part.parse().ok())
        .filter(|number| *number < 1_000)
        .collect()
}

/// The name a provider knows the model by.
pub fn wire_name(id: &str) -> &str {
    id.split_once('/').map_or(id, |(_, name)| name)
}

impl From<ProviderProblem> for Problem {
    fn from(problem: ProviderProblem) -> Self {
        use dae_providers::Reason as R;
        let reason = match problem.reason {
            R::Unauthorized => Reason::Unauthorized,
            R::RateLimited => Reason::RateLimited,
            R::Overloaded => Reason::Overloaded,
            R::ContextTooLong => Reason::ContextTooLong,
            R::Unreachable => Reason::Unreachable,
            R::UnknownModel => Reason::UnknownModel,
            R::Invalid => Reason::Invalid,
            R::Internal => Reason::Internal,
        };
        let mut told = Self::new(reason, problem.message).of_provider(problem.provider);
        told.retry_after_ms = problem.retry_after.map(|wait| wait.as_millis() as u64);
        told
    }
}

/// A provider's failure as the protocol names it.
pub fn problem_of(failure: &LlmError, provider: &str) -> Problem {
    ProviderProblem::from_llm(provider, failure).into()
}
