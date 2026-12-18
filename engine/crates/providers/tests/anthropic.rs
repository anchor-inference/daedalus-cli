//! The Messages API: what is sent, what is made of the reply, and what comes back with the next
//! request.

mod support;

use std::time::Duration;

use dae_providers::{Callbacks, Opened, Reason, Retries};
use protocore::contracts::llm::{FinishReason, ProviderDelta, ProviderDeltaKind as Kind};
use protocore::contracts::types::{ContentBlock, ImageRefBlock, MessageRole, ToolResultBlock};
use protocore::exec::cancel::cancellable_task;
use protocore_openai::provider::llm_error_of;
use serde_json::{Value, json};
use support::*;
use wiremock::{MockServer, ResponseTemplate};

fn open(server: &MockServer, model: &str) -> Opened {
    let catalogue = catalogue("anthropic", &server.uri(), json!({}));
    let id = format!("anthropic/{model}");
    catalogue.open(&id, "session-1").expect("the model opens")
}

fn start(usage: Value) -> Value {
    json!({"type": "message_start", "message": {
        "id": "msg_1", "type": "message", "role": "assistant", "content": [],
        "model": "claude-opus-5-5", "stop_reason": null, "usage": usage,
    }})
}

fn block(index: u64, block: Value, deltas: &[Value]) -> Vec<Value> {
    let mut events =
        vec![json!({"type": "content_block_start", "index": index, "content_block": block})];
    events.extend(
        deltas
            .iter()
            .map(|delta| json!({"type": "content_block_delta", "index": index, "delta": delta})),
    );
    events.push(json!({"type": "content_block_stop", "index": index}));
    events
}

fn thinking(index: u64, text: &[&str], signature: &str) -> Vec<Value> {
    let mut deltas: Vec<Value> = text
        .iter()
        .map(|piece| json!({"type": "thinking_delta", "thinking": piece}))
        .collect();
    deltas.push(json!({"type": "signature_delta", "signature": signature}));
    let empty = json!({"type": "thinking", "thinking": "", "signature": ""});
    block(index, empty, &deltas)
}

fn text(index: u64, pieces: &[&str]) -> Vec<Value> {
    let deltas: Vec<Value> = pieces
        .iter()
        .map(|piece| json!({"type": "text_delta", "text": piece}))
        .collect();
    block(index, json!({"type": "text", "text": ""}), &deltas)
}

fn call(index: u64, id: &str, arguments: &[&str]) -> Vec<Value> {
    let deltas: Vec<Value> = arguments
        .iter()
        .map(|piece| json!({"type": "input_json_delta", "partial_json": piece}))
        .collect();
    let empty = json!({"type": "tool_use", "id": id, "name": "Read", "input": {}});
    block(index, empty, &deltas)
}

fn end(reason: &str, output: i64) -> Vec<Value> {
    vec![
        json!({"type": "message_delta", "delta": {"stop_reason": reason, "stop_sequence": null},
               "usage": {"output_tokens": output}}),
        json!({"type": "message_stop"}),
    ]
}

fn whole(blocks: Vec<Vec<Value>>, reason: &str) -> ResponseTemplate {
    let mut events = vec![start(json!({"input_tokens": 10, "output_tokens": 1}))];
    events.push(json!({"type": "ping"}));
    events.extend(blocks.into_iter().flatten());
    events.extend(end(reason, 20));
    sse(&events)
}

fn kinds(deltas: &[ProviderDelta]) -> Vec<Kind> {
    deltas.iter().map(|delta| delta.kind).collect()
}

