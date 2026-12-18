//! `WebSearch`, over whichever search service the person has.
//!
//! Without a key or an address the provider of the model is asked, where it searches by itself.
//! Otherwise there is no search: the pages of the known engines answer programs with a check for
//! humans, and the free endpoints that exist run into their limit after a few questions. A tool that
//! fails every other time costs more than one that is not there.

use std::sync::Arc;
use std::time::Duration;

use protocore::contracts::tools::ToolContext;
use protocore::contracts::types::records::{ToolDefinition, ToolResult};
use protocore::ports::tools::Tool;
use protocore::ports::{CallCx, PortError, PortFuture};
use reqwest::{RequestBuilder, Url};
use serde_json::{Map, Value, json};

use crate::config::Config;
use crate::host::{Call, Host, Search, arguments, definition};
use crate::roots::Roots;
use crate::web::{USER_AGENT, reason};

const TIMEOUT: Duration = Duration::from_secs(20);
const RESULTS: usize = 8;
const LONGEST_SNIPPET: usize = 400;

/// A service that is set up.
#[derive(Clone)]
pub(crate) struct Engine {
    kind: Service,
    key: String,
    url: String,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Service {
    Brave,
    Tavily,
    Exa,
    Serper,
    Searxng,
}

impl Service {
    const ALL: [Self; 5] = [
        Self::Brave,
        Self::Tavily,
        Self::Exa,
        Self::Serper,
        Self::Searxng,
    ];

    fn name(self) -> &'static str {
        match self {
            Self::Brave => "brave",
            Self::Tavily => "tavily",
            Self::Exa => "exa",
            Self::Serper => "serper",
            Self::Searxng => "searxng",
        }
    }

    fn variables(self) -> &'static [&'static str] {
        match self {
            Self::Brave => &["BRAVE_API_KEY", "BRAVE_SEARCH_API_KEY"],
            Self::Tavily => &["TAVILY_API_KEY"],
            Self::Exa => &["EXA_API_KEY"],
            Self::Serper => &["SERPER_API_KEY"],
            Self::Searxng => &["SEARXNG_URL"],
        }
    }

    fn url(self) -> &'static str {
        match self {
            Self::Brave => "https://api.search.brave.com/res/v1/web/search",
            Self::Tavily => "https://api.tavily.com/search",
            Self::Exa => "https://api.exa.ai/search",
            Self::Serper => "https://google.serper.dev/search",
            Self::Searxng => "",
        }
    }
}

impl Engine {
    /// The service of the configuration, or the first that has a key in the credentials or in the
    /// variables. An error when one is named and cannot work.
    pub(crate) fn choose(config: &Config, roots: &Roots) -> Result<Option<Self>, String> {
        let search = config.web.search.clone().unwrap_or_default();
        let variable = |name: &str| {
            config
                .env
                .get(name)
                .map(String::as_str)
                .or(roots.env.get(name))
                .filter(|it| !it.is_empty())
        };
        let found = |service: Service| -> Option<String> {
            let kept = roots.credentials.get(service.name()).map(String::as_str);
            let named = service.variables().iter().find_map(|name| variable(name));
            kept.or(named).map(str::to_owned)
        };
        let Some(name) = search.engine else {
            return Ok(Service::ALL.into_iter().find_map(|kind| {
                let value = found(kind)?;
                Some(match kind {
                    Service::Searxng => Self {
                        kind,
                        key: String::new(),
                        url: value,
                    },
                    _ => Self {
                        kind,
                        key: value,
                        url: kind.url().to_owned(),
                    },
                })
            }));
        };
        let kind = Service::ALL
            .into_iter()
            .find(|kind| kind.name().eq_ignore_ascii_case(&name))
            .ok_or_else(|| {
                let known = Service::ALL.map(Service::name).join(", ");
                format!("`web.search.engine` is `{name}`; it can be one of {known}")
            })?;
        let mut missing = Vec::new();
        let given = search
            .key
            .map(|key| crate::mcp::expand(&key, &mut missing, variable));
        if let Some(name) = missing.first() {
            return Err(format!(
                "`web.search.key` needs the variable {name}, which is not set"
            ));
        }
        if kind == Service::Searxng {
            let url = search.url.or(found(kind));
            let url = url.ok_or("`web.search` needs the `url` of the SearXNG server")?;
            return Ok(Some(Self {
                kind,
                key: given.unwrap_or_default(),
                url,
            }));
        }
        let key = given.or(found(kind)).ok_or_else(|| {
            format!(
                "`web.search` needs a `key` for {name}, or {}",
                kind.variables()[0]
            )
        })?;
        let url = search.url.unwrap_or_else(|| kind.url().to_owned());
        Ok(Some(Self { kind, key, url }))
    }

