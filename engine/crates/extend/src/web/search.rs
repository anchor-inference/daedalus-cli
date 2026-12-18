//! `WebSearch`, over the services the person has, their model's own search and one that wants no key.

use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use protocore::contracts::tools::ToolContext;
use protocore::contracts::types::records::{ToolDefinition, ToolResult};
use protocore::ports::tools::Tool;
use protocore::ports::{CallCx, PortError, PortFuture};
use serde_json::{Map, Value, json};

use crate::host::{Call, Host, Search, arguments, definition};
use crate::web::searcher::{Answered, Own, Passed, Searcher, spoken};

pub(crate) struct WebSearch {
    host: Arc<dyn Host>,
    searcher: Arc<Searcher>,
}

const DESCRIPTION: &str = "\
Searches the web and gives titles, addresses and short extracts. Use it for what may have changed \
since you were trained, or what you are not sure of: current versions, documentation, error \
messages. Write the query as you would for a search engine. Read a result with WebFetch before you \
rely on it. Name the sources you used in your answer.";

/// The search of the model that asks.
struct OfModel<'a> {
    host: &'a dyn Host,
    session_id: &'a str,
}

#[async_trait]
impl Own for OfModel<'_> {
    async fn search(&self, ask: &Search) -> Result<Option<String>, String> {
        self.host.search(self.session_id, ask.clone()).await
    }
}

impl WebSearch {
    pub(crate) fn new(host: Arc<dyn Host>, searcher: Arc<Searcher>) -> Self {
        Self { host, searcher }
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
        let own = OfModel {
            host: &*self.host,
            session_id: &call.session_id,
        };
        match self.searcher.search(&ask, &own).await {
            Ok(answered) => {
                for passed in answered.passed.iter().filter(|it| it.new) {
                    self.host.notice(&told(passed, answered.label));
                }
                call.answer(written(&answered, &ask.query))
            }
            Err(why) => call.fail(format!("The search failed: {why}.")),
        }
    }
}

/// What the person reads when a service they count on did not answer.
fn told(passed: &Passed, instead: &str) -> String {
    let Passed { label, why, .. } = passed;
    let rest = spoken(Duration::from_secs(passed.rest));
    let why = why.trim_end_matches('.');
    format!(
        "Web search: {label} {why}. {instead} answered instead; {label} is asked again in {rest}. \
         /websearch shows the services."
    )
}

