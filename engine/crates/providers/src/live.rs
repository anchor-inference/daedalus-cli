//! The models a provider itself lists.
//!
//! What the snapshot cannot know: which models a local server holds, and what a router added since
//! the snapshot was written.

use std::path::Path;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use crate::catalogue::{ModelEntry, Wire};
use crate::price::{Price, PriceTier};

/// How long a list is good for.
const FRESH: Duration = Duration::from_secs(24 * 60 * 60);
/// A server on this machine answers at once or is not there.
const LOCAL_TIMEOUT: Duration = Duration::from_secs(2);
const REMOTE_TIMEOUT: Duration = Duration::from_secs(20);
/// The window assumed for a model whose server does not say. Small on purpose: a conversation
/// summed up too early still works, and one past the window does not.
pub(crate) const UNKNOWN_WINDOW: i64 = 32_768;
const LONGEST_REPLY: i64 = 131_072;

/// A server that runs on somebody's own machine, by how it describes its models.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "snake_case")]
pub(crate) enum Local {
    Ollama,
    LmStudio,
    LlamaCpp,
    /// `/models` and no more, as vLLM.
    Plain,
}

/// Asks one provider.
pub(crate) struct Asker {
    pub client: reqwest::Client,
    /// The API root.
    pub base_url: String,
    /// Where the list is, where that is not `/models`.
    pub path: Option<String>,
    pub headers: Vec<(String, String)>,
    pub local: Option<Local>,
}

/// Where a list is, when nothing else is said of it.
pub(crate) const LIST_PATH: &str = "/models?limit=1000";

/// The models in the answer of a provider that is not a local one with an API of its own.
pub(crate) fn in_answer(body: &Value) -> Vec<ModelEntry> {
    let mut models = listed(body);
    models.retain(worth_listing);
    models
}

fn worth_listing(model: &ModelEntry) -> bool {
    !model.id.contains("embed")
}

impl Asker {
    pub async fn models(&self) -> Result<Vec<ModelEntry>, reqwest::Error> {
        let mut models = match self.local {
            Some(Local::Ollama) => self.ollama().await?,
            Some(Local::LmStudio) => {
                let url = format!("{}/api/v1/models", self.root());
                lm_studio(&self.get(&url).await?)
            }
            Some(Local::LlamaCpp) => self.llama_cpp().await?,
            _ => {
                let path = self.path.as_deref().unwrap_or(LIST_PATH);
                listed(&self.get(&format!("{}{path}", self.base())).await?)
            }
        };
        models.retain(worth_listing);
        Ok(models)
    }

    fn base(&self) -> &str {
        self.base_url.trim_end_matches('/')
    }

    /// Where a local server's own API is, beside the `/v1` it shares with everybody.
    fn root(&self) -> &str {
        self.base().trim_end_matches("/v1")
    }

    async fn get(&self, url: &str) -> Result<Value, reqwest::Error> {
        self.send(self.client.get(url)).await
    }

    async fn send(&self, mut request: reqwest::RequestBuilder) -> Result<Value, reqwest::Error> {
        for (name, value) in &self.headers {
            request = request.header(name, value);
        }
        let timeout = if self.local.is_some() {
            LOCAL_TIMEOUT
        } else {
            REMOTE_TIMEOUT
        };
        let response = request.timeout(timeout).send().await?;
        response.error_for_status()?.json().await
    }

    async fn ollama(&self) -> Result<Vec<ModelEntry>, reqwest::Error> {
        let tags = self.get(&format!("{}/api/tags", self.root())).await?;
        let running = self
            .get(&format!("{}/api/ps", self.root()))
            .await
            .unwrap_or_default();
        let names = rows(&tags, "models").filter_map(|row| row["name"].as_str());
        let shown = names.map(|name| {
            let running = &running;
            async move {
                let request = self
                    .client
                    .post(format!("{}/api/show", self.root()))
                    .json(&json!({ "model": name }));
                let details = self.send(request).await.ok()?;
                ollama_model(name, &details, running)
            }
        });
        let shown = futures::future::join_all(shown).await;
        Ok(shown.into_iter().flatten().collect())
    }

