//! While a tool runs for minutes, the conversation stays in the provider's cache, and only then.
//!
//! The script's cache lives for as long as a test says, so nothing here waits for minutes.

mod common;

use std::time::{Duration, Instant};

use common::{Client, assert_begins_with, check};
use serde_json::{Value, json};

/// What the model `script/claude-scripted` costs, in dollars for a token.
const INPUT: f64 = 3e-6;
const OUTPUT: f64 = 15e-6;
const READ: f64 = 0.3e-6;
const WRITE: f64 = 3.75e-6;

fn usage(input: i64, read: i64, written: i64) -> Value {
    json!({"input_tokens": input + read + written, "output_tokens": 10,
        "cache_read_input_tokens": read, "cache_creation_input_tokens": written})
}

/// A conversation of `cached` tokens whose model calls a tool and then is done.
fn script(lifetime_ms: u64, cached: i64) -> Value {
    json!({
        "cache_lifetime_ms": lifetime_ms,
        "replies": {"main": [
            {"tools": [{"name": "Read", "input": {"path": "a"}}], "usage": usage(100, 0, cached)},
            {"text": "Done.", "usage": usage(100, cached, 50)},
        ]},
    })
}

/// A session whose tool has been called and is not answered yet.
fn waiting(dir: &std::path::Path, mut script: Value, open: Value) -> (Client, String, Value) {
    let mut client = Client::start_with(dir, &mut script, json!({}));
    client.answer = false;
    let opened = client.open(open);
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    client.send(&id, "Build it");
    let call = client.until(|m| m["method"] == "tool.call");
    (client, id, call)
}

fn answer(client: &mut Client, call: &Value) {
    let result = json!({"content": [{"type": "text", "text": "built"}], "is_error": false});
    client.reply(call, result);
}

