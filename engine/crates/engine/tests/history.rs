//! Looking into past conversations.

mod common;

use serde_json::{Value, json};

use common::Client;

fn call(name: &str, arguments: Value) -> Value {
    json!({"tools": [{"name": "CallTool", "input": {"name": name, "arguments": arguments}}]})
}

fn answers(client: &Client) -> Vec<String> {
    let request = client.requests("main").pop().unwrap();
    let messages = request["messages"].as_array().unwrap().iter();
    messages
        .filter(|message| message["role"] == "tool")
        .flat_map(|message| message["content_blocks"].as_array().unwrap().clone())
        .map(|block| block["content"].as_str().unwrap().to_owned())
        .collect()
}

fn open(client: &mut Client, more: Value) -> String {
    let opened = client.open(more);
    opened["session"]["id"].as_str().unwrap().to_owned()
}

#[test]
fn a_past_conversation_is_found_by_its_words_and_read() {
    let dir = tempfile::tempdir().unwrap();
    let key = "sk-abcdefghijklmnopqrstuvwxyz";
    let script = json!({"replies": {"main": [
        {"tools": [{"name": "Read", "input": {"path": "retry-policy.md"}}]},
        {"text": format!("Решили: повторять три раза. The key was {key}.")},
        {"text": "Something about colours."},
    ]}});
    let mut client = Client::start(dir.path(), script);
    let first = open(&mut client, json!({"cwd": "/work/api"}));
    client.turn(&first, "Сколько раз повторять запрос?");
    let second = open(&mut client, json!({"cwd": "/work/site"}));
    client.turn(&second, "Which colours?");
    client.end();

    let script = json!({"replies": {"main": [
        call("HistorySearch", json!({"query": "ПОВТОРЯТЬ \"три раза\""})),
        call("HistorySearch", json!({"query": "abcdefghijklmnopqrstuvwxyz"})),
        call("HistorySearch", json!({"query": "retry-policy", "folder": "/work/site"})),
        call("HistorySearch", json!({"query": "colours", "after": "2999-01-01"})),
        call("HistorySearch", json!({})),
        call("HistoryRead", json!({"session_id": first, "from": 2, "count": 2})),
        call("HistoryRead", json!({"session_id": "nobody"})),
        {"text": "Three times."},
    ]}});
    let mut client = Client::start(dir.path(), script);
    // A run without a person may look back as well.
    let id = open(&mut client, json!({"headless": true, "cwd": "/work/api"}));
    assert_eq!(
        client.turn(&id, "How often did we retry?")["outcome"],
        "completed"
    );
    let told = answers(&client);
    assert!(
        told[0].contains(&first) && told[0].contains("in /work/api"),
        "{}",
        told[0]
    );
    assert!(
        told[0].contains("- [1] person: Сколько раз повторять запрос?"),
        "{}",
        told[0]
    );
    assert!(
        told[0].contains("- [4] agent: Решили: повторять три раза."),
        "{}",
        told[0]
    );
    assert!(!told[0].contains(key) && !told[0].contains(&second));
    // Neither a key nor whether it was one.
    for nothing in &told[1..4] {
        assert!(
            nothing.starts_with("No past conversation fits"),
            "{nothing}"
        );
    }
    let (latest, earlier) = (told[4].find(&second), told[4].find(&first));
    assert!(latest.unwrap() < earlier.unwrap(), "{}", told[4]);
    assert!(
        !told[4].contains(&id),
        "its own conversation is not a past one"
    );
    assert!(
        told[5].contains("[2] tool:\nRead\npath: retry-policy.md"),
        "{}",
        told[5]
    );
    assert!(
        told[5].contains("[3] tool:\ncontents of retry-policy.md"),
        "{}",
        told[5]
    );
    assert!(
        told[5].ends_with("Messages 2 to 3 of 4. Go on with from=4."),
        "{}",
        told[5]
    );
    assert!(told[6].contains("there is no session nobody"));

    let found = client.ask(
        "session.search",
        json!({"query": "retry-policy", "cwd": "/work"}),
    );
    let found = &found["sessions"];
    assert_eq!(
        (found.as_array().unwrap().len(), &found[0]["id"]),
        (1, &json!(first))
    );
    assert_eq!(found[0]["pieces"][0]["who"], "tool");
}

#[test]
fn what_a_summary_replaced_can_still_be_read() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {
        "main": [{"text": "The port is 4711. ".repeat(40)}, {"text": "Hm."},
            call("HistorySearch", json!({"query": "port", "session_id": "this"})),
            call("HistoryRead", json!({"from": 2, "count": 1})), {"text": "4711."}],
        "compact": [{"text": "A port was chosen."}],
    }});
    let mut client = Client::start(dir.path(), script);
    let id = open(&mut client, json!({}));
    client.turn(&id, "Choose a number");
    client.turn(&id, "Good");
    client.ask("session.compact", json!({"session_id": id}));
    client.until(|m| m["params"]["payload"]["state"] == "finished");
    client.turn(&id, "Which was it?");
    let told = answers(&client);
    assert!(
        told[0].contains("- [2] agent: The port is 4711."),
        "{}",
        told[0]
    );
    assert!(
        told[1].contains("[2] agent:\nThe port is 4711."),
        "{}",
        told[1]
    );
}

#[test]
fn what_was_taken_back_is_not_found() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [{"text": "Yes."}, {"text": "Purple it is."}, {"text": "Green."}]}});
    let mut client = Client::start(dir.path(), script);
    let id = open(&mut client, json!({}));
    client.turn(&id, "Hello");
    client.turn(&id, "Make it purple");
    let prompts = client.ask("session.prompts", json!({"session_id": id}));
    let second = prompts["prompts"][1]["id"].clone();
    client.ask(
        "session.rewind",
        json!({"session_id": id, "prompt_id": second}),
    );
    client.turn(&id, "Make it green");
    let mut count = |query: &str| {
        let found = client.ask("session.search", json!({"query": query}));
        found["sessions"].as_array().unwrap().len()
    };
    assert_eq!((count("purple"), count("green")), (0, 1));
}

#[test]
fn a_value_the_client_keeps_secret_today_does_not_come_back() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [{"text": "The router says hunter2."}]}});
    let mut client = Client::start(dir.path(), script);
    let first = open(&mut client, json!({}));
    client.turn(&first, "Look at the router");
    client.end();

    let script = json!({"replies": {"main": [
        call("HistorySearch", json!({"query": "router says"})),
        call("HistoryRead", json!({"session_id": first})),
        {"text": "Found."},
    ]}});
    let mut client = Client::start(dir.path(), script);
    let id = open(&mut client, json!({"clean": true}));
    client.turn(&id, "What did the router say?");
    for answer in answers(&client) {
        assert!(answer.contains("router says «»"), "{answer}");
    }
}