    async fn llama_cpp(&self) -> Result<Vec<ModelEntry>, reqwest::Error> {
        let mut models = listed(&self.get(&format!("{}/models", self.base())).await?);
        let props = self.get(&format!("{}/props", self.root())).await;
        // A server that holds several models has no one set of properties.
        if let (Ok(props), [model]) = (props, models.as_mut_slice()) {
            let settings = &props["default_generation_settings"];
            if let Some(window) = settings["n_ctx"]
                .as_i64()
                .or(settings["params"]["n_ctx"].as_i64())
            {
                model.context_window = Some(window);
            }
            model.images = props["modalities"]["vision"].as_bool().unwrap_or(false);
            model.efforts = words(&props["chat_template_caps"]["reasoning_effort_levels"]);
        }
        Ok(models)
    }
}

fn rows<'a>(body: &'a Value, key: &str) -> impl Iterator<Item = &'a Value> {
    body[key].as_array().into_iter().flatten()
}

fn words(value: &Value) -> Vec<String> {
    let words = value.as_array().into_iter().flatten();
    words.filter_map(Value::as_str).map(str::to_owned).collect()
}

fn supported(value: &Value) -> bool {
    value["supported"].as_bool().unwrap_or(false)
}

const LEVELS: [&str; 7] = ["none", "minimal", "low", "medium", "high", "xhigh", "max"];

/// Orders levels from the least thinking to the most, and drops what is none.
fn in_order(levels: Vec<String>) -> Vec<String> {
    LEVELS
        .iter()
        .filter(|level| levels.iter().any(|have| have == *level))
        .map(|level| (*level).to_owned())
        .collect()
}

/// `GET /models` of anybody: every server adds its own fields to OpenAI's bare list of names, and
/// no two mean different things by the same one. ChatGPT's list is `models`, Together's has no name.
fn listed(body: &Value) -> Vec<ModelEntry> {
    let lists = [body, &body["data"], &body["models"]];
    let list = lists.into_iter().find_map(Value::as_array);
    list.into_iter().flatten().filter_map(row).collect()
}

/// Whether an agent can work with the model: it writes text, calls tools and is meant to be shown.
/// What a server does not say is taken to be so.
fn fits(row: &Value) -> bool {
    let has = |list: &Value, wanted: &str| {
        let words = words(list);
        words.is_empty() || words.iter().any(|word| word == wanted)
    };
    let capabilities = &row["capabilities"];
    let told = [
        &capabilities["tools"]["supported"],
        &capabilities["tool_calling"],
        &capabilities["function_calling"],
        &row["supports_tool_calling"],
        &row["supports_tools"],
        &row["model_spec"]["capabilities"]["supportsFunctionCalling"],
    ];
    let kind = row["type"].as_str().or(row["model_type"].as_str());
    let hosts = || rows(row, "providers");
    told.iter().all(|says| says.as_bool() != Some(false))
        && has(&row["supported_parameters"], "tools")
        && has(&row["supported_features"], "tools")
        && has(&row["architecture"]["output_modalities"], "text")
        && has(&row["output_modalities"], "text")
        // One that draws is made for that, unless the server names tools as a feature of it: Poe says
        // of every GPT that it draws.
        && (words(&row["supported_features"]).iter().any(|word| word == "tools")
            || !words(&row["architecture"]["output_modalities"])
                .iter()
                .any(|kind| kind == "image"))
        && has(&row["modalities"]["output"], "text")
        && kind.is_none_or(|kind| matches!(kind, "chat" | "language" | "text" | "llm" | "model"))
        && row["visibility"].as_str().is_none_or(|seen| seen == "list")
        && row["supported_endpoints"] != json!([])
        && (hosts().next().is_none() || hosts().any(|host| host["supports_tools"] != false))
}

