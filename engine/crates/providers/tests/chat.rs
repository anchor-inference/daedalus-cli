//! Chat completions: the turns of that API each built-in provider has.

mod support;

use protocore::contracts::types::Message;
use serde_json::{Value, json};
use support::*;
use wiremock::ResponseTemplate;

fn whole(deltas: &[Value], reason: &str) -> ResponseTemplate {
    let chunk = |delta: &Value, reason: Value, usage: Value| {
        json!({"id": "c1", "object": "chat.completion.chunk", "model": "m",
               "choices": [{"index": 0, "delta": delta, "finish_reason": reason}], "usage": usage})
    };
    let mut body = String::new();
    for delta in deltas {
        body.push_str(&format!(
            "data: {}\n\n",
            chunk(delta, Value::Null, Value::Null)
        ));
    }
    let usage = json!({"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110,
                       "prompt_tokens_details": {"cached_tokens": 60}, "cost": 0.0125});
    body.push_str(&format!(
        "data: {}\n\n",
        chunk(&json!({}), json!(reason), usage)
    ));
    body.push_str("data: [DONE]\n\n");
    ResponseTemplate::new(200).set_body_raw(body, "text/event-stream")
}

fn called(more: Value) -> Vec<Value> {
    let mut call = json!({"index": 0, "id": "call_1", "type": "function",
        "function": {"name": "Read", "arguments": "{\"path\":"}});
    for (key, value) in more.as_object().unwrap() {
        call[key] = value.clone();
    }
    vec![
        json!({"role": "assistant", "tool_calls": [call]}),
        json!({"tool_calls": [{"index": 0, "function": {"arguments": " \"a.rs\"}"}}]}),
    ]
}

/// A reply with a call, and the request that follows it.
async fn round(provider: &str, model: &str, deltas: &[Value], effort: &str) -> (Value, Value) {
    let server = server(vec![
        whole(deltas, "tool_calls"),
        whole(&[json!({"content": "Done."})], "stop"),
    ])
    .await;
    let catalogue = catalogue(provider, &server.uri(), json!({}));
    let opened = catalogue.open(&format!("{provider}/{model}"), "session-1");
    let opened = opened.expect("the model opens");
    let ask = |messages: Vec<Message>| {
        let mut request = request(messages);
        request.tools = vec![read_tool()];
        extra(request, "reasoning_effort", json!(effort))
    };
    let question = vec![system("Be brief."), user("Read.")];
    let answer = reply(&opened, ask(question.clone())).await;
    let mut more = question;
    more.extend([answer, result("call_1", "text")]);
    reply(&opened, ask(more)).await;
    let bodies = bodies(&server).await;
    (bodies[0].clone(), bodies[1].clone())
}

#[tokio::test]
async fn deepseek_gets_its_reasoning_back() {
    let mut deltas = vec![json!({"reasoning_content": "Read it."})];
    deltas.extend(called(json!({})));
    let (first, second) = round("deepseek", "deepseek-v4-pro", &deltas, "high").await;
    assert_eq!(first["thinking"]["type"], "enabled");
    assert_eq!(first["reasoning_effort"], "high");
    assert_eq!(second["messages"][2]["reasoning_content"], "Read it.");
}

#[tokio::test]
async fn zai_keeps_the_reasoning_of_earlier_turns() {
    let mut deltas = vec![json!({"reasoning_content": "Read it."})];
    deltas.extend(called(json!({})));
    let (first, second) = round("zai", "glm-5.4", &deltas, "high").await;
    assert_eq!(
        first["thinking"],
        json!({"type": "enabled", "clear_thinking": false})
    );
    assert_eq!(second["messages"][2]["reasoning_content"], "Read it.");
}

#[tokio::test]
async fn moonshot_is_told_the_session() {
    let mut deltas = vec![json!({"reasoning_content": "Read it."})];
    deltas.extend(called(json!({})));
    let (first, second) = round("moonshot", "kimi-k3.1-pro", &deltas, "high").await;
    assert_eq!(first["prompt_cache_key"], "session-1");
    assert_eq!(first["max_completion_tokens"], 8_000);
    assert!(first.get("max_tokens").is_none());
    assert_eq!(second["messages"][2]["reasoning_content"], "Read it.");
}

