//! Which providers there are, which models they have, and how one is opened.
//!
//! A provider is a piece of JSON, the built-in ones too: the person's `providers.<id>` is laid over
//! the built-in of the same name key by key, so a gateway in front of a known provider is one
//! `base_url`, and a provider nobody here heard of is written the same way as Anthropic.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::{Arc, LazyLock, Mutex, PoisonError, RwLock};
use std::time::Duration;

use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use futures::StreamExt as _;
use futures::stream::FuturesUnordered;
use protocore::ports::PortError;
use protocore::ports::llm::LlmProvider;
use protocore_openai::failures::error_for_response;
use protocore_openai::host;
use protocore_openai::http::{
    build_client, header_map, read_head, request_header_map, transport_error, with_headers,
};
use protocore_openai::spec::ApiKey;
use protocore_openai::wire::ImageLoader;
use protocore_openai::{EndpointSpec, OpenAiCompatProvider, ProviderCapabilities, ProviderOptions};
use serde::de::{DeserializeOwned, Error as _, Visitor};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::{Map, Value, json};

use crate::anthropic::{Anthropic, AnthropicCapabilities};
use crate::chat::{Quirk, QuirkTransport};
use crate::live::{self, Asker, Local, UNKNOWN_WINDOW};
use crate::price::{Price, TokenUsage, cost};
use crate::problem::{ProviderProblem, Reason};
use crate::responses::{Responses, ResponsesCapabilities};
use crate::retry::{Callbacks, Guard, Guarded, PromptCache, Retries, no_key, read_again};
use crate::search::{self, By, OwnSearch, SearchReport, SearchRequest};
use crate::wire::{Dialect, Endpoint, LiveKey, Native};

const PROVIDERS: &str = include_str!("providers.json");
const MODELS: &str = include_str!("models.json");
/// Written by `scripts/models` from models.dev; what `models.json` says comes first.
const MORE_MODELS: &str = include_str!("more-models.json");
/// The window of a model of a hosted provider that nobody here knows: one that came out since.
const USUAL_WINDOW: i64 = 131_072;
/// What requests call this program. Some plans serve only programs that say who they are.
const USER_AGENT: &str = concat!("dae/", env!("CARGO_PKG_VERSION"));
/// The reply limit of a model whose provider does not say.
const USUAL_REPLY: i64 = 32_768;
const CHECK_TIMEOUT: Duration = Duration::from_secs(20);
/// Enough of a list of models to count them.
const LIST_LIMIT: usize = 8 << 20;
const ANSWER_LIMIT: usize = 16 << 20;
/// A model waits for the answer, and can ask again itself.
const SEARCH_ATTEMPTS: u32 = 3;

/// The API a provider speaks.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Wire {
    /// Anthropic's Messages.
    Anthropic,
    /// OpenAI's Responses.
    Responses,
    /// Chat completions.
    #[default]
    Chat,
}

/// How a provider is paid, which is how a person looks for it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Group {
    /// A subscription: the tokens are paid already, so a request has no price.
    Plan,
    /// By the token.
    Api,
    /// A server of the person's own, on this machine or another.
    Local,
}

/// A way to a key other than typing it. The client walks it and hands over what comes out.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SignIn {
    /// Sign in with ChatGPT, whose tokens live for an hour.
    Chatgpt,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "kebab-case")]
enum Auth {
    XApiKey,
    Bearer,
}

/// A model as it is offered to a person; the JSON of it is the protocol's `Model`.
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct Model {
    /// `<provider>/<the provider's own name>`.
    pub id: String,
    /// The name to show.
    pub label: String,
    /// The provider's id.
    pub provider: String,
    /// How many tokens a prompt and its reply may take together.
    pub context_window: i64,
    /// The most a reply may take of them.
    pub max_output_tokens: i64,
    /// The effort levels the model takes, from the least. `none` among them means that thinking
    /// can be turned off.
    pub efforts: Vec<String>,
    /// The level used when none is asked for.
    pub default_effort: Option<String>,
    /// Whether it sees images.
    pub images: bool,
    /// Whether its provider can search the web for it.
    pub search: bool,
    /// What it costs, when that is known.
    pub price: Option<Price>,
    /// Whether a subscription pays for it.
    pub plan: bool,
}

/// A model as the snapshot, a provider's list and the configuration name it: what is not known is
/// left out. The configuration may give a bare name.
#[derive(Clone, Debug, Default, PartialEq, Serialize)]
pub(crate) struct ModelEntry {
    pub id: String,
    pub label: Option<String>,
    pub context_window: Option<i64>,
    pub max_output_tokens: Option<i64>,
    pub efforts: Vec<String>,
    pub default_effort: Option<String>,
    pub images: bool,
    pub price: Option<Price>,
    /// The API it is spoken to in, where its provider has several.
    pub wire: Option<Wire>,
}

impl<'de> Deserialize<'de> for ModelEntry {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        #[derive(Deserialize)]
        #[serde(deny_unknown_fields)]
        struct Whole {
            id: String,
            label: Option<String>,
            context_window: Option<i64>,
            max_output_tokens: Option<i64>,
            #[serde(default)]
            efforts: Vec<String>,
            default_effort: Option<String>,
            #[serde(default)]
            images: bool,
            price: Option<Price>,
            wire: Option<Wire>,
        }
        let whole = match Value::deserialize(deserializer)? {
            Value::String(id) => {
                return Ok(Self {
                    id,
                    ..Self::default()
                });
            }
            other => Whole::deserialize(other).map_err(D::Error::custom)?,
        };
        Ok(Self {
            id: whole.id,
            label: whole.label,
            context_window: whole.context_window,
            max_output_tokens: whole.max_output_tokens,
            efforts: whole.efforts,
            default_effort: whole.default_effort,
            images: whole.images,
            price: whole.price,
            wire: whole.wire,
        })
    }
}

