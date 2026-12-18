//! Which models there are and how to reach one.
//!
//! `Catalogue` is what `dae-providers` hands the engine. `Plain` behind it speaks chat completions
//! only, from the providers written in the configuration file.

use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};

use async_trait::async_trait;
use base64::Engine as _;
use protocore::contracts::llm::{LlmError, LlmErrorKind, ProviderFailureReason};
use protocore::ports::llm::LlmProvider;
use protocore::ports::native;
use protocore_openai::spec::{ApiKey, EndpointSpec, ReasoningReplay};
use protocore_openai::{OpenAiCompatProvider, ProviderCapabilities, ProviderOptions};
use serde::Deserialize;

use crate::config::Config;
use crate::host::error;
use crate::protocol::{Model, Price, Problem, ProviderInfo, Reason};
use crate::usage::Tokens;

pub struct Opened {
    /// Streams `ProviderDelta`s. The request's `model` is the part of the id after the provider.
    pub llm: Arc<dyn LlmProvider>,
    pub model: Model,
}

#[async_trait]
pub trait Catalogue: Send + Sync {
    /// The models of the providers that have what they need.
    fn models(&self) -> Vec<Model>;
    fn model(&self, id: &str) -> Option<Model>;
    /// `session_key` keeps one conversation on one cache shard where a provider has such a field.
    fn open(&self, id: &str, session_key: &str) -> Result<Opened, Problem>;
    fn providers(&self) -> Vec<ProviderInfo>;
    /// One cheap request with `key`, or with the key in use.
    async fn check(&self, provider: &str, key: Option<String>) -> Result<Vec<Model>, Problem>;
    fn set_credential(&self, provider: &str, key: Option<String>);
}