#[tokio::test]
async fn a_reply_is_streamed_as_it_is_written() {
    let mut events = vec![start(json!({
        "input_tokens": 25,
        "cache_read_input_tokens": 4_000,
        "cache_creation_input_tokens": 700,
        "cache_creation": {"ephemeral_5m_input_tokens": 200, "ephemeral_1h_input_tokens": 500},
        "output_tokens": 1,
    }))];
    events.extend(thinking(0, &["I should ", "read it."], "c2ln"));
    events.extend(text(1, &["Reading ", "it."]));
    // Split inside a string and inside an escape.
    events.extend(call(
        2,
        "toolu_1",
        &["", "{\"path\": \"a\\", "\"b", ".rs\"}"],
    ));
    events.extend(call(3, "toolu_2", &["{\"path\":", " \"c.rs\"}"]));
    events.push(json!({"type": "message_delta",
        "delta": {"stop_reason": "tool_use"},
        "usage": {"output_tokens": 90, "output_tokens_details": {"thinking_tokens": 30}}}));
    events.push(json!({"type": "message_stop"}));
    let server = server(vec![sse(&events)]).await;
    let heard = Heard::default();
    let opened = catalogue("anthropic", &server.uri(), json!({}))
        .open_with("anthropic/claude-opus-5-5", "session-1", heard.callbacks())
        .unwrap();

    let mut request = request(vec![system("Be brief."), user("Read them.")]);
    request.tools = vec![read_tool()];
    let (deltas, error) = stream(&opened, request).await;

    assert!(error.is_none(), "{error:?}");
    assert_eq!(joined(&deltas, Kind::Thinking), "I should read it.");
    assert_eq!(joined(&deltas, Kind::Text), "Reading it.");
    let calls: Vec<_> = deltas
        .iter()
        .filter(|delta| delta.kind == Kind::ToolUseStop)
        .map(|delta| {
            let input = delta.tool_input_final.as_ref().unwrap();
            (
                delta.tool_call_id.as_deref().unwrap(),
                input["path"].clone(),
            )
        })
        .collect();
    assert_eq!(
        calls,
        [("toolu_1", json!("a\"b.rs")), ("toolu_2", json!("c.rs"))]
    );
    let last = deltas.last().unwrap();
    assert_eq!(last.finish_reason, Some(FinishReason::ToolUse));

    let usage = heard.usage.lock().unwrap().clone();
    assert_eq!(usage.len(), 1);
    assert_eq!(
        (usage[0].input, usage[0].output, usage[0].cache_read),
        (25, 90, 4_000)
    );
    assert_eq!(
        (usage[0].cache_write, usage[0].cache_write_long),
        (700, 500)
    );
    assert_eq!(usage[0].reasoning, 30);
}

#[tokio::test]
async fn a_request_is_what_the_current_api_takes() {
    let server = server(vec![whole(vec![text(0, &["Hello."])], "end_turn")]).await;
    let opened = open(&server, "claude-opus-5-5");

    let mut request = request(vec![system("Be brief."), user("Hi.")]);
    request.tools = vec![read_tool()];
    request.temperature = Some(0.3);
    reply(&opened, extra(request, "reasoning_effort", json!("high"))).await;

    let sent = &server.received_requests().await.unwrap()[0];
    assert_eq!(sent.url.path(), "/messages");
    assert_eq!(sent.headers["x-api-key"], "key-1");
    assert_eq!(sent.headers["anthropic-version"], "2026-10-21");
    assert!(!sent.headers.contains_key("authorization"));
    let body: Value = sent.body_json().unwrap();
    assert_eq!(body["model"], "claude-opus-5-5");
    assert_eq!(body["max_tokens"], 8_000);
    assert_eq!(body["thinking"]["type"], "adaptive");
    assert_eq!(body["thinking"]["display"], "summarized");
    assert_eq!(body["output_config"], json!({"effort": "high"}));
    assert!(body.get("temperature").is_none());
    assert_eq!(body["tools"][0]["eager_input_streaming"], true);
    assert_eq!(
        body["tools"][0]["input_schema"]["required"],
        json!(["path"])
    );
    assert_eq!(
        body["system"],
        json!([{"type": "text", "text": "Be brief.",
                "cache_control": {"type": "ephemeral", "ttl": "1h"}}])
    );
}

