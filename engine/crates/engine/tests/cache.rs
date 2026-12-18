//! Every request begins with the exact bytes of the one before it. A provider reads such a beginning
//! from its cache; one changed byte in it is paid for with the whole conversation.

mod common;

use common::{Client, assert_begins_with, check, tools};
use serde_json::{Value, json};

fn misses(client: &Client) -> Vec<Value> {
    let usage = client
        .events()
        .into_iter()
        .filter(|(kind, _)| kind == "usage.changed");
    usage
        .map(|(_, payload)| payload["cache_miss"].clone())
        .filter(|miss| !miss.is_null())
        .collect()
}

#[test]
fn nothing_that_happens_in_a_session_changes_what_was_sent() {
    let dir = tempfile::tempdir().unwrap();
    let read = |path: &str| json!({"name": "Read", "input": {"path": path}});
    let script = json!({
        "replies": {
            "main": [
                {"thinking": "a plan", "tools": [{"name": "TodoWrite", "input": {"items": [
                    {"text": "look", "status": "active"}, {"text": "change", "status": "pending"}]}}]},
                {"text": "Reading.", "tools": [read("a"), read("b")]},
                {"text": "Two helpers.", "tools": [
                    {"name": "Task", "input": {"description": "one", "prompt": "look at c"}},
                    {"name": "Task", "input": {"description": "two", "prompt": "look at d"}}]},
                {"tools": [{"name": "Edit", "input": {"path": "a", "old": "x", "new": "y"}}]},
                {"text": "Done at first."},
                {"text": "Done, and nothing can check it."},
                {"tools": [{"name": "CallTool", "input": {"name": "late_search"}}]},
                {"tools": [{"name": "CallTool", "input":
                    {"name": "late_search", "arguments": {"query": "q"}}}]},
                {"text": "Found it."},
            ],
            "task": [
                {"tools": [read("c")]}, {"tools": [read("d")]},
                {"text": "c is fine"}, {"text": "d is fine"},
            ],
            "side": [{"text": "an aside"}],
        },
        "tools": [{"name": "late_search", "description": "Search late.", "output": "a hit",
            "after": 6, "input_schema": {"properties": {"query": {"type": "string"}},
            "required": ["query"]}}],
    });
    let mut client = Client::start(dir.path(), script);
    client.answer = false;
    let id = client.open(json!({}))["session"]["id"]
        .as_str()
        .unwrap()
        .to_owned();
    client.send(&id, "Do the work");

    let first = client.until(|m| m["method"] == "tool.call");
    // While tools run: a message, another guard, a question on the side.
    client.send(&id, "Mind the edge cases");
    client.ask(
        "session.set_guard",
        json!({"session_id": id, "guard": "plan"}),
    );
    let aside = client.ask(
        "btw.ask",
        json!({"session_id": id, "text": "What is this?"}),
    );
    assert_eq!(aside["text"], "an aside");
    client.answer = true;
    let result = json!({"content": [{"type": "text", "text": "a"}], "is_error": false});
    client.reply(&first, result);
    let second = client.until(|m| m["method"] == "tool.call");
    if client.calls.len() == 2 && second["params"]["name"] == "Read" {
        let result = json!({"content": [{"type": "text", "text": "b"}], "is_error": false});
        client.reply(&second, result);
    }
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    client.ask(
        "session.set_guard",
        json!({"session_id": id, "guard": "ask"}),
    );
    assert_eq!(client.turn(&id, "And the rest?")["outcome"], "completed");

    assert!(check(&client) >= 14, "{}", check(&client));
    assert_eq!(misses(&client), Vec::<Value>::new());
    // It all arrived, at the end.
    let last = client.requests("main").pop().unwrap()["messages"].to_string();
    for told in [
        "Mind the edge cases",
        "Plan mode is on",
        "Plan mode is off",
        "late_search",
        "c is fine",
        "d is fine",
        "nothing was run successfully",
        "a hit",
    ] {
        assert!(last.contains(told), "{told} is missing");
    }
    assert!(!last.contains("an aside"));
}

