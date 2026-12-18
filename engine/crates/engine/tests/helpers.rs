//! Agents that are written to again.

mod common;

use serde_json::{Value, json};

use common::{Client, assert_begins_with};

fn start(script: Value) -> (tempfile::TempDir, Client, String) {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(dir.path(), script);
    let opened = client.open(json!({}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    (dir, client, id)
}

fn task(id: &str, more: Value) -> Value {
    let mut input = json!({"description": "Find it", "prompt": "Find the parser"});
    for (key, value) in more.as_object().unwrap() {
        input[key] = value.clone();
    }
    json!({"name": "Task", "id": id, "input": input})
}

fn changed(client: &Client) -> Vec<Value> {
    let events = client.events().into_iter();
    events
        .filter(|(kind, _)| kind == "subagent.changed")
        .map(|(_, payload)| payload)
        .collect()
}

fn results(client: &Client) -> String {
    let request = client.requests("main").pop().unwrap();
    request["messages"].to_string()
}

#[test]
fn an_agent_goes_on_with_all_it_knows() {
    let (_dir, mut client, id) = start(json!({"replies": {
        "main": [{"tools": [task("t1", json!({}))]}, {"text": "There."},
            {"tools": [task("t2", json!({"agent_id": "$agent", "prompt": "And its tests?"}))]},
            {"text": "Both."}],
        "task": [{"tools": [{"name": "Read", "input": {"path": "src"}}]}, {"text": "src/parse.rs:10"},
            {"text": "tests/parse.rs", "expect": "And its tests?"}],
    }}));
    client.turn(&id, "Where is the parser?");
    let agent = changed(&client)[0]["agent_id"].as_str().unwrap().to_owned();
    assert!(results(&client).contains(&format!("src/parse.rs:10\\n\\n(agent_id: {agent})")));
    assert_eq!(client.turn(&id, "And the tests?")["outcome"], "completed");
    let asked = client.requests("task");
    assert_eq!(asked.len(), 3);
    assert_begins_with(&asked[1], &asked[2], "the further message");
    assert!(results(&client).contains("tests/parse.rs"));
    // It is shown under the call that went on with it.
    let last = changed(&client).pop().unwrap();
    assert_eq!(
        (
            &last["id"],
            &last["agent_id"],
            &last["again"],
            &last["state"]
        ),
        (&json!("t2"), &json!(agent), &json!(true), &json!("done"))
    );
    common::check(&client);
}

#[test]
fn a_message_reaches_an_agent_that_still_works() {
    let (_dir, mut client, id) = start(json!({"replies": {
        "main": [{"tools": [task("t1", json!({"background": true}))]}, {"text": "It runs."},
            {"tools": [task("t2", json!({"agent_id": "$agent", "prompt": "Skip the tests"}))]},
            {"text": "Told."}, {"text": "So it is.", "expect": "without the tests"}],
        "task": [{"delay_ms": 300, "tools": [{"name": "Read", "input": {"path": "slow"}}]},
            {"text": "without the tests", "expect": "Skip the tests"}],
    }}));
    client.answer = false;
    client.turn(&id, "Dig");
    let slow = client.until(|m| m["method"] == "tool.call");
    client.turn(&id, "Leave the tests");
    assert!(results(&client).contains("is still working and reads this before its next step"));
    client.reply(&slow, json!({"content": [{"type": "text", "text": "x"}]}));
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    let asked = client.requests("task");
    assert_begins_with(&asked[0], &asked[1], "a message on the way");
    assert!(results(&client).contains("is done. Its report:"));
}

#[test]
fn an_agent_that_was_stopped_can_go_on() {
    let (_dir, mut client, id) = start(json!({"replies": {
        "main": [{"tools": [task("t1", json!({}))]},
            {"tools": [task("t2", json!({"agent_id": "$agent", "prompt": "Go on"}))]}, {"text": "Done."},
            {"tools": [task("t3", json!({"agent_id": "nobody"}))]}, {"text": "No."}],
        "task": [{"tools": [{"name": "Read", "input": {"path": "slow"}}]},
            {"text": "All found."}],
    }}));
    client.answer = false;
    client.send(&id, "Begin");
    client.until(|m| m["method"] == "tool.call");
    client.ask("turn.interrupt", json!({"session_id": id}));
    assert_eq!(client.event("turn.ended")["outcome"], "interrupted");
    client.until(|m| m["params"]["payload"]["state"] == "stopped");
    assert_eq!(client.turn(&id, "Go on")["outcome"], "completed");
    assert!(results(&client).contains("All found."));
    let asked = client.requests("task").pop().unwrap()["messages"].to_string();
    assert!(asked.contains("interrupted before it returned"));
    client.turn(&id, "And the other?");
    assert!(results(&client).contains("there is no agent nobody"));
}

#[test]
fn a_quick_agent_only_reads_and_runs_on_the_small_model() {
    let dir = tempfile::tempdir().unwrap();
    let mut script = json!({"replies": {
        "main": [{"tools": [task("t1", json!({"subagent_type": "quick"}))]}, {"text": "So."}],
        "task": [{"text": "Yes."}],
    }});
    let small = json!({"small_model": "script/gpt-scripted"});
    let mut client = Client::start_with(dir.path(), &mut script, small);
    let opened = client.open(json!({}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    client.turn(&id, "Ask");
    let (main, asked) = (client.requests("main"), client.requests("task"));
    assert_ne!(main[0]["model"], asked[0]["model"]);
    let names: Vec<&str> = asked[0]["tools"]
        .as_array()
        .unwrap()
        .iter()
        .map(|tool| tool["name"].as_str().unwrap())
        .collect();
    assert!(names.contains(&"Read"));
    assert!(
        !names.contains(&"Edit") && !names.contains(&"Bash"),
        "{names:?}"
    );
}