#[tokio::test]
async fn what_every_conversation_shares_is_cached_by_itself() {
    let hello = || whole(vec![text(0, &["Hello."])], "end_turn");
    let server = server(vec![hello(), hello()]).await;
    let opened = open(&server, "claude-sonnet-5-5");
    let text = format!("Be brief.{}- Folder: /a", dae_providers::ENVIRONMENT);
    let asked = || request(vec![system(&text), user("Hi.")]);
    reply(&opened, asked()).await;
    reply(
        &opened,
        extra(asked(), dae_providers::NO_PAUSES, json!(true)),
    )
    .await;

    let hour = json!({"type": "ephemeral", "ttl": "1h"});
    for (body, mark) in bodies(&server)
        .await
        .iter()
        .zip([hour, json!({"type": "ephemeral"})])
    {
        assert_eq!(
            body["system"],
            json!([{"type": "text", "text": "Be brief.", "cache_control": mark},
                   {"type": "text", "text": "\n# Environment\n- Folder: /a", "cache_control": mark}])
        );
        assert!(body.get(dae_providers::NO_PAUSES).is_none());
    }
}

#[tokio::test]
async fn a_gateway_gets_a_bearer_token_and_none_of_the_extras() {
    let server = server(vec![whole(vec![text(0, &["Hello."])], "end_turn")]).await;
    let more = json!({
        "wire": "anthropic", "auth": "bearer", "api_key_env": "GATEWAY_KEY",
        "headers": {"X-Team": "you"},
        "models": [{"id": "claude-sonnet-5-5", "context_window": 1_000_000,
                    "efforts": ["low", "high"]}],
    });
    let catalogue = catalogue("gateway", &server.uri(), more);
    let opened = catalogue.open("gateway/claude-sonnet-5-5", "s").unwrap();

    let mut request = request(vec![system("Be brief."), user("Hi.")]);
    request.tools = vec![read_tool()];
    reply(&opened, request).await;

    let sent = &server.received_requests().await.unwrap()[0];
    assert_eq!(sent.headers["authorization"], "Bearer key-1");
    assert_eq!(sent.headers["x-team"], "you");
    assert!(!sent.headers.contains_key("x-api-key"));
    assert!(!sent.headers.contains_key("anthropic-beta"));
    let body: Value = sent.body_json().unwrap();
    assert!(body["thinking"].get("block_binding").is_none());
    assert!(body["tools"][0].get("eager_input_streaming").is_none());
    assert_eq!(
        body["system"][0]["cache_control"],
        json!({"type": "ephemeral"})
    );
}

#[tokio::test]
async fn thinking_is_turned_off_the_way_each_model_has() {
    for (model, thinking, effort) in [
        ("claude-opus-5-5", "adaptive", json!("low")),
        ("claude-sonnet-5-5", "between_tools", Value::Null),
        ("claude-haiku-5-5", "disabled", Value::Null),
    ] {
        let server = server(vec![whole(vec![text(0, &["Hello."])], "end_turn")]).await;
        let request = extra(request(vec![user("Hi.")]), "enable_thinking", json!(false));
        reply(&open(&server, model), request).await;
        let body = &bodies(&server).await[0];
        assert_eq!(body["thinking"]["type"], thinking, "{model}");
        assert_eq!(body["output_config"]["effort"], effort, "{model}");
    }
}