impl ModelEntry {
    /// What `other` knows and this does not.
    fn filled(&self, other: &Self) -> Self {
        Self {
            label: self.label.clone().or(other.label.clone()),
            context_window: self.context_window.or(other.context_window),
            max_output_tokens: self.max_output_tokens.or(other.max_output_tokens),
            efforts: if self.efforts.is_empty() {
                other.efforts.clone()
            } else {
                self.efforts.clone()
            },
            default_effort: self.default_effort.clone().or(other.default_effort.clone()),
            images: self.images || other.images,
            price: self.price.clone().or(other.price.clone()),
            wire: self.wire.or(other.wire),
            ..self.clone()
        }
    }

    fn offer(&self, provider: &Provider) -> Model {
        let definition = &provider.definition;
        let context_window = self.context_window.unwrap_or(UNKNOWN_WINDOW);
        let plan = provider.group() == Group::Plan;
        Model {
            id: format!("{}/{}", provider.id, self.id),
            label: self.label.clone().unwrap_or_else(|| self.id.clone()),
            provider: provider.id.clone(),
            context_window,
            // A reply that may take all of a small window leaves nothing for the question.
            max_output_tokens: self
                .max_output_tokens
                .unwrap_or(USUAL_REPLY)
                .min((context_window / 2).max(1)),
            efforts: self.efforts.clone(),
            default_effort: self.default_effort.clone(),
            images: self.images,
            search: definition.web_search.is_some(),
            price: self.price.clone().filter(|_| !plan),
            plan,
        }
    }
}

/// One name or several.
#[derive(Clone, Debug, Default)]
struct Names(Vec<String>);

impl<'de> Deserialize<'de> for Names {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        #[derive(Deserialize)]
        #[serde(untagged)]
        enum Either {
            One(String),
            Several(Vec<String>),
        }
        Ok(Self(match Either::deserialize(deserializer)? {
            Either::One(name) => vec![name],
            Either::Several(names) => names,
        }))
    }
}

/// `providers.<id>`.
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
struct Definition {
    label: Option<String>,
    /// Where it is listed. By itself a built-in is an API and what a person adds is their own.
    group: Option<Group>,
    /// What a person should know before they choose it.
    note: Option<String>,
    sign_in: Option<SignIn>,
    wire: Wire,
    /// The API root, its version included: the wire adds `/messages`, `/responses` or
    /// `/chat/completions`.
    base_url: String,
    api_key_env: Names,
    /// Where a person gets a key.
    key_url: Option<String>,
    /// How the key is sent; by default as the wire's own provider takes it.
    auth: Option<Auth>,
    headers: BTreeMap<String, String>,
    /// What the server supports; the keys are the wire's.
    capabilities: Map<String, Value>,
    /// For models whose name starts with a key: another wire at the same address.
    wires: BTreeMap<String, OtherWire>,
    /// The API roots of other wires, for models that name theirs.
    base_urls: BTreeMap<Wire, String>,
    /// The header that carries the conversation's key.
    session_header: Option<String>,
    quirk: Option<Quirk>,
    /// The body field that carries the session's cache key (`chat` only).
    cache_key_field: Option<String>,
    /// Fields added to every request body (`chat` only).
    extra_body: Map<String, Value>,
    models: Vec<ModelEntry>,
    default_model: Option<String>,
    /// The model for titles, summaries and light subagents.
    small_model: Option<String>,
    /// Ask the provider for its models. Without it, only a provider that names none is asked.
    list_models: Option<bool>,
    /// Its own list is the whole truth about its models, once it is here. Elsewhere it has models of
    /// every kind and does not say which, so that only known ones are taken from it.
    trust_list: bool,
    /// Its list only takes away from the models known here: it names ones that are gone, and one that
    /// is missing from it is refused.
    list_narrows: bool,
    /// Where the list is, where that is not `/models`.
    models_path: Option<String>,
    /// Anybody may read the list, so that a key is tried with a request that has no messages. It is
    /// refused either way, for the key or for the messages, and costs nothing.
    open_list: bool,
    /// What `check` asks for instead of `/models`.
    check_path: Option<String>,
    /// A server on somebody's own machine, which needs no key.
    local: Option<Local>,
    /// Look for it without being told that it is there.
    probe: bool,
    /// The search tool of its own that it has.
    web_search: Option<OwnSearch>,
    /// The longest silence of a reply, in seconds.
    timeout_seconds: Option<f64>,
}

#[derive(Clone, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct OtherWire {
    wire: Wire,
    auth: Option<Auth>,
    #[serde(default)]
    capabilities: Map<String, Value>,
}

/// How one model is reached.
struct Route<'a> {
    wire: Wire,
    auth: Auth,
    capabilities: &'a Map<String, Value>,
    base_url: &'a str,
}

/// The capabilities of a wire nothing is said of.
static USUAL: LazyLock<Map<String, Value>> = LazyLock::new(Map::new);

struct Provider {
    id: String,
    definition: Definition,
    /// Whether the person's configuration names it.
    named: bool,
    built_in: bool,
    snapshot: Vec<ModelEntry>,
    client: Mutex<Option<reqwest::Client>>,
}

/// A provider as `providers.list` tells it.
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct ProviderInfo {
    /// Its key in the configuration.
    pub id: String,
    /// The name to show.
    pub label: String,
    /// The API it speaks.
    pub wire: Wire,
    /// Whether it can be used as things are: it has a key, or needs none and answers.
    pub configured: bool,
    /// The variable its key is read from.
    pub env: Option<String>,
    /// Where a person gets a key.
    pub key_url: Option<String>,
    /// How it is paid.
    pub group: Group,
    /// The way to sign in, where no key is typed.
    pub sign_in: Option<SignIn>,
    /// What a person should know before they choose it.
    pub note: Option<String>,
}

/// A model ready to be driven.
pub struct Opened {
    /// The provider, its retries and limits in place.
    pub llm: Arc<dyn LlmProvider>,
    /// The model it answers as, whatever a request names.
    pub model: Model,
    /// The provider's prompt cache, where reading an entry keeps it.
    pub cache: Option<Arc<dyn PromptCache>>,
}

/// Reads an environment variable.
pub type Environment = Arc<dyn Fn(&str) -> Option<String> + Send + Sync>;