/// The wire a model asks to be spoken to in, where its server has several: OpenCode's list says so.
/// `None` is a wire that is not spoken here.
fn wire(row: &Value) -> Option<Option<Wire>> {
    Some(match row["recommended_api"].as_str() {
        None => None,
        Some("chat-completions") => Some(Wire::Chat),
        Some("responses") => Some(Wire::Responses),
        Some("messages") => Some(Wire::Anthropic),
        Some(_) => return None,
    })
}

fn row(row: &Value) -> Option<ModelEntry> {
    let id = row["id"].as_str().or(row["slug"].as_str())?;
    // The same model again: OpenRouter's `:batch` answers in hours, and Requesty's `@` is a region.
    if !fits(row) || id.ends_with(":batch") || id.contains('@') {
        return None;
    }
    let wire = wire(row)?;
    let first = |keys: &[&Value]| {
        keys.iter()
            .find_map(|value| value.as_i64())
            .filter(|n| *n > 0)
    };
    let spec = &row["model_spec"];
    // A router that does not say where a request goes has the window of the smallest host.
    let hosts = rows(row, "providers").filter(|host| host["supports_tools"] != false);
    let smallest = hosts
        .filter_map(|host| host["context_length"].as_i64())
        .min();
    let smallest = json!(smallest);
    let window = first(&[
        &row["meta"]["n_ctx"],
        &row["loaded_context_length"],
        &row["max_model_len"],
        // ChatGPT's list: what its own program uses unless told otherwise is `context_window`.
        &row["max_context_window"],
        &row["context_window"],
        &row["context_length"],
        &row["max_input_tokens"],
        &row["context_size"],
        &row["limit"]["input"],
        &row["limit"]["context"],
        &row["metadata"]["context_length"],
        &spec["availableContextTokens"],
        &smallest,
        &row["meta"]["n_ctx_train"],
    ]);
    let output = first(&[
        &row["top_provider"]["max_completion_tokens"],
        &row["max_completion_tokens"],
        &row["max_tokens"],
        &row["max_output_length"],
        &row["max_output_tokens"],
        &row["limit"]["output"],
        &spec["maxCompletionTokens"],
    ]);
    let capabilities = &row["capabilities"];
    let mut efforts = match &capabilities["effort"] {
        Value::Object(levels) => {
            let mut efforts: Vec<String> = levels
                .iter()
                .filter(|(_, level)| supported(level))
                .map(|(level, _)| level.clone())
                .collect();
            if supported(&capabilities["thinking"]["types"]["disabled"]) && !efforts.is_empty() {
                efforts.push("none".to_owned());
            }
            efforts
        }
        _ => [
            &row["reasoning"]["supported_efforts"],
            &capabilities["reasoning"]["effort"],
            &row["reasoning_parameters"]["efforts"],
            &spec["capabilities"]["reasoningEffortOptions"],
        ]
        .into_iter()
        .map(words)
        .find(|levels| !levels.is_empty())
        .unwrap_or_else(|| {
            rows(row, "supported_reasoning_levels")
                .chain(rows(row, "reasoning_options"))
                .flat_map(|level| match level["effort"].as_str() {
                    Some(effort) => vec![effort.to_owned()],
                    None => words(&level["values"]),
                })
                .collect()
        }),
    };
    let reasoning = &row["reasoning"];
    if let Some(mandatory) = reasoning["mandatory"].as_bool() {
        // OpenRouter's words: `null` is every level there is, and a model without the field can only
        // be switched on and off, where any level is on.
        match reasoning.get("supported_efforts") {
            Some(Value::Null) => efforts.extend(LEVELS[1..].iter().map(|l| (*l).to_owned())),
            None if !mandatory => efforts.push("high".to_owned()),
            _ => {}
        }
        if mandatory {
            efforts.retain(|effort| effort != "none");
        } else if !efforts.is_empty() {
            efforts.push("none".to_owned());
        }
    }
    // Poe lists what a request may carry. Its Claude models take the effort under names of their own,
    // which are not sent, so those are left out.
    let knob = rows(row, "parameters").find(|knob| {
        knob["name"] == "reasoning_effort"
            || knob["name"] == "thinking_level" && reasoning["supports_reasoning_effort"] == true
    });
    if let Some(knob) = knob.filter(|_| efforts.is_empty()) {
        efforts = words(&knob["schema"]["enum"]);
    }
    let efforts = in_order(efforts);
    let default_effort = row["reasoning"]["default_effort"]
        .as_str()
        .or(knob.and_then(|knob| knob["default_value"].as_str()))
        .or(row["default_reasoning_level"].as_str())
        .or(spec["capabilities"]["defaultReasoningEffort"].as_str())
        .or((reasoning["default_enabled"] == false).then_some("none"))
        .or((reasoning.is_object() && efforts.len() == 2 && efforts[0] == "none").then_some("high"))
        .filter(|effort| efforts.iter().any(|level| level == effort))
        .map(str::to_owned);
    let inputs = [
        &row["architecture"]["input_modalities"],
        &row["input_modalities"],
        &row["modalities"]["input"],
    ];

    Some(ModelEntry {
        id: id.to_owned(),
        label: ["display_name", "name"]
            .iter()
            .find_map(|key| row[*key].as_str())
            .map(str::to_owned),
        context_window: window,
        // A limit as long as the window is the server's way to say that there is none.
        max_output_tokens: output
            .map(|tokens| tokens.min(LONGEST_REPLY))
            .filter(|tokens| window.is_none_or(|window| *tokens < window)),
        efforts,
        default_effort,
        images: supported(&capabilities["image_input"])
            || row["supports_vision"] == true
            || spec["capabilities"]["supportsVision"] == true
            || inputs
                .into_iter()
                .flat_map(words)
                .any(|kind| kind.starts_with("image")),
        price: price(row),
        wire,
    })
}

