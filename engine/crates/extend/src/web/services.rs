//! The search services and the readers of pages: what each needs, how it is asked, how it answers.
//!
//! One row a service and nothing shared between two of them but the shape of what they give back.
//! Addresses, parameters and fields are those of each service's own documentation. Every request
//! says who asks, [`USER_AGENT`](crate::web::USER_AGENT), and carries the query or the address of the
//! page and nothing else of the person's.

use std::time::Duration;

use reqwest::header::RETRY_AFTER;
use reqwest::{Client, RequestBuilder, Url};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use crate::host::Search;
use crate::web::reason;

pub(crate) const RESULTS: usize = 8;
pub(crate) const LONGEST_SNIPPET: usize = 400;

/// How long a service that cannot answer is left alone. Short enough that the one the person put
/// first is back soon, long enough that its failure does not cost every search a request.
const LIMITED: Duration = Duration::from_secs(60);
const REFUSED: Duration = Duration::from_secs(60 * 60);
const DOWN: Duration = Duration::from_secs(2 * 60);

/// In the order they are asked when the person did not choose one.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Service {
    Brave,
    Tavily,
    Exa,
    Serper,
    Perplexity,
    Firecrawl,
    Jina,
    Linkup,
    You,
    Parallel,
    Keenable,
    Searxng,
    /// The search the provider of the model has itself.
    Model,
}

/// What a service wants before it answers.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Needs {
    Key,
    /// It answers without a key too, with a lower limit.
    Nothing,
    Address,
    /// A model whose provider searches.
    Model,
}

/// One result, whoever found it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct Found {
    pub title: String,
    pub url: String,
    pub snippet: String,
    /// As the service writes it, a day where it gives a time; empty when it is not known.
    pub date: String,
}

/// Why there is no answer, and how long the service is left alone for it; `None` when only this one
/// question was at fault.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct Miss {
    pub why: String,
    pub rest: Option<Duration>,
}

impl Miss {
    pub(crate) fn once(why: impl Into<String>) -> Self {
        Self {
            why: why.into(),
            rest: None,
        }
    }

    pub(crate) fn down(why: impl Into<String>) -> Self {
        Self {
            why: why.into(),
            rest: Some(DOWN),
        }
    }
}

/// What a service is asked with.
#[derive(Clone, Default)]
pub(crate) struct Access {
    pub key: String,
    pub url: String,
}

impl Service {
    pub(crate) const ALL: [Self; 13] = [
        Self::Brave,
        Self::Tavily,
        Self::Exa,
        Self::Serper,
        Self::Perplexity,
        Self::Firecrawl,
        Self::Jina,
        Self::Linkup,
        Self::You,
        Self::Parallel,
        Self::Keenable,
        Self::Searxng,
        Self::Model,
    ];

