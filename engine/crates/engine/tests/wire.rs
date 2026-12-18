//! The same promises where they cost money: in the bytes a provider gets.

mod common;

use std::collections::{HashMap, VecDeque};
use std::sync::Mutex;

use common::Client;
use serde_json::{Value, json};
use wiremock::matchers::{header, method};
use wiremock::{Mock, MockServer, Request, Respond, ResponseTemplate};

struct Script(Mutex<VecDeque<ResponseTemplate>>);

impl Respond for Script {
    fn respond(&self, _: &Request) -> ResponseTemplate {
        let next = self.0.lock().unwrap().pop_front();
        next.unwrap_or_else(|| ResponseTemplate::new(418).set_body_string("the script is over"))
    }
}

/// A Messages API that answers one request after another.
struct Api {
    runtime: tokio::runtime::Runtime,
    server: MockServer,
}

impl Api {
    fn start(replies: Vec<ResponseTemplate>) -> Self {
        let runtime = tokio::runtime::Runtime::new().unwrap();
        let server = runtime.block_on(async {
            let server = MockServer::start().await;
            let script = Script(Mutex::new(replies.into()));
            Mock::given(method("POST"))
                .respond_with(script)
                .mount(&server)
                .await;
            server
        });
        Self { runtime, server }
    }

    fn client(&self, dir: &std::path::Path) -> Client {
        let config = json!({
            "model": "anthropic/claude-opus-5-5",
            "providers": {"anthropic": {"base_url": self.server.uri()}, "broken": {"wire": "telex"}},
        });
        Client::start_real(dir, &config, &json!({"anthropic": "key-1"}))
    }

    fn bodies(&self) -> Vec<Value> {
        let requests = self
            .runtime
            .block_on(self.server.received_requests())
            .unwrap();
        let posts = requests
            .iter()
            .filter(|request| request.method.as_str() == "POST");
        posts.map(|request| request.body_json().unwrap()).collect()
    }
}

fn reply(thought: &str, text: &str, calls: &[(&str, &str, Value)]) -> ResponseTemplate {
    let mut events = vec![json!({"type": "message_start", "message": {
        "id": "msg_1", "type": "message", "role": "assistant", "content": [],
        "model": "claude-opus-5-5", "stop_reason": null,
        "usage": {"input_tokens": 100, "output_tokens": 1, "cache_read_input_tokens": 3_000,
            "cache_creation_input_tokens": 1_000,
            "cache_creation": {"ephemeral_5m_input_tokens": 0, "ephemeral_1h_input_tokens": 1_000}},
    }})];
    let mut index = 0;
    let mut block = |empty: Value, deltas: Vec<Value>| {
        events.push(json!({"type": "content_block_start", "index": index, "content_block": empty}));
        for delta in deltas {
            events.push(json!({"type": "content_block_delta", "index": index, "delta": delta}));
        }
        events.push(json!({"type": "content_block_stop", "index": index}));
        index += 1;
    };
    if !thought.is_empty() {
        block(
            json!({"type": "thinking", "thinking": "", "signature": ""}),
            vec![
                json!({"type": "thinking_delta", "thinking": thought}),
                json!({"type": "signature_delta", "signature": format!("signed {thought}")}),
            ],
        );
    }
    if !text.is_empty() {
        block(
            json!({"type": "text", "text": ""}),
            vec![json!({"type": "text_delta", "text": text})],
        );
    }
    for (id, name, input) in calls {
        block(
            json!({"type": "tool_use", "id": id, "name": name, "input": {}}),
            vec![json!({"type": "input_json_delta", "partial_json": input.to_string()})],
        );
    }
    let reason = if calls.is_empty() {
        "end_turn"
    } else {
        "tool_use"
    };
    events.push(
        json!({"type": "message_delta", "delta": {"stop_reason": reason},
        "usage": {"output_tokens": 200}}),
    );
    events.push(json!({"type": "message_stop"}));
    let mut body = String::new();
    for event in events {
        body.push_str(&format!(
            "event: {}\ndata: {event}\n\n",
            event["type"].as_str().unwrap()
        ));
    }
    ResponseTemplate::new(200).set_body_raw(body, "text/event-stream")
}

