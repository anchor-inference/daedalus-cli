//! Whole turns, over the real protocol, with models from a script.

mod common;

use common::Client;
use serde_json::json;

fn kinds(client: &Client) -> Vec<String> {
    client.events().into_iter().map(|(kind, _)| kind).collect()
}

#[test]
fn a_turn_calls_the_clients_tools_and_answers() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [
        {"thinking": "look first", "text": "Let me look.", "tools": [
            {"name": "Read", "input": {"path": "a.rs", "limit": "2"}},
            {"name": "Read", "input": {"path": "b.rs"}},
        ]},
        {"text": "Both are fine.", "expect": "contents of b.rs"},
    ]}});
    let mut client = Client::start(dir.path(), script);
    let opened = client.open(json!({}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    assert_eq!(opened["history"], json!([]));

    let ended = client.turn(&id, "Are the files fine?");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    assert_eq!(ended["usage"]["steps"], 2);
    assert_eq!(ended["usage"]["requests"], 2);
    // The number came as text and was put right.
    assert_eq!(
        client.calls[0]["params"]["input"],
        json!({"path": "a.rs", "limit": 2})
    );

    let shown: Vec<String> = kinds(&client)
        .into_iter()
        .filter(|kind| kind != "message.delta" && kind != "usage.changed")
        .collect();
    assert_eq!(
        shown,
        [
            "turn.started",
            "session.updated",
            "user.message",
            "message.done",
            "message.done",
            "tool.started",
            "tool.started",
            "tool.finished",
            "tool.finished",
            "message.done",
            "turn.ended",
        ]
    );
    client.end();
}