/// Everything a reply holds goes back as it came, byte for byte and in its order: a signature
/// covers the thinking it was made for and nothing else.
#[tokio::test]
async fn thinking_goes_back_exactly_as_it_came() {
    let thought = "  Two\n\n\"files\" \u{2014} \u{1f980} \\ one after\tanother ";
    let first = vec![
        thinking(0, &[&thought[..9], &thought[9..]], "EqQB+/sig=="),
        block(
            1,
            json!({"type": "redacted_thinking", "data": "Encrypted+/=="}),
            &[],
        ),
        text(2, &["Let me \u{43f}\u{43e}", "\u{441}\u{43c}."]),
        // Thinking hidden from view: no text, only the signature.
        thinking(3, &[], "c2Vjb25k"),
        call(4, "toolu_1", &["{\"path\": \"a.rs\"}"]),
    ];
    let server = server(vec![
        whole(first, "tool_use"),
        whole(vec![text(0, &["Done."])], "end_turn"),
    ])
    .await;
    let opened = open(&server, "claude-opus-5-5");

    let question = user("Look.");
    let answer = reply(&opened, request(vec![question.clone()])).await;
    reply(
        &opened,
        request(vec![question, answer, result("toolu_1", "fn main() {}")]),
    )
    .await;

    let body = &bodies(&server).await[1];
    assert_eq!(
        body["messages"][1]["content"],
        json!([
            {"type": "thinking", "thinking": thought, "signature": "EqQB+/sig=="},
            {"type": "redacted_thinking", "data": "Encrypted+/=="},
            {"type": "text", "text": "Let me \u{43f}\u{43e}\u{441}\u{43c}."},
            {"type": "thinking", "thinking": "", "signature": "c2Vjb25k"},
            {"type": "tool_use", "id": "toolu_1", "name": "Read", "input": {"path": "a.rs"}},
        ])
    );
}

#[tokio::test]
async fn thinking_of_another_provider_stays_behind() {
    let first = vec![thinking(0, &["Hm."], "c2ln"), text(1, &["Hello."])];
    let one = server(vec![whole(first, "end_turn")]).await;
    let answer = reply(&open(&one, "claude-opus-5-5"), request(vec![user("Hi.")])).await;
    assert!(answer.reasoning_items.is_some());

    let other = server(vec![whole(vec![text(0, &["Yes."])], "end_turn")]).await;
    let more = json!({"wire": "anthropic", "models": ["claude-opus-5-5"]});
    let gateway = catalogue("gateway", &other.uri(), more);
    let opened = gateway.open("gateway/claude-opus-5-5", "s").unwrap();
    reply(&opened, request(vec![user("Hi."), answer, user("Well?")])).await;
    assert_eq!(
        bodies(&other).await[0]["messages"][1]["content"],
        json!([{"type": "text", "text": "Hello."}])
    );
}

#[tokio::test]
async fn images_go_in_prompts_and_in_tool_results() {
    let server = server(vec![whole(vec![text(0, &["A cat."])], "end_turn")]).await;
    let opened = open(&server, "claude-opus-5-5");
    let mut question = user("What is it?");
    question
        .content_blocks
        .push(ContentBlock::ImageRef(ImageRefBlock {
            blob_ref: "data:image/png;base64,AAEC".into(),
            mime_type: "image/png".into(),
        }));
    let mut shot: ToolResultBlock = serde_json::from_value(json!({
        "tool_call_id": "toolu_1", "content": "The page:",
        "images": [{"mime_type": "image/jpeg", "blob_ref": "data:image/jpeg;base64,AwQF"}],
    }))
    .unwrap();
    shot.is_error = true;
    let mut call = protocore::contracts::types::Message::new(MessageRole::Assistant, vec![]);
    call.content_blocks.push(ContentBlock::ToolUse(
        serde_json::from_value(json!({
            "tool_call_id": "toolu_1", "name": "Read", "arguments_json": "{}",
        }))
        .unwrap(),
    ));
    let tool = protocore::contracts::types::Message::new(
        MessageRole::Tool,
        vec![ContentBlock::ToolResult(shot)],
    );
    reply(&opened, request(vec![question, call, tool])).await;

    let body = &bodies(&server).await[0];
    let image = |kind: &str, data: &str| {
        json!({"type": "image",
        "source": {"type": "base64", "media_type": kind, "data": data}})
    };
    let first = &body["messages"][0]["content"];
    assert_eq!(first[0], json!({"type": "text", "text": "What is it?"}));
    assert_eq!(first[1]["source"], image("image/png", "AAEC")["source"]);
    let result = &body["messages"][2]["content"][0];
    assert_eq!(result["is_error"], true);
    assert_eq!(
        result["content"],
        json!([{"type": "text", "text": "The page:"}, image("image/jpeg", "AwQF")])
    );
}