/// Every provider that could be used, and what is known of its models.
pub struct Catalogue {
    /// In the order a default is looked for: the hosted ones, the person's own, the local ones.
    providers: Vec<Provider>,
    warnings: Vec<String>,
    credentials: Arc<RwLock<BTreeMap<String, String>>>,
    environment: Environment,
    /// What is known of a model at any provider, by its bare name.
    facts: BTreeMap<String, ModelEntry>,
    /// What the providers themselves listed, by provider.
    listed: RwLock<BTreeMap<String, Vec<ModelEntry>>>,
    folder: PathBuf,
    retries: Retries,
}

impl Catalogue {
    /// The built-in providers with `configuration` (the `providers` object of the settings) laid
    /// over them. `credentials` are keys by provider id; a provider without one takes the variable
    /// it names. Lists of models are kept under `data_dir`.
    ///
    /// An entry that cannot be read is left out and told by [`warnings`](Self::warnings): a typing
    /// mistake in one provider must not take the others away.
    pub fn new(
        configuration: &Map<String, Value>,
        credentials: BTreeMap<String, String>,
        data_dir: &Path,
    ) -> Self {
        let environment: Environment = Arc::new(|name| std::env::var(name).ok());
        Self::with_environment(configuration, credentials, data_dir, environment)
    }

    /// [`new`](Self::new) over an environment of the caller's.
    pub fn with_environment(
        configuration: &Map<String, Value>,
        credentials: BTreeMap<String, String>,
        data_dir: &Path,
        environment: Environment,
    ) -> Self {
        let built_in: Map<String, Value> =
            serde_json::from_str(PROVIDERS).expect("providers.json is checked by a test");
        let mut snapshot: BTreeMap<String, Vec<ModelEntry>> =
            serde_json::from_str(MODELS).expect("models.json is checked by a test");
        let more: BTreeMap<String, Vec<ModelEntry>> =
            serde_json::from_str(MORE_MODELS).expect("more-models.json is checked by a test");
        snapshot.extend(more);
        let mut facts: BTreeMap<String, ModelEntry> = BTreeMap::new();
        for entry in snapshot.values().flatten() {
            let fact = facts
                .entry(bare(&entry.id))
                .or_insert_with(|| entry.clone());
            // Not every server gives a model its whole window.
            if entry.context_window < fact.context_window {
                *fact = entry.clone();
            }
        }
        let mut warnings = Vec::new();
        let mut providers = Vec::new();
        let own = configuration
            .keys()
            .filter(|id| !built_in.contains_key(*id));
        for id in built_in.keys().chain(own) {
            let given = configuration.get(id);
            let (mut definition, like) = whole(&built_in, id);
            if let Some(given) = given {
                lay_over(&mut definition, given);
            }
            let read = serde_json::from_value::<Definition>(definition)
                .map_err(|error| error.to_string())
                .and_then(|definition| definition.checked());
            let (definition, named) = match read {
                Ok(definition) => (definition, given.is_some()),
                Err(error) => {
                    warnings.push(format!("providers.{id}: {error}"));
                    if !built_in.contains_key(id) {
                        continue;
                    }
                    let definition = serde_json::from_value(whole(&built_in, id).0);
                    (definition.expect("checked by a test"), false)
                }
            };
            providers.push(Provider {
                snapshot: [Some(id.as_str()), like]
                    .into_iter()
                    .flatten()
                    .find_map(|id| snapshot.get(id).cloned())
                    .unwrap_or_default(),
                built_in: built_in.contains_key(id),
                id: id.clone(),
                definition,
                named,
                client: Mutex::new(None),
            });
        }
        providers.sort_by_key(|provider| provider.definition.local.is_some());
        let catalogue = Self {
            providers,
            warnings,
            credentials: Arc::new(RwLock::new(credentials)),
            environment,
            facts,
            listed: RwLock::default(),
            folder: data_dir.join("models"),
            retries: Retries::default(),
        };
        let kept: BTreeMap<_, _> = catalogue
            .providers
            .iter()
            // A local server that answered yesterday may not be there today.
            .filter(|provider| provider.lists() && provider.definition.local.is_none())
            .filter_map(|provider| {
                let file = catalogue.file_of(provider);
                let (models, _) = live::kept(&file, &provider.definition.base_url)?;
                Some((provider.id.clone(), models))
            })
            .collect();
        *write(&catalogue.listed) = kept;
        catalogue
    }

    /// Sends refused requests again on other terms than [`Retries::default`].
    pub fn with_retries(mut self, retries: Retries) -> Self {
        self.retries = retries;
        self
    }

    /// What is wrong with the configuration's `providers`, for a person.
    pub fn warnings(&self) -> &[String] {
        &self.warnings
    }

    /// Every provider, usable or not.
    pub fn providers(&self) -> Vec<ProviderInfo> {
        self.providers
            .iter()
            .map(|provider| ProviderInfo {
                id: provider.id.clone(),
                label: provider.label().to_owned(),
                wire: provider.definition.wire,
                configured: self.is_configured(provider),
                env: provider.definition.api_key_env.0.first().cloned(),
                key_url: provider.definition.key_url.clone(),
                group: provider.group(),
                sign_in: provider.definition.sign_in,
                note: provider.definition.note.clone(),
            })
            .collect()
    }

    /// Gives a provider its key, or takes it away. Models opened before keep the old one, but for
    /// those of a provider one signs in to: its keys are gone within the hour.
    pub fn set_credential(&self, provider: &str, key: Option<String>) {
        let mut credentials = write(&self.credentials);
        match key.filter(|key| !key.trim().is_empty()) {
            Some(key) => credentials.insert(provider.to_owned(), key),
            None => credentials.remove(provider),
        };
    }

    /// The models of the configured providers.
    pub fn models(&self) -> Vec<Model> {
        self.providers
            .iter()
            .filter(|provider| self.is_configured(provider))
            .flat_map(|provider| self.models_of(provider))
            .collect()
    }

    /// The model `<provider>/<model>`, whether or not its provider has a key: the answer to "what
    /// is this session's model" must not depend on a key that was taken away.
    pub fn model(&self, id: &str) -> Option<Model> {
        let (provider, _) = self.split(id)?;
        self.models_of(provider)
            .into_iter()
            .find(|model| model.id == id)
    }