    /// Its name in the settings and on the command line.
    pub fn id(self) -> &'static str {
        match self {
            Self::Brave => "brave",
            Self::Tavily => "tavily",
            Self::Exa => "exa",
            Self::Serper => "serper",
            Self::Perplexity => "perplexity",
            Self::Firecrawl => "firecrawl",
            Self::Jina => "jina",
            Self::Linkup => "linkup",
            Self::You => "you",
            Self::Parallel => "parallel",
            Self::Keenable => "keenable",
            Self::Searxng => "searxng",
            Self::Model => "model",
        }
    }

    pub(crate) fn of(id: &str) -> Option<Self> {
        Self::ALL
            .into_iter()
            .find(|service| service.id().eq_ignore_ascii_case(id))
    }

    pub fn label(self) -> &'static str {
        match self {
            Self::Brave => "Brave Search",
            Self::Tavily => "Tavily",
            Self::Exa => "Exa",
            Self::Serper => "Serper",
            Self::Perplexity => "Perplexity",
            Self::Firecrawl => "Firecrawl",
            Self::Jina => "Jina",
            Self::Linkup => "Linkup",
            Self::You => "You.com",
            Self::Parallel => "Parallel",
            Self::Keenable => "Keenable",
            Self::Searxng => "SearXNG",
            Self::Model => "The model's own search",
        }
    }

    pub(crate) fn needs(self) -> Needs {
        match self {
            Self::Keenable => Needs::Nothing,
            Self::Searxng => Needs::Address,
            Self::Model => Needs::Model,
            _ => Needs::Key,
        }
    }

    /// The variables its key is usually kept in; for SearXNG the one of its address.
    pub(crate) fn variables(self) -> &'static [&'static str] {
        match self {
            Self::Brave => &["BRAVE_API_KEY", "BRAVE_SEARCH_API_KEY"],
            Self::Tavily => &["TAVILY_API_KEY"],
            Self::Exa => &["EXA_API_KEY"],
            Self::Serper => &["SERPER_API_KEY"],
            Self::Perplexity => &["PERPLEXITY_API_KEY"],
            Self::Firecrawl => &["FIRECRAWL_API_KEY"],
            Self::Jina => &["JINA_API_KEY"],
            Self::Linkup => &["LINKUP_API_KEY"],
            Self::You => &["YDC_API_KEY"],
            Self::Parallel => &["PARALLEL_API_KEY"],
            Self::Keenable => &["KEENABLE_API_KEY"],
            Self::Searxng => &["SEARXNG_URL"],
            Self::Model => &[],
        }
    }

    /// Where a person gets a key.
    pub(crate) fn key_url(self) -> &'static str {
        match self {
            Self::Brave => "https://api-dashboard.search.brave.com/app/keys",
            Self::Tavily => "https://app.tavily.com",
            Self::Exa => "https://dashboard.exa.ai/api-keys",
            Self::Serper => "https://serper.dev/api-key",
            Self::Perplexity => "https://console.perplexity.ai/project/keys",
            Self::Firecrawl => "https://www.firecrawl.dev/app/api-keys",
            Self::Jina => "https://jina.ai/?sui=apikey",
            Self::Linkup => "https://app.linkup.so",
            Self::You => "https://you.com/platform",
            Self::Parallel => "https://platform.parallel.ai",
            Self::Keenable => "https://app.keenable.ai/console/api-keys",
            Self::Searxng | Self::Model => "",
        }
    }

    /// Where it answers. Jina reads pages at another address than it searches at, so its two are
    /// made from one.
    pub(crate) fn url(self) -> &'static str {
        match self {
            Self::Brave => "https://api.search.brave.com",
            Self::Tavily => "https://api.tavily.com",
            Self::Exa => "https://api.exa.ai",
            Self::Serper => "https://google.serper.dev",
            Self::Perplexity => "https://api.perplexity.ai",
            Self::Firecrawl => "https://api.firecrawl.dev",
            Self::Jina => "https://s.jina.ai",
            Self::Linkup => "https://api.linkup.so",
            Self::You => "https://ydc-index.io",
            Self::Parallel => "https://api.parallel.ai",
            Self::Keenable => "https://api.keenable.ai",
            Self::Searxng | Self::Model => "",
        }
    }

    /// Whether it can read one page for WebFetch.
    pub(crate) fn reads(self) -> bool {
        matches!(
            self,
            Self::Tavily | Self::Exa | Self::Firecrawl | Self::Jina | Self::Keenable
        )
    }

    /// Whether its reader answers without a key.
    pub(crate) fn reads_without_a_key(self) -> bool {
        matches!(self, Self::Jina | Self::Keenable)
    }

    /// Whether it can leave out what is older than a day, a week, a month or a year.
    pub(crate) fn knows_time(self) -> bool {
        self != Self::Jina
    }

    pub(crate) async fn search(
        self,
        client: &Client,
        access: &Access,
        ask: &Search,
    ) -> Result<Vec<Found>, Miss> {
        let request = || self.request(client, access, ask);
        match self.send(request, access).await {
            Ok(body) => self.found(&body),
            // Linkup calls it an error when there is nothing.
            Err(miss) if miss.why.contains("SEARCH_QUERY_NO_RESULT") => Ok(Vec::new()),
            Err(miss) => Err(miss),
        }
    }

    /// The text of a page as Markdown.
    pub(crate) async fn read(
        self,
        client: &Client,
        access: &Access,
        page: &Url,
    ) -> Result<String, Miss> {
        let request = || Ok(self.reading(client, access, page));
        let body = self.send(request, access).await?;
        let text = |at: &str| body.pointer(at).and_then(Value::as_str).unwrap_or_default();
        let (title, text) = match self {
            Self::Firecrawl => (text("/data/metadata/title"), text("/data/markdown")),
            Self::Jina => (text("/data/title"), text("/data/content")),
            Self::Tavily => (text("/results/0/title"), text("/results/0/raw_content")),
            Self::Exa => (text("/results/0/title"), text("/results/0/text")),
            _ => (text("/results/0/title"), text("/results/0/content")),
        };
        if text.trim().is_empty() {
            let why = ["/results/0/error", "/failed_results/0", "/statuses/0"]
                .iter()
                .find_map(|at| said(body.pointer(at)?));
            let why = why.unwrap_or_else(|| "found no text in it".to_owned());
            return Err(Miss::once(why));
        }
        Ok(match title.is_empty() || text.contains(title) {
            true => text.trim().to_owned(),
            false => format!("Title: {title}\n\n{}", text.trim()),
        })
    }

    /// Sends it, and once more when the reason may pass by itself in a moment: several searches of
    /// one reply run together, and some services take one a second.
    async fn send(
        self,
        request: impl Fn() -> Result<RequestBuilder, Miss>,
        access: &Access,
    ) -> Result<Value, Miss> {
        let mut last = Miss::down("did not answer");
        for pause in [0, 1100] {
            tokio::time::sleep(Duration::from_millis(pause)).await;
            let response = match request()?.send().await {
                Ok(response) => response,
                Err(error) if error.is_builder() => {
                    return Err(Miss::once("has an address that is none"));
                }
                Err(error) => {
                    let why = reason(&error.without_url());
                    last = Miss::down(format!("could not be reached: {why}"));
                    continue;
                }
            };
            let status = response.status();
            let wait = response.headers().get(RETRY_AFTER);
            let wait = wait.and_then(|it| it.to_str().ok()?.trim().parse().ok());
            let body = match response.bytes().await {
                Ok(body) => body,
                Err(error) => {
                    last = Miss::down(format!("broke off: {}", reason(&error.without_url())));
                    continue;
                }
            };
            let body: Option<Value> = serde_json::from_slice(&body).ok();
            if status.is_success() {
                return body.ok_or_else(|| Miss::down("answered with something that is not JSON"));
            }
            // A service that repeats the key in its complaint would put it on the screen.
            let detail = body.as_ref().and_then(said).map(|text| match &*access.key {
                "" => text,
                key => text.replace(key, "…"),
            });
            last = self.refusal(status.as_u16(), access, detail.as_deref(), wait);
            let passes = status.as_u16() == 429 || status.is_server_error();
            if !passes || wait.is_some_and(|seconds| seconds > 2) {
                break;
            }
        }
        Err(last)
    }

    fn refusal(self, code: u16, access: &Access, detail: Option<&str>, wait: Option<u64>) -> Miss {
        let with = |text: String| match detail {
            Some(detail) => format!("{text}: {detail}"),
            None => text,
        };
        let (why, rest) = match (self, code) {
            (Self::Searxng, 403) => (
                "answered 403: its `json` format is not turned on (`search.formats` in its \
                 settings.yml)"
                    .to_owned(),
                Some(REFUSED),
            ),
            (_, 401 | 403) if access.key.is_empty() => {
                (with(format!("refused the request ({code})")), Some(REFUSED))
            }
            (_, 401 | 403) => (with(format!("refused the key ({code})")), Some(REFUSED)),
            // Tavily has numbers of its own for a plan that is used up.
            (_, 402) | (Self::Tavily, 432 | 433) => {
                (with(format!("has no credit left ({code})")), Some(REFUSED))
            }
            // Without a key Keenable does not search some sites, and says so with this number.
            (Self::Keenable, 429) if detail.is_some_and(|it| it.contains("API key")) => {
                (with(format!("answered {code}")), None)
            }
            (_, 429) => {
                let wait = wait.map_or(LIMITED, Duration::from_secs);
                (
                    with(format!("has reached its limit ({code})")),
                    Some(wait.clamp(LIMITED, REFUSED)),
                )
            }
            (_, 500..) => (with(format!("answered {code}")), Some(DOWN)),
            _ => (with(format!("answered {code}")), None),
        };
        Miss { why, rest }
    }

    fn request(
        self,
        client: &Client,
        access: &Access,
        ask: &Search,
    ) -> Result<RequestBuilder, Miss> {
        let base = access.url.trim_end_matches('/');
        let key = &access.key;
        let query = self.query(ask);
        let within = ask.time_range;
        let post = |path: &str, body: Value| client.post(format!("{base}{path}")).json(&body);
        let get = |url: String, pairs: &[(&str, &str)]| {
            let url = Url::parse_with_params(&url, pairs);
            url.map(|url| client.get(url))
                .map_err(|_| Miss::once("has an address that is none"))
        };
        let domains = |body: &mut Value, only: &str, without: &str| {
            if !ask.allowed_domains.is_empty() {
                body[only] = json!(ask.allowed_domains);
            }
            if !ask.blocked_domains.is_empty() {
                body[without] = json!(ask.blocked_domains);
            }
        };
        Ok(match self {
            Self::Brave => {
                let mut pairs = vec![("q", &*query), ("count", "10")];
                pairs.extend(within.map(|it| ("freshness", it.brave())));
                get(format!("{base}/res/v1/web/search"), &pairs)?
                    .header("X-Subscription-Token", key)
            }
            Self::Tavily => {
                let mut body = json!({"query": query, "max_results": RESULTS});
                domains(&mut body, "include_domains", "exclude_domains");
                if let Some(within) = within {
                    body["time_range"] = json!(within);
                }
                post("/search", body).bearer_auth(key)
            }
            Self::Exa => {
                let mut body = json!({"query": query, "numResults": RESULTS,
                    "contents": {"highlights": {"maxCharacters": LONGEST_SNIPPET}}});
                domains(&mut body, "includeDomains", "excludeDomains");
                if let Some(within) = within {
                    let since = format!("{}T00:00:00.000Z", within.since());
                    body["startPublishedDate"] = json!(since);
                }
                post("/search", body).header("x-api-key", key)
            }
            Self::Serper => {
                let mut body = json!({"q": query, "num": 10});
                if let Some(within) = within {
                    body["tbs"] = json!(within.google());
                }
                post("/search", body).header("X-API-KEY", key)
            }
            Self::Perplexity => {
                let mut body = json!({"query": query, "max_results": RESULTS});
                let without = ask.blocked_domains.iter().map(|it| format!("-{it}"));
                let filter: Vec<String> =
                    ask.allowed_domains.iter().cloned().chain(without).collect();
                if !filter.is_empty() {
                    body["search_domain_filter"] = json!(filter);
                }
                if let Some(within) = within {
                    body["search_recency_filter"] = json!(within);
                }
                post("/search", body).bearer_auth(key)
            }
            Self::Firecrawl => {
                let mut body = json!({"query": query, "limit": RESULTS});
                domains(&mut body, "includeDomains", "excludeDomains");
                if let Some(within) = within {
                    body["tbs"] = json!(within.google());
                }
                post("/v2/search", body).bearer_auth(key)
            }
            // Without the header it reads every page it found, which takes long and costs by length.
            Self::Jina => post("/", json!({"q": query}))
                .header("Accept", "application/json")
                .header("X-Respond-With", "no-content")
                .bearer_auth(key),
            Self::Linkup => {
                let mut body = json!({"q": query, "depth": "fast", "outputType": "searchResults",
                    "maxResults": RESULTS});
                domains(&mut body, "includeDomains", "excludeDomains");
                if let Some(within) = within {
                    body["fromDate"] = json!(within.since());
                }
                post("/v1/search", body).bearer_auth(key)
            }
            Self::You => {
                let mut body = json!({"query": query, "count": RESULTS});
                domains(&mut body, "include_domains", "exclude_domains");
                if let Some(within) = within {
                    body["freshness"] = json!(within);
                }
                post("/v1/search", body).header("X-API-Key", key)
            }
            Self::Parallel => {
                let mut policy = json!({});
                domains(&mut policy, "include_domains", "exclude_domains");
                if let Some(within) = within {
                    policy["after_date"] = json!(within.since());
                }
                let body = json!({"search_queries": [query], "mode": "fast",
                    "advanced_settings": {"max_results": RESULTS, "source_policy": policy}});
                post("/v1/search", body).header("x-api-key", key)
            }
            Self::Keenable => {
                let mut body = json!({"query": query, "max_results": RESULTS,
                    "snippet_max_length": LONGEST_SNIPPET});
                if let Some(within) = within {
                    body["published_after"] = json!(within.since());
                }
                keenable(key, "/v1/search", |path| post(path, body))
            }
            Self::Searxng => {
                let mut pairs = vec![("q", &*query), ("format", "json")];
                pairs.extend(within.map(|it| ("time_range", it.name())));
                get(
                    format!("{}/search", base.trim_end_matches("/search")),
                    &pairs,
                )?
            }
            Self::Model => return Err(Miss::once("is not asked by request")),
        })
    }

    fn reading(self, client: &Client, access: &Access, page: &Url) -> RequestBuilder {
        let base = access.url.trim_end_matches('/');
        let key = &access.key;
        let post = |path: &str, body: Value| client.post(format!("{base}{path}")).json(&body);
        match self {
            Self::Firecrawl => {
                let body = json!({"url": page, "formats": ["markdown"], "onlyMainContent": true});
                post("/v2/scrape", body).bearer_auth(key)
            }
            Self::Jina => {
                let base = base.replacen("s.jina.ai", "r.jina.ai", 1);
                let request = client.post(format!("{base}/")).json(&json!({"url": page}));
                let request = request
                    .header("Accept", "application/json")
                    .header("X-Retain-Images", "none");
                match key.is_empty() {
                    true => request,
                    false => request.bearer_auth(key),
                }
            }
            Self::Tavily => {
                let body = json!({"urls": [page], "extract_depth": "advanced",
                    "format": "markdown"});
                post("/extract", body).bearer_auth(key)
            }
            Self::Exa => {
                let body = json!({"urls": [page], "text": true});
                post("/contents", body).header("x-api-key", key)
            }
            _ => {
                let body = json!({"urls": [page]});
                keenable(key, "/v1/fetch", |path| post(path, body))
            }
        }
    }

    /// The words, with the sites written into them for a service that has no field for those.
    fn query(self, ask: &Search) -> String {
        let in_words = matches!(
            self,
            Self::Brave | Self::Serper | Self::Searxng | Self::Jina | Self::Keenable
        );
        if !in_words {
            return ask.query.clone();
        }
        let sites = ask.allowed_domains.iter().map(|it| format!("site:{it}"));
        let sites: Vec<String> = sites.collect();
        let mut query = ask.query.clone();
        if !sites.is_empty() {
            query = format!("{query} {}", sites.join(" OR "));
        }
        for domain in &ask.blocked_domains {
            query.push_str(&format!(" -site:{domain}"));
        }
        query
    }

    fn found(self, body: &Value) -> Result<Vec<Found>, Miss> {
        let list = match self {
            Self::Brave => "/web/results",
            Self::Serper => "/organic",
            Self::Firecrawl => "/data/web",
            Self::Jina => "/data",
            Self::You => "/results/web",
            _ => "/results",
        };
        let items = body.pointer(list).and_then(Value::as_array);
        let items = items.map(Vec::as_slice).unwrap_or_default();
        let unanswered = body.get("unresponsive_engines").and_then(Value::as_array);
        if items.is_empty() && unanswered.is_some_and(|engines| !engines.is_empty()) {
            // Not the same as "there is nothing": the model would take that for a fact.
            return Err(Miss::down("got no answer from the engines behind it"));
        }
        Ok(items.iter().filter_map(found).collect())
    }
}

