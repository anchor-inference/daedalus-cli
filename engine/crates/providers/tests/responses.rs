//! The Responses API: what is sent, what is made of the reply, and what comes back with the next
//! request.

mod support;

use dae_providers::{Opened, Reason};
use protocore::contracts::llm::{FinishReason, ProviderDeltaKind as Kind};
use serde_json::{Value, json};
use support::*;
use wiremock::{MockServer, ResponseTemplate};

fn open(server: &MockServer, model: &str) -> Opened {
    let catalogue = catalogue("openai", &server.uri(), json!({}));
    let id = format!("openai/{model}");
    catalogue.open(&id, "session-1").expect("the model opens")
}

fn added(index: u64, item: Value) -> Value {
    json!({"type": "response.output_item.added", "output_index": index, "item": item})
}

fn done(index: u64, item: Value) -> Value {
    json!({"type": "response.output_item.done", "output_index": index, "item": item})
}

fn reasoning(index: u64, id: &str, secret: &str) -> Vec<Value> {
    let item = |content: &str, summary: Value| {
        json!({"type": "reasoning", "id": id,
        "encrypted_content": content, "summary": summary})
    };
    let summary = json!([{"type": "summary_text", "text": "**Plan** first"},
                         {"type": "summary_text", "text": "then read"}]);
    vec![
        added(index, item("early", json!([]))),
        json!({"type": "response.reasoning_summary_part.added", "output_index": index, "summary_index": 0}),
        json!({"type": "response.reasoning_summary_text.delta", "output_index": index, "summary_index": 0,
               "delta": "**Plan** first"}),
        json!({"type": "response.reasoning_summary_part.added", "output_index": index, "summary_index": 1}),
        json!({"type": "response.reasoning_summary_text.delta", "output_index": index, "summary_index": 1,
               "delta": "then read"}),
        done(index, item(secret, summary)),
    ]
}

fn message(index: u64, phase: &str, pieces: &[&str]) -> Vec<Value> {
    let item = |text: &str| {
        json!({"type": "message", "id": format!("msg_{index}"), "role": "assistant",
        "phase": phase, "content": [{"type": "output_text", "text": text, "annotations": []}]})
    };
    let mut events = vec![added(index, item(""))];
    events.extend(pieces.iter().map(|piece| {
        json!({"type": "response.output_text.delta", "output_index": index, "content_index": 0,
               "delta": piece})
    }));
    events.push(done(index, item(&pieces.concat())));
    events
}

fn call(index: u64, id: &str, pieces: &[&str]) -> Vec<Value> {
    let item = |arguments: &str| {
        json!({"type": "function_call", "id": format!("fc_{index}"),
        "call_id": id, "name": "Read", "arguments": arguments})
    };
    let mut events = vec![added(index, item(""))];
    events.extend(pieces.iter().map(|piece| {
        json!({"type": "response.function_call_arguments.delta", "output_index": index, "delta": piece})
    }));
    events.push(done(index, item(&pieces.concat())));
    events
}

fn whole(items: Vec<Vec<Value>>) -> ResponseTemplate {
    let mut events = vec![json!({"type": "response.created", "response": {"id": "resp_1"}})];
    events.extend(items.into_iter().flatten());
    events.push(json!({"type": "response.completed", "response": {
        "id": "resp_1", "status": "completed",
        "usage": {
            "input_tokens": 5_000,
            "input_tokens_details": {"cached_tokens": 4_000, "cache_write_tokens": 900},
            "output_tokens": 200,
            "output_tokens_details": {"reasoning_tokens": 150},
            "total_tokens": 5_200,
        },
    }}));
    sse(&events)
}

fn refusal(status: u16, code: &str, message: &str) -> ResponseTemplate {
    let body =
        json!({"error": {"message": message, "type": "invalid_request_error", "code": code}});
    error(status, body)
}