    /// The model to use when a person set none: the default of the first provider that has a key,
    /// a local one only when no other does.
    pub fn default_model(&self) -> Option<Model> {
        self.providers
            .iter()
            .filter(|provider| self.is_configured(provider))
            .find_map(|provider| {
                let models = self.models_of(provider);
                let named = provider.definition.default_model.as_ref();
                let default = named.map(|name| format!("{}/{name}", provider.id));
                let chosen = models
                    .iter()
                    .find(|model| Some(&model.id) == default.as_ref());
                chosen.or(models.first()).cloned()
            })
    }

    /// The model for small work beside `id` (titles, summaries, light subagents), of the same
    /// provider so that no other key is needed; `id` itself where the provider names none.
    pub fn small_model(&self, id: &str) -> Option<Model> {
        let (provider, _) = self.split(id)?;
        provider
            .definition
            .small_model
            .as_ref()
            .and_then(|name| self.model(&format!("{}/{name}", provider.id)))
            .or_else(|| self.model(id))
    }

    /// Opens a model for one conversation. `session_key` keeps its requests on one cache where the
    /// provider has several; a conversation must use the same one for its whole life, and no two
    /// conversations should share one.
    pub fn open(&self, id: &str, session_key: &str) -> Result<Opened, ProviderProblem> {
        self.open_with(id, session_key, Callbacks::default())
    }

    /// [`open`](Self::open) with somebody to hear of retries, usage and failures.
    pub fn open_with(
        &self,
        id: &str,
        session_key: &str,
        callbacks: Callbacks,
    ) -> Result<Opened, ProviderProblem> {
        let unknown = |provider: &str, message: String| {
            ProviderProblem::new(Reason::UnknownModel, provider, message)
        };
        let Some((provider, name)) = self.split(id) else {
            let of = id.split('/').next().unwrap_or_default();
            return Err(unknown(of, format!("there is no provider for {id:?}")));
        };
        let Some(model) = self.model(id) else {
            return Err(unknown(
                &provider.id,
                format!("{} has no model {name:?}", provider.label()),
            ));
        };
        let key = self.key_of(provider);
        if key.is_none() && provider.needs_key() {
            return Err(provider.no_key());
        }
        let route = self.route(provider, name);
        let load_image = image_loader(callbacks.load_image.clone());
        let opening = Opening {
            key: key.as_deref(),
            live_key: self.live_key(provider),
            model: &model,
            session_key,
            load_image,
        };
        let (llm, native) = provider.llm(&route, opening)?;
        let guard = Guard {
            llm,
            provider: provider.id.clone(),
            model: name.to_owned(),
            session_key: session_key.to_owned(),
            max_output_tokens: model.max_output_tokens,
            efforts: model.efforts.clone(),
            default_effort: model.default_effort.clone(),
            wire_turns_thinking_off: route.wire == Wire::Anthropic
                && bare(name).starts_with("claude"),
            retries: self.retries,
            callbacks,
        };
        let guarded = Guarded::new(guard);
        let cache = native.and_then(|native| guarded.cache(native));
        Ok(Opened {
            llm: Arc::new(guarded),
            model,
            cache,
        })
    }

    /// Has the provider of the model `id` search the web with its own tool and answer. A model whose
    /// [`Model::search`] is false has none.
    pub async fn search(
        &self,
        id: &str,
        request: &SearchRequest,
    ) -> Result<SearchReport, ProviderProblem> {
        let opened = self.split(id).zip(self.model(id));
        let Some(((provider, name), model)) = opened else {
            let of = id.split('/').next().unwrap_or_default();
            let message = format!("there is no model {id:?}");
            return Err(ProviderProblem::new(Reason::UnknownModel, of, message));
        };
        let failed = |message: &str| {
            let message = format!("{}: {message}", provider.label());
            ProviderProblem::new(Reason::Invalid, &*provider.id, message)
        };
        let Some(own) = provider.definition.web_search else {
            return Err(failed("it has no web search of its own"));
        };
        let key = self.key_of(provider);
        if key.is_none() && provider.needs_key() {
            return Err(provider.no_key());
        }
        let mut route = self.route(provider, name);
        if own.by == By::OpenRouter {
            // One address for the models of every maker.
            (route.wire, route.auth) = (Wire::Responses, Auth::Bearer);
        }
        let headers = provider.headers(&route, key.as_deref());
        let mut messages = own.by.opening(request);
        let mut usage = TokenUsage::default();
        let (mut spent, mut pages) = (0.0, Vec::new());
        for _ in 0..search::ROUNDS {
            let longest = model.max_output_tokens;
            let body = own
                .by
                .body(name, &model.efforts, longest, &messages, request);
            let answer = self.post(provider, own.by.path(), &headers, &body).await?;
            let reply = own.by.read(&answer, &messages);
            let tokens = model.price.as_ref().map(|price| cost(price, &reply.usage));
            spent += reply
                .usage
                .reported_cost
                .unwrap_or_else(|| tokens.unwrap_or_default() + reply.searches as f64 * own.price);
            usage.input += reply.usage.input;
            usage.output += reply.usage.output;
            usage.cache_read += reply.usage.cache_read;
            usage.cache_write += reply.usage.cache_write;
            usage.reasoning += reply.usage.reasoning;
            usage.reported_cost = Some(spent);
            pages.extend(reply.pages);
            if let Some(more) = reply.go_on {
                messages = more;
                continue;
            }
            let mut text = reply.text.trim().to_owned();
            if text.is_empty() {
                let why = reply
                    .failed
                    .as_deref()
                    .unwrap_or("the search found no answer");
                return Err(failed(why));
            }
            if !pages.is_empty() {
                text.push_str("\n\nSources:");
            }
            for (title, url) in pages {
                text.push_str(&format!("\n- {title}: {url}"));
            }
            return Ok(SearchReport { text, usage });
        }
        Err(failed("the search did not come to an end"))
    }