#[tokio::test]
async fn gemini_gets_its_signatures_back() {
    let signature = json!({"google": {"thought_signature": "c2ln+/=="}});
    let deltas = called(json!({"extra_content": signature}));
    let (_, second) = round("google", "gemini-4-carbon", &deltas, "low").await;
    let answer = &second["messages"][2];
    assert_eq!(answer["tool_calls"][0]["extra_content"], signature);
    assert!(answer.get("reasoning_details").is_none());

    // A conversation that came from another model.
    let (_, second) = round("google", "gemini-4-carbon", &called(json!({})), "low").await;
    assert_eq!(
        second["messages"][2]["tool_calls"][0]["extra_content"]["google"]["thought_signature"],
        "skip_thought_signature_validator"
    );
}

#[tokio::test]
async fn qwen_stops_thinking_by_a_switch_of_its_own() {
    let (thinks, _) = round("alibaba", "qwen4-max", &called(json!({})), "high").await;
    assert_eq!(thinks["enable_thinking"], true);
    let (quiet, _) = round("alibaba", "qwen4-max", &called(json!({})), "none").await;
    assert_eq!(quiet["enable_thinking"], false);
    assert!(quiet.get("reasoning_effort").is_none());
}

#[tokio::test]
async fn openrouter_says_what_a_request_cost() {
    let server = server(vec![whole(&[json!({"content": "Hi."})], "stop")]).await;
    let heard = Heard::default();
    let opened = catalogue("openrouter", &server.uri(), json!({}))
        .open_with("openrouter/z-ai/glm-5.4", "session-1", heard.callbacks())
        .unwrap();
    reply(&opened, request(vec![user("Hi.")])).await;
    let body = &bodies(&server).await[0];
    assert_eq!(body["session_id"], "session-1");
    assert_eq!(body["model"], "z-ai/glm-5.4");
    let usage = heard.usage.lock().unwrap()[0].clone();
    assert_eq!((usage.input, usage.cache_read, usage.output), (40, 60, 10));
    let price = opened.model.price.unwrap();
    assert!((dae_providers::cost(&price, &usage) - 0.0125).abs() < 1e-12);
}

/// Claude through OpenRouter speaks Anthropic's own API there, which is the one that keeps signed
/// thinking and cache breakpoints whole.
#[tokio::test]
async fn claude_through_openrouter_goes_over_its_own_wire() {
    let events = [
        json!({"type": "message_start", "message": {"usage": {"input_tokens": 3}}}),
        json!({"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}}),
        json!({"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "Hi."}}),
        json!({"type": "content_block_stop", "index": 0}),
        json!({"type": "message_delta", "delta": {"stop_reason": "end_turn"},
               "usage": {"output_tokens": 2, "cost": 0.5}}),
        json!({"type": "message_stop"}),
    ];
    let server = server(vec![sse(&events)]).await;
    let heard = Heard::default();
    let opened = catalogue("openrouter", &server.uri(), json!({}))
        .open_with(
            "openrouter/anthropic/claude-opus-5.5",
            "session-1",
            heard.callbacks(),
        )
        .unwrap();
    reply(&opened, request(vec![user("Hi.")])).await;
    let sent = &server.received_requests().await.unwrap()[0];
    assert_eq!(sent.url.path(), "/messages");
    assert_eq!(sent.headers["authorization"], "Bearer key-1");
    let body: Value = sent.body_json().unwrap();
    assert_eq!(body["model"], "anthropic/claude-opus-5.5");
    assert_eq!(body["session_id"], "session-1");
    assert_eq!(heard.usage.lock().unwrap()[0].reported_cost, Some(0.5));
}

#[tokio::test]
async fn the_loop_works_over_chat_too() {
    let server = server(vec![
        whole(&called(json!({})), "tool_calls"),
        whole(&[json!({"content": "Done."})], "stop"),
    ])
    .await;
    let catalogue = catalogue("groq", &server.uri(), json!({}));
    let engine = engine(catalogue.open("groq/openai/gpt-oss-120b", "s").unwrap().llm);
    turn(&engine, "Read.").await;
    let body = &bodies(&server).await[1];
    let messages = body["messages"].as_array().unwrap();
    let tool = messages.iter().find(|m| m["role"] == "tool").unwrap();
    assert_eq!(tool["content"], "the text of a.rs");
}