/// What the cache goes by, in the order of the prompt. The marks that say how far to cache move
/// with the conversation and are no part of it.
fn prompt(body: &Value) -> Vec<String> {
    fn unmarked(value: &Value) -> Value {
        match value {
            Value::Object(map) => map
                .iter()
                .filter(|(key, _)| *key != "cache_control")
                .map(|(key, value)| (key.clone(), unmarked(value)))
                .collect(),
            Value::Array(items) => items.iter().map(unmarked).collect(),
            other => other.clone(),
        }
    }
    let mut parts = vec![
        format!(
            "{} {} {}",
            body["model"], body["thinking"], body["output_config"]
        ),
        unmarked(&body["tools"]).to_string(),
        unmarked(&body["system"]).to_string(),
    ];
    for message in body["messages"].as_array().unwrap() {
        let role = message["role"].as_str().unwrap();
        match &message["content"] {
            Value::Array(blocks) => {
                parts.extend(
                    blocks
                        .iter()
                        .map(|block| format!("{role}: {}", unmarked(block))),
                );
            }
            text => parts.push(format!("{role}: {}", json!({"type": "text", "text": text}))),
        }
    }
    parts
}

#[test]
fn the_bytes_on_the_wire_only_grow() {
    let read = |id: &'static str, path: &str| (id, "Read", json!({"path": path}));
    let task = json!({"description": "look", "prompt": "HELPER look at c"});
    let api = Api::start(vec![
        reply("first", "Reading.", &[read("t1", "a"), read("t2", "b")]),
        ResponseTemplate::new(529).set_body_json(json!({"type": "error",
            "error": {"type": "overloaded_error", "message": "Overloaded"}})),
        reply("then", "", &[("t3", "Task", task)]),
        reply("helping", "", &[read("t4", "c")]),
        reply("", "c is fine", &[]),
        reply("last", "All fine.", &[]),
        reply("", "an aside", &[]),
        reply("more", "Still fine.", &[]),
        reply("", "SUMMARY of it", &[]),
        reply("", "Going on.", &[]),
    ]);
    let dir = tempfile::tempdir().unwrap();
    let mut client = api.client(dir.path());
    client.answer = false;
    let opened = client.open(json!({"headless": true}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    let notice = opened["history"][0].clone();
    assert!(
        notice["payload"]["text"]
            .as_str()
            .unwrap()
            .contains("providers.broken"),
        "{opened}"
    );

    client.send(&id, "Look at everything");
    for _ in 0..2 {
        let call = client.until(|m| m["method"] == "tool.call");
        client.send(&id, "Mind the edge cases");
        client.ask(
            "session.set_guard",
            json!({"session_id": id, "guard": "plan"}),
        );
        client.reply(
            &call,
            json!({"content": [{"type": "text", "text": "read"}], "is_error": false}),
        );
    }
    client.answer = true;
    let ended = client.event("turn.ended");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    assert_eq!(client.event("retry")["reason"], "overloaded");
    client.ask("btw.ask", json!({"session_id": id, "text": "And?"}));
    assert_eq!(client.turn(&id, "Sure?")["outcome"], "completed");
    client.ask("session.compact", json!({"session_id": id}));
    client.until(|m| m["params"]["payload"]["state"] == "finished");
    assert_eq!(client.turn(&id, "Go on")["outcome"], "completed");

    let bodies = api.bodies();
    assert_eq!(bodies.len(), 10);
    let mut last: HashMap<bool, Vec<String>> = HashMap::new();
    for (index, body) in bodies.iter().enumerate().take(9) {
        let parts = prompt(body);
        let helper = body["messages"][0].to_string().contains("HELPER");
        if let Some(before) = last.get(&helper) {
            for (at, part) in before.iter().enumerate() {
                assert_eq!(
                    parts.get(at),
                    Some(part),
                    "part {at} of request {index} changed"
                );
            }
        }
        let aside = body["messages"].to_string().contains("And?");
        if !aside {
            last.insert(helper, parts);
        }
    }
    // What the model thought goes back to it signed, as long as the conversation lasts.
    assert!(bodies[8]["messages"].to_string().contains("signed first"));
    let after = bodies[9]["messages"].to_string();
    assert!(
        after.contains("SUMMARY of it") && !after.contains("signed first"),
        "{after}"
    );

    let events = client.events();
    let misses = events
        .iter()
        .filter(|(kind, p)| kind == "usage.changed" && !p["cache_miss"].is_null());
    let misses: Vec<&Value> = misses
        .map(|(_, payload)| &payload["cache_miss"]["cause"])
        .collect();
    assert_eq!(misses, [&json!("compaction")]);

    // The cache written for an hour has its own price.
    let usage = client.ask("session.usage", json!({"session_id": id}));
    assert_eq!(usage["requests"], 9);
    let models = client.ask("models.list", json!({}));
    let models = models["models"].as_array().unwrap().clone();
    let model = models
        .iter()
        .find(|model| model["id"] == "anthropic/claude-opus-5-5")
        .unwrap();
    let price = |name: &str| model["price"][name].as_f64().unwrap();
    let one = 100.0 * price("input")
        + 200.0 * price("output")
        + 3_000.0 * price("cache_read")
        + 1_000.0 * price("cache_write_long");
    let cost = usage["cost_usd"].as_f64().unwrap();
    assert!((cost - 9.0 * one / 1e6).abs() < 1e-9, "{cost} {one}");
}

#[test]
fn a_refused_key_is_told_and_not_tried_again() {
    let refused = ResponseTemplate::new(401).set_body_json(json!({"type": "error",
        "error": {"type": "authentication_error", "message": "invalid x-api-key"}}));
    let api = Api::start(vec![refused]);
    let dir = tempfile::tempdir().unwrap();
    let mut client = api.client(dir.path());
    let opened = client.open(json!({"headless": true}));
    let ended = client.turn(opened["session"]["id"].as_str().unwrap(), "Hello");
    assert_eq!(ended["outcome"], "failed");
    assert_eq!(ended["error"]["reason"], "unauthorized");
    assert_eq!(ended["error"]["provider"], "anthropic");
    assert_eq!(api.bodies().len(), 1);
}

#[test]
fn pictures_reach_the_model_from_the_person_and_from_tools() {
    let api = Api::start(vec![
        reply("", "", &[("t1", "Read", json!({"path": "a.png"}))]),
        reply("", "A cat and a dog.", &[]),
    ]);
    let dir = tempfile::tempdir().unwrap();
    let mut client = api.client(dir.path());
    client.answer = false;
    let opened = client.open(json!({"headless": true}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    client.ask(
        "turn.send",
        json!({"session_id": id, "text": "Compare", "client_id": "c",
        "mode": "auto", "images": [{"mime": "image/png", "data_b64": "Y2F0", "name": "cat.png"}]}),
    );
    assert_eq!(
        client.event("user.message")["images"],
        json!([{"mime": "image/png", "name": "cat.png"}])
    );
    let call = client.until(|m| m["method"] == "tool.call");
    client.reply(&call, json!({"is_error": false, "content": [
        {"type": "text", "text": "a picture"}, {"type": "image", "mime": "image/png", "data_b64": "ZG9n"}]}));
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    let sent = api.bodies()[1]["messages"].to_string();
    assert!(sent.contains("Y2F0") && sent.contains("ZG9n"), "{sent}");
}

/// The screen of the settings asks an engine of its own, without a conversation.
#[test]
fn the_search_services_are_listed_and_tried_without_a_session() {
    let dir = tempfile::tempdir().unwrap();
    let runtime = tokio::runtime::Runtime::new().unwrap();
    let hit = json!({"results": [{"title": "T", "url": "https://a.example/x", "text": "x"}]});
    let server = runtime.block_on(async {
        let server = MockServer::start().await;
        Mock::given(header("x-api-key", "good"))
            .respond_with(ResponseTemplate::new(200).set_body_json(hit))
            .mount(&server)
            .await;
        server
    });
    let config = json!({"components": {"websearch": {"off": ["keenable"],
        "addresses": {"exa": server.uri()}}}});
    let mut client = Client::start_with(dir.path(), &mut json!({"replies": {}}), config);
    let services = client.ask("web.services", json!({}))["services"].take();
    let (first, second) = (&services[0], &services[1]);
    assert_eq!(
        (&first["id"], &second["id"]),
        (&json!("model"), &json!("keenable"))
    );
    assert_eq!(
        (&second["ready"], &second["on"]),
        (&json!(true), &json!(false))
    );
    let search = |more: Value| {
        let mut asked = json!({"query": "rust"});
        asked
            .as_object_mut()
            .unwrap()
            .extend(more.as_object().unwrap().clone());
        asked
    };
    let nothing = client.try_ask("web.search", search(json!({}))).unwrap_err();
    assert!(
        nothing["message"]
            .as_str()
            .unwrap()
            .contains("no web search"),
        "{nothing}"
    );
    let bad = search(json!({"service": "exa", "key": "bad"}));
    assert!(client.try_ask("web.search", bad).is_err());
    let good = search(json!({"service": "exa", "key": "good"}));
    assert_eq!(client.ask("web.search", good)["results"][0]["title"], "T");
    // A key that was kept counts at once and comes before what needed nothing.
    client.ask(
        "credentials.set",
        json!({"provider": "search:exa", "key": "good"}),
    );
    let services = client.ask("web.services", json!({}))["services"].take();
    assert_eq!(
        (&services[0]["id"], &services[0]["from"]),
        (&json!("exa"), &json!("stored"))
    );
    let answered = client.ask("web.search", search(json!({})));
    assert_eq!(
        (&answered["id"], &answered["passed"]),
        (&json!("exa"), &json!([]))
    );
}