    /// One request whose answer comes whole, sent again when it was not taken.
    async fn post(
        &self,
        provider: &Provider,
        path: &str,
        headers: &[(String, String)],
        body: &Value,
    ) -> Result<Value, ProviderProblem> {
        let id = provider.id.as_str();
        let headers = request_header_map(headers)
            .map_err(|error| ProviderProblem::new(Reason::Invalid, id, error))?;
        let url = format!(
            "{}{path}",
            provider.definition.base_url.trim_end_matches('/')
        );
        let client = provider.client()?;
        let mut attempt = 1;
        loop {
            let request = with_headers(client.post(&url), &headers).json(body);
            let mut error = match request.timeout(search::TIMEOUT).send().await {
                Err(error) => transport_error(id, &error),
                Ok(response) => {
                    let status = i64::from(response.status().as_u16());
                    let headers = header_map(response.headers());
                    match read_head(response, ANSWER_LIMIT).await {
                        Err(error) => transport_error(id, &error),
                        Ok(answer) if status < 300 => {
                            return serde_json::from_slice(&answer).map_err(|error| {
                                let message = format!("{id}: the answer is no JSON: {error}");
                                ProviderProblem::new(Reason::Internal, id, message)
                            });
                        }
                        Ok(answer) => {
                            let text = String::from_utf8_lossy(&answer);
                            error_for_response(id, status, &text, &headers, false)
                        }
                    }
                }
            };
            read_again(&mut error);
            let problem = ProviderProblem::from_llm(id, &error);
            let asked = problem.retry_after;
            let patient = asked.unwrap_or_default() <= self.retries.patience;
            if !error.retryable || attempt >= SEARCH_ATTEMPTS || !patient {
                return Err(problem);
            }
            tokio::time::sleep(self.retries.wait(attempt, asked)).await;
            attempt += 1;
        }
    }

    /// Asks the providers that list their own models, unless their list is less than a day old;
    /// local servers every time. One that does not answer keeps the list it had. Each list counts from
    /// the moment it is here: whoever waits for this gives up before a slow one, and Windows takes
    /// seconds to say that no server listens at an address of this machine.
    ///
    /// Nothing waits for this: call it at the start and when somebody opens the list of models.
    pub async fn refresh(&self) {
        let due = self.providers.iter().filter(|provider| {
            let local = provider.definition.local.is_some();
            let wanted = provider.named || provider.definition.probe;
            provider.lists()
                && if local {
                    wanted
                } else {
                    self.is_configured(provider) && !self.is_fresh(provider)
                }
        });
        let asked = due.map(|provider| async move {
            let client = provider.client().ok()?;
            let route = provider.route("", None);
            let asker = Asker {
                client,
                base_url: provider.definition.base_url.clone(),
                path: provider.definition.models_path.clone(),
                headers: provider.headers(&route, self.key_of(provider).as_deref()),
                local: provider.definition.local,
            };
            Some((provider, asker.models().await))
        });
        let mut asked: FuturesUnordered<_> = asked.collect();
        while let Some(answered) = asked.next().await {
            let Some((provider, answer)) = answered else {
                continue;
            };
            match answer {
                Ok(models) => self.keep_list(provider, models),
                Err(error) if provider.definition.local.is_some() => {
                    tracing::debug!("{} is not there: {error}", provider.id);
                    write(&self.listed).remove(&provider.id);
                }
                Err(error) => {
                    let error = error.without_url();
                    tracing::warn!("{} did not list its models: {error}", provider.id);
                }
            }
        }
    }

    fn keep_list(&self, provider: &Provider, models: Vec<ModelEntry>) {
        if provider.definition.local.is_none() {
            let file = self.file_of(provider);
            if let Err(error) = live::keep(&file, &provider.definition.base_url, &models) {
                tracing::warn!("the models of {} were not kept: {error}", provider.id);
            }
        }
        write(&self.listed).insert(provider.id.clone(), models);
    }

    /// Tries a provider with `key`, or with the one it has: one request that costs nothing. Tells
    /// how many models it lists, where the answer says.
    pub async fn check(
        &self,
        provider: &str,
        key: Option<&str>,
    ) -> Result<Option<usize>, ProviderProblem> {
        let Some(found) = self.providers.iter().find(|known| known.id == provider) else {
            let message = format!("there is no provider {provider:?}");
            return Err(ProviderProblem::new(
                Reason::UnknownModel,
                provider,
                message,
            ));
        };
        let key = key.map(str::to_owned).or_else(|| self.key_of(found));
        if key.is_none() && found.needs_key() {
            return Err(found.no_key());
        }
        let route = found.route("", None);
        // The list is wanted next, and some take longer for it than anybody waits for a screen.
        let lists = found.lists()
            && found.definition.check_path.is_none()
            && !found.definition.open_list
            && matches!(found.definition.local, None | Some(Local::Plain));
        let path = match &found.definition.check_path {
            Some(path) => path,
            None if found.definition.open_list => "/chat/completions",
            None if lists => match &found.definition.models_path {
                Some(path) => path,
                None => live::LIST_PATH,
            },
            None => "/models",
        };
        let base = found.definition.base_url.trim_end_matches('/');
        let headers = request_header_map(&found.headers(&route, key.as_deref()))
            .map_err(|error| ProviderProblem::new(Reason::Invalid, provider, error))?;
        let client = found.client()?;
        let url = format!("{base}{path}");
        let request = if found.definition.open_list {
            let model = &found.definition.default_model;
            client
                .post(url)
                .json(&json!({"model": model, "messages": []}))
        } else {
            client.get(url)
        };
        let request = with_headers(request, &headers);
        let unreached = |error: reqwest::Error| {
            ProviderProblem::from_llm(provider, &transport_error(provider, &error))
        };
        let response = request
            .timeout(CHECK_TIMEOUT)
            .send()
            .await
            .map_err(unreached)?;
        let status = response.status().as_u16();
        let headers = header_map(response.headers());
        let body = read_head(response, LIST_LIMIT).await.map_err(unreached)?;
        match status {
            200..=299 => {
                let body: Value = serde_json::from_slice(&body).unwrap_or_default();
                if lists {
                    self.keep_list(found, live::in_answer(&body));
                }
                let listed = body["data"].as_array().or(body["models"].as_array());
                Ok(listed.map(Vec::len))
            }
            400 | 404 | 422 if found.definition.open_list => Ok(None),
            // A gateway without a list of models: it is there, and did not mind the key.
            404 | 405 if found.definition.check_path.is_none() => Ok(None),
            _ => {
                let text = String::from_utf8_lossy(&body);
                let mut error =
                    error_for_response(provider, i64::from(status), &text, &headers, false);
                read_again(&mut error);
                Err(ProviderProblem::from_llm(provider, &error))
            }
        }
    }

