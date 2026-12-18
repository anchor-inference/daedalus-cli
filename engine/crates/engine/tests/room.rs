//! Conversations that outgrow their model's window.

mod common;

use common::Client;
use serde_json::{Value, json};

fn small_model() -> Value {
    json!([{"id": "script/small", "label": "Small", "context_window": 40_000,
        "max_output_tokens": 4_000, "price": null}])
}

fn read(path: &str, words: u32) -> Value {
    json!({"tools": [{"name": "Read", "input": {"path": path, "limit": words}}]})
}

fn run(script: Value) -> (tempfile::TempDir, Client, String) {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(dir.path(), script);
    let opened = client.open(json!({}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    (dir, client, id)
}

fn states(client: &Client) -> Vec<Value> {
    let events = client
        .events()
        .into_iter()
        .filter(|(kind, _)| kind == "compaction");
    events
        .map(|(_, payload)| payload["state"].clone())
        .collect()
}

#[test]
fn a_full_window_is_summarised_in_the_middle_of_a_turn() {
    // Two results of some twelve thousand tokens each: too few to put out, too many to keep.
    let (_dir, mut client, id) = run(json!({"models": small_model(), "replies": {
        "main": [read("a", 10_000), read("b", 10_000), {"text": "Both read."}],
        "compact": [{"text": "a and b were read"}],
    }}));
    let ended = client.turn(&id, "Read a and b, and mind the 80 columns");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    assert_eq!(states(&client), ["started", "finished"]);
    let last = client.requests("main").pop().unwrap()["messages"].to_string();
    assert!(
        last.contains("a and b were read") && last.contains("80 columns"),
        "{last}"
    );
    assert!(last.len() < 20_000, "{}", last.len());
    let context = client.ask("session.context", json!({"session_id": id}));
    assert!(
        context["used"].as_i64() < context["compact_at"].as_i64(),
        "{context}"
    );
    assert!(
        !context.to_string().contains("MCP"),
        "no servers are set up"
    );
}

#[test]
fn a_request_refused_as_too_long_is_summarised_and_made_again() {
    let full = json!({"reason": "context_overflow", "message": "too long"});
    let (_dir, mut client, id) = run(json!({"replies": {
        "main": [read("a", 1), {"error": full}, {"text": "Better."}, {"error": full}, {"error": full}],
        "compact": [{"text": "a was read"}, {"text": "again"}],
    }}));
    assert_eq!(client.turn(&id, "Begin")["outcome"], "completed");
    assert_eq!(states(&client), ["started", "finished"]);
    let ended = client.turn(&id, "Once more");
    assert_eq!(ended["error"]["reason"], "context_too_long", "{ended}");
}

#[test]
fn a_summary_that_cannot_be_had_at_once_is_made_in_pieces() {
    let full = json!({"reason": "context_overflow", "message": "too long"});
    let (_dir, mut client, id) = run(json!({"replies": {
        "main": [read("a", 1), {"error": full}, {"text": "Better."}],
        "compact": [{"error": full}],
    }}));
    let ended = client.turn(&id, "Begin");
    assert_eq!(
        ended["outcome"],
        "completed",
        "{ended} {:?}",
        states(&client)
    );
}

#[test]
fn old_results_go_out_together_before_anything_is_summarised() {
    let mut main: Vec<Value> = (0..20).map(|n| read(&format!("file-{n}"), 1_200)).collect();
    main.push(json!({"text": "All read."}));
    let (dir, mut client, id) = run(json!({"models": small_model(), "replies": {"main": main}}));
    let ended = client.turn(&id, "Read them all");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    assert_eq!(states(&client), Vec::<Value>::new());
    let misses: Vec<Value> = client
        .events()
        .into_iter()
        .filter(|(kind, p)| kind == "usage.changed" && !p["cache_miss"].is_null())
        .map(|(_, p)| p["cache_miss"]["cause"].clone())
        .collect();
    assert!(!misses.is_empty() && misses.len() <= 3, "{misses:?}");
    assert!(misses.iter().all(|cause| cause == "eviction"), "{misses:?}");
    let last = client.requests("main").pop().unwrap()["messages"].to_string();
    assert!(last.contains("old result was removed") && last.contains("contents of file-19"));

    // The person still sees all of it, also when the session is taken up again.
    client.end();
    let mut client = Client::start(dir.path(), json!({"models": small_model(), "replies": {}}));
    let opened = client.open(json!({"resume": id}));
    assert!(
        opened["history"]
            .to_string()
            .contains("contents of file-0 line")
    );
}

#[test]
fn a_result_of_any_size_is_cut_and_kept_in_a_file() {
    let long = "x".repeat(60_000);
    let (_dir, mut client, id) = run(json!({
        "tools": [{"name": "dump", "description": "Much.", "output": format!("BEGIN{long}END")}],
        "replies": {"main": [
            {"tools": [{"name": "CallTool", "input": {"name": "dump", "arguments": {}}}]}, {"text": "Ok."}]},
    }));
    client.send(&id, "Dump");
    let finished = client.event("tool.finished");
    assert_eq!(finished["name"], "dump");
    let output = finished["output"].as_str().unwrap();
    assert!(output.len() < 41_000 && output.starts_with("BEGIN") && output.ends_with("END"));
    let path = output
        .split("is in ")
        .nth(1)
        .unwrap()
        .split("; read")
        .next()
        .unwrap();
    assert_eq!(std::fs::read_to_string(path).unwrap().len(), 60_008);
    client.event("turn.ended");
}

#[test]
fn the_person_says_when_a_conversation_is_summed_up() {
    let (dir, mut client, id) = run(json!({"replies": {"main": [{"text": "Hi."}]}}));
    let context = client.ask("session.context", json!({"session_id": id}));
    let window = context["window"].as_i64().unwrap();
    let usual = context["compact_at"].clone();
    let mut set = |compaction: Value| {
        let asked = json!({"session_id": id, "compaction": compaction});
        client.try_ask("session.set_compaction", asked)
    };
    assert_eq!(
        set(json!({"at": 0.5})).unwrap()["compact_at"],
        json!(window / 2)
    );
    assert_eq!(set(json!({"at": 60_000})).unwrap()["compact_at"], 60_000);
    // More than the model has is what the model has.
    assert_eq!(set(json!({"at": 9_000_000})).unwrap()["compact_at"], usual);
    assert_eq!(
        set(json!({"auto": false})).unwrap()["compact_at"],
        json!(window)
    );
    assert!(set(json!({"at": 100})).is_err());
    assert_eq!(set(Value::Null).unwrap()["compact_at"], usual);
    set(json!({"at": 60_000})).unwrap();

    client.turn(&id, "Hi");
    client.end();
    let mut client = Client::start(dir.path(), json!({"replies": {}}));
    client.open(json!({"resume": id}));
    let context = client.ask("session.context", json!({"session_id": id}));
    assert_eq!(context["compact_at"], 60_000);
}