/// Takes the cache breakpoints off and tells where they were, as (message, block); the system
/// prompt's is message -1.
fn breakpoints(body: &mut Value) -> Vec<(i64, usize)> {
    let mut found = Vec::new();
    let mut take = |message: i64, content: &mut Value| {
        for (index, block) in content.as_array_mut().into_iter().flatten().enumerate() {
            if block
                .as_object_mut()
                .unwrap()
                .remove("cache_control")
                .is_some()
            {
                found.push((message, index));
            }
        }
    };
    take(-1, &mut body["system"]);
    let messages = body["messages"].as_array_mut().unwrap();
    for (index, message) in messages.iter_mut().enumerate() {
        take(index as i64, &mut message["content"]);
    }
    found
}

/// The blocks of a request up to and with the one at `end`: what the cache entry written there
/// covers.
fn prefix(body: &Value, end: (i64, usize)) -> String {
    let mut out = format!("{}{}{}", body["tools"], body["system"], body["thinking"]);
    for (index, message) in body["messages"].as_array().unwrap().iter().enumerate() {
        for (at, block) in message["content"].as_array().unwrap().iter().enumerate() {
            if (index as i64, at) <= end {
                out.push_str(&format!("{}{block}", message["role"]));
            }
        }
    }
    out
}

/// The whole point of the breakpoints: what one request wrote to the cache, the next one reads,
/// in protocore's own loop, with many parallel calls in a step.
#[tokio::test]
async fn every_request_reads_what_the_one_before_wrote() {
    let step = |n: u64, calls: u64| {
        let mut blocks = vec![thinking(0, &["Next."], &format!("c2ln{n}"))];
        for i in 0..calls {
            let path = format!("{{\"path\": \"{n}-{i}.rs\"}}");
            blocks.push(call(i + 1, &format!("toolu_{n}_{i}"), &[&path]));
        }
        whole(blocks, "tool_use")
    };
    let done = || whole(vec![text(0, &["Done."])], "end_turn");
    let server = server(vec![
        step(1, 1),
        step(2, 30),
        step(3, 2),
        done(),
        step(5, 1),
        done(),
    ])
    .await;
    let engine = engine(open(&server, "claude-opus-5-5").llm);
    turn(&engine, "Read everything.").await;
    turn(&engine, "And again.").await;

    let mut bodies = bodies(&server).await;
    assert_eq!(bodies.len(), 6);
    let marks: Vec<_> = bodies.iter_mut().map(breakpoints).collect();
    for (n, marks) in marks.iter().enumerate() {
        assert!(marks.len() <= 4, "request {n}: {marks:?}");
        assert!(marks.contains(&(-1, 0)), "request {n}: {marks:?}");
        assert!(marks.iter().any(|(message, _)| *message >= 0), "{marks:?}");
    }
    for n in 1..bodies.len() {
        let written = *marks[n - 1].last().unwrap();
        assert!(
            marks[n].contains(&written),
            "request {n} looks for {written:?} at {:?}",
            marks[n]
        );
        assert_eq!(
            prefix(&bodies[n], written),
            prefix(&bodies[n - 1], written),
            "request {n} begins as the one before"
        );
    }
}

#[tokio::test]
async fn a_passing_message_is_never_cached() {
    let server = server(vec![whole(vec![text(0, &["Yes."])], "end_turn")]).await;
    let opened = open(&server, "claude-opus-5-5");
    let request = request(vec![user("Hi."), user("The time is 12:00.")]);
    let request = extra(
        request,
        protocore::contracts::turn_context::VOLATILE_SUFFIX_MESSAGES_EXTRA_KEY,
        json!(1),
    );
    reply(&opened, request).await;
    let content = &bodies(&server).await[0]["messages"][0]["content"];
    assert!(content[0].get("cache_control").is_some());
    assert!(content[1].get("cache_control").is_none());
}

