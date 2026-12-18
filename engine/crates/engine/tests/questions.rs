//! Questions the agent leaves for the person, and works on.

mod common;

use serde_json::{Value, json};

use common::Client;

fn call(name: &str, arguments: Value) -> Value {
    json!({"name": "CallTool", "input": {"name": name, "arguments": arguments}})
}

fn ask(question: &str) -> Value {
    call(
        "SideQuestion",
        json!({"question": question, "why": "I take the first.", "options": ["--here", "--cwd"]}),
    )
}

fn last(client: &Client) -> String {
    let request = client.requests("main").pop().unwrap();
    request["messages"]
        .as_array()
        .unwrap()
        .last()
        .unwrap()
        .to_string()
}

fn open(client: &mut Client, more: Value) -> (String, Value) {
    let opened = client.open(more);
    (opened["session"]["id"].as_str().unwrap().to_owned(), opened)
}

fn ids(questions: &Value) -> Vec<&str> {
    let items = questions.as_array().unwrap().iter();
    items.map(|it| it["id"].as_str().unwrap()).collect()
}

#[test]
fn a_question_waits_while_the_work_goes_on_and_its_answer_begins_a_turn() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [
        {"tools": [ask("Which name reads better?"), ask("May the old script go?")]},
        {"text": "Done, with --here.", "expect": "Left for the person as [q2]"},
        {"text": "Renamed.", "expect": "Which name reads better?\\nAnswer: --cwd: as git does"},
        {"tools": [call("DropSideQuestion", json!({"ids": ["q2"], "reason": "found it"}))]},
        {"text": "Settled.", "expect": "taken back: [q2]"},
    ]}});
    let mut client = Client::start(dir.path(), script);
    let (id, opened) = open(&mut client, json!({}));
    assert_eq!(opened["questions"], json!([]));
    assert_eq!(client.turn(&id, "Add a flag")["outcome"], "completed");
    let first = client.requests("main").remove(0)["messages"].to_string();
    assert!(first.contains(
        "- SideQuestion(question, why?, options?): Leave the person a question that can wait"
    ));

    client.event("questions.changed");
    assert_eq!(
        ids(&client.event("questions.changed")["items"]),
        ["q1", "q2"]
    );
    let answers = json!([{"id": "q1", "selected": ["--cwd"], "text": "as git does"}]);
    let left = client.ask(
        "questions.answer",
        json!({"session_id": id, "answers": answers}),
    );
    assert_eq!(ids(&left["questions"]), ["q2"]);
    let shown = client.event("questions.answered");
    assert_eq!(shown["answers"][0]["answer"], "--cwd: as git does");
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    let again = json!({"session_id": id, "answers": [{"id": "q1", "text": "no"}]});
    assert!(client.try_ask("questions.answer", again).is_err());

    assert_eq!(client.turn(&id, "And the script?")["outcome"], "completed");
    client.ask("session.close", json!({"session_id": id}));
    let (_, opened) = open(&mut client, json!({"resume": id}));
    assert_eq!(opened["questions"], json!([]));
    let history = opened["history"].as_array().unwrap();
    assert!(history.iter().any(|it| it["kind"] == "questions.answered"));
    common::check(&client);
}

#[test]
fn an_answer_is_read_at_the_next_request_of_a_running_turn() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [
        {"tools": [ask("Which name?")]},
        {"tools": [{"name": "Read", "input": {"path": "slow"}}]},
        {"text": "With it.", "expect": "They leave it to you"},
    ]}});
    let mut client = Client::start(dir.path(), script);
    client.answer = false;
    let (id, _) = open(&mut client, json!({}));
    client.send(&id, "Go");
    let slow = client.until(|m| m["method"] == "tool.call");
    let answers = json!({"session_id": id, "answers": [{"id": "q1", "decide": true}]});
    client.ask("questions.answer", answers);
    client.reply(&slow, json!({"content": [{"type": "text", "text": "x"}]}));
    let ended = client.event("turn.ended");
    assert_eq!(
        (&ended["outcome"], &ended["usage"]["steps"]),
        (&json!("completed"), &json!(3))
    );
}

#[test]
fn questions_outlive_the_program_and_a_stopped_turn_takes_its_own_along() {
    let dir = tempfile::tempdir().unwrap();
    let script = || {
        json!({"replies": {"main": [
            {"tools": [ask("Old?")]}, {"text": "Done."},
            {"tools": [ask("New?")]}, {"tools": [{"name": "Read", "input": {"path": "slow"}}]},
            {"text": "Yes."},
        ]}})
    };
    let mut client = Client::start(dir.path(), script());
    let (id, _) = open(&mut client, json!({}));
    client.turn(&id, "Go");
    client.answer = false;
    client.send(&id, "More");
    client.until(|m| m["method"] == "tool.call");
    client.ask("turn.interrupt", json!({"session_id": id}));
    assert_eq!(client.event("turn.ended")["outcome"], "interrupted");
    assert_eq!(ids(&client.event("questions.changed")["items"]), ["q1"]);
    client.turn(&id, "Why?");
    assert!(
        last(&client).contains("were taken back: [q2]"),
        "{}",
        last(&client)
    );
    client.end();

    let script = json!({"replies": {"main": [{"text": "Hm.", "expect": "still wait for the person's answer:\\n[q1] Old?"}, {"text": "Good."}]}});
    let mut client = Client::start(dir.path(), script);
    let (id, opened) = open(&mut client, json!({"resume": id}));
    assert_eq!(opened["questions"][0]["why"], "I take the first.");
    assert_eq!(client.turn(&id, "Hello")["outcome"], "completed");
    // Put aside, it is no reason for a turn; the agent hears of it with the next message.
    let aside = json!({"session_id": id, "answers": [{"id": "q1", "dismiss": true}]});
    assert_eq!(
        client.ask("questions.answer", aside)["questions"],
        json!([])
    );
    client.turn(&id, "Go on");
    assert!(last(&client).contains("They put it aside"));
    let begun = client
        .events()
        .iter()
        .filter(|(kind, _)| kind == "turn.started")
        .count();
    assert_eq!(begun, 2);
}

#[test]
fn a_run_without_a_person_and_a_helper_have_nobody_to_ask() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {
        "main": [{"text": "Alone."}, {"tools": [{"name": "Task", "input": {"description": "d", "prompt": "p"}}]}, {"text": "So."}],
        "task": [{"tools": [ask("Which?")]}, {"text": "None.", "expect": "There is no such tool"}],
    }});
    let mut client = Client::start(dir.path(), script);
    let (id, _) = open(&mut client, json!({"headless": true}));
    client.turn(&id, "Hi");
    assert!(
        !client.requests("main")[0]["messages"]
            .as_array()
            .unwrap()
            .last()
            .unwrap()
            .to_string()
            .contains("SideQuestion")
    );
    let (id, _) = open(&mut client, json!({}));
    assert_eq!(client.turn(&id, "Hi")["outcome"], "completed");
    assert_eq!(client.requests("task").len(), 2);
    assert!(
        client.requests("task")[1]["messages"]
            .to_string()
            .contains("no such tool")
    );
}