/// The price a list tells, in the ways whose unit is certain.
fn price(row: &Value) -> Option<Price> {
    let text = &row["cost"]["text"];
    if let (Some(input), Some(output)) = (
        text["input"]["price"].as_f64(),
        text["output"]["price"].as_f64(),
    ) {
        // OpenCode's, for a million tokens.
        let cache = &text["input"]["cache"];
        return Some(Price {
            input,
            output,
            cache_read: cache["read"].as_f64(),
            cache_write: cache["write"].as_f64(),
            ..Price::default()
        });
    }
    let dollars = |key: &str| {
        let one = row[key].as_f64()?;
        (one >= 0.0).then(|| (one * 1e12).round() / 1e6)
    };
    if let (Some(input), Some(output)) = (dollars("input_price"), dollars("output_price")) {
        // Requesty's, for one.
        return Some(Price {
            input,
            output,
            cache_read: dollars("cached_price"),
            cache_write: dollars("caching_price"),
            ..Price::default()
        });
    }
    prices(&row["pricing"])
}

/// OpenRouter's prices: dollars for one token, as text, and `-1` where it depends on the model a
/// router picks. Vercel has other names for two of them.
fn prices(pricing: &Value) -> Option<Price> {
    let dollars = |value: &Value| {
        let one: f64 = value.as_str()?.parse().ok()?;
        // Back to the round number the provider set: 0.0000002 is not 0.2 in binary.
        (one >= 0.0).then(|| (one * 1e12).round() / 1e6)
    };
    let of = |prices: &Value| {
        Some(Price {
            input: dollars(&prices["prompt"]).or_else(|| dollars(&prices["input"]))?,
            output: dollars(&prices["completion"]).or_else(|| dollars(&prices["output"]))?,
            cache_read: dollars(&prices["input_cache_read"]),
            cache_write: dollars(&prices["input_cache_write"]),
            cache_write_long: dollars(&prices["input_cache_write_1h"]),
            tiers: Vec::new(),
        })
    };
    let mut price = of(pricing)?;
    price.tiers = rows(pricing, "overrides")
        .filter_map(|tier| {
            Some(PriceTier {
                over: tier["min_prompt_tokens"].as_i64()?,
                price: of(tier)?,
            })
        })
        .collect();
    Some(price)
}

