//! Web search by a provider's own tool: one request beside the conversation, in which the provider
//! searches, reads and answers.

use std::time::Duration;

use serde::Deserialize;
use serde_json::{Map, Value, json};

use crate::price::TokenUsage;

/// The reply is a report, not a conversation.
const LONGEST_REPORT: i64 = 8_000;
/// Searches in one request. A question that needs more is several questions.
const MOST_SEARCHES: i64 = 5;
/// The provider reads pages before it answers, and says nothing meanwhile.
pub(crate) const TIMEOUT: Duration = Duration::from_secs(180);
/// How often a search that was paused is taken up again.
pub(crate) const ROUNDS: usize = 4;

/// Whose search tool it is, and what one search costs beside the tokens.
#[derive(Clone, Copy, Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct OwnSearch {
    pub by: By,
    #[serde(default)]
    pub price: f64,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum By {
    /// `web_search` of the Messages API.
    Anthropic,
    /// `web_search` of the Responses API.
    OpenAi,
    /// `openrouter:web_search`, which works for every model there.
    OpenRouter,
}

/// What to search for.
#[derive(Clone, Debug, Default)]
pub struct SearchRequest {
    /// The question, as a message to the model that searches.
    pub prompt: String,
    /// Only these sites, when there are any.
    pub allowed_domains: Vec<String>,
    /// Never these. Passed over beside `allowed_domains`: most services take one of the two.
    pub blocked_domains: Vec<String>,
}

/// What a search brought.
#[derive(Clone, Debug, PartialEq)]
pub struct SearchReport {
    /// The answer and the pages it rests on.
    pub text: String,
    /// The tokens; `reported_cost` has the price of the searches in it.
    pub usage: TokenUsage,
}

/// One answer of the provider.
pub(crate) struct Reply {
    pub text: String,
    /// Title and address of each page the answer names, or of each that was found if it names none.
    pub pages: Vec<(String, String)>,
    pub usage: TokenUsage,
    pub searches: i64,
    /// Why the search itself did not work.
    pub failed: Option<String>,
    /// The messages to go on with: the provider took a pause.
    pub go_on: Option<Vec<Value>>,
}

impl By {
    pub fn path(self) -> &'static str {
        match self {
            Self::Anthropic => "/messages",
            Self::OpenAi | Self::OpenRouter => "/responses",
        }
    }

    pub fn opening(self, request: &SearchRequest) -> Vec<Value> {
        vec![json!({"role": "user", "content": request.prompt})]
    }

    pub fn body(
        self,
        model: &str,
        efforts: &[String],
        longest: i64,
        messages: &[Value],
        request: &SearchRequest,
    ) -> Value {
        let (allowed, blocked) = domains(request);
        let longest = longest.min(LONGEST_REPORT);
        let mut filter = Map::new();
        let mut only = |key: &str, list: &[String]| {
            if !list.is_empty() {
                filter.insert(key.to_owned(), json!(list));
            }
        };
        only("allowed_domains", &allowed);
        let blocked_key = match self {
            Self::OpenRouter => "excluded_domains",
            _ => "blocked_domains",
        };
        only(blocked_key, &blocked);
        let mut body = match self {
            Self::Anthropic => {
                let mut tool = filter;
                // The later versions filter by running code, which not every model takes.
                tool.insert("type".into(), json!("web_search_20250305"));
                tool.insert("name".into(), json!("web_search"));
                tool.insert("max_uses".into(), json!(MOST_SEARCHES));
                return json!({
                    "model": model,
                    "max_tokens": longest,
                    "messages": messages,
                    "tools": [tool],
                });
            }
            Self::OpenAi => {
                let mut tool = json!({"type": "web_search"});
                if !filter.is_empty() {
                    tool["filters"] = Value::Object(filter);
                }
                json!({"tools": [tool], "store": false})
            }
            Self::OpenRouter => {
                let mut tool = json!({"type": "openrouter:web_search"});
                if !filter.is_empty() {
                    tool["parameters"] = Value::Object(filter);
                }
                json!({"tools": [tool]})
            }
        };
        body["model"] = json!(model);
        body["input"] = json!(messages);
        body["max_output_tokens"] = json!(longest);
        body["max_tool_calls"] = json!(MOST_SEARCHES);
        body["tool_choice"] = json!("required");
        if efforts.iter().any(|effort| effort == "low") {
            body["reasoning"] = json!({"effort": "low"});
        }
        body
    }

    pub fn read(self, answer: &Value, messages: &[Value]) -> Reply {
        match self {
            Self::Anthropic => messages_reply(answer, messages),
            Self::OpenAi | Self::OpenRouter => responses_reply(answer),
        }
    }
}