#[tokio::test]
async fn a_request_the_provider_did_not_take_is_sent_again() {
    let overloaded = json!({"type": "error",
        "error": {"type": "overloaded_error", "message": "Overloaded"}});
    let limited = json!({"type": "error",
        "error": {"type": "rate_limit_error", "message": "Too many tokens"}});
    let server = server(vec![
        error(529, overloaded.clone()),
        error(429, limited).insert_header("retry-after", "0"),
        // Accepted and dropped before the first word.
        sse(&[start(json!({"input_tokens": 1})), overloaded]),
        whole(vec![text(0, &["At last."])], "end_turn"),
    ])
    .await;
    let heard = Heard::default();
    let opened = catalogue("anthropic", &server.uri(), json!({}))
        .open_with("anthropic/claude-opus-5-5", "s", heard.callbacks())
        .unwrap();

    let (deltas, error) = stream(&opened, request(vec![user("Hi.")])).await;

    assert!(error.is_none(), "{error:?}");
    assert_eq!(joined(&deltas, Kind::Text), "At last.");
    let retries = heard.retries.lock().unwrap();
    let told: Vec<_> = retries
        .iter()
        .map(|retry| (retry.attempt, retry.max, retry.problem.reason))
        .collect();
    assert_eq!(
        told,
        [
            (1, 4, Reason::Overloaded),
            (2, 4, Reason::RateLimited),
            (3, 4, Reason::Overloaded),
        ]
    );
    assert!(heard.failures.lock().unwrap().is_empty());
}

#[tokio::test]
async fn failures_have_the_reasons_of_the_protocol() {
    let body = |kind: &str, message: &str| {
        json!({"type": "error",
        "error": {"type": kind, "message": message}})
    };
    let cases = [
        (
            401,
            body("authentication_error", "invalid x-api-key"),
            Reason::Unauthorized,
        ),
        (
            400,
            body(
                "invalid_request_error",
                "prompt is too long: 1000001 tokens > 1000000 maximum",
            ),
            Reason::ContextTooLong,
        ),
        (
            404,
            body("not_found_error", "model: claude-opus-5-5"),
            Reason::UnknownModel,
        ),
        (
            400,
            body(
                "invalid_request_error",
                "messages.1.content: Field required",
            ),
            Reason::Invalid,
        ),
    ];
    for (status, body, reason) in cases {
        let server = server(vec![error(status, body)]).await;
        let heard = Heard::default();
        let opened = catalogue("anthropic", &server.uri(), json!({}))
            .open_with("anthropic/claude-opus-5-5", "s", heard.callbacks())
            .unwrap();
        let (_, error) = stream(&opened, request(vec![user("Hi.")])).await;
        assert!(error.is_some());
        assert_eq!(heard.failures.lock().unwrap()[0].reason, reason, "{status}");
        assert_eq!(bodies(&server).await.len(), 1, "{status} is final");
    }
}

#[tokio::test]
async fn a_limit_that_lasts_longer_than_patience_is_told_at_once() {
    let limited = json!({"type": "error",
        "error": {"type": "rate_limit_error", "message": "Too many requests"}});
    let server = server(vec![
        error(429, limited).insert_header("retry-after", "3600"),
    ])
    .await;
    let heard = Heard::default();
    let opened = catalogue("anthropic", &server.uri(), json!({}))
        .open_with("anthropic/claude-opus-5-5", "s", heard.callbacks())
        .unwrap();
    let (_, error) = stream(&opened, request(vec![user("Hi.")])).await;
    assert!(!llm_error_of(&error.unwrap()).unwrap().retryable);
    let failures = heard.failures.lock().unwrap();
    assert_eq!(failures[0].reason, Reason::RateLimited);
    assert_eq!(failures[0].retry_after, Some(Duration::from_secs(3_600)));
}