    fn split<'a>(&self, id: &'a str) -> Option<(&Provider, &'a str)> {
        let (provider, name) = id.split_once('/')?;
        let provider = self.providers.iter().find(|known| known.id == provider)?;
        Some((provider, name))
    }

    /// What the person wrote comes before what the snapshot says, and that before what the
    /// provider lists, whose words about its own models are the fewest. A router's list is the
    /// exception: prices and windows there change by the day.
    fn models_of(&self, provider: &Provider) -> Vec<Model> {
        let listed = read(&self.listed);
        self.entries(provider, &listed)
            .into_iter()
            .map(|entry| self.completed(provider, entry).offer(provider))
            .collect()
    }

    fn entries<'a>(
        &self,
        provider: &'a Provider,
        listed: &'a BTreeMap<String, Vec<ModelEntry>>,
    ) -> Vec<&'a ModelEntry> {
        let listed = listed.get(&provider.id).map_or(&[][..], Vec::as_slice);
        let mut entries: Vec<&ModelEntry> = provider.definition.models.iter().collect();
        if provider.definition.list_narrows && !listed.is_empty() {
            let offered = |entry: &&ModelEntry| listed.iter().any(|known| known.id == entry.id);
            entries.extend(provider.snapshot.iter().filter(offered));
            return entries;
        }
        let (first, second) = if !provider.definition.trust_list {
            (provider.snapshot.as_slice(), listed)
        } else if listed.is_empty() {
            (listed, provider.snapshot.as_slice())
        } else {
            (listed, &[][..])
        };
        let known = |entry: &&ModelEntry| {
            provider.definition.trust_list
                || !provider.built_in
                || provider.definition.local.is_some()
                || entry.context_window.is_some()
                || self.facts.contains_key(&bare(&entry.id))
        };
        for entry in first.iter().chain(second).filter(known) {
            if !entries.iter().any(|known| known.id == entry.id) {
                entries.push(entry);
            }
        }
        entries
    }

    /// A list of models is often a list of names. What is missing is taken from the snapshot of the
    /// provider, then the window from the same model elsewhere. A window that is too small only has
    /// the conversation summed up early, but the one assumed for a small local model would do so
    /// every other minute.
    fn completed(&self, provider: &Provider, entry: &ModelEntry) -> ModelEntry {
        let known = provider.snapshot.iter().find(|known| known.id == entry.id);
        let mut entry = known.map_or_else(|| entry.clone(), |known| entry.filled(known));
        if entry.context_window.is_none()
            && provider.built_in
            && provider.definition.local.is_none()
        {
            let fact = self.facts.get(&bare(&entry.id));
            entry.context_window = fact
                .and_then(|fact| fact.context_window)
                .or(Some(USUAL_WINDOW));
            entry.images |= fact.is_some_and(|fact| fact.images);
        }
        if entry.default_effort.is_none() {
            entry.default_effort = usual_effort(&entry.efforts);
        }
        entry
    }

    /// How the model called `name` is reached.
    fn route<'a>(&self, provider: &'a Provider, name: &str) -> Route<'a> {
        let listed = read(&self.listed);
        let entries = self.entries(provider, &listed);
        let entry = entries.into_iter().find(|entry| entry.id == name);
        provider.route(name, entry.and_then(|entry| entry.wire))
    }

    /// Reads a key that changes while a model is open.
    fn live_key(&self, provider: &Provider) -> Option<LiveKey> {
        provider.definition.sign_in?;
        let (credentials, id) = (Arc::clone(&self.credentials), provider.id.clone());
        Some(Arc::new(move || read(&credentials).get(&id).cloned()))
    }

    fn key_of(&self, provider: &Provider) -> Option<String> {
        let given = read(&self.credentials).get(&provider.id).cloned();
        let names = &provider.definition.api_key_env.0;
        given
            .or_else(|| names.iter().find_map(|name| (self.environment)(name)))
            .map(|key| key.trim().to_owned())
            .filter(|key| !key.is_empty())
    }

    fn is_configured(&self, provider: &Provider) -> bool {
        if provider.needs_key() {
            return self.key_of(provider).is_some();
        }
        !provider.definition.models.is_empty()
            || read(&self.listed)
                .get(&provider.id)
                .is_some_and(|models| !models.is_empty())
            || provider.named && provider.definition.local.is_none()
    }

    fn is_fresh(&self, provider: &Provider) -> bool {
        live::kept(&self.file_of(provider), &provider.definition.base_url)
            .is_some_and(|(_, fresh)| fresh)
    }

    fn file_of(&self, provider: &Provider) -> PathBuf {
        // An id is a key of somebody's configuration, and may hold anything.
        let name: String = provider
            .id
            .chars()
            .map(|c| if c.is_ascii_alphanumeric() { c } else { '_' })
            .collect();
        self.folder.join(format!("{name}.json"))
    }
}

/// The definition of a built-in and the one it is `like`, over which it is laid.
fn whole<'a>(built_in: &'a Map<String, Value>, id: &str) -> (Value, Option<&'a str>) {
    let Some(Value::Object(own)) = built_in.get(id) else {
        return (Value::Null, None);
    };
    let mut own = own.clone();
    own.remove("like");
    let like = built_in[id]["like"].as_str();
    let mut definition = like.map_or(Value::Null, |like| whole(built_in, like).0);
    lay_over(&mut definition, &Value::Object(own));
    (definition, like)
}