fn ollama_model(name: &str, details: &Value, running: &Value) -> Option<ModelEntry> {
    let capabilities = words(&details["capabilities"]);
    let can = |what: &str| capabilities.iter().any(|known| known == what);
    if !can("tools") {
        return None;
    }
    // Loaded, the window is a fact; set in the model's file it is a promise. Otherwise it depends
    // on the machine's memory, and a prompt past it is cut without a word.
    let loaded = rows(running, "models")
        .find(|model| model["name"] == name)
        .and_then(|model| model["context_length"].as_i64());
    let set = details["parameters"].as_str().and_then(|text| {
        text.lines()
            .find_map(|line| line.trim().strip_prefix("num_ctx"))
            .and_then(|value| value.trim().parse().ok())
    });
    let most = details["model_info"].as_object().and_then(|info| {
        info.iter()
            .find(|(key, _)| key.ends_with(".context_length"))
            .and_then(|(_, value)| value.as_i64())
    });
    let mut efforts = Vec::new();
    for value in rows(&details["thinking"], "values") {
        match value {
            Value::Bool(false) => efforts.push("none".to_owned()),
            // On or off: any level is on.
            Value::Bool(true) => efforts.push("high".to_owned()),
            Value::String(level) => efforts.push(level.clone()),
            _ => {}
        }
    }
    let default_effort = match &details["thinking"]["default"] {
        Value::Bool(on) => Some(if *on { "high" } else { "none" }.to_owned()),
        Value::String(level) => Some(level.clone()),
        _ => None,
    };
    Some(ModelEntry {
        id: name.to_owned(),
        context_window: loaded
            .or(set)
            .or(most.map(|window| window.min(UNKNOWN_WINDOW))),
        efforts: in_order(efforts),
        default_effort,
        images: can("vision"),
        ..ModelEntry::default()
    })
}

fn lm_studio(body: &Value) -> Vec<ModelEntry> {
    rows(body, "models")
        .filter(|model| model["type"] == "llm")
        .filter_map(|model| {
            let loaded = &model["loaded_instances"][0];
            // A loaded copy answers to its own name.
            let id = loaded["id"].as_str().or(model["key"].as_str())?;
            let most = model["max_context_length"].as_i64();
            Some(ModelEntry {
                id: id.to_owned(),
                label: model["display_name"].as_str().map(str::to_owned),
                context_window: loaded["config"]["context_length"]
                    .as_i64()
                    .or(most.map(|window| window.min(UNKNOWN_WINDOW))),
                images: model["capabilities"]["vision"].as_bool().unwrap_or(false),
                ..ModelEntry::default()
            })
        })
        .collect()
}

#[derive(Serialize, Deserialize)]
struct Kept {
    base_url: String,
    fetched_at: u64,
    models: Vec<ModelEntry>,
}

fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |time| time.as_secs())
}

/// The list kept in `file`, and whether it is still good. A list of another address is none.
pub(crate) fn kept(file: &Path, base_url: &str) -> Option<(Vec<ModelEntry>, bool)> {
    let kept: Kept = serde_json::from_slice(&std::fs::read(file).ok()?).ok()?;
    if kept.base_url != base_url {
        return None;
    }
    let age = now().checked_sub(kept.fetched_at)?;
    Some((kept.models, age < FRESH.as_secs()))
}

/// Keeps a list, whole or not at all: another engine may read the file at any moment.
pub(crate) fn keep(file: &Path, base_url: &str, models: &[ModelEntry]) -> std::io::Result<()> {
    let kept = Kept {
        base_url: base_url.to_owned(),
        fetched_at: now(),
        models: models.to_vec(),
    };
    if let Some(folder) = file.parent() {
        std::fs::create_dir_all(folder)?;
    }
    let part = file.with_extension(format!("{}.part", uuid::Uuid::new_v4().simple()));
    std::fs::write(&part, serde_json::to_vec(&kept)?)?;
    std::fs::rename(&part, file)
}
