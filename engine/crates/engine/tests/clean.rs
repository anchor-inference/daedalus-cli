//! What the client keeps secret does not reach a model through the engine's own tools and hooks, and
//! what its components say stands at the end of the system prompt.
#![cfg(unix)]

mod common;

use common::Client;
use serde_json::json;

#[test]
fn results_of_the_engines_tools_and_hooks_are_cleaned() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({
        "replies": {"main": [
            {"tools": [{"name": "CallTool", "input": {"name": "Peek", "arguments": {}}}]},
            {"text": "Seen."},
        ]},
        "tools": [{"name": "Peek", "description": "Look.", "input_schema": {}, "output": "it is hunter2"}],
    });
    let mut client = Client::start(dir.path(), script);
    client.allow = true;
    let said = dir.path().join("said");
    std::fs::write(&said, "the password is hunter2").unwrap();
    let hook =
        json!([{"hooks": [{"type": "command", "command": format!("cat {}", said.display())}]}]);
    let settings = json!({"hooks": {"UserPromptSubmit": hook}});
    let opened = client.open(json!({"clean": true, "settings": settings}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    client.turn(&id, "Look");
    let requests = client.requests("main");
    let last = requests.last().unwrap()["messages"].to_string();
    assert!(last.contains("it is «»"), "{last}");
    assert!(last.contains("the password is «»"), "{last}");
    let shown = client.seen.iter().filter(|seen| seen["method"] == "event");
    for event in shown {
        assert!(!event.to_string().contains("hunter2"), "{event}");
    }
    for file in walk(&dir.path().join("data")) {
        let text = std::fs::read_to_string(&file).unwrap_or_default();
        assert!(!text.contains("hunter2"), "{}", file.display());
    }
}

fn walk(dir: &std::path::Path) -> Vec<std::path::PathBuf> {
    let mut found = Vec::new();
    for entry in std::fs::read_dir(dir).unwrap().flatten() {
        match entry.path() {
            path if path.is_dir() => found.extend(walk(&path)),
            path => found.push(path),
        }
    }
    assert!(!found.is_empty());
    found
}

#[test]
fn notes_stand_at_the_end_of_the_prompt_and_can_be_changed() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [{"text": "One."}, {"text": "Two."}]}});
    let mut client = Client::start(dir.path(), script);
    let opened = client.open(json!({"append_system_prompt": "Be kind."}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    let mut set = |text: &str| {
        client.ask("session.set_notes", json!({"session_id": id, "text": text}));
        client.turn(&id, "Go on");
        let context = client.ask("session.context", json!({"session_id": id}));
        let request = client.requests("main").pop().unwrap();
        (request["messages"][0].to_string(), context.to_string())
    };
    let (system, context) = set("# Memory\nThe person likes tabs.");
    assert!(system.contains("Be kind.") && system.contains("The person likes tabs."));
    assert!(context.contains("Memory and notes"), "{context}");
    let (system, context) = set("");
    assert!(!system.contains("The person likes tabs."), "{system}");
    assert!(!context.contains("Memory and notes"), "{context}");
}