fn written(answered: &Answered, query: &str) -> String {
    let label = answered.label;
    if !answered.text.is_empty() {
        return format!("From the search of your own provider:\n\n{}", answered.text);
    }
    if answered.results.is_empty() {
        return format!("{label} found nothing for “{query}”.");
    }
    let mut parts = vec![format!("Results from {label}:")];
    parts.extend(answered.results.iter().enumerate().map(|(at, it)| {
        let date = match it.date.is_empty() {
            true => String::new(),
            false => format!(" ({})", it.date),
        };
        format!(
            "{}. {}{date}\n   {}\n   {}",
            at + 1,
            it.title,
            it.url,
            it.snippet
        )
    }));
    if !answered.remark.is_empty() {
        parts.push(answered.remark.clone());
    }
    parts.join("\n\n")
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
                "time_range": {"type": "string", "enum": ["day", "week", "month", "year"],
                    "description": "Only pages published within the last day, week, month or year"},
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
    use crate::testing::{Asked, Folder, ScriptedHost};
    use wiremock::matchers::path;
    use wiremock::{Mock, MockServer, ResponseTemplate};

    /// A person's configuration with every service at the server of the test.
    fn set_up(folder: &Folder, server: &MockServer, mut own: Value) -> Arc<Searcher> {
        let addresses: Map<String, Value> = ["serper", "brave", "exa", "tavily", "keenable"]
            .iter()
            .map(|id| ((*id).to_owned(), json!(format!("{}/{id}", server.uri()))))
            .collect();
        own["addresses"] = json!(addresses);
        let config = json!({"components": {"websearch": own}});
        folder.write("config/config.json", &config.to_string());
        let roots = folder.roots("repo");
        for (id, key) in [("serper", "key-1"), ("exa", "key-2")] {
            let name = format!("search:{id}");
            roots.credentials.set(&name, Some(key.to_owned()));
        }
        Arc::new(Searcher::new(&roots, &Default::default()))
    }

    async fn answer(server: &MockServer, at: &str, response: ResponseTemplate, times: u64) {
        Mock::given(path(at))
            .respond_with(response)
            .expect(times)
            .mount(server)
            .await;
    }

    fn hits(list: &str) -> ResponseTemplate {
        let hit = json!([{"title": "T", "url": "https://a.example/x", "link": "https://a.example/x",
            "snippet": "text", "published_at": "2026-01-02T00:00:00Z"},
            {"title": "no", "url": "https://nota.example/", "link": "https://nota.example/"}]);
        ResponseTemplate::new(200).set_body_json(json!({list: hit}))
    }

    async fn run(host: &Arc<ScriptedHost>, searcher: &Arc<Searcher>, input: Value) -> ToolResult {
        let call = Call {
            session_id: "s".into(),
            call_id: "c".into(),
        };
        let tool = WebSearch::new(host.clone(), searcher.clone());
        tool.run(call, input.as_object().unwrap().clone()).await
    }

    fn ids(searcher: &Searcher) -> Vec<&'static str> {
        let services = searcher.list().services.into_iter();
        services.filter(|it| it.ready).map(|it| it.id).collect()
    }

    #[tokio::test]
    async fn a_service_that_refuses_is_left_for_the_next_and_the_person_hears_of_it_once() {
        let folder = Folder::new();
        let server = MockServer::start().await;
        let refused = ResponseTemplate::new(401).set_body_json(json!({"message": "Expired"}));
        answer(&server, "/exa/search", refused, 1).await;
        answer(&server, "/serper/search", hits("organic"), 2).await;
        let searcher = set_up(&folder, &server, json!({}));
        let host = ScriptedHost::allowing();
        let input = json!({"query": "rust", "allowed_domains": ["a.example"]});
        for _ in 0..2 {
            let result = run(&host, &searcher, input.clone()).await;
            assert_eq!(
                result.content,
                "Results from Serper:\n\n1. T (2026-01-02)\n   https://a.example/x\n   text"
            );
        }
        let notices: Vec<String> = host
            .asked()
            .into_iter()
            .filter_map(|it| match it {
                Asked::Notice(text) => Some(text),
                _ => None,
            })
            .collect();
        assert_eq!(
            notices,
            [
                "Web search: Exa refused the key (401): Expired. Serper answered instead; Exa is \
              asked again in an hour. /websearch shows the services."
            ]
        );
        let exa = searcher.list().services.remove(0);
        assert!(exa.fault.is_some() && exa.worked == 0, "{exa:?}");
        // Another key is another chance.
        searcher.forget_fault("exa");
        assert!(searcher.list().services.remove(0).fault.is_none());
    }

    #[tokio::test]
    async fn one_that_failed_is_still_asked_when_nobody_else_is_left() {
        let folder = Folder::new();
        let server = MockServer::start().await;
        let refused = ResponseTemplate::new(402);
        answer(&server, "/exa/search", refused, 2).await;
        let off = json!({"off": ["serper", "model", "keenable"]});
        let searcher = set_up(&folder, &server, off);
        let host = ScriptedHost::allowing();
        for _ in 0..2 {
            let result = run(&host, &searcher, json!({"query": "rust"})).await;
            assert_eq!(
                result.content,
                "The search failed: Exa has no credit left (402)."
            );
        }
    }

    /// Nobody set up a service: the model's own provider searches, after the person was asked; where
    /// it has no search, the service that wants no key does.
    #[tokio::test]
    async fn without_a_service_the_model_searches_and_then_the_one_without_a_key() {
        let folder = Folder::new();
        let server = MockServer::start().await;
        answer(&server, "/keenable/v1/search/public", hits("results"), 1).await;
        let searcher = set_up(&folder, &server, json!({"off": ["exa", "serper"]}));
        let host = ScriptedHost::allowing();
        let input = json!({"query": "rust", "time_range": "week"});
        let result = run(&host, &searcher, input.clone()).await;
        assert_eq!(
            result.model_content(),
            "From the search of your own provider:\n\nfound"
        );
        let asked = host.asked();
        assert!(matches!(&asked[0], Asked::Permit(ask) if ask.name == "WebSearch"));
        assert!(matches!(&asked[1], Asked::Search(search) if search.time_range.is_some()));
        host.without_search();
        let result = run(&host, &searcher, input).await;
        assert!(
            result
                .content
                .starts_with("Results from Keenable:\n\n1. T (2026-01-02)")
        );
    }

    #[test]
    fn the_order_is_the_persons_and_a_new_service_comes_before_what_needed_nothing() {
        let folder = Folder::new();
        let set = |own: Value| {
            let config = json!({"components": {"websearch": own}});
            folder.write("config/config.json", &config.to_string());
        };
        let roots = folder.roots("repo");
        let searcher = Searcher::new(&roots, &[("EXA_API_KEY".into(), "k".into())].into());
        let key = |id: &str| {
            roots
                .credentials
                .set(&format!("search:{id}"), Some("k".into()))
        };
        assert_eq!(ids(&searcher), ["exa", "model", "keenable"]);
        key("serper");
        key("keenable");
        assert_eq!(ids(&searcher), ["exa", "serper", "keenable", "model"]);
        set(json!({"order": ["model", "serper", "nobody", "brave"]}));
        assert_eq!(ids(&searcher), ["model", "serper", "exa", "keenable"]);
        set(json!({"order": 5, "addresses": {"searxng": "http://127.0.0.1:1"}}));
        assert_eq!(
            ids(&searcher),
            ["exa", "serper", "keenable", "searxng", "model"]
        );
        let listed = searcher.list().services;
        assert_eq!(listed.len(), 13);
        assert_eq!(listed[0].from, "EXA_API_KEY");
        assert_eq!(listed[1].from, "stored");
        assert_eq!(listed[3].address, "http://127.0.0.1:1");
    }

    #[tokio::test]
    async fn a_key_is_tried_before_it_is_kept() {
        let folder = Folder::new();
        let server = MockServer::start().await;
        Mock::given(path("/brave/res/v1/web/search"))
            .and(wiremock::matchers::header("x-subscription-token", "new"))
            .respond_with(ResponseTemplate::new(200).set_body_json(json!({"web": {"results": []}})))
            .mount(&server)
            .await;
        let searcher = set_up(&folder, &server, json!({}));
        let host = ScriptedHost::allowing();
        let own = OfModel {
            host: &*host,
            session_id: "s",
        };
        let ask = Search::default();
        let tried = async |id: &str, key: Option<&str>| {
            let key = key.map(str::to_owned);
            searcher.try_one(id, key, &ask, &own).await
        };
        assert!(tried("brave", Some(" new\n")).await.is_ok());
        assert!(
            tried("brave", Some("old"))
                .await
                .unwrap_err()
                .contains("404")
        );
        assert_eq!(
            tried("brave", None).await.unwrap_err(),
            "Brave Search has no key"
        );
        assert!(tried("bing", None).await.unwrap_err().contains("there are"));
    }
}