/// How many refreshes were sent. A line of the record may be half written, so it is not parsed.
fn refreshes(client: &Client) -> usize {
    let text = std::fs::read_to_string(client.dir.join("requests.jsonl")).unwrap_or_default();
    text.matches(r#""purpose":"refresh""#).count()
}

fn until_refreshed(client: &Client, times: usize) {
    let end = Instant::now() + Duration::from_secs(20);
    while refreshes(client) < times {
        assert!(Instant::now() < end, "{} refreshes", refreshes(client));
        std::thread::sleep(Duration::from_millis(5));
    }
}

fn pause(ms: u64) {
    std::thread::sleep(Duration::from_millis(ms));
}

fn close_to(usage: &Value, cost: f64) {
    let told = usage["cost_usd"].as_f64().unwrap();
    assert!((told - cost).abs() < 1e-9, "{told} instead of {cost}");
}

const FIRST: f64 = 100.0 * INPUT + 10.0 * OUTPUT + 40_000.0 * WRITE;
const SECOND: f64 = 100.0 * INPUT + 10.0 * OUTPUT + 40_000.0 * READ + 50.0 * WRITE;
const REFRESH: f64 = 100.0 * INPUT + 40_000.0 * READ;

#[test]
fn the_last_request_is_repeated_before_its_entry_ends() {
    let dir = tempfile::tempdir().unwrap();
    let mut script = script(3_000, 40_000);
    let refreshed = json!({"usage": usage(100, 40_000, 0)});
    script["replies"]["refresh"] = json!([refreshed, refreshed]);
    let sent = Instant::now();
    let (mut client, id, call) = waiting(dir.path(), script, json!({"headless": true}));
    until_refreshed(&client, 1);
    assert!(sent.elapsed() > Duration::from_millis(2_400));
    let first = Instant::now();
    until_refreshed(&client, 2);
    assert!(
        first.elapsed() < Duration::from_millis(2_900),
        "it was late"
    );
    pause(100);
    answer(&mut client, &call);
    let ended = client.event("turn.ended");
    assert_eq!(ended["outcome"], "completed", "{ended}");

    let (main, refresh) = (client.requests("main"), client.requests("refresh"));
    assert_eq!(main.len(), 2);
    for again in &refresh {
        assert_begins_with(&main[0], again, "a refresh");
        assert_begins_with(again, &main[0], "a refresh");
        assert_eq!(again["extra"], main[0]["extra"]);
    }
    // The conversation knows nothing of it…
    assert_eq!(check(&client), 4);
    assert_eq!(ended["usage"]["steps"], 2);
    assert_eq!(ended["usage"]["requests"], 2);
    let events = client.events();
    assert!(
        events
            .iter()
            .all(|(kind, payload)| kind != "usage.changed" || payload["cache_miss"].is_null())
    );
    // …but whoever pays does.
    assert_eq!(ended["usage"]["cache_read"], 3 * 40_000);
    close_to(&ended["usage"], FIRST + SECOND + 2.0 * REFRESH);
    client.end();
    let mut client = Client::start(dir.path(), json!({}));
    client.open(json!({"resume": id}));
    let usage = client.ask("session.usage", json!({"session_id": id}));
    assert_eq!(usage["requests"], 2);
    close_to(&usage, FIRST + SECOND + 2.0 * REFRESH);
}

#[test]
fn a_tool_outside_the_list_keeps_the_cache_as_well() {
    let dir = tempfile::tempdir().unwrap();
    let mut script = script(1_000, 40_000);
    script["replies"]["main"][0]["tools"] = json!([{"name": "CallTool", "input": {
        "name": "WaitFor", "arguments": {"file": "/tmp/built"}}}]);
    let mut tools = common::tools();
    tools.as_array_mut().unwrap().push(json!({
        "name": "WaitFor", "description": "Wait for one thing.", "deferred": true,
        "input_schema": {"type": "object", "properties": {"file": {"type": "string"}}}}));
    let (mut client, _id, call) = waiting(dir.path(), script, json!({"tools": tools}));
    assert_eq!(call["params"]["name"], "WaitFor");
    until_refreshed(&client, 1);
    answer(&mut client, &call);
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
}

#[test]
fn nothing_is_refreshed_that_is_not_worth_it() {
    let no_cache = |mut script: Value| {
        script.as_object_mut().unwrap().remove("cache_lifetime_ms");
        script
    };
    let no_price = |mut script: Value| {
        script["models"] = json!([{"id": "script/free", "label": "Free",
            "context_window": 200_000, "max_output_tokens": 8_000}]);
        script
    };
    let cases = [
        ("a small conversation", script(300, 3_000), json!({})),
        ("no such cache", no_cache(script(300, 40_000)), json!({})),
        ("no known price", no_price(script(300, 40_000)), json!({})),
        (
            "the money is needed for the answer",
            script(300, 40_000),
            json!({"headless": true, "max_cost_usd": 2.0 * FIRST + REFRESH / 2.0}),
        ),
        ("a short command", script(60_000, 40_000), json!({})),
    ];
    for (what, script, open) in cases {
        let dir = tempfile::tempdir().unwrap();
        let (mut client, _, call) = waiting(dir.path(), script, open);
        pause(1_000);
        answer(&mut client, &call);
        assert_eq!(client.event("turn.ended")["outcome"], "completed", "{what}");
        assert_eq!(refreshes(&client), 0, "{what}");
    }
}

#[test]
fn another_model_needs_no_cache_of_this_one() {
    let dir = tempfile::tempdir().unwrap();
    let (mut client, id, call) = waiting(dir.path(), script(1_000, 40_000), json!({}));
    let other = json!({"session_id": id, "model": "script/gpt-scripted"});
    client.ask("session.set_model", other);
    pause(1_500);
    answer(&mut client, &call);
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    assert_eq!(refreshes(&client), 0);
}

#[test]
fn an_idle_session_costs_nothing() {
    let dir = tempfile::tempdir().unwrap();
    let mut script = script(300, 40_000);
    script["replies"]["main"] = json!([{"text": "Done.", "usage": usage(100, 0, 40_000)}]);
    let mut client = Client::start(dir.path(), script);
    let opened = client.open(json!({}));
    client.turn(opened["session"]["id"].as_str().unwrap(), "Hello");
    pause(1_000);
    assert_eq!(refreshes(&client), 0);
}

#[test]
fn a_command_that_hangs_stops_being_paid_for() {
    let dir = tempfile::tempdir().unwrap();
    // To write an entry costs a little less than three reads more than to read it. The script's own
    // count of a refresh is far lower than that, as that of a server may be.
    let mut script = script(300, 400_000);
    script["models"] = json!([{"id": "script/claude-scripted", "label": "Scripted",
        "context_window": 1_000_000, "max_output_tokens": 8_000,
        "price": {"input": 0.0, "output": 0.0, "cache_read": 1.0, "cache_write": 4.0}}]);
    let (mut client, _, call) = waiting(dir.path(), script, json!({}));
    until_refreshed(&client, 2);
    pause(1_200);
    assert_eq!(refreshes(&client), 2);
    answer(&mut client, &call);
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
}

#[test]
fn it_stops_with_the_wait() {
    for interrupted in [false, true] {
        let dir = tempfile::tempdir().unwrap();
        let mut script = script(1_000, 40_000);
        // The next reply takes longer than an entry lives, and it is no wait for a tool. An
        // interruption comes while the refresh is still on its way.
        script["replies"]["main"][1]["delay_ms"] = json!(2_500);
        let delay = if interrupted { 60_000 } else { 0 };
        let refreshed = json!({"delay_ms": delay, "usage": usage(100, 40_000, 0)});
        script["replies"]["refresh"] = json!([refreshed]);
        let (mut client, id, call) = waiting(dir.path(), script, json!({}));
        until_refreshed(&client, 1);
        let stopped = Instant::now();
        if interrupted {
            client.ask("turn.interrupt", json!({"session_id": id}));
        } else {
            answer(&mut client, &call);
        }
        let ended = client.event("turn.ended");
        if interrupted {
            assert_eq!(ended["outcome"], "interrupted");
            assert!(stopped.elapsed() < Duration::from_secs(1));
            pause(1_500);
        } else {
            assert_eq!(ended["outcome"], "completed");
        }
        assert_eq!(refreshes(&client), 1);
        // The provider had the interrupted one too, so it is taken for paid.
        let usage = client.ask("session.usage", json!({"session_id": id}));
        let answered = if interrupted { 0.0 } else { SECOND };
        close_to(&usage, FIRST + REFRESH + answered);
    }
}

#[test]
fn a_refresh_that_fails_is_nobodys_business() {
    for (reply, cost) in [
        (
            json!({"error": {"reason": "overloaded", "message": "Overloaded"}}),
            0.0,
        ),
        (json!({"delay_ms": 60_000}), REFRESH),
    ] {
        let dir = tempfile::tempdir().unwrap();
        let mut script = script(500, 40_000);
        script["replies"]["refresh"] = json!([reply]);
        let (mut client, id, call) = waiting(dir.path(), script, json!({}));
        until_refreshed(&client, 1);
        pause(1_000);
        // One that takes too long is given up while the tool still runs.
        let usage = client.ask("session.usage", json!({"session_id": id}));
        close_to(&usage, FIRST + cost);
        answer(&mut client, &call);
        let ended = client.event("turn.ended");
        assert_eq!(ended["outcome"], "completed", "{ended}");
        // The entry is gone: another one would only write it again.
        assert_eq!(refreshes(&client), 1);
        close_to(&ended["usage"], FIRST + SECOND + cost);
        let kinds: Vec<String> = client.events().into_iter().map(|(kind, _)| kind).collect();
        for told in ["retry", "notice"] {
            assert!(!kinds.iter().any(|kind| kind == told), "{kinds:?}");
        }
    }
}

#[test]
fn a_wait_for_a_helper_is_a_wait() {
    for background in [false, true] {
        let dir = tempfile::tempdir().unwrap();
        let task = json!({"description": "look", "prompt": "look at a", "background": background});
        let mut main = vec![
            json!({"tools": [{"name": "Task", "input": task}], "usage": usage(100, 0, 40_000)}),
        ];
        if background {
            // Nothing else to do: the turn only waits for the report.
            main.push(json!({"text": "Waiting.", "usage": usage(100, 40_000, 50)}));
        }
        main.push(json!({"text": "Done."}));
        let script = json!({
            "cache_lifetime_ms": 1_000,
            "replies": {"main": main, "task": [
                {"tools": [{"name": "Read", "input": {"path": "a"}}], "usage": usage(100, 0, 30_000)},
                {"text": "It is fine."},
            ]},
        });
        let (mut client, id, call) = waiting(dir.path(), script, json!({"headless": true}));
        until_refreshed(&client, 2);
        pause(50);
        answer(&mut client, &call);
        assert_eq!(client.event("turn.ended")["outcome"], "completed");
        let refreshed = client.requests("refresh");
        let of_session = |request: &&Value| request["session_key"] == id;
        let own = refreshed.iter().filter(of_session).count();
        assert!(
            own > 0 && own < refreshed.len(),
            "both the session and the helper wait"
        );
        check(&client);
    }
}
