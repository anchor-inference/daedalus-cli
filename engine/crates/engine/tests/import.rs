//! Conversations of other programs, brought over in the neutral form the client gives them.

mod common;

use common::Client;
use serde_json::{Value, json};

const PICTURE: &str = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

fn asked(client: &Client, mark: &str, messages: &[Value]) -> Value {
    let path = client.dir.join("messages.jsonl");
    let lines: Vec<String> = messages.iter().map(Value::to_string).collect();
    std::fs::write(&path, lines.join("\n")).unwrap();
    json!({
        "cwd": "/work/project", "branch": "main", "title": "Sums", "created_at": 1_700_000_000_000_i64,
        "updated_at": 1_700_000_500_000_i64, "model": "claude_scripted-20250101",
        "origin": {"agent": "claude", "name": "Claude Code", "id": "abc", "mark": mark},
        "note": "From Claude Code.", "messages": path,
    })
}

fn bring(client: &mut Client, mark: &str, messages: &[Value]) -> String {
    let asked = asked(client, mark, messages);
    let answer = client.ask("session.import", asked);
    answer["session_id"].as_str().unwrap().to_owned()
}

fn row(client: &mut Client) -> Value {
    let mut listed = client.ask("session.list", json!({}));
    let rows = listed["sessions"].as_array_mut().unwrap();
    assert_eq!(rows.len(), 1, "{rows:?}");
    rows.remove(0)
}

fn resume(client: &mut Client, id: &str) -> Value {
    client.open(json!({"resume": id}))
}

fn sums() -> Vec<Value> {
    vec![
        json!({"role": "user", "at": 1, "text": "What is in sum.go?",
               "images": [{"mime": "image/png", "data_b64": PICTURE, "name": "a.png"}]}),
        json!({"role": "assistant", "at": 2, "text": "Let me look."}),
        json!({"role": "assistant", "at": 3, "text": "", "calls": [
            {"name": "Read", "input": {"path": "sum.go"}, "output": "package sum"},
            {"name": "Bash", "input": {"command": "go test"}},
        ]}),
        json!({"role": "assistant", "at": 4, "text": "A sum."}),
    ]
}

#[test]
fn an_imported_conversation_is_listed_shown_and_gone_on_with() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [{"text": "Yes.", "expect": "took place in Claude Code"}, {"text": "Good."}]}}),
    );
    let id = bring(&mut client, "1", &sums());

    let listed = row(&mut client);
    assert_eq!(listed["id"], id.as_str());
    assert_eq!(listed["title"], "Sums");
    assert_eq!(listed["updated_at"], 1_700_000_500_000_i64);
    assert_eq!(listed["messages"], 1);
    assert_eq!(listed["origin"]["id"], "abc");
    assert_eq!(listed["untouched"], true);

    let opened = resume(&mut client, &id);
    assert_eq!(opened["session"]["model"], "script/claude-scripted");
    let history = opened["history"].as_array().unwrap();
    let kinds: Vec<&str> = history
        .iter()
        .map(|e| e["kind"].as_str().unwrap())
        .collect();
    assert_eq!(
        kinds,
        [
            "user.message",
            "message.done",
            "tool.started",
            "tool.started",
            "tool.finished",
            "tool.finished",
            "message.done",
            "notice"
        ]
    );
    assert_eq!(history[5]["payload"]["is_error"], true);
    assert_eq!(history[7]["payload"]["text"], "From Claude Code.");

    let ended = client.turn(&id, "Is it right?");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    client.turn(&id, "Good");
    let requests = client.requests("main");
    let messages = requests[0]["messages"].as_array().unwrap();
    let roles: Vec<&str> = messages
        .iter()
        .map(|m| m["role"].as_str().unwrap())
        .collect();
    assert_eq!(
        roles,
        [
            "system",
            "user",
            "assistant",
            "tool",
            "tool",
            "assistant",
            "user"
        ]
    );
    assert!(messages[1].to_string().contains(PICTURE));
    // Two pieces of one reply, and the calls it ends with.
    let reply = messages[2].to_string();
    assert!(
        reply.contains("Let me look.") && reply.contains("import_1") && reply.contains("import_2")
    );
    assert!(
        messages[4]
            .to_string()
            .contains("interrupted before it returned")
    );
    // What is said of the import is said once.
    let later = requests[1]["messages"].to_string();
    assert_eq!(later.matches("took place in Claude Code").count(), 1);
    assert_eq!(row(&mut client)["untouched"], Value::Null);
    common::check(&client);
}

