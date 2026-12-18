//! Tokens and money, by model, for the main conversation, its subagents and the requests beside it.

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

use crate::protocol::Price;

/// One request's tokens. `input` leaves out what was read from or written to the cache.
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Tokens {
    pub input: i64,
    pub output: i64,
    pub cache_read: i64,
    pub cache_write: i64,
}

impl Tokens {
    /// From the core's shape, whose `input_tokens` is the whole prompt.
    pub fn of_core(usage: &Map<String, Value>) -> Self {
        let get = |name: &str| usage.get(name).and_then(Value::as_i64).unwrap_or(0);
        let cache_read = get("cache_read_input_tokens").max(get("cache_read_tokens"));
        let cache_write = get("cache_creation_input_tokens");
        Self {
            input: (get("input_tokens") - cache_read - cache_write).max(0),
            output: get("output_tokens"),
            cache_read,
            cache_write,
        }
    }

    pub fn prompt(&self) -> i64 {
        self.input + self.cache_read + self.cache_write
    }
}

#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct ModelUsage {
    pub model: String,
    #[serde(flatten)]
    pub tokens: Tokens,
    pub requests: i64,
    pub cost_usd: f64,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Usage {
    #[serde(flatten)]
    pub tokens: Tokens,
    pub requests: i64,
    pub steps: i64,
    pub cost_usd: f64,
    /// False once a model without a known price was asked.
    pub cost_known: bool,
    pub by_model: Vec<ModelUsage>,
    pub duration_ms: i64,
    pub api_duration_ms: i64,
}

impl Default for Usage {
    fn default() -> Self {
        Self {
            tokens: Tokens::default(),
            requests: 0,
            steps: 0,
            cost_usd: 0.0,
            cost_known: true,
            by_model: Vec::new(),
            duration_ms: 0,
            api_duration_ms: 0,
        }
    }
}

/// One request as it is added and written down.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Spent {
    pub model: String,
    #[serde(flatten)]
    pub tokens: Tokens,
    /// Absent when the model's price is not known.
    pub cost_usd: Option<f64>,
    pub api_ms: i64,
    /// Whether the main conversation asked.
    pub step: bool,
}

impl Spent {
    pub fn new(
        model: &str,
        price: Option<&Price>,
        tokens: Tokens,
        api_ms: i64,
        step: bool,
    ) -> Self {
        Self {
            model: model.to_owned(),
            tokens,
            cost_usd: price.map(|price| crate::models::cost(price, &tokens)),
            api_ms,
            step,
        }
    }
}

impl Usage {
    pub fn add(&mut self, spent: &Spent) {
        let cost = spent.cost_usd.unwrap_or(0.0);
        self.cost_known &= spent.cost_usd.is_some();
        self.requests += 1;
        self.steps += i64::from(spent.step);
        self.cost_usd += cost;
        self.api_duration_ms += spent.api_ms;
        add(&mut self.tokens, &spent.tokens);
        let at = self
            .by_model
            .iter()
            .position(|row| row.model == spent.model);
        let at = at.unwrap_or_else(|| {
            self.by_model.push(ModelUsage {
                model: spent.model.clone(),
                ..Default::default()
            });
            self.by_model.len() - 1
        });
        let row = &mut self.by_model[at];
        add(&mut row.tokens, &spent.tokens);
        row.requests += 1;
        row.cost_usd += cost;
    }
}

fn add(sum: &mut Tokens, more: &Tokens) {
    sum.input += more.input;
    sum.output += more.output;
    sum.cache_read += more.cache_read;
    sum.cache_write += more.cache_write;
}
