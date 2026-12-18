//! Which models there are and how to reach one: `dae-providers`, or the script of a test.

use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
pub use dae_providers::{Callbacks, Model, Retry};
use dae_providers::{ProviderInfo, ProviderProblem, TokenUsage};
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
    })
}

/// Ask the providers for their lists. It goes on alone when the wait is over.
pub async fn refresh(catalogue: &Arc<dyn Catalogue>) {
    let catalogue = Arc::clone(catalogue);
    let asked = tokio::spawn(async move { catalogue.refresh().await });
    let _ = tokio::time::timeout(REFRESH_PATIENCE, asked).await;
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