#[test]
fn what_other_programs_leave_is_made_into_something_a_provider_takes() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [{"text": "Fine."}]}}),
    );
    let long = "line of output\n".repeat(20_000);
    let id = bring(
        &mut client,
        "1",
        &[
            json!({"role": "assistant", "at": 1, "text": "", "calls": []}),
            json!({"role": "assistant", "at": 1, "text": "Already at work."}),
            json!({"role": "user", "at": 2, "text": "  "}),
            json!({"role": "user", "at": 2, "text": "The old wish"}),
            json!({"role": "assistant", "at": 3, "calls": [
                {"name": "Read", "input": {"path": "old.go"}, "output": "gone with the summary"}]}),
            json!({"role": "summary", "at": 4, "text": "They wished for something."}),
            json!({"role": "user", "at": 5, "text": "Run it"}),
            json!({"role": "assistant", "at": 6, "calls": [
                {"name": "Bash", "input": {"command": "run"}, "output": long,
                 "images": [{"mime": "image/png", "data_b64": "not base64!"}]}]}),
        ],
    );
    let opened = resume(&mut client, &id);
    let shown = opened["history"].to_string();
    assert!(
        shown.contains("gone with the summary"),
        "the screen keeps it"
    );
    assert!(shown.contains("They wished for something."));

    assert_eq!(client.turn(&id, "And now?")["outcome"], "completed");
    let request = client.requests("main").remove(0);
    let messages = request["messages"].as_array().unwrap();
    let text = request["messages"].to_string();
    assert_eq!(messages[1]["role"], "user");
    assert!(!text.contains("gone with the summary"));
    assert!(text.contains("They wished for something."));
    // The person's own words outlive a summary of any program's.
    assert!(text.contains("<said>\\nThe old wish\\n</said>") && text.contains("old.go"));
    assert!(text.len() < 60_000, "{}", text.len());
    let place = text.split("The whole output is in ").nth(1).unwrap();
    let place = place.split("; read").next().unwrap();
    assert_eq!(std::fs::read_to_string(place).unwrap(), long);
}

#[test]
fn a_conversation_too_long_for_the_model_is_summed_up_at_the_first_turn() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": []},
            "models": [{"id": "script/small", "label": "Small", "context_window": 30_000, "max_output_tokens": 2_000}]}),
    );
    let mut messages = Vec::new();
    for n in 0..150 {
        messages.push(json!({"role": "user", "at": n, "text": format!("Question {n}")}));
        messages.push(json!({"role": "assistant", "at": n, "text": "word ".repeat(600)}));
    }
    let id = bring(&mut client, "1", &messages);
    resume(&mut client, &id);
    let ended = client.turn(&id, "Go on");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    // Longer than the window, it is read in pieces before the turn's own request is made.
    let requests = client.requests("").len();
    assert!((2..20).contains(&requests), "{requests}");
    let request = client.requests("main").pop().unwrap()["messages"].to_string();
    assert!(request.contains("replaced by this summary"), "{request}");
    assert!(request.contains("Question 149") && request.len() < 60_000);
}

#[test]
fn a_copy_nobody_went_on_with_takes_what_the_original_gained() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(dir.path(), json!({"replies": {"main": [{"text": "Yes."}]}}));
    let mut messages = sums();
    let id = bring(&mut client, "1", &messages);
    client.ask(
        "session.rename",
        json!({"session_id": id, "title": "My sums"}),
    );

    messages.push(json!({"role": "user", "at": 5, "text": "And the tests?"}));
    let again = |client: &Client, mark: &str| {
        let mut again = asked(client, mark, &messages);
        again["replace"] = json!(id);
        again
    };
    let grown = again(&client, "2");
    assert_eq!(
        client.ask("session.import", grown)["session_id"],
        id.as_str()
    );
    let listed = row(&mut client);
    assert_eq!(listed["messages"], 2);
    assert_eq!(listed["last_prompt"], "And the tests?");
    assert_eq!(listed["title"], "My sums");
    assert_eq!(listed["origin"]["mark"], "2");

    let mut other = again(&client, "3");
    other["origin"]["id"] = json!("another");
    assert_eq!(
        client.try_ask("session.import", other).unwrap_err()["data"]["reason"],
        "invalid"
    );

    resume(&mut client, &id);
    let grown = again(&client, "3");
    assert_eq!(
        client.try_ask("session.import", grown.clone()).unwrap_err()["data"]["reason"],
        "busy"
    );
    client.turn(&id, "Is it right?");
    client.ask("session.close", json!({"session_id": id}));
    let refused = client.try_ask("session.import", grown).unwrap_err();
    assert!(
        refused["message"]
            .as_str()
            .unwrap()
            .contains("went on here"),
        "{refused}"
    );
    assert_eq!(row(&mut client)["messages"], 3);
}

#[test]
fn what_cannot_be_imported_leaves_nothing_behind() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(dir.path(), json!({}));
    let silent = asked(
        &client,
        "1",
        &[json!({"role": "assistant", "at": 1, "text": "Hm."})],
    );
    assert!(client.try_ask("session.import", silent).is_err());
    let odd = asked(&client, "1", &[sums()[0].clone(), json!({"role": "robot"})]);
    assert!(client.try_ask("session.import", odd).is_err());
    let listed = client.ask("session.list", json!({}));
    assert_eq!(listed["sessions"], json!([]));
    let folder = dir.path().join("data/sessions/work-project");
    assert_eq!(std::fs::read_dir(folder).unwrap().count(), 0);
}