/// The effort of a model nobody said one for. What is sent and what the screen shows must be the
/// same, so it is chosen here rather than left to the provider.
fn usual_effort(efforts: &[String]) -> Option<String> {
    let has = |wanted: &&str| efforts.iter().any(|effort| effort == wanted);
    let usual = ["medium", "high", "max", "low"].into_iter().find(has);
    usual.map(str::to_owned).or_else(|| efforts.last().cloned())
}

/// A model's name without its maker, as most providers write it one way or another.
fn bare(id: &str) -> String {
    id.rsplit('/').next().unwrap_or(id).to_lowercase()
}

fn read<T>(lock: &RwLock<T>) -> std::sync::RwLockReadGuard<'_, T> {
    lock.read().unwrap_or_else(PoisonError::into_inner)
}

fn write<T>(lock: &RwLock<T>) -> std::sync::RwLockWriteGuard<'_, T> {
    lock.write().unwrap_or_else(PoisonError::into_inner)
}

/// Objects are merged key by key; anything else is replaced.
fn lay_over(under: &mut Value, over: &Value) {
    match (under, over) {
        (Value::Object(under), Value::Object(over)) => {
            for (key, value) in over {
                lay_over(under.entry(key.clone()).or_insert(Value::Null), value);
            }
        }
        (under, over) => *under = over.clone(),
    }
}

fn parse<T: DeserializeOwned>(capabilities: &Map<String, Value>) -> Result<T, String> {
    serde_json::from_value(Value::Object(capabilities.clone()))
        .map_err(|error| format!("capabilities: {error}"))
}

/// The names of the fields a structure is read from.
fn fields_of<T: DeserializeOwned>() -> &'static [&'static str] {
    struct Ask(&'static [&'static str]);
    impl<'de> Deserializer<'de> for &mut Ask {
        type Error = serde::de::value::Error;

        fn deserialize_any<V: Visitor<'de>>(self, _: V) -> Result<V::Value, Self::Error> {
            Err(Self::Error::custom("only asked for its fields"))
        }

        fn deserialize_struct<V: Visitor<'de>>(
            self,
            _: &'static str,
            fields: &'static [&'static str],
            visitor: V,
        ) -> Result<V::Value, Self::Error> {
            self.0 = fields;
            self.deserialize_any(visitor)
        }

        serde::forward_to_deserialize_any! {
            bool i8 i16 i32 i64 i128 u8 u16 u32 u64 u128 f32 f64 char str string bytes byte_buf
            option unit unit_struct newtype_struct seq tuple tuple_struct map enum identifier
            ignored_any
        }
    }
    let mut ask = Ask(&[]);
    let _ = T::deserialize(&mut ask);
    ask.0
}

impl Definition {
    /// Finds now what would otherwise fail the first request.
    fn checked(self) -> Result<Self, String> {
        EndpointSpec::new("provider", &self.base_url)
            .validate()
            .map_err(|_| "base_url must be an http(s) URL".to_owned())?;
        for url in self.base_urls.values() {
            EndpointSpec::new("provider", url)
                .validate()
                .map_err(|_| "base_urls must be http(s) URLs".to_owned())?;
        }
        let others = self
            .wires
            .values()
            .map(|other| (other.wire, &other.capabilities));
        for (wire, capabilities) in others.chain([(self.wire, &self.capabilities)]) {
            match wire {
                Wire::Anthropic => drop(parse::<AnthropicCapabilities>(capabilities)?),
                Wire::Responses => drop(parse::<ResponsesCapabilities>(capabilities)?),
                Wire::Chat => {
                    drop(parse::<ProviderCapabilities>(capabilities)?);
                    // protocore-openai passes over a key it does not know.
                    let known = fields_of::<ProviderCapabilities>();
                    let unknown = capabilities
                        .keys()
                        .find(|key| !known.contains(&key.as_str()));
                    if let Some(key) = unknown {
                        return Err(format!("capabilities: unknown field `{key}`"));
                    }
                }
            }
        }
        Ok(self)
    }
}

impl Provider {
    fn label(&self) -> &str {
        self.definition.label.as_deref().unwrap_or(&self.id)
    }

    /// A provider that names no variable for a key is one that wants none: a gateway on somebody's
    /// own network.
    fn needs_key(&self) -> bool {
        self.definition.local.is_none()
            && (self.definition.sign_in.is_some() || !self.definition.api_key_env.0.is_empty())
    }

    fn no_key(&self) -> ProviderProblem {
        if self.definition.sign_in.is_some() {
            let message = format!(
                "nobody is signed in to {}; run `dae login {}`",
                self.label(),
                self.id
            );
            return ProviderProblem::new(Reason::Unauthorized, &*self.id, message);
        }
        no_key(&self.id, self.label(), &self.definition.api_key_env.0)
    }

    fn group(&self) -> Group {
        let definition = &self.definition;
        definition
            .group
            .unwrap_or(if definition.local.is_some() || !self.built_in {
                Group::Local
            } else {
                Group::Api
            })
    }

    fn lists(&self) -> bool {
        self.definition
            .list_models
            .unwrap_or(self.snapshot.is_empty() && self.definition.models.is_empty())
    }