/// The sites as these services want them: without a scheme.
fn domains(request: &SearchRequest) -> (Vec<String>, Vec<String>) {
    let bare = |list: &[String]| -> Vec<String> {
        list.iter()
            .map(|site| {
                site.split_once("://")
                    .map_or(site.as_str(), |(_, rest)| rest)
            })
            .map(|site| site.trim_end_matches('/').to_owned())
            .filter(|site| !site.is_empty())
            .collect()
    };
    let allowed = bare(&request.allowed_domains);
    let blocked = match allowed.is_empty() {
        true => bare(&request.blocked_domains),
        false => Vec::new(),
    };
    (allowed, blocked)
}

fn items<'a>(value: &'a Value, key: &str) -> impl Iterator<Item = &'a Value> {
    value[key].as_array().into_iter().flatten()
}

fn page(of: &Value) -> Option<(String, String)> {
    let url = of["url"].as_str()?;
    let title = of["title"].as_str().filter(|title| !title.is_empty());
    Some((title.unwrap_or(url).to_owned(), url.to_owned()))
}

/// Every page once.
fn listed(cited: Vec<(String, String)>, found: Vec<(String, String)>) -> Vec<(String, String)> {
    let mut pages: Vec<(String, String)> = Vec::new();
    for page in if cited.is_empty() { found } else { cited } {
        if !pages.iter().any(|(_, url)| *url == page.1) {
            pages.push(page);
        }
    }
    pages
}

fn messages_reply(answer: &Value, messages: &[Value]) -> Reply {
    let (mut text, mut cited, mut found, mut failed) = (String::new(), vec![], vec![], None);
    for block in items(answer, "content") {
        match block["type"].as_str() {
            Some("text") => {
                text.push_str(block["text"].as_str().unwrap_or_default());
                cited.extend(items(block, "citations").filter_map(page));
            }
            Some("web_search_tool_result") => {
                found.extend(items(block, "content").filter_map(page));
                if let Some(code) = block["content"]["error_code"].as_str() {
                    failed = Some(code.to_owned());
                }
            }
            // What was said before a search is about the search.
            Some("server_tool_use") => text.clear(),
            _ => {}
        }
    }
    let used = &answer["usage"];
    let count = |key: &str| used[key].as_i64().unwrap_or(0).max(0);
    let go_on = (answer["stop_reason"] == "pause_turn").then(|| {
        let mut messages = messages.to_vec();
        messages.push(json!({"role": "assistant", "content": answer["content"]}));
        messages
    });
    Reply {
        text,
        pages: listed(cited, found),
        usage: TokenUsage {
            input: count("input_tokens"),
            output: count("output_tokens"),
            cache_read: count("cache_read_input_tokens"),
            cache_write: count("cache_creation_input_tokens"),
            ..TokenUsage::default()
        },
        searches: used["server_tool_use"]["web_search_requests"]
            .as_i64()
            .unwrap_or(0),
        failed,
        go_on,
    }
}

fn responses_reply(answer: &Value) -> Reply {
    let (mut text, mut cited, mut searches, mut failed) = (String::new(), vec![], 0, None);
    for item in items(answer, "output") {
        match item["type"].as_str() {
            Some("message") => {
                for part in items(item, "content") {
                    text.push_str(part["text"].as_str().unwrap_or_default());
                    for note in items(part, "annotations") {
                        // Chat completions hold it one level deeper, and a router may keep that.
                        cited.extend(page(note).or_else(|| page(&note["url_citation"])));
                    }
                }
            }
            Some("web_search_call") => {
                // Opening a page that was found costs tokens only.
                let opens = matches!(
                    item["action"]["type"].as_str(),
                    Some("open_page" | "find_in_page")
                );
                searches += i64::from(!opens);
                if item["status"] == "failed" {
                    failed = Some("the search failed".to_owned());
                }
            }
            _ => {}
        }
    }
    let used = &answer["usage"];
    let count = |value: &Value| value.as_i64().unwrap_or(0).max(0);
    let cached = count(&used["input_tokens_details"]["cached_tokens"]);
    Reply {
        text,
        pages: listed(cited, Vec::new()),
        usage: TokenUsage {
            input: (count(&used["input_tokens"]) - cached).max(0),
            output: count(&used["output_tokens"]),
            cache_read: cached,
            reasoning: count(&used["output_tokens_details"]["reasoning_tokens"]),
            reported_cost: used["cost"].as_f64(),
            ..TokenUsage::default()
        },
        searches,
        failed,
        go_on: None,
    }
}