#[tokio::test]
async fn a_reply_is_streamed_and_its_usage_counted() {
    let server = server(vec![whole(vec![
        reasoning(0, "rs_1", "c2VjcmV0"),
        message(1, "commentary", &["Reading ", "both."]),
        call(2, "call_1", &["{\"pa", "th\":\"a.rs\"}"]),
        call(3, "call_2", &["{\"path\":\"b.rs\"}"]),
    ])])
    .await;
    let heard = Heard::default();
    let opened = catalogue("openai", &server.uri(), json!({}))
        .open_with("openai/gpt-6.3-astra", "session-1", heard.callbacks())
        .unwrap();
    let mut request = request(vec![system("Be brief."), user("Read.")]);
    request.tools = vec![read_tool()];
    let (deltas, error) = stream(&opened, request).await;

    assert!(error.is_none(), "{error:?}");
    assert_eq!(
        joined(&deltas, Kind::Thinking),
        "**Plan** first\n\nthen read"
    );
    assert_eq!(joined(&deltas, Kind::Text), "Reading both.");
    let calls: Vec<_> = deltas
        .iter()
        .filter(|delta| delta.kind == Kind::ToolUseStop)
        .map(|delta| delta.tool_input_final.as_ref().unwrap()["path"].clone())
        .collect();
    assert_eq!(calls, ["a.rs", "b.rs"]);
    assert_eq!(
        deltas.last().unwrap().finish_reason,
        Some(FinishReason::ToolUse)
    );
    let usage = heard.usage.lock().unwrap()[0].clone();
    assert_eq!(
        (usage.input, usage.cache_read, usage.cache_write),
        (100, 4_000, 900)
    );
    assert_eq!((usage.output, usage.reasoning), (200, 150));
}

#[tokio::test]
async fn nothing_is_stored_and_the_session_keeps_its_cache() {
    let server = server(vec![whole(vec![message(0, "final_answer", &["Hi."])])]).await;
    let opened = open(&server, "gpt-6.3-astra");
    let mut request = request(vec![system("Be brief."), user("Hi.")]);
    request.tools = vec![read_tool()];
    request.temperature = Some(0.2);
    reply(&opened, extra(request, "reasoning_effort", json!("high"))).await;

    let sent = &server.received_requests().await.unwrap()[0];
    assert_eq!(sent.url.path(), "/responses");
    assert_eq!(sent.headers["authorization"], "Bearer key-1");
    let body: Value = sent.body_json().unwrap();
    assert_eq!(body["store"], false);
    assert_eq!(body["include"], json!(["reasoning.encrypted_content"]));
    assert_eq!(body["prompt_cache_key"], "session-1");
    assert_eq!(body["parallel_tool_calls"], true);
    assert_eq!(
        body["reasoning"],
        json!({"effort": "high", "summary": "auto"})
    );
    assert_eq!(body["max_output_tokens"], 8_000);
    assert!(body.get("temperature").is_none());
    assert!(body.get("previous_response_id").is_none());
    assert_eq!(body["input"][0]["role"], "developer");
    assert_eq!(body["tools"][0]["strict"], false);
    assert_eq!(body["tools"][0]["name"], "Read");
}

/// The next request begins with the one before it and the reply's own items: the encrypted
/// reasoning unchanged, beside the call it led to.
#[tokio::test]
async fn the_loop_sends_back_what_it_was_given() {
    let server = server(vec![
        whole(vec![
            reasoning(0, "rs_1", "Zmlyc3Q="),
            message(1, "commentary", &["One."]),
            call(2, "call_1", &["{\"path\":\"a.rs\"}"]),
            reasoning(3, "rs_2", "c2Vjb25k"),
            call(4, "call_2", &["{\"path\":\"b.rs\"}"]),
        ]),
        whole(vec![message(0, "final_answer", &["Done."])]),
        whole(vec![message(0, "final_answer", &["Again."])]),
    ])
    .await;
    let engine = engine(open(&server, "gpt-6.3-astra").llm);
    turn(&engine, "Read.").await;
    turn(&engine, "And?").await;

    let mut bodies = bodies(&server).await;
    let inputs: Vec<Vec<Value>> = bodies
        .iter_mut()
        .map(|body| {
            for item in body["input"].as_array_mut().unwrap() {
                for key in ["content", "output"] {
                    for part in item[key].as_array_mut().into_iter().flatten() {
                        let part = part.as_object_mut().unwrap();
                        part.remove("prompt_cache_breakpoint");
                    }
                }
                // Indexing by a missing key has put a null there.
                item.as_object_mut().unwrap().retain(|_, v| !v.is_null());
            }
            body["input"].as_array().unwrap().clone()
        })
        .collect();
    let kinds: Vec<&str> = inputs[1]
        .iter()
        .map(|item| item["type"].as_str().unwrap())
        .collect();
    let reply = kinds.iter().position(|kind| *kind == "reasoning").unwrap();
    assert_eq!(
        kinds[reply..reply + 7],
        [
            "reasoning",
            "message",
            "function_call",
            "reasoning",
            "function_call",
            "function_call_output",
            "function_call_output",
        ]
    );
    assert_eq!(inputs[1][reply]["encrypted_content"], "Zmlyc3Q=");
    assert_eq!(inputs[1][reply]["id"], "rs_1");
    assert_eq!(inputs[1][reply + 1]["phase"], "commentary");
    assert!(inputs[1][reply + 2].get("id").is_none());
    assert_eq!(inputs[1][reply + 3]["encrypted_content"], "c2Vjb25k");
    for n in 1..inputs.len() {
        // The loop's passing messages at the end are gone from the next request.
        let same = inputs[n - 1]
            .iter()
            .zip(&inputs[n])
            .take_while(|(before, after)| before == after)
            .count();
        assert!(
            same >= inputs[n - 1].len().saturating_sub(1),
            "request {n} shares {same} of {} items",
            inputs[n - 1].len()
        );
    }
}

