//! The models a provider itself lists.
//!
//! What the snapshot cannot know: which models a local server holds, and what a router added since
//! the snapshot was written.

use std::path::Path;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use crate::catalogue::ModelEntry;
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
    pub headers: Vec<(String, String)>,
    pub local: Option<Local>,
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
            _ => listed(
                &self
                    .get(&format!("{}/models?limit=1000", self.base()))
                    .await?,
            ),
        };
        models.retain(|model| !model.id.contains("embed"));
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

/// Orders levels from the least thinking to the most, and drops what is none.
fn in_order(levels: Vec<String>) -> Vec<String> {
    ["none", "minimal", "low", "medium", "high", "xhigh", "max"]
        .iter()
        .filter(|level| levels.iter().any(|have| have == *level))
        .map(|level| (*level).to_owned())
        .collect()
}

/// `GET /models` of anybody: every server adds its own fields to OpenAI's bare list of names, and
/// no two mean different things by the same one.
fn listed(body: &Value) -> Vec<ModelEntry> {
    rows(body, "data").filter_map(row).collect()
}

fn row(row: &Value) -> Option<ModelEntry> {
    let id = row["id"].as_str()?;
    let parameters = words(&row["supported_parameters"]);
    let without_tools = !parameters.is_empty() && !parameters.iter().any(|name| name == "tools");
    // OpenRouter's `:batch` answers in hours.
    if without_tools || id.ends_with(":batch") || row["type"] == "embedding" {
        return None;
    }
    let first = |keys: &[&Value]| {
        keys.iter()
            .find_map(|value| value.as_i64())
            .filter(|n| *n > 0)
    };
    let window = first(&[
        &row["meta"]["n_ctx"],
        &row["loaded_context_length"],
        &row["max_model_len"],
        &row["context_window"],
        &row["context_length"],
        &row["max_input_tokens"],
        &row["meta"]["n_ctx_train"],
    ]);
    let output = first(&[
        &row["top_provider"]["max_completion_tokens"],
        &row["max_completion_tokens"],
        &row["max_tokens"],
    ]);
    let capabilities = &row["capabilities"];
    let efforts = match &capabilities["effort"] {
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
        _ => words(&row["reasoning"]["supported_efforts"]),
    };
    Some(ModelEntry {
        id: id.to_owned(),
        label: ["display_name", "name"]
            .iter()
            .find_map(|key| row[*key].as_str())
            .map(str::to_owned),
        context_window: window,
        max_output_tokens: output.map(|tokens| tokens.min(LONGEST_REPLY)),
        efforts: in_order(efforts),
        default_effort: row["reasoning"]["default_effort"]
            .as_str()
            .map(str::to_owned),
        images: supported(&capabilities["image_input"])
            || words(&row["architecture"]["input_modalities"])
                .iter()
                .any(|kind| kind == "image"),
        price: price(&row["pricing"]),
    })
}

/// OpenRouter's prices: dollars for one token, as text, and `-1` where it depends on the model a
/// router picks.
fn price(pricing: &Value) -> Option<Price> {
    let dollars = |value: &Value| {
        let one: f64 = value.as_str()?.parse().ok()?;
        // Back to the round number the provider set: 0.0000002 is not 0.2 in binary.
        (one >= 0.0).then(|| (one * 1e12).round() / 1e6)
    };
    let of = |prices: &Value| {
        Some(Price {
            input: dollars(&prices["prompt"])?,
            output: dollars(&prices["completion"])?,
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