    async fn search(&self, client: &reqwest::Client, ask: &Search) -> Result<Vec<Found>, String> {
        let mut last = String::new();
        // One more try for what passes by itself. The wait is short: the model is waiting too.
        for pause in [0, 1000] {
            tokio::time::sleep(Duration::from_millis(pause)).await;
            let response = match self.request(client, ask)?.send().await {
                Ok(response) => response,
                Err(error) => {
                    last = format!("could not be reached: {}", reason(&error.without_url()));
                    continue;
                }
            };
            let status = response.status();
            if status.as_u16() == 429 || status.is_server_error() {
                last = format!("answered {status}");
                continue;
            }
            if !status.is_success() {
                return Err(self.refusal(status.as_u16(), &status.to_string()));
            }
            let body: Value = response
                .json()
                .await
                .map_err(|_| format!("{} answered with something that is not JSON", self.name()))?;
            return self.read(&body);
        }
        Err(format!("{} {last}", self.name()))
    }

    fn name(&self) -> &'static str {
        self.kind.name()
    }

    fn refusal(&self, code: u16, status: &str) -> String {
        match (self.kind, code) {
            (Service::Searxng, 403) => "searxng answered 403: its `json` format is not turned on \
                (`search.formats` in its settings.yml)"
                .to_owned(),
            (_, 401 | 403) => format!("{} refused the key ({status})", self.name()),
            (_, 402) => format!("{} has no credit left ({status})", self.name()),
            _ => format!("{} answered {status}", self.name()),
        }
    }

    fn request(&self, client: &reqwest::Client, ask: &Search) -> Result<RequestBuilder, String> {
        let query = self.query(ask);
        let post = |body: Value| client.post(&self.url).json(&body);
        let get = |url: &str, pairs: &[(&str, &str)]| {
            let mut url =
                Url::parse(url).map_err(|error| format!("`web.search.url` is wrong: {error}"))?;
            url.query_pairs_mut().extend_pairs(pairs);
            Ok::<_, String>(client.get(url))
        };
        Ok(match self.kind {
            Service::Brave => get(&self.url, &[("q", &query), ("count", "10")])?
                .header("X-Subscription-Token", &self.key),
            Service::Tavily => post(with_domains(
                json!({"query": query, "max_results": RESULTS}),
                ask,
                "include_domains",
                "exclude_domains",
            ))
            .bearer_auth(&self.key),
            Service::Exa => post(with_domains(
                json!({"query": query, "numResults": RESULTS,
                       "contents": {"highlights": {"maxCharacters": LONGEST_SNIPPET}}}),
                ask,
                "includeDomains",
                "excludeDomains",
            ))
            .header("x-api-key", &self.key),
            Service::Serper => post(json!({"q": query, "num": 10})).header("X-API-KEY", &self.key),
            Service::Searxng => {
                let base = self.url.trim_end_matches('/');
                let url = match base.ends_with("/search") {
                    true => base.to_owned(),
                    false => format!("{base}/search"),
                };
                let request = get(&url, &[("q", &query), ("format", "json")])?;
                if self.key.is_empty() {
                    request
                } else {
                    request.bearer_auth(&self.key)
                }
            }
        })
    }

    /// The words, with the sites written into them for a service that has no field for those.
    fn query(&self, ask: &Search) -> String {
        if matches!(self.kind, Service::Tavily | Service::Exa) {
            return ask.query.clone();
        }
        let sites: Vec<String> = ask
            .allowed_domains
            .iter()
            .map(|domain| format!("site:{domain}"))
            .collect();
        let mut query = ask.query.clone();
        if !sites.is_empty() {
            query = format!("{query} {}", sites.join(" OR "));
        }
        for domain in &ask.blocked_domains {
            query.push_str(&format!(" -site:{domain}"));
        }
        query
    }

    fn read(&self, body: &Value) -> Result<Vec<Found>, String> {
        let (list, snippet, date) = match self.kind {
            Service::Brave => ("/web/results", "description", "age"),
            Service::Tavily => ("/results", "content", "published_date"),
            Service::Exa => ("/results", "text", "publishedDate"),
            Service::Serper => ("/organic", "snippet", "date"),
            Service::Searxng => ("/results", "content", "publishedDate"),
        };
        let items = body.pointer(list).and_then(Value::as_array);
        let items = items.map(Vec::as_slice).unwrap_or_default();
        let unanswered = body.get("unresponsive_engines").and_then(Value::as_array);
        if items.is_empty() && unanswered.is_some_and(|engines| !engines.is_empty()) {
            // Not the same as "there is nothing": the model would take that for a fact.
            return Err("searxng got no answer from the engines behind it".to_owned());
        }
        let text = |item: &Value, key: &str| {
            item.get(key)
                .and_then(Value::as_str)
                .map(plain)
                .unwrap_or_default()
        };
        let found = items.iter().filter_map(|item| {
            let url = item
                .get("url")
                .or_else(|| item.get("link"))
                .and_then(Value::as_str)
                .filter(|url| url.starts_with("http"))?;
            let highlights = item.get("highlights").and_then(Value::as_array);
            let highlights: Vec<String> = highlights
                .into_iter()
                .flatten()
                .filter_map(Value::as_str)
                .map(plain)
                .collect();
            Some(Found {
                url: url.to_owned(),
                title: text(item, "title"),
                snippet: match highlights.is_empty() {
                    true => text(item, snippet),
                    false => highlights.join(" … "),
                },
                date: text(item, date).chars().take(10).collect(),
            })
        });
        Ok(found.collect())
    }
}