#[test]
fn a_resumed_session_goes_on_with_the_same_bytes() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [
        {"thinking": "hm", "text": "One.", "tools": [{"name": "Read", "input": {"path": "a"}}]},
        {"text": "Two."},
    ]}});
    let mut client = Client::start(dir.path(), script);
    let id = client.open(json!({}))["session"]["id"]
        .as_str()
        .unwrap()
        .to_owned();
    client.turn(&id, "First");
    client.end();

    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [{"text": "Three."}]}}),
    );
    client.open(json!({"resume": id}));
    client.turn(&id, "Second");
    assert_eq!(check(&client), 3);
}

#[test]
fn a_summary_is_asked_for_with_the_bytes_of_the_last_request() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {
        "main": [
            {"text": "Read.", "tools": [{"name": "Read", "input": {"path": "a"}}]},
            // Longer than what is kept word for word of so short a conversation.
            {"text": "Good. ".repeat(100)}, {"text": "Going on."}, {"text": "And on."}],
        "compact": [{"text": "SUMMARY: all is well"}],
    }});
    let mut client = Client::start(dir.path(), script);
    let id = client.open(json!({}))["session"]["id"]
        .as_str()
        .unwrap()
        .to_owned();
    client.turn(&id, "Remember the number 4711");
    client.ask(
        "session.compact",
        json!({"session_id": id, "focus": "the number"}),
    );
    client.until(|m| m["params"]["payload"]["state"] == "finished");
    client.turn(&id, "Go on");
    client.turn(&id, "More");

    let (main, compact) = (client.requests("main"), client.requests("compact"));
    assert_begins_with(&main[1], &compact[0], "the summary's request");
    let asked = compact[0]["messages"]
        .as_array()
        .unwrap()
        .last()
        .unwrap()
        .to_string();
    assert!(asked.contains("the number"), "{asked}");
    let after = main[2]["messages"].to_string();
    assert!(
        after.contains("SUMMARY: all is well") && after.contains("number 4711"),
        "{after}"
    );
    assert!(!after.contains("contents of a"), "{after}");
    assert_begins_with(&main[2], &main[3], "after the summary");
    assert_eq!(
        misses(&client),
        [json!({"part": "message", "index": 0, "cause": "compaction"})]
    );
}

#[test]
fn what_came_before_a_prompt_can_be_summarised_alone() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {
        "main": [
            {"text": "Read.", "tools": [{"name": "Read", "input": {"path": "a"}}]},
            {"text": "Good."}, {"text": "The second answer."}, {"text": "Third."}, {"text": "Fourth."}],
        "compact": [{"text": "SUMMARY: a was read"}],
    }});
    let mut client = Client::start(dir.path(), script);
    let id = client.open(json!({}))["session"]["id"]
        .as_str()
        .unwrap()
        .to_owned();
    for text in ["First", "Second", "Third"] {
        client.turn(&id, text);
    }
    let prompts = client.ask("session.prompts", json!({"session_id": id}))["prompts"].clone();
    let up_to = |at: usize| json!({"session_id": id, "prompt_id": prompts[at]["id"]});
    assert!(client.try_ask("session.compact", up_to(0)).is_err());
    client.ask("session.compact", up_to(1));
    client.until(|m| m["params"]["payload"]["state"] == "finished");
    client.turn(&id, "Go on");

    let (main, compact) = (client.requests("main"), client.requests("compact"));
    assert_begins_with(&main[1], &compact[0], "the summary's request");
    let read = compact[0]["messages"].to_string();
    assert!(!read.contains("The second answer"), "{read}");
    let after = main[4]["messages"].to_string();
    for kept in ["SUMMARY: a was read", "The second answer", "Third."] {
        assert!(after.contains(kept), "{kept} is missing in {after}");
    }
    assert!(!after.contains("contents of a"), "{after}");
    // It is in the summary now.
    let again = client.try_ask("session.compact", up_to(0)).unwrap_err();
    assert_eq!(again["data"]["reason"], "invalid");
    // The session file says the same.
    client.end();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [{"text": "Last."}]}}),
    );
    client.open(json!({"resume": id}));
    client.turn(&id, "And now?");
    assert_begins_with(&main[4], &client.requests("main")[5], "taken up again");
}

