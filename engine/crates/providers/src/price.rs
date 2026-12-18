//! What a request costs.

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

/// Dollars per million tokens.
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Price {
    /// Prompt tokens that were neither read from a cache nor written to one.
    pub input: f64,
    /// Reply tokens, the reasoning among them.
    pub output: f64,
    /// Prompt tokens read from the cache; the input price when the provider gives no discount.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_read: Option<f64>,
    /// Prompt tokens written to the cache; the input price when writing costs nothing extra.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_write: Option<f64>,
    /// Prompt tokens written to a cache that is kept for longer (an hour at Anthropic), where that
    /// has a price of its own.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_write_long: Option<f64>,
    /// The prices of long prompts, shortest first. A request past a threshold pays them for every
    /// one of its tokens, not for those past it.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub tiers: Vec<PriceTier>,
}

/// The prices of the requests whose whole prompt is longer than `over` tokens.
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct PriceTier {
    /// The prompt length, cache reads and writes included, past which the tier applies.
    pub over: i64,
    /// The tier's own prices; a price it leaves out falls back as in [`Price`].
    #[serde(flatten)]
    pub price: Price,
}

/// The tokens of one request, or of many added up.
///
/// `input` leaves out what was read from or written to the cache, unlike the `input_tokens` of
/// protocore's usage, which is the whole prompt.
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct TokenUsage {
    /// Prompt tokens paid in full.
    pub input: i64,
    /// Reply tokens, the reasoning among them.
    pub output: i64,
    /// Prompt tokens read from the cache.
    pub cache_read: i64,
    /// Prompt tokens written to the cache, the long-lived ones among them.
    pub cache_write: i64,
    /// The part of `cache_write` that is kept for longer.
    pub cache_write_long: i64,
    /// The part of `output` the model thought with.
    pub reasoning: i64,
    /// What the provider itself says the request cost (OpenRouter does).
    pub reported_cost: Option<f64>,
}

/// The key under which the Anthropic wire notes the long-lived part of the cache writes in a usage
/// map; protocore passes over keys it does not know.
pub(crate) const CACHE_WRITE_LONG_KEY: &str = "cache_creation_long_input_tokens";

impl TokenUsage {
    /// The usage of a protocore usage map (a `Usage` delta, an observation).
    pub fn from_map(usage: &Map<String, Value>) -> Self {
        let count = |key: &str| usage.get(key).and_then(Value::as_i64).unwrap_or(0).max(0);
        let cache_read = count("cache_read_tokens").max(count("cache_read_input_tokens"));
        let cache_write = count("cache_creation_input_tokens");
        Self {
            input: (count("input_tokens") - cache_read - cache_write).max(0),
            output: count("output_tokens"),
            cache_read,
            cache_write,
            cache_write_long: count(CACHE_WRITE_LONG_KEY).min(cache_write),
            reasoning: count("reasoning_tokens"),
            reported_cost: usage.get("cost_usd").and_then(Value::as_f64),
        }
    }

    /// The whole prompt, cached or not.
    pub fn prompt(&self) -> i64 {
        self.input + self.cache_read + self.cache_write
    }
}

/// What `usage` cost in dollars: what the provider reported when it did, else by `price`.
///
/// `usage` must be one request's. The price of a long prompt depends on that prompt alone, so a
/// sum over several requests would pay it for short ones.
pub fn cost(price: &Price, usage: &TokenUsage) -> f64 {
    if let Some(reported) = usage.reported_cost {
        return reported;
    }
    let price = price
        .tiers
        .iter()
        .filter(|tier| usage.prompt() > tier.over)
        .max_by_key(|tier| tier.over)
        .map_or(price, |tier| &tier.price);
    let write = price.cache_write.unwrap_or(price.input);
    let long = usage.cache_write_long.clamp(0, usage.cache_write.max(0));
    let dollars = usage.input as f64 * price.input
        + usage.output as f64 * price.output
        + usage.cache_read as f64 * price.cache_read.unwrap_or(price.input)
        + (usage.cache_write - long) as f64 * write
        + long as f64 * price.cache_write_long.unwrap_or(write);
    dollars / 1_000_000.0
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn opus() -> Price {
        Price {
            input: 4.0,
            output: 20.0,
            cache_read: Some(0.2),
            cache_write: Some(5.0),
            cache_write_long: Some(8.0),
            tiers: Vec::new(),
        }
    }

    #[test]
    fn every_kind_of_prompt_token_has_its_own_price() {
        let usage = TokenUsage {
            input: 10_000,
            output: 15_000,
            cache_read: 40_000,
            cache_write: 3_000,
            cache_write_long: 1_000,
            ..Default::default()
        };
        let expected = 0.04 + 0.3 + 0.008 + 0.01 + 0.008;
        assert!((cost(&opus(), &usage) - expected).abs() < 1e-12);
    }

    #[test]
    fn a_long_prompt_pays_the_long_price_for_all_of_it() {
        let price = Price {
            input: 0.1,
            output: 0.5,
            cache_read: Some(0.01),
            tiers: vec![PriceTier {
                over: 100_000,
                price: Price {
                    input: 0.5,
                    output: 2.5,
                    cache_read: Some(0.05),
                    ..Default::default()
                },
            }],
            ..Default::default()
        };
        // The cached part counts towards the length of the prompt.
        let mut usage = TokenUsage {
            input: 1_000,
            cache_read: 99_000,
            ..Default::default()
        };
        assert!((cost(&price, &usage) - (0.0001 + 0.00099)).abs() < 1e-12);
        usage.input += 1;
        assert!((cost(&price, &usage) - (1_001.0 * 0.5 + 99_000.0 * 0.05) / 1e6).abs() < 1e-12);
    }

    #[test]
    fn the_reported_cost_wins() {
        let usage = json!({"input_tokens": 1000, "output_tokens": 10, "cost_usd": 0.5});
        let usage = TokenUsage::from_map(usage.as_object().unwrap());
        assert_eq!(cost(&opus(), &usage), 0.5);
    }

    #[test]
    fn the_core_counts_the_whole_prompt_as_input() {
        let usage = json!({
            "input_tokens": 1000, "output_tokens": 10, "cache_read_tokens": 700,
            "cache_read_input_tokens": 700, "cache_creation_input_tokens": 200,
            "cache_creation_long_input_tokens": 150, "reasoning_tokens": 4,
        });
        let usage = TokenUsage::from_map(usage.as_object().unwrap());
        assert_eq!(
            (
                usage.input,
                usage.cache_read,
                usage.cache_write,
                usage.cache_write_long
            ),
            (100, 700, 200, 150)
        );
        assert_eq!(usage.prompt(), 1000);
    }
}