/// Keenable takes the same requests with and without a key, at two addresses.
fn keenable(key: &str, path: &str, post: impl FnOnce(&str) -> RequestBuilder) -> RequestBuilder {
    match key.is_empty() {
        true => post(&format!("{path}/public")).header("X-Keenable-Title", "dae"),
        false => post(path).header("X-API-Key", key),
    }
}

/// One result. The services agree on little more than that there is a title and an address, but none
/// uses a name another one has for something else.
fn found(item: &Value) -> Option<Found> {
    let text = |names: &[&str]| {
        let texts = names.iter().filter_map(|name| item.get(name)?.as_str());
        texts.map(plain).find(|text| !text.is_empty())
    };
    let url = item.get("url").or_else(|| item.get("link"))?.as_str()?;
    let pieces = ["highlights", "snippets", "excerpts"];
    let pieces = pieces
        .iter()
        .find_map(|name| item.get(name)?.as_array())
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .map(plain)
        .filter(|piece| !piece.is_empty())
        .collect::<Vec<_>>()
        .join(" … ");
    let snippet = match pieces.is_empty() {
        true => text(&["snippet", "content", "description", "text"]).unwrap_or_default(),
        false => pieces,
    };
    let date = text(&[
        "publishedDate",
        "published_date",
        "publishedAt",
        "published_at",
        "publish_date",
        "page_age",
        "date",
        "age",
    ]);
    // The service names the moment, "2026-10-30T00:00:00Z"; the day is enough. Others write it out.
    let date = date.map(|date| match date.get(..10) {
        Some(day) if date.contains('T') && day.as_bytes()[4] == b'-' => day.to_owned(),
        _ => date.chars().take(30).collect(),
    });
    url.starts_with("http").then(|| Found {
        url: url.to_owned(),
        title: text(&["title", "name"]).unwrap_or_else(|| url.to_owned()),
        snippet: snippet.chars().take(LONGEST_SNIPPET).collect(),
        date: date.unwrap_or_default(),
    })
}