pub fn cost(price: &Price, tokens: &Tokens) -> f64 {
    (tokens.input as f64 * price.input
        + tokens.output as f64 * price.output
        + tokens.cache_read as f64 * price.cache_read
        + tokens.cache_write as f64 * price.cache_write)
        / 1e6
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

/// A provider's failure as the protocol names it.
pub fn problem_of(failure: &LlmError, provider: &str) -> Problem {
    use ProviderFailureReason as R;
    let verdict = failure.classified.as_ref();
    let reason = match (failure.kind, verdict.map(|verdict| verdict.reason)) {
        (LlmErrorKind::ContextWindowExceeded, _)
        | (_, Some(R::ContextOverflow | R::PayloadTooLarge)) => Reason::ContextTooLong,
        (_, Some(R::Auth | R::AuthPermanent | R::Billing)) => Reason::Unauthorized,
        (LlmErrorKind::RateLimit, _) | (_, Some(R::RateLimit)) => Reason::RateLimited,
        (_, Some(R::Overloaded | R::ServerError)) => Reason::Overloaded,
        (_, Some(R::ModelNotFound)) => Reason::UnknownModel,
        (LlmErrorKind::Timeout | LlmErrorKind::StreamIdle, _)
        | (_, Some(R::Connection | R::Timeout)) => Reason::Unreachable,
        (_, Some(R::FormatError | R::ProviderPolicyBlocked | R::ImageTooLarge)) => Reason::Invalid,
        _ => Reason::Internal,
    };
    let mut problem = Problem::new(reason, failure.message.clone()).of_provider(provider);
    problem.retry_after_ms = verdict
        .and_then(|verdict| verdict.retry_after_seconds)
        .map(|seconds| (seconds * 1000.0) as u64);
    problem
}

/// A provider as the configuration file names it.
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct ProviderSettings {
    pub label: Option<String>,
    pub base_url: String,
    /// The environment variable that holds the key.
    pub env: Option<String>,
    pub models: BTreeMap<String, ModelSettings>,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct ModelSettings {
    pub label: Option<String>,
    pub context_window: Option<i64>,
    pub max_output_tokens: Option<i64>,
    pub efforts: Vec<String>,
    pub default_effort: Option<String>,
    pub images: bool,
    pub price: Option<Price>,
}

/// Chat completions at the addresses the person wrote down.
pub struct Plain {
    providers: BTreeMap<String, ProviderSettings>,
    keys: Mutex<BTreeMap<String, String>>,
}

impl Plain {
    pub fn new(config: &Config, keys: BTreeMap<String, String>) -> Self {
        Self {
            providers: config.providers.clone(),
            keys: Mutex::new(keys),
        }
    }

    fn key(&self, provider: &str) -> Option<String> {
        if let Some(key) = self.keys.lock().unwrap().get(provider) {
            return Some(key.clone());
        }
        let variable = self.providers.get(provider)?.env.as_ref()?;
        std::env::var(variable).ok().filter(|key| !key.is_empty())
    }

    fn configured(&self, provider: &str) -> bool {
        // A local server has no key and names no variable for one.
        let keyless = self
            .providers
            .get(provider)
            .is_some_and(|p| p.env.is_none());
        keyless || self.key(provider).is_some()
    }

    fn describe(provider: &str, name: &str, settings: &ModelSettings) -> Model {
        let window = settings.context_window.unwrap_or(128_000);
        Model {
            id: format!("{provider}/{name}"),
            label: settings.label.clone().unwrap_or_else(|| name.to_owned()),
            provider: provider.to_owned(),
            context_window: window,
            max_output_tokens: settings
                .max_output_tokens
                .unwrap_or((window / 4).min(32_000)),
            efforts: settings.efforts.clone(),
            default_effort: settings.default_effort.clone(),
            images: settings.images,
            price: settings.price.clone(),
        }
    }

    fn endpoint(
        &self,
        provider: &str,
        key: Option<String>,
        images: bool,
    ) -> Result<OpenAiCompatProvider, Problem> {
        let settings = &self.providers[provider];
        let mut spec = EndpointSpec::new(provider, &settings.base_url);
        spec.api_key = ApiKey::new(key.unwrap_or_default());
        let mut able = ProviderCapabilities::default();
        able.reasoning_replay = ReasoningReplay::WhenPresent;
        able.images = images.then(Default::default);
        spec.capabilities = able;
        let options = ProviderOptions {
            image_loader: Some(Arc::new(|_, address| {
                native(async move { inline_image(&address).ok_or_else(|| error("not an image")) })
            })),
            ..Default::default()
        };
        OpenAiCompatProvider::new(spec, options)
            .map_err(|problem| Problem::invalid(problem.to_string()).of_provider(provider))
    }
}

/// The bytes and the type of a `data:` address: images live in the messages themselves.
pub fn inline_image(address: &str) -> Option<(Vec<u8>, String)> {
    let (mime, data) = address.strip_prefix("data:")?.split_once(";base64,")?;
    let data = base64::engine::general_purpose::STANDARD
        .decode(data)
        .ok()?;
    Some((data, mime.to_owned()))
}

#[async_trait]
impl Catalogue for Plain {
    fn models(&self) -> Vec<Model> {
        let ready = self.providers.iter().filter(|(id, _)| self.configured(id));
        ready
            .flat_map(|(id, provider)| {
                let models = provider.models.iter();
                models.map(move |(name, settings)| Self::describe(id, name, settings))
            })
            .collect()
    }

    fn model(&self, id: &str) -> Option<Model> {
        let (provider, name) = id.split_once('/')?;
        let settings = self.providers.get(provider)?;
        // A model nobody described may still be one the server has.
        let model = settings.models.get(name).cloned().unwrap_or_default();
        Some(Self::describe(provider, name, &model))
    }

    fn open(&self, id: &str, _session_key: &str) -> Result<Opened, Problem> {
        let model = self
            .model(id)
            .ok_or_else(|| Problem::new(Reason::UnknownModel, format!("there is no model {id}")))?;
        if !self.configured(&model.provider) {
            let message = format!("no key for {}", model.provider);
            return Err(Problem::new(Reason::Unauthorized, message).of_provider(&model.provider));
        }
        let llm = self.endpoint(&model.provider, self.key(&model.provider), model.images)?;
        Ok(Opened {
            llm: Arc::new(llm),
            model,
        })
    }

    fn providers(&self) -> Vec<ProviderInfo> {
        let all = self.providers.iter();
        all.map(|(id, provider)| ProviderInfo {
            id: id.clone(),
            label: provider.label.clone().unwrap_or_else(|| id.clone()),
            wire: "chat".into(),
            configured: self.configured(id),
            env: provider.env.clone(),
            key_url: None,
        })
        .collect()
    }

    async fn check(&self, provider: &str, _key: Option<String>) -> Result<Vec<Model>, Problem> {
        if !self.providers.contains_key(provider) {
            return Err(Problem::invalid(format!("there is no provider {provider}")));
        }
        let models = self.models().into_iter();
        Ok(models.filter(|model| model.provider == provider).collect())
    }

    fn set_credential(&self, provider: &str, key: Option<String>) {
        let mut keys = self.keys.lock().unwrap();
        match key {
            Some(key) => keys.insert(provider.to_owned(), key),
            None => keys.remove(provider),
        };
    }
}