#[tokio::test]
async fn an_organisation_that_may_not_see_reasoning_still_gets_its_answer() {
    let unverified = "Your organization must be verified to generate reasoning summaries. \
                      Param: 'reasoning.summary'.";
    let server = server(vec![
        refusal(400, "unsupported_value", unverified),
        whole(vec![message(0, "final_answer", &["Hi."])]),
        whole(vec![message(0, "final_answer", &["Hi again."])]),
    ])
    .await;
    let opened = open(&server, "gpt-6.3-astra");
    for _ in 0..2 {
        reply(&opened, request(vec![user("Hi.")])).await;
    }
    let bodies = bodies(&server).await;
    assert_eq!(bodies.len(), 3, "asked for once, then no more");
    assert_eq!(bodies[0]["reasoning"]["summary"], "auto");
    assert!(bodies[1]["reasoning"].get("summary").is_none());
    assert!(bodies[2]["reasoning"].get("summary").is_none());
}

#[tokio::test]
async fn failures_have_the_reasons_of_the_protocol() {
    let failed = |code: &str| {
        sse(&[
            json!({"type": "response.failed", "response": {"status": "failed",
            "error": {"code": code, "message": "It failed."}}}),
        ])
    };
    let cases = [
        (
            refusal(401, "invalid_api_key", "Incorrect API key provided."),
            Reason::Unauthorized,
        ),
        (
            refusal(
                400,
                "context_length_exceeded",
                "Your input exceeds the context window of this model.",
            ),
            Reason::ContextTooLong,
        ),
        (
            refusal(404, "model_not_found", "The model does not exist."),
            Reason::UnknownModel,
        ),
        (
            refusal(
                429,
                "insufficient_quota",
                "You exceeded your current quota.",
            ),
            Reason::Unauthorized,
        ),
        (failed("invalid_prompt"), Reason::Invalid),
    ];
    for (answer, reason) in cases {
        let server = server(vec![answer]).await;
        let heard = Heard::default();
        let opened = catalogue("openai", &server.uri(), json!({}))
            .open_with("openai/gpt-6.3-astra", "s", heard.callbacks())
            .unwrap();
        let (_, error) = stream(&opened, request(vec![user("Hi.")])).await;
        assert!(error.is_some());
        let problem = heard.failures.lock().unwrap()[0].clone();
        assert_eq!(problem.reason, reason, "{}", problem.message);
        assert_eq!(bodies(&server).await.len(), 1);
    }
}

#[tokio::test]
async fn a_stream_that_ends_without_its_last_event_was_cut() {
    let mut events = message(0, "final_answer", &["Half"]);
    events.truncate(2);
    let server = server(vec![sse(&events)]).await;
    let opened = open(&server, "gpt-6.3-astra");
    let (deltas, error) = stream(&opened, request(vec![user("Hi.")])).await;
    assert_eq!(joined(&deltas, Kind::Text), "Half");
    assert!(error.is_some());
}

#[tokio::test]
async fn a_reply_at_its_limit_says_so() {
    let mut events = message(0, "final_answer", &["Half"]);
    events.push(json!({"type": "response.incomplete", "response": {
        "incomplete_details": {"reason": "max_output_tokens"},
        "usage": {"input_tokens": 1, "output_tokens": 1}}}));
    let server = server(vec![sse(&events)]).await;
    let opened = open(&server, "gpt-6.3-astra");
    let (deltas, error) = stream(&opened, request(vec![user("Hi.")])).await;
    assert!(error.is_none(), "{error:?}");
    assert_eq!(
        deltas.last().unwrap().finish_reason,
        Some(FinishReason::Length)
    );
}