#[tokio::test]
async fn a_reply_cut_midway_is_said_to_be_cut() {
    let mut events = vec![start(json!({"input_tokens": 10}))];
    events.extend(text(0, &["Half of a"]).into_iter().take(2));
    let server = server(vec![sse(&events)]).await;
    let heard = Heard::default();
    let opened = catalogue("anthropic", &server.uri(), json!({}))
        .open_with("anthropic/claude-opus-5-5", "s", heard.callbacks())
        .unwrap();
    let (deltas, error) = stream(&opened, request(vec![user("Hi.")])).await;
    assert_eq!(kinds(&deltas), [Kind::Text]);
    let error = error.expect("the cut is an error");
    assert!(
        llm_error_of(&error).unwrap().retryable,
        "the loop may go on"
    );
    assert_eq!(
        bodies(&server).await.len(),
        1,
        "not sent again behind its back"
    );
    assert!(heard.retries.lock().unwrap().is_empty());
    assert_eq!(
        heard.failures.lock().unwrap()[0].reason,
        Reason::Unreachable
    );
}

#[tokio::test]
async fn a_call_cut_by_the_output_limit_is_not_taken_for_a_whole_one() {
    let mut cut = call(0, "toolu_1", &["{\"path\": \"a"]);
    cut.truncate(2);
    let server = server(vec![whole(vec![cut], "max_tokens")]).await;
    let opened = open(&server, "claude-opus-5-5");
    let (deltas, error) = stream(&opened, request(vec![user("Hi.")])).await;
    assert!(error.is_none(), "{error:?}");
    assert_eq!(
        deltas.last().unwrap().finish_reason,
        Some(FinishReason::Length)
    );
    let stop = deltas.iter().find(|d| d.kind == Kind::ToolUseStop).unwrap();
    assert!(stop.truncated_by_output_cap && stop.args_partial_truncated);
}

#[tokio::test]
async fn a_refusal_is_told_with_its_reason() {
    let refusal = json!({"type": "message_delta", "delta": {"stop_reason": "refusal",
        "stop_details": {"type": "refusal", "category": "cyber", "explanation": "Not this."}},
        "usage": {"output_tokens": 0}});
    let events = [
        start(json!({"input_tokens": 1})),
        refusal,
        json!({"type": "message_stop"}),
    ];
    let server = server(vec![sse(&events)]).await;
    let opened = open(&server, "claude-opus-5-5");
    let (_, error) = stream(&opened, request(vec![user("Hi.")])).await;
    let error = error.unwrap();
    let error = llm_error_of(&error).unwrap();
    assert!(!error.retryable);
    assert!(error.message.contains("Not this."), "{}", error.message);
}

#[tokio::test]
async fn a_wait_for_the_next_attempt_ends_when_the_run_is_stopped() {
    let overloaded = json!({"type": "error",
        "error": {"type": "overloaded_error", "message": "Overloaded"}});
    let server = server(vec![error(529, overloaded)]).await;
    let waits = std::sync::Arc::new(tokio::sync::Notify::new());
    let waiting = std::sync::Arc::clone(&waits);
    let opened = catalogue("anthropic", &server.uri(), json!({}))
        .with_retries(Retries {
            first_wait: Duration::from_secs(3_600),
            longest_wait: Duration::from_secs(3_600),
            ..QUICK
        })
        .open_with(
            "anthropic/claude-opus-5-5",
            "s",
            Callbacks {
                on_retry: Some(std::sync::Arc::new(move |_| waiting.notify_one())),
                ..Callbacks::default()
            },
        )
        .unwrap();
    let cx = witness();
    let request = request(vec![user("Hi.")]);
    let mut stream = opened.llm.stream_with_tools(&cx, request).await.unwrap();
    let read = async {
        // Signs of life come before the end.
        while let Ok(Ok(Some(_))) = cancellable_task(cx.cancel(), stream.next(&cx)).await {}
    };
    let stop = async {
        waits.notified().await;
        cx.cancel().request();
    };
    let both = async { tokio::join!(read, stop) };
    let ended = tokio::time::timeout(Duration::from_secs(20), both).await;
    assert!(ended.is_ok(), "the wait went on");
}