/// The sentence in an answer that is an error, wherever the service puts it.
fn said(body: &Value) -> Option<String> {
    let places = [
        "/error/message",
        "/detail/error",
        "/error/code",
        "/error/tag",
        "/message",
        "/detail",
        "/error",
    ];
    let mut texts = places
        .iter()
        .filter_map(|at| body.pointer(at)?.as_str())
        .map(plain)
        .filter(|text| !text.is_empty());
    let text = texts.next()?;
    let code = body.pointer("/error/code").and_then(Value::as_str);
    let text = match code.filter(|code| !text.contains(code)) {
        Some(code) => format!("{text} [{code}]"),
        None => text,
    };
    Some(text.chars().take(200).collect())
}

/// Without the tags and the escapes some services put around the words that fit.
fn plain(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(at) = rest.find('<') {
        let tag = rest[at + 1..].starts_with(|it: char| it.is_ascii_alphabetic() || it == '/');
        match rest[at..].find('>').filter(|_| tag) {
            Some(end) => {
                out.push_str(&rest[..at]);
                rest = &rest[at + end + 1..];
            }
            None => {
                out.push_str(&rest[..=at]);
                rest = &rest[at + 1..];
            }
        }
    }
    out.push_str(rest);
    for (escape, letter) in [
        ("&#x27;", "'"),
        ("&#39;", "'"),
        ("&quot;", "\""),
        ("&lt;", "<"),
        ("&gt;", ">"),
        ("&amp;", "&"),
    ] {
        out = out.replace(escape, letter);
    }
    // Whoever wrote the page may have put in what moves the cursor of a terminal.
    let words = out.split(|it: char| it.is_whitespace() || it.is_control());
    let words = words.filter(|word| !word.is_empty());
    words.collect::<Vec<_>>().join(" ")
}

