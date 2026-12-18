//! Web search by the providers' own tools.

mod support;

use dae_providers::{Reason, SearchRequest};
use serde_json::{Value, json};
use support::*;
use wiremock::ResponseTemplate;

fn ask(allowed: &[&str], blocked: &[&str]) -> SearchRequest {
    let own = |list: &[&str]| list.iter().map(|site| (*site).to_owned()).collect();
    SearchRequest {
        prompt: "Search for the newest release".to_owned(),
        allowed_domains: own(allowed),
        blocked_domains: own(blocked),
    }
}

fn whole(body: Value) -> ResponseTemplate {
    ResponseTemplate::new(200).set_body_json(body)
}

#[tokio::test]
async fn anthropic_goes_on_after_a_pause_and_the_searches_are_paid() {
    let found = json!({"type": "web_search_tool_result", "tool_use_id": "s1", "content": [
        {"type": "web_search_result", "url": "https://a.example/1", "title": "One", "encrypted_content": "x"},
        {"type": "web_search_result", "url": "https://a.example/2", "title": "Two", "encrypted_content": "y"}]});
    let paused = json!([
        {"type": "text", "text": "I will search."},
        {"type": "server_tool_use", "id": "s1", "name": "web_search", "input": {"query": "release"}},
        found]);
    let server = server(vec![
        error(
            529,
            json!({"type": "error", "error": {"type": "overloaded_error", "message": "busy"}}),
        ),
        whole(json!({"content": paused, "stop_reason": "pause_turn",
            "usage": {"input_tokens": 1000, "output_tokens": 100,
                      "server_tool_use": {"web_search_requests": 1}}})),
        whole(json!({"stop_reason": "end_turn", "content": [
            {"type": "text", "text": "It is "},
            {"type": "text", "text": "4.2", "citations": [{"type": "web_search_result_location",
                "url": "https://a.example/2", "title": "Two", "cited_text": "4.2"}]}],
            "usage": {"input_tokens": 2000, "output_tokens": 50}})),
    ])
    .await;
    let model = json!({"id": "m", "price": {"input": 1.0, "output": 10.0}});
    let catalogue = catalogue("anthropic", &server.uri(), json!({"models": [model]}));
    assert!(catalogue.model("anthropic/m").unwrap().search);

    let request = ask(&["https://a.example/"], &["b.example"]);
    let report = catalogue.search("anthropic/m", &request).await.unwrap();

    assert!(report.text.starts_with("It is 4.2\n\nSources:"));
    assert!(report.text.contains("- Two: https://a.example/2"));
    let expected = (3000.0 * 1.0 + 150.0 * 10.0) / 1e6 + 0.01;
    assert!((report.usage.reported_cost.unwrap() - expected).abs() < 1e-9);
    let sent = bodies(&server).await;
    assert_eq!(sent.len(), 3);
    let tool = &sent[0]["tools"][0];
    assert_eq!(tool["type"], "web_search_20250305");
    assert_eq!(tool["allowed_domains"], json!(["a.example"]));
    // The API refuses both lists together.
    assert!(tool.get("blocked_domains").is_none());
    assert_eq!(
        sent[2]["messages"][1],
        json!({"role": "assistant", "content": paused})
    );
}

#[tokio::test]
async fn openai_names_its_sources_and_only_searches_cost() {
    let server = server(vec![whole(json!({
        "output": [
            {"type": "web_search_call", "status": "completed", "action": {"type": "search", "queries": ["q"]}},
            {"type": "web_search_call", "status": "completed", "action": {"type": "open_page"}},
            {"type": "message", "content": [{"type": "output_text", "text": "It is 4.2", "annotations": [
                {"type": "url_citation", "url": "https://a.example/1", "title": "One"},
                {"type": "url_citation", "url": "https://a.example/1", "title": "One"}]}]}],
        "usage": {"input_tokens": 1000, "output_tokens": 100,
                  "input_tokens_details": {"cached_tokens": 400}}}))])
    .await;
    let model = json!({"id": "m", "efforts": ["low", "high"],
        "price": {"input": 1.0, "output": 10.0, "cache_read": 0.0}});
    let catalogue = catalogue("openai", &server.uri(), json!({"models": [model]}));

    let request = ask(&[], &["b.example"]);
    let report = catalogue.search("openai/m", &request).await.unwrap();

    assert_eq!(
        report.text,
        "It is 4.2\n\nSources:\n- One: https://a.example/1"
    );
    let expected = (600.0 + 1000.0) / 1e6 + 0.01;
    assert!((report.usage.reported_cost.unwrap() - expected).abs() < 1e-9);
    let sent = &bodies(&server).await[0];
    assert_eq!(
        sent["tools"],
        json!([{"type": "web_search", "filters": {"blocked_domains": ["b.example"]}}])
    );
    assert_eq!(sent["reasoning"], json!({"effort": "low"}));
}

#[tokio::test]
async fn openrouter_searches_for_every_model_at_one_address_and_says_the_price() {
    let server = server(vec![whole(json!({
        "output": [{"type": "message", "content": [{"type": "output_text", "text": "It is 4.2"}]}],
        "usage": {"input_tokens": 10, "output_tokens": 5, "cost": 0.0123}}))])
    .await;
    let models = json!({"models": ["anthropic/some"]});
    let catalogue = catalogue("openrouter", &server.uri(), models);

    let id = "openrouter/anthropic/some";
    let report = catalogue
        .search(id, &ask(&["a.example"], &[]))
        .await
        .unwrap();

    assert_eq!(report.usage.reported_cost, Some(0.0123));
    let request = &server.received_requests().await.unwrap()[0];
    assert_eq!(request.url.path(), "/responses");
    assert_eq!(request.headers["authorization"], "Bearer key-1");
    let sent = &bodies(&server).await[0];
    assert_eq!(sent["model"], "anthropic/some");
    assert_eq!(
        sent["tools"],
        json!([{"type": "openrouter:web_search", "parameters": {"allowed_domains": ["a.example"]}}])
    );
}

#[tokio::test]
async fn a_search_that_failed_says_why() {
    let server = server(vec![whole(json!({"stop_reason": "end_turn", "content": [
        {"type": "server_tool_use", "id": "s1", "name": "web_search", "input": {}},
        {"type": "web_search_tool_result", "tool_use_id": "s1",
         "content": {"type": "web_search_tool_result_error", "error_code": "unavailable"}}],
        "usage": {"input_tokens": 1, "output_tokens": 1}}))])
    .await;
    let catalogue = catalogue("anthropic", &server.uri(), json!({"models": ["m"]}));
    let problem = catalogue
        .search("anthropic/m", &ask(&[], &[]))
        .await
        .unwrap_err();
    assert_eq!(problem.reason, Reason::Invalid);
    assert!(problem.message.contains("unavailable"));
}