/// The target is ten to twelve thousand tokens for the first request with about thirteen tools. The
/// client brings some eight tools and the extensions two or three; this is what is left for the rest.
#[test]
fn the_beginning_of_every_conversation_is_small() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [{"text": "Hello."}]}}),
    );
    let opened = client.open(json!({"tools": []}));
    client.turn(opened["session"]["id"].as_str().unwrap(), "Hello");
    let request = client.requests("main").remove(0);
    let names: Vec<&str> = request["tools"]
        .as_array()
        .unwrap()
        .iter()
        .map(|t| t["name"].as_str().unwrap())
        .collect();
    let tools = request["tools"].to_string().len() / 4;
    let messages = request["messages"].to_string().len() / 4;
    println!("{names:?}: about {tools} tokens; system prompt and first message: about {messages}");
    let own = [
        "AskUser",
        "CallTool",
        "Task",
        "TodoWrite",
        "WebFetch",
        "WebSearch",
    ];
    assert_eq!(names, own);
    assert!(
        // `CallTool` is in every list and takes 130 of them; every tool behind it costs one line.
        tools < 1_700,
        "the engine's tools take about {tools} tokens"
    );
    assert!(
        messages < 2_000,
        "the system prompt takes about {messages} tokens"
    );
}

#[test]
fn the_clients_tools_outside_the_list_come_and_go_without_touching_it() {
    let dir = tempfile::tempdir().unwrap();
    let call = |name: &str| {
        json!({"tools": [{"name": "CallTool", "input":
        {"name": name, "arguments": {"path": "x"}}}]})
    };
    let script = json!({"replies": {"main": [
        call("Verify"), {"text": "Checked."}, call("Browse"), {"text": "Seen."}, call("Verify"), {"text": "Gone."},
    ]}});
    let aside = |name: &str, about: &str| {
        json!({"name": name, "description": about, "deferred": true,
            "input_schema": {"properties": {"path": {"type": "string"}}}})
    };
    let mut tools = tools();
    let offered = tools.as_array_mut().unwrap();
    offered.push(aside("Verify", "Check a claim.\nAt length."));
    let mut client = Client::start(dir.path(), script);
    let opened = client.open(json!({"tools": tools}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    client.turn(&id, "Check it");
    let first = client.requests("main")[0].clone();
    let names: Vec<&str> = first["tools"]
        .as_array()
        .unwrap()
        .iter()
        .filter_map(|tool| tool["name"].as_str())
        .collect();
    assert!(
        names.contains(&"CallTool") && !names.contains(&"Verify"),
        "{names:?}"
    );
    let told = first["messages"].to_string();
    assert!(
        told.contains("- Verify(path?): Check a claim.") && !told.contains("At length."),
        "{told}"
    );
    assert_eq!(client.calls[0]["params"]["name"], "Verify");

    // One was installed and the other switched off.
    let now = json!([aside("Browse", "Open a page.")]);
    client.ask("session.set_tools", json!({"session_id": id, "tools": now}));
    client.turn(&id, "Look at it");
    assert_eq!(client.calls[1]["params"]["name"], "Browse");
    client.turn(&id, "And again");
    assert_eq!(client.calls.len(), 2);
    let last = client.requests("main").pop().unwrap()["messages"].to_string();
    assert!(last.contains("There is no such tool"), "{last}");
    assert!(check(&client) >= 6);
    assert_eq!(misses(&client), Vec::<Value>::new());
}