/// How old a result may be.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum TimeRange {
    Day,
    Week,
    Month,
    Year,
}

impl TimeRange {
    pub fn name(self) -> &'static str {
        match self {
            Self::Day => "day",
            Self::Week => "week",
            Self::Month => "month",
            Self::Year => "year",
        }
    }

    fn brave(self) -> &'static str {
        match self {
            Self::Day => "pd",
            Self::Week => "pw",
            Self::Month => "pm",
            Self::Year => "py",
        }
    }

    fn google(self) -> &'static str {
        match self {
            Self::Day => "qdr:d",
            Self::Week => "qdr:w",
            Self::Month => "qdr:m",
            Self::Year => "qdr:y",
        }
    }

    /// The day it begins, for a service that wants a date.
    fn since(self) -> String {
        let days = match self {
            Self::Day => 1,
            Self::Week => 7,
            Self::Month => 31,
            Self::Year => 366,
        };
        let now = jiff::Timestamp::now() - jiff::SignedDuration::from_hours(24 * days);
        now.strftime("%Y-%m-%d").to_string()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::web::USER_AGENT;
    use wiremock::matchers::{body_partial_json, header, method, path, query_param};
    use wiremock::{Mock, MockBuilder, MockServer, ResponseTemplate};

    fn ask(time_range: Option<TimeRange>) -> Search {
        Search {
            query: "rust".into(),
            allowed_domains: vec!["a.example".into()],
            blocked_domains: Vec::new(),
            time_range,
        }
    }

    /// Asks the service behind `expected` and gives what it found in `answer`.
    async fn one(service: Service, expected: MockBuilder, answer: Value) -> Found {
        let server = MockServer::start().await;
        expected
            .and(header("user-agent", USER_AGENT))
            .respond_with(ResponseTemplate::new(200).set_body_json(answer))
            .mount(&server)
            .await;
        let access = Access {
            key: "key".into(),
            url: server.uri(),
        };
        let client = crate::web::client();
        let found = service
            .search(&client, &access, &ask(Some(TimeRange::Week)))
            .await;
        let found = found.unwrap_or_else(|miss| panic!("{service:?}: {}", miss.why));
        assert_eq!(found.len(), 1, "{service:?}");
        found.into_iter().next().unwrap()
    }

    fn is(found: &Found, date: &str) {
        let (title, url) = (found.title.as_str(), found.url.as_str());
        assert_eq!((title, url), ("T", "https://a.example/x"));
        assert_eq!(found.snippet, "some text & more");
        assert_eq!(found.date, date);
    }

    const TEXT: &str = "some <b>text</b> \u{1b}&amp; more";
    const URL: &str = "https://a.example/x";

    #[tokio::test]
    async fn brave() {
        let asked = Mock::given(path("/res/v1/web/search"))
            .and(query_param("q", "rust site:a.example"))
            .and(query_param("freshness", "pw"))
            .and(header("x-subscription-token", "key"));
        let answer = json!({"web": {"results": [{"title": "T", "url": URL, "description": TEXT,
            "page_age": "2026-01-02T03:04:05", "age": "January 2, 2026"}]}});
        is(&one(Service::Brave, asked, answer).await, "2026-01-02");
    }

    #[tokio::test]
    async fn tavily() {
        let asked = Mock::given(path("/search"))
            .and(header("authorization", "Bearer key"))
            .and(body_partial_json(json!({"query": "rust",
                "include_domains": ["a.example"], "time_range": "week"})));
        let answer = json!({"results": [{"title": "T", "url": URL, "content": TEXT,
            "score": 0.9, "raw_content": null}]});
        is(&one(Service::Tavily, asked, answer).await, "");
    }

    #[tokio::test]
    async fn exa() {
        let since = format!("{}T00:00:00.000Z", TimeRange::Week.since());
        let asked = Mock::given(path("/search"))
            .and(header("x-api-key", "key"))
            .and(body_partial_json(json!({"includeDomains": ["a.example"],
                "startPublishedDate": since})));
        let answer = json!({"results": [{"title": "T", "url": URL,
            "publishedDate": "2026-01-02T00:00:00.000Z", "highlights": ["some text & more"]}]});
        is(&one(Service::Exa, asked, answer).await, "2026-01-02");
    }

    #[tokio::test]
    async fn serper() {
        let asked = Mock::given(path("/search"))
            .and(header("x-api-key", "key"))
            .and(body_partial_json(
                json!({"q": "rust site:a.example", "tbs": "qdr:w"}),
            ));
        let answer = json!({"organic": [{"title": "T", "link": URL, "snippet": TEXT,
            "date": "Jan 2, 2026", "position": 1}]});
        is(&one(Service::Serper, asked, answer).await, "Jan 2, 2026");
    }

    #[tokio::test]
    async fn perplexity() {
        let asked = Mock::given(path("/search"))
            .and(header("authorization", "Bearer key"))
            .and(body_partial_json(json!({"query": "rust",
                "search_domain_filter": ["a.example"], "search_recency_filter": "week"})));
        let answer = json!({"results": [{"title": "T", "url": URL, "snippet": TEXT,
            "date": "2026-01-02", "last_updated": "2026-01-03"}], "id": "1"});
        is(&one(Service::Perplexity, asked, answer).await, "2026-01-02");
    }

    #[tokio::test]
    async fn firecrawl() {
        let asked = Mock::given(path("/v2/search"))
            .and(header("authorization", "Bearer key"))
            .and(body_partial_json(json!({"query": "rust",
                "includeDomains": ["a.example"], "tbs": "qdr:w"})));
        let answer = json!({"success": true, "data": {"web": [{"title": "T", "url": URL,
            "description": TEXT, "position": 1}]}});
        is(&one(Service::Firecrawl, asked, answer).await, "");
    }

    #[tokio::test]
    async fn jina() {
        let asked = Mock::given(path("/"))
            .and(header("authorization", "Bearer key"))
            .and(header("x-respond-with", "no-content"))
            .and(body_partial_json(json!({"q": "rust site:a.example"})));
        let answer = json!({"code": 200, "data": [{"title": "T", "url": URL,
            "description": TEXT, "content": "", "date": "Jan 2, 2026"}]});
        is(&one(Service::Jina, asked, answer).await, "Jan 2, 2026");
    }

    #[tokio::test]
    async fn linkup() {
        let asked = Mock::given(path("/v1/search"))
            .and(header("authorization", "Bearer key"))
            .and(body_partial_json(
                json!({"q": "rust", "outputType": "searchResults",
                "includeDomains": ["a.example"], "fromDate": TimeRange::Week.since()}),
            ));
        let answer = json!({"results": [{"type": "text", "name": "T", "url": URL,
            "content": TEXT, "publishedAt": "2026-01-02"}]});
        is(&one(Service::Linkup, asked, answer).await, "2026-01-02");
    }

    #[tokio::test]
    async fn you() {
        let asked = Mock::given(path("/v1/search"))
            .and(header("x-api-key", "key"))
            .and(body_partial_json(json!({"query": "rust",
                "include_domains": ["a.example"], "freshness": "week"})));
        let answer = json!({"results": {"web": [{"title": "T", "url": URL,
            "description": "less", "snippets": [TEXT], "page_age": "2026-01-02T00:00:00"}]}});
        is(&one(Service::You, asked, answer).await, "2026-01-02");
    }

    #[tokio::test]
    async fn parallel() {
        let policy = json!({"include_domains": ["a.example"],
            "after_date": TimeRange::Week.since()});
        let asked = Mock::given(path("/v1/search"))
            .and(header("x-api-key", "key"))
            .and(body_partial_json(json!({"search_queries": ["rust"],
                "advanced_settings": {"source_policy": policy}})));
        let answer = json!({"search_id": "1", "results": [{"title": "T", "url": URL,
            "publish_date": null, "excerpts": ["some text\n& more"]}]});
        is(&one(Service::Parallel, asked, answer).await, "");
    }

    #[tokio::test]
    async fn keenable_with_a_key_and_without() {
        let answer = json!({"mode": "pro", "results": [{"title": "T", "url": URL,
            "description": "", "snippet": TEXT, "published_at": "2026-01-02T00:00:00Z"}]});
        let asked = Mock::given(path("/v1/search"))
            .and(header("x-api-key", "key"))
            .and(body_partial_json(json!({"query": "rust site:a.example",
                "published_after": TimeRange::Week.since()})));
        let found = one(Service::Keenable, asked, answer.clone()).await;
        is(&found, "2026-01-02");

        let server = MockServer::start().await;
        Mock::given(path("/v1/search/public"))
            .and(header("x-keenable-title", "dae"))
            .respond_with(ResponseTemplate::new(200).set_body_json(answer))
            .mount(&server)
            .await;
        let access = Access {
            key: String::new(),
            url: server.uri(),
        };
        let client = crate::web::client();
        let found = Service::Keenable.search(&client, &access, &ask(None)).await;
        assert_eq!(found.unwrap().len(), 1);
    }

    #[tokio::test]
    async fn searxng() {
        let asked = Mock::given(method("GET"))
            .and(path("/search"))
            .and(query_param("format", "json"))
            .and(query_param("time_range", "week"));
        let answer = json!({"results": [{"title": "T", "url": URL, "content": TEXT,
            "publishedDate": "2026-01-02T00:00:00", "engines": ["bing"]}],
            "unresponsive_engines": [["google", "timeout"]]});
        is(&one(Service::Searxng, asked, answer).await, "2026-01-02");
    }

    #[tokio::test]
    async fn every_reader_is_asked_and_read_in_its_own_way() {
        let page = Url::parse("https://a.example/x").unwrap();
        for (service, at, body, answer) in [
            (
                Service::Firecrawl,
                "/v2/scrape",
                json!({"url": page, "formats": ["markdown"]}),
                json!({"success": true, "data": {"markdown": "# Use", "metadata": {"title": "T"}}}),
            ),
            (
                Service::Jina,
                "/",
                json!({"url": page}),
                json!({"code": 200, "data": {"title": "T", "url": page, "content": "# Use"}}),
            ),
            (
                Service::Tavily,
                "/extract",
                json!({"urls": [page]}),
                json!({"results": [{"url": page, "title": "T", "raw_content": "# Use"}],
                    "failed_results": []}),
            ),
            (
                Service::Exa,
                "/contents",
                json!({"urls": [page], "text": true}),
                json!({"results": [{"title": "T", "url": page, "text": "# Use"}]}),
            ),
            (
                Service::Keenable,
                "/v1/fetch",
                json!({"urls": [page]}),
                json!({"results": [{"url": page, "title": "T", "content": "# Use"}]}),
            ),
        ] {
            assert!(service.reads());
            let server = MockServer::start().await;
            Mock::given(method("POST"))
                .and(path(at))
                .and(body_partial_json(body))
                .respond_with(ResponseTemplate::new(200).set_body_json(answer))
                .mount(&server)
                .await;
            let access = Access {
                key: "key".into(),
                url: server.uri(),
            };
            let read = service.read(&crate::web::client(), &access, &page).await;
            assert_eq!(read.unwrap(), "Title: T\n\n# Use", "{service:?}");
        }
    }

    #[tokio::test]
    async fn a_refusal_says_what_is_wrong_and_how_long_it_counts() {
        let get = async |service: Service, response: ResponseTemplate| {
            let server = MockServer::start().await;
            Mock::given(method("POST"))
                .respond_with(response.clone())
                .mount(&server)
                .await;
            Mock::given(method("GET"))
                .respond_with(response)
                .mount(&server)
                .await;
            let access = Access {
                key: "secret".into(),
                url: server.uri(),
            };
            let client = crate::web::client();
            service.search(&client, &access, &ask(None)).await
        };
        let with = |code: u16, body: Value| ResponseTemplate::new(code).set_body_json(body);
        let refused = with(401, json!({"error": {"message": "Bad key secret"}}));
        let miss = get(Service::Exa, refused).await.unwrap_err();
        assert_eq!(miss.why, "refused the key (401): Bad key …");
        assert_eq!(miss.rest, Some(REFUSED));
        let limited = with(429, json!({"message": "Slow down"})).insert_header("retry-after", "90");
        let miss = get(Service::Serper, limited).await.unwrap_err();
        assert_eq!(miss.rest, Some(Duration::from_secs(90)));
        assert!(miss.why.contains("limit") && miss.why.contains("Slow down"));
        let empty = with(432, json!({"detail": {"error": "Plan used up"}}));
        let miss = get(Service::Tavily, empty).await.unwrap_err();
        assert!(miss.why.contains("no credit") && miss.rest == Some(REFUSED));
        // A question it does not take says nothing about the next one.
        let odd = with(400, json!({"message": "Query too long"}));
        assert_eq!(get(Service::Brave, odd).await.unwrap_err().rest, None);
        let none = with(
            400,
            json!({"statusCode": 400, "error": {"code": "SEARCH_QUERY_NO_RESULT",
                "message": "No result"}}),
        );
        assert_eq!(get(Service::Linkup, none).await, Ok(Vec::new()));
        let off = get(Service::Searxng, ResponseTemplate::new(403)).await;
        assert!(off.unwrap_err().why.contains("`json` format"));
        let mute = json!({"results": [], "unresponsive_engines": [["google", "timeout"]]});
        assert!(get(Service::Searxng, with(200, mute)).await.is_err());
        let nothing = with(200, json!({"results": []}));
        assert_eq!(get(Service::Searxng, nothing).await, Ok(Vec::new()));
    }
}