#[tokio::test]
async fn a_refresh_is_the_same_prompt_with_no_answer_asked_for() {
    let usage = json!({"input_tokens": 3, "cache_read_input_tokens": 40_000,
        "cache_creation_input_tokens": 0, "output_tokens": 0});
    let refreshed = json!({"id": "msg_2", "type": "message", "role": "assistant", "content": [],
        "model": "claude-sonnet-5-5", "stop_reason": "max_tokens", "usage": usage});
    let server = server(vec![
        whole(vec![call(0, "toolu_1", &["{\"path\": \"a\"}"])], "tool_use"),
        ResponseTemplate::new(200).set_body_json(refreshed),
        error(
            529,
            json!({"error": {"type": "overloaded_error", "message": "Overloaded"}}),
        ),
    ])
    .await;
    let heard = Heard::default();
    let opened = catalogue("anthropic", &server.uri(), json!({}))
        .open_with(
            "anthropic/claude-sonnet-5-5",
            "session-1",
            heard.callbacks(),
        )
        .unwrap();
    let cache = opened.cache.as_ref().expect("Anthropic's cache is kept");
    assert_eq!(cache.lifetime(), Duration::from_secs(300));

    let mut asked = request(vec![system("Be brief."), user("Read it.")]);
    asked.tools = vec![read_tool()];
    let asked = extra(asked, "reasoning_effort", json!("low"));
    reply(&opened, asked.clone()).await;
    let used = cache.refresh(asked.clone()).await.unwrap();
    assert_eq!((used.input, used.output), (3, 0));
    assert_eq!((used.cache_read, used.cache_write), (40_000, 0));

    let failed = cache.refresh(asked).await.unwrap_err();
    assert_eq!(failed.reason, Reason::Overloaded);

    // Sent once each, and the marks, the thinking and the effort are those of the first one.
    let mut bodies = bodies(&server).await;
    assert_eq!(bodies.len(), 3);
    let first = bodies.remove(0);
    assert!(first["messages"].to_string().contains("cache_control"));
    for mut again in bodies {
        assert_eq!(again["max_tokens"], 0);
        assert_eq!(again["stream"], false);
        again["max_tokens"] = first["max_tokens"].clone();
        again["stream"] = json!(true);
        assert_eq!(again, first);
    }
    let sent = server.received_requests().await.unwrap();
    assert_eq!(
        sent[1].headers["anthropic-beta"],
        sent[0].headers["anthropic-beta"]
    );
    // What is not the conversation's is told by the answer alone.
    assert_eq!(heard.usage.lock().unwrap().len(), 1);
    assert!(heard.retries.lock().unwrap().is_empty());
    assert!(heard.failures.lock().unwrap().is_empty());
}

#[tokio::test]
async fn what_cannot_be_refreshed_is_not_sent() {
    let server = server(vec![]).await;
    // A thinking budget is part of an output there would be none of.
    let named = json!({"models": ["claude-haiku-4-5"]});
    let catalogue = catalogue("anthropic", &server.uri(), named);
    let opened = catalogue.open("anthropic/claude-haiku-4-5", "session-1");
    let opened = opened.unwrap();
    let cache = opened.cache.unwrap();
    let asked = request(vec![user("Hi.")]);
    assert!(cache.refresh(asked).await.is_err());
    assert!(bodies(&server).await.is_empty());

    // Nobody said of these that a read keeps their cache, or how long.
    for (provider, model) in [
        ("openrouter", "anthropic/claude-sonnet-5.5"),
        ("openai", "gpt-6.3-astra"),
        ("deepseek", "deepseek-v4-pro"),
    ] {
        let catalogue = support::catalogue(provider, &server.uri(), json!({}));
        let opened = catalogue.open(&format!("{provider}/{model}"), "session-1");
        assert!(opened.unwrap().cache.is_none(), "{provider}");
    }
}