fn with_domains(mut body: Value, ask: &Search, include: &str, exclude: &str) -> Value {
    if !ask.allowed_domains.is_empty() {
        body[include] = json!(ask.allowed_domains);
    }
    if !ask.blocked_domains.is_empty() {
        body[exclude] = json!(ask.blocked_domains);
    }
    body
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
    out.split_whitespace().collect::<Vec<_>>().join(" ")
}

#[derive(Debug, PartialEq, Eq)]
struct Found {
    url: String,
    title: String,
    snippet: String,
    date: String,
}

pub(crate) struct WebSearch {
    host: Arc<dyn Host>,
    /// `None`: the model's provider is asked.
    engine: Option<Engine>,
    client: reqwest::Client,
}

const DESCRIPTION: &str = "\
Searches the web and gives titles, addresses and short extracts. Use it for what may have changed \
since you were trained, or what you are not sure of: current versions, documentation, error \
messages. Write the query as you would for a search engine. Read a result with WebFetch before you \
rely on it. Name the sources you used in your answer.";

impl WebSearch {
    pub(crate) fn new(host: Arc<dyn Host>, engine: Option<Engine>) -> Self {
        let client = reqwest::Client::builder()
            .timeout(TIMEOUT)
            .user_agent(USER_AGENT)
            .build();
        Self {
            host,
            engine,
            client: client.unwrap_or_default(),
        }
    }

    async fn run(&self, call: Call, input: Map<String, Value>) -> ToolResult {
        let ask: Search = match arguments(&input) {
            Ok(ask) => ask,
            Err(why) => return call.fail(why),
        };
        if ask.query.trim().is_empty() {
            return call.fail("The query is empty.");
        }
        if !ask.allowed_domains.is_empty() && !ask.blocked_domains.is_empty() {
            return call.fail("Give `allowed_domains` or `blocked_domains`, not both.");
        }
        let title = format!("Search the web for “{}”", ask.query);
        if let Err(refused) = call
            .permit(&*self.host, "WebSearch", &input, true, title)
            .await
        {
            return *refused;
        }
        let Some(engine) = &self.engine else {
            return match self.host.search(&call.session_id, ask).await {
                Ok(text) => call.answer(text),
                Err(why) => call.fail(format!("The search failed: {why}.")),
            };
        };
        let mut found = match engine.search(&self.client, &ask).await {
            Ok(found) => found,
            Err(why) => return call.fail(format!("The search failed: {why}.")),
        };
        // `site:` is a wish to most engines.
        found.retain(|it| {
            let on = |domain: &String| is_on(&it.url, domain);
            (ask.allowed_domains.is_empty() || ask.allowed_domains.iter().any(on))
                && !ask.blocked_domains.iter().any(on)
        });
        found.truncate(RESULTS);
        if found.is_empty() {
            return call.answer(format!("Nothing was found for “{}”.", ask.query));
        }
        let lines = found.iter().enumerate().map(|(at, it)| {
            let date = if it.date.is_empty() {
                String::new()
            } else {
                format!(" ({})", it.date)
            };
            let snippet: String = it.snippet.chars().take(LONGEST_SNIPPET).collect();
            format!(
                "{}. {}{date}\n   {}\n   {snippet}",
                at + 1,
                it.title,
                it.url
            )
        });
        call.answer(lines.collect::<Vec<_>>().join("\n\n"))
    }
}