    /// `own` is the wire the model itself names.
    fn route(&self, model: &str, own: Option<Wire>) -> Route<'_> {
        let definition = &self.definition;
        if let Some(wire) = own.filter(|wire| *wire != definition.wire) {
            let base_url = definition.base_urls.get(&wire);
            return Route {
                wire,
                auth: definition.auth.unwrap_or(wire.auth()),
                capabilities: &USUAL,
                base_url: base_url.unwrap_or(&definition.base_url),
            };
        }
        let other = definition
            .wires
            .iter()
            .find(|(prefix, _)| model.starts_with(prefix.as_str()));
        let (wire, auth, capabilities) = match other {
            Some((_, other)) => (other.wire, other.auth, &other.capabilities),
            None => (definition.wire, definition.auth, &definition.capabilities),
        };
        Route {
            wire,
            auth: auth.unwrap_or(wire.auth()),
            capabilities,
            base_url: &definition.base_url,
        }
    }

    /// The headers of every request: the key and the person's own, which win.
    fn headers(&self, route: &Route<'_>, key: Option<&str>) -> Vec<(String, String)> {
        let mut headers = vec![("user-agent".to_owned(), USER_AGENT.to_owned())];
        if route.wire == Wire::Anthropic {
            headers.push((
                "anthropic-version".to_owned(),
                crate::anthropic::VERSION.to_owned(),
            ));
        }
        if let Some(key) = key {
            headers.push(match route.auth {
                Auth::XApiKey => ("x-api-key".to_owned(), key.to_owned()),
                Auth::Bearer => ("authorization".to_owned(), format!("Bearer {key}")),
            });
        }
        for (name, value) in &self.definition.headers {
            let name = name.to_lowercase();
            headers.retain(|(known, _)| *known != name);
            headers.push((name, value.clone()));
        }
        headers
    }

    /// The header that tells the provider which conversation a request belongs to.
    fn session(&self, key: &str) -> Option<(String, String)> {
        let name = self.definition.session_header.as_ref()?;
        Some((name.to_lowercase(), key.to_owned()))
    }

    fn spec(&self, base_url: &str) -> EndpointSpec {
        let mut spec = EndpointSpec::new(self.id.as_str(), base_url);
        if let Some(seconds) = self.definition.timeout_seconds.filter(|s| *s > 0.0) {
            spec.timeout_seconds = seconds;
        }
        spec
    }

    /// One client for a provider's whole life: its connections are what the next request saves.
    fn client(&self) -> Result<reqwest::Client, ProviderProblem> {
        let mut client = self.client.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(client) = &*client {
            return Ok(client.clone());
        }
        let built = build_client(&self.spec(&self.definition.base_url)).map_err(|error| {
            ProviderProblem::new(Reason::Internal, &*self.id, error.to_string())
        })?;
        Ok(client.insert(built).clone())
    }

    /// The model's wire, and the same once more when it is one of those written here.
    fn llm(
        &self,
        route: &Route<'_>,
        opening: Opening<'_>,
    ) -> Result<(Arc<dyn LlmProvider>, Option<Native>), ProviderProblem> {
        let model = opening.model;
        let internal =
            |error: String| ProviderProblem::new(Reason::Internal, self.id.as_str(), error);
        let dialect: Box<dyn Dialect> = match route.wire {
            Wire::Chat => return Ok((self.chat(route, opening)?, None)),
            Wire::Anthropic => Box::new(Anthropic {
                provider: self.id.clone(),
                capabilities: parse(route.capabilities).map_err(internal)?,
                takes_effort: !model.efforts.is_empty(),
            }),
            Wire::Responses => Box::new(Responses::new(
                self.id.clone(),
                parse(route.capabilities).map_err(internal)?,
                !model.efforts.is_empty(),
            )),
        };
        let mut headers = self.headers(route, opening.key);
        headers.extend(self.session(opening.session_key));
        let endpoint = Endpoint {
            provider: self.id.clone(),
            base_url: route.base_url.to_owned(),
            headers,
            live_key: opening.live_key,
            client: self.client()?,
        };
        let native = Native::new(endpoint, dialect, opening.load_image, model.images);
        Ok((Arc::new(native.clone()), Some(native)))
    }

    fn chat(
        &self,
        route: &Route<'_>,
        opening: Opening<'_>,
    ) -> Result<Arc<dyn LlmProvider>, ProviderProblem> {
        let model = opening.model;
        let internal =
            |error: String| ProviderProblem::new(Reason::Internal, self.id.as_str(), error);
        let mut capabilities: ProviderCapabilities = parse(route.capabilities).map_err(internal)?;
        capabilities.images = model
            .images
            .then(|| capabilities.images.unwrap_or_default());
        if model.efforts.iter().any(|effort| effort == "none") {
            capabilities
                .reasoning_off_effort
                .get_or_insert_with(|| "none".to_owned());
        }
        let mut spec = self.spec(route.base_url);
        spec.api_key = ApiKey::new(opening.key.unwrap_or_default());
        spec.headers
            .insert("user-agent".to_owned(), USER_AGENT.to_owned());
        spec.headers.extend(self.session(opening.session_key));
        for (name, value) in &self.definition.headers {
            spec.headers.insert(name.to_lowercase(), value.clone());
        }
        spec.capabilities = capabilities;
        spec.cache_key_field
            .clone_from(&self.definition.cache_key_field);
        spec.extra_body.clone_from(&self.definition.extra_body);
        let client = self.client()?;
        let options = ProviderOptions {
            image_loader: Some(opening.load_image),
            transport: self.definition.quirk.map(|quirk| {
                let client = client.clone();
                Arc::new(QuirkTransport { client, quirk }) as Arc<_>
            }),
            ..ProviderOptions::default()
        };
        let provider = OpenAiCompatProvider::with_client(spec, client, options)
            .map_err(|error| internal(error.to_string()))?;
        Ok(Arc::new(provider))
    }
}

/// What a model is opened with.
struct Opening<'a> {
    key: Option<&'a str>,
    live_key: Option<LiveKey>,
    model: &'a Model,
    session_key: &'a str,
    load_image: ImageLoader,
}

impl Wire {
    fn auth(self) -> Auth {
        match self {
            Self::Anthropic => Auth::XApiKey,
            _ => Auth::Bearer,
        }
    }
}

/// Reads `data:` URLs itself and leaves every other reference to `other`.
fn image_loader(other: Option<ImageLoader>) -> ImageLoader {
    Arc::new(move |host, reference| {
        if let Some(image) = data_url(&reference) {
            return protocore::ports::ready(Ok(image));
        }
        match &other {
            Some(load) => load(host, reference),
            None => host::callback(async move {
                Err(PortError::exception(
                    ["builtins.LookupError", "builtins.Exception"],
                    "there is nobody to load this image",
                ))
            }),
        }
    })
}

fn data_url(reference: &str) -> Option<(Vec<u8>, String)> {
    let (media_type, data) = reference.strip_prefix("data:")?.split_once(";base64,")?;
    Some((STANDARD.decode(data).ok()?, media_type.to_owned()))
}