/// Whether a page is on a domain or below it.
fn is_on(url: &str, domain: &str) -> bool {
    let domain = domain
        .trim_start_matches("*.")
        .trim_start_matches("www.")
        .to_lowercase();
    let Ok(url) = Url::parse(url) else {
        return false;
    };
    let host = url.host_str().unwrap_or_default().to_lowercase();
    host.strip_suffix(&domain)
        .is_some_and(|rest| rest.is_empty() || rest.ends_with('.'))
}

impl Tool for WebSearch {
    fn name(&self, _: &CallCx) -> Result<String, PortError> {
        Ok("WebSearch".to_owned())
    }

    fn definition(&self, _: &CallCx) -> Result<ToolDefinition, PortError> {
        let domains =
            |text: &str| json!({"type": "array", "items": {"type": "string"}, "description": text});
        let schema = json!({
            "type": "object",
            "properties": {
                "query": {"type": "string", "description": "The search query"},
                "allowed_domains": domains("Only results from these domains"),
                "blocked_domains": domains("No results from these domains"),
            },
            "required": ["query"],
            "additionalProperties": false,
        });
        Ok(definition("WebSearch", DESCRIPTION, schema))
    }

    fn untrusted(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn is_concurrent_safe(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn should_defer(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    /// In the model's list from the first request.
    fn always_load(&self) -> bool {
        true
    }

    fn invoke<'a>(
        &'a self,
        _: &CallCx,
        context: ToolContext,
        arguments: Map<String, Value>,
    ) -> PortFuture<'a, ToolResult> {
        protocore::ports::native(async move { Ok(self.run(Call::of(&context), arguments).await) })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testing::{Folder, ScriptedHost};
    use crate::web::SearchConfig;
    use wiremock::matchers::{body_partial_json, header, method, path, query_param};
    use wiremock::{Mock, MockServer, ResponseTemplate};

    async fn search(service: Service, url: &str, input: Value) -> ToolResult {
        let engine = Engine {
            kind: service,
            key: "key".into(),
            url: url.to_owned(),
        };
        let tool = WebSearch::new(ScriptedHost::allowing(), Some(engine));
        let call = Call {
            session_id: "s".into(),
            call_id: "c".into(),
        };
        tool.run(call, input.as_object().unwrap().clone()).await
    }

    #[tokio::test]
    async fn every_service_is_asked_and_read_in_its_own_way() {
        let server = MockServer::start().await;
        let answer = |body: Value| ResponseTemplate::new(200).set_body_json(body);
        let hit = |url: &str, title: &str, text: &str| json!({url: "https://a.example/x", title: "T", text: "some <b>text</b> &amp; more"});
        Mock::given(path("/brave"))
            .and(query_param("q", "rust site:a.example"))
            .and(header("x-subscription-token", "key"))
            .respond_with(answer(
                json!({"web": {"results": [hit("url", "title", "description")]}}),
            ))
            .mount(&server)
            .await;
        Mock::given(path("/tavily"))
            .and(header("authorization", "Bearer key"))
            .and(body_partial_json(
                json!({"query": "rust", "include_domains": ["a.example"]}),
            ))
            .respond_with(answer(json!({"results": [hit("url", "title", "content")]})))
            .mount(&server)
            .await;
        Mock::given(path("/exa"))
            .and(header("x-api-key", "key"))
            .and(body_partial_json(json!({"includeDomains": ["a.example"]})))
            .respond_with(answer(
                json!({"results": [{"url": "https://a.example/x", "title": "T",
                "highlights": ["some text", "& more"]}]}),
            ))
            .mount(&server)
            .await;
        Mock::given(path("/serper"))
            .and(header("x-api-key", "key"))
            .and(body_partial_json(json!({"q": "rust site:a.example"})))
            .respond_with(answer(
                json!({"organic": [hit("link", "title", "snippet")]}),
            ))
            .mount(&server)
            .await;
        Mock::given(path("/searxng/search"))
            .and(query_param("format", "json"))
            .respond_with(answer(json!({"results": [hit("url", "title", "content"),
                {"url": "https://nota.example/", "title": "no"}]})))
            .mount(&server)
            .await;
        for service in Service::ALL {
            let url = format!("{}/{}", server.uri(), service.name());
            let input = json!({"query": "rust", "allowed_domains": ["a.example"]});
            let result = search(service, &url, input).await;
            assert!(!result.is_error, "{service:?}: {}", result.content);
            assert!(
                result
                    .content
                    .starts_with("1. T\n   https://a.example/x\n   some text")
            );
            assert!(
                result.content.ends_with("& more"),
                "{service:?}: {}",
                result.content
            );
        }
    }

    #[tokio::test]
    async fn a_failure_is_not_the_same_as_nothing() {
        let server = MockServer::start().await;
        let on = async |at: &str, response: ResponseTemplate| {
            Mock::given(method("GET"))
                .and(path(at))
                .respond_with(response)
                .mount(&server)
                .await;
        };
        on("/off/search", ResponseTemplate::new(403)).await;
        on(
            "/mute/search",
            ResponseTemplate::new(200).set_body_json(
                json!({"results": [], "unresponsive_engines": [["google", "timeout"]]}),
            ),
        )
        .await;
        on(
            "/none/search",
            ResponseTemplate::new(200).set_body_json(json!({"results": []})),
        )
        .await;
        let get = async |at: &str| {
            let url = format!("{}{at}", server.uri());
            search(Service::Searxng, &url, json!({"query": "x"})).await
        };
        assert!(get("/off").await.content.contains("`json` format"));
        assert!(get("/mute").await.is_error);
        let none = get("/none").await;
        assert!(!none.is_error && none.content.starts_with("Nothing was found"));
    }

    #[test]
    fn a_service_is_chosen_by_what_there_is_a_key_for() {
        let folder = Folder::new();
        let mut roots = folder.roots("repo");
        let mut config = Config::default();
        assert!(Engine::choose(&config, &roots).unwrap().is_none());
        config.env.insert("EXA_API_KEY".into(), "k".into());
        assert_eq!(
            Engine::choose(&config, &roots).unwrap().unwrap().name(),
            "exa"
        );
        roots.credentials.insert("tavily".into(), "t".into());
        assert_eq!(
            Engine::choose(&config, &roots).unwrap().unwrap().name(),
            "tavily"
        );
        let named = |engine: &str, key: Option<&str>| SearchConfig {
            engine: Some(engine.into()),
            key: key.map(str::to_owned),
            url: None,
        };
        config.web.search = Some(named("brave", Some("${EXA_API_KEY}")));
        assert_eq!(Engine::choose(&config, &roots).unwrap().unwrap().key, "k");
        for (wrong, says) in [
            (named("brave", None), "BRAVE_API_KEY"),
            (named("brave", Some("${NONE}")), "NONE"),
            (named("bing", None), "one of"),
            (named("searxng", None), "`url`"),
        ] {
            config.web.search = Some(wrong);
            let said = Engine::choose(&config, &roots).err().unwrap();
            assert!(said.contains(says), "{said}");
        }
    }

    /// Nobody set up a service: the host is asked, after the person was.
    #[tokio::test]
    async fn without_a_service_the_host_searches() {
        let host = ScriptedHost::allowing();
        let tool = WebSearch::new(host.clone(), None);
        let call = Call {
            session_id: "s".into(),
            call_id: "c".into(),
        };
        let input = json!({"query": "rust", "allowed_domains": ["doc.rust-lang.org"]});
        let result = tool.run(call, input.as_object().cloned().unwrap()).await;
        assert_eq!(result.model_content(), "found");
        let asked = host.asked();
        assert!(matches!(&asked[0], crate::testing::Asked::Permit(ask) if ask.name == "WebSearch"));
        assert!(matches!(&asked[1], crate::testing::Asked::Search(search)
            if search.allowed_domains == ["doc.rust-lang.org"]));
    }
}
