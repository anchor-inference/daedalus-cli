//! Whole turns, over the real protocol, with models from a script.

mod common;

use common::Client;
use serde_json::{Value, json};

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

fn id_of(opened: &Value) -> String {
    opened["session"]["id"].as_str().unwrap().to_owned()
}

fn start(script: Value) -> (tempfile::TempDir, Client, String) {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(dir.path(), script);
    let id = id_of(&client.open(json!({})));
    (dir, client, id)
}

fn last_message(client: &Client) -> String {
    let request = client.requests("main").pop().unwrap();
    request["messages"]
        .as_array()
        .unwrap()
        .last()
        .unwrap()
        .to_string()
}

#[test]
fn a_message_sent_while_the_agent_works_is_read_at_the_next_request() {
    let (_dir, mut client, id) = start(json!({"replies": {"main": [
        {"tools": [{"name": "Read", "input": {"path": "a"}}]},
        {"text": "I see."}, {"text": "The queued one."}]}}));
    client.answer = false;
    client.send(&id, "Begin");
    let call = client.until(|m| m["method"] == "tool.call");
    assert_eq!(client.send(&id, "Also this")["queued"], true);
    let later = json!({"session_id": id, "text": "Then that", "client_id": "", "mode": "queue"});
    client.ask("turn.send", later.clone());
    client.ask("turn.send", later);
    let queue = client.until(|m| {
        m["params"]["payload"]["items"]
            .as_array()
            .is_some_and(|i| i.len() == 3)
    });
    let items = queue["params"]["payload"]["items"].clone();
    assert_eq!(
        (items[0]["mode"].clone(), items[1]["mode"].clone()),
        (json!("steer"), json!("queue"))
    );
    let withdrawn = client.ask(
        "queue.withdraw",
        json!({"session_id": id, "id": items[2]["id"]}),
    );
    assert_eq!(withdrawn["text"], "Then that");

    client.reply(
        &call,
        json!({"content": [{"type": "text", "text": "x"}], "is_error": false}),
    );
    assert_eq!(client.event("turn.ended")["usage"]["steps"], 2);
    assert_eq!(client.event("turn.ended")["usage"]["steps"], 1);
    let requests = client.requests("main");
    assert_eq!(requests.len(), 3);
    assert!(requests[1]["messages"].to_string().contains("Also this"));
    assert!(!requests[1]["messages"].to_string().contains("Then that"));
    assert!(last_message(&client).contains("Then that"));
    let read: Vec<Value> = client
        .events()
        .into_iter()
        .filter(|(kind, _)| kind == "user.message")
        .map(|(_, p)| p["text"].clone())
        .collect();
    assert_eq!(read, ["Begin", "Also this", "Then that"]);
}

#[test]
fn an_interruption_cancels_tools_and_keeps_the_conversation_whole() {
    let (_dir, mut client, id) = start(json!({"replies": {"main": [
        {"text": "Two calls.", "tools": [
            {"name": "Read", "input": {"path": "quick"}}, {"name": "Read", "input": {"path": "slow"}}]},
        {"text": "one two three four five six seven eight nine ten", "pause_ms": 60},
        {"text": "Go on then."}]}}));
    client.answer = false;
    client.send(&id, "Begin");
    let quick = client.until(|m| m["method"] == "tool.call");
    let slow = client.until(|m| m["method"] == "tool.call");
    client.reply(
        &quick,
        json!({"content": [{"type": "text", "text": "kept"}], "is_error": false}),
    );
    client.event("tool.finished");
    client.ask("turn.interrupt", json!({"session_id": id}));
    let cancelled = client.until(|m| m["method"] == "$/cancel");
    assert_eq!(cancelled["params"]["id"], slow["id"]);
    assert_eq!(client.event("tool.finished")["is_error"], true);
    assert_eq!(client.event("turn.ended")["outcome"], "interrupted");
    // A late answer changes nothing.
    client.reply(
        &slow,
        json!({"content": [{"type": "text", "text": "late"}], "is_error": false}),
    );

    // In the middle of the words: what was said stays.
    client.send(&id, "Talk");
    client.until(|m| m["params"]["payload"]["text"] == "two ");
    client.ask("turn.interrupt", json!({"session_id": id}));
    assert_eq!(client.event("turn.ended")["outcome"], "interrupted");
    let error = client
        .try_ask("turn.interrupt", json!({"session_id": id}))
        .unwrap_err();
    assert_eq!(error["data"]["reason"], "not_running");

    assert_eq!(client.turn(&id, "Go on")["outcome"], "completed");
    let sent = client.requests("main").pop().unwrap()["messages"].to_string();
    assert!(
        sent.contains("kept") && sent.contains("interrupted before it returned"),
        "{sent}"
    );
    assert!(
        sent.contains("one two") && !sent.contains("nine") && !sent.contains("late"),
        "{sent}"
    );
}

#[test]
fn failed_requests_are_tried_again_and_cut_replies_taken_back() {
    let again =
        json!({"reason": "rate_limit", "message": "slow down", "retry_after_seconds": 0.01});
    let cut = json!({"reason": "connection", "message": "reset", "after_text": true});
    let refused = json!({"reason": "auth", "message": "bad key"});
    let (_dir, mut client, id) = start(json!({"replies": {"main": [
        {"error": again}, {"text": "half an ans", "error": cut}, {"text": "The whole answer."},
        {"error": refused}, {"text": "First."}, {"text": "Second."}]}}));
    assert_eq!(client.turn(&id, "Hello")["outcome"], "completed");
    let events = client.events();
    let of = |kind: &str| -> Vec<Value> {
        events
            .iter()
            .filter(|(k, _)| k == kind)
            .map(|(_, p)| p.clone())
            .collect()
    };
    let reasons: Vec<Value> = of("retry").iter().map(|r| r["reason"].clone()).collect();
    assert_eq!(reasons, ["rate_limited", "unreachable"]);
    let (discarded, done) = (of("message.discarded"), of("message.done"));
    assert_eq!((discarded.len(), done.len()), (1, 1));
    assert_ne!(discarded[0]["message_id"], done[0]["message_id"]);
    assert!(
        !client.requests("main")[2]["messages"]
            .to_string()
            .contains("half an ans")
    );

    let ended = client.turn(&id, "Again");
    assert_eq!(ended["outcome"], "failed");
    assert_eq!(
        ended["error"],
        json!({"reason": "unauthorized", "provider": "script", "message": "bad key"})
    );
    assert_eq!(client.turn(&id, "Once more")["outcome"], "completed");
}

#[test]
fn a_crash_costs_the_torn_line_and_nothing_else() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [
        {"text": "Looking.", "tools": [{"name": "Read", "input": {"path": "a"}}]},
        {"text": "Fine.", "tools": [{"name": "Edit", "input": {"path": "a", "old": "1", "new": "2"}}]}]}}),
    );
    let id = id_of(&client.open(json!({})));
    client.send(&id, "Begin");
    client.event("tool.finished");
    client.answer = false;
    client.until(|m| m["params"]["name"] == "Edit");
    let shown = client.events();
    client.kill();
    let folder = dir.path().join("data/sessions/work-project");
    let file = folder.join(format!("{id}.jsonl"));
    let mut text = std::fs::read_to_string(&file).unwrap();
    text.push_str("{\"type\":\"message\",\"at\":17");
    std::fs::write(&file, text).unwrap();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        assert_eq!(
            std::fs::metadata(&file).unwrap().permissions().mode() & 0o777,
            0o600
        );
    }

    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [{"text": "Going on."}]}}),
    );
    let opened = client.open(json!({"continue": true}));
    assert_eq!(id_of(&opened), id);
    let history = opened["history"].as_array().unwrap();
    let kinds: Vec<&str> = history
        .iter()
        .map(|event| event["kind"].as_str().unwrap())
        .collect();
    assert_eq!(
        kinds,
        [
            "user.message",
            "message.done",
            "tool.started",
            "tool.finished",
            "message.done",
            "tool.started",
            "tool.finished"
        ]
    );
    let interrupted = &history[6]["payload"];
    assert_eq!(
        (interrupted["name"].clone(), interrupted["is_error"].clone()),
        (json!("Edit"), json!(true))
    );
    // The screen drawn from the file is the screen that was there.
    let live = shown
        .iter()
        .find(|(kind, _)| kind == "tool.finished")
        .unwrap();
    let mut live = live.1.clone();
    live["at"] = history[3]["payload"]["at"].clone();
    assert_eq!(live, history[3]["payload"]);

    assert_eq!(client.turn(&id, "Go on")["outcome"], "completed");
    client.end();
    let whole = std::fs::read_to_string(&file).unwrap();
    assert!(
        whole
            .lines()
            .all(|line| serde_json::from_str::<Value>(line).is_ok())
    );
}

#[test]
fn a_session_is_one_processs_at_a_time() {
    let script = || json!({"replies": {"main": [{"text": "Fine."}, {"text": "Again."}]}});
    let dir = tempfile::tempdir().unwrap();
    let mut first = Client::start(dir.path(), script());
    let id = id_of(&first.open(json!({})));
    first.turn(&id, "Begin");
    let file = dir
        .path()
        .join(format!("data/sessions/work-project/{id}.jsonl"));
    let holder = file.with_extension("holder");
    assert!(holder.is_file());

    let mut second = Client::start(dir.path(), script());
    let refused = |second: &mut Client, method: &str| {
        let asked = json!({"session_id": id, "title": "x", "resume": id,
            "cwd": "/work/project", "trusted": true, "tools": []});
        let error = second.try_ask(method, asked).unwrap_err();
        assert_eq!(error["data"]["reason"], "busy", "{method}");
        let message = error["message"].as_str().unwrap();
        let who = "this session is open in a test (process 4711, since ";
        assert!(message.starts_with(who), "{message}");
    };
    refused(&mut second, "session.open");
    refused(&mut second, "session.rename");
    refused(&mut second, "session.delete");
    assert!(file.is_file());
    // A copy only reads.
    second.open(json!({"resume": id, "fork": true}));

    // Who is killed leaves the holder's name behind, and it holds nothing.
    first.kill();
    assert!(holder.is_file());
    second.open(json!({"resume": id}));
    assert_eq!(second.turn(&id, "Go on")["outcome"], "completed");
    second.ask("session.close", json!({"session_id": id}));
    second.end();
    assert!(!holder.exists());
}

#[test]
fn a_prompt_the_client_put_together_is_shown_as_what_it_was_made_of() {
    let script = json!({"replies": {"main": [{"text": "Fine."}]}});
    let (_dir, mut client, id) = start(script);
    let sent = json!({"session_id": id, "text": "[a loop] Look at the build", "display": "Look at the build",
        "client_id": "1", "mode": "queue"});
    client.ask("turn.send", sent);
    assert_eq!(client.event("user.message")["display"], "Look at the build");
    client.event("turn.ended");
    assert!(last_message(&client).contains("[a loop]"));
}

#[test]
fn a_name_given_before_the_first_prompt_is_kept() {
    let (_dir, mut client, id) = start(json!({"replies": {"main": [{"text": "Fine."}]}}));
    client.ask(
        "session.rename",
        json!({"session_id": id, "title": "Nightly"}),
    );
    client.turn(&id, "Look at the build");
    let list = client.ask("session.list", json!({}));
    assert_eq!(list["sessions"][0]["title"], "Nightly");
}

#[test]
fn sessions_are_listed_renamed_forked_rewound_and_cleared() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start_with(
        dir.path(),
        &mut json!({"replies": {
            "main": [{"text": "A1"}, {"text": "A2"}, {"text": "A3"}, {"text": "A4"}],
            "title": [{"text": "\"The better title.\"", "delay_ms": 20}],
        }}),
        json!({"small_model": "script/gpt-scripted"}),
    );
    let id = id_of(&client.open(json!({})));
    assert_eq!(client.ask("session.list", json!({}))["sessions"], json!([]));
    client.turn(&id, "The first question\nwith more below");
    assert_eq!(
        client.event("session.updated")["session"]["title"],
        "The first question"
    );
    assert_eq!(
        client.event("session.updated")["session"]["title"],
        "The better title"
    );
    client.turn(&id, "The second question");

    let list = client.ask(
        "session.list",
        json!({"cwd": "/work/project", "query": "SECOND"}),
    );
    let entry = &list["sessions"][0];
    assert_eq!(
        (entry["title"].clone(), entry["messages"].clone()),
        (json!("The better title"), json!(2))
    );
    assert!(entry["cost_usd"].as_f64().unwrap() > 0.0);
    assert_eq!(
        client.ask("session.list", json!({"cwd": "/work/other"}))["sessions"],
        json!([])
    );

    let fork = client.open(json!({"resume": id, "fork": true}));
    let fork_id = id_of(&fork);
    assert_ne!(fork_id, id);
    assert_eq!(fork["history"].as_array().unwrap().len(), 4);

    let prompts = client.ask("session.prompts", json!({"session_id": id}))["prompts"].clone();
    assert_eq!(prompts[1]["text"], "The second question");
    let back = client.ask(
        "session.rewind",
        json!({"session_id": id, "prompt_id": prompts[1]["id"]}),
    );
    assert_eq!(back["history"].as_array().unwrap().len(), 2);
    client.turn(&id, "Another second question");
    let sent = client.requests("main").pop().unwrap()["messages"].to_string();
    assert!(
        sent.contains("first question") && !sent.contains("The second question"),
        "{sent}"
    );
    let listed = client.ask("session.list", json!({"cwd": "/work/project"}))["sessions"].clone();
    let listed = listed.as_array().unwrap().iter();
    let row = listed.clone().find(|row| row["id"] == *id).unwrap();
    assert_eq!(row["messages"], 2, "{row}");
    assert_eq!(row["last_prompt"], "Another second question");
    let messages = client.ask("session.messages", json!({"session_id": id, "after": 2}));
    assert_eq!(
        (
            messages["messages"].as_array().unwrap().len(),
            messages["next"].clone()
        ),
        (2, json!(4))
    );

    client.ask(
        "session.rename",
        json!({"session_id": fork_id, "title": "Mine"}),
    );
    client.ask("session.close", json!({"session_id": fork_id}));
    let saved = client.ask("session.history", json!({"session_id": fork_id}));
    assert_eq!(saved["history"], fork["history"]);
    let unknown = client.try_ask("session.history", json!({"session_id": "../config"}));
    assert_eq!(unknown.unwrap_err()["data"]["reason"], "unknown_session");
    let reopened = client.open(json!({"resume": fork_id}));
    assert_eq!(reopened["session"]["title"], "Mine");
    assert_eq!(reopened["history"].as_array().unwrap().len(), 4);

    let cleared = client.ask("session.clear", json!({"session_id": id}));
    assert_eq!(cleared["history"], json!([]));
    let gone = client
        .try_ask("session.prompts", json!({"session_id": id}))
        .unwrap_err();
    assert_eq!(gone["data"]["reason"], "unknown_session");
    client.ask("session.delete", json!({"session_id": id}));
    let left = client.ask("session.list", json!({}))["sessions"].clone();
    assert_eq!(left.as_array().unwrap().len(), 1);
    let busy = client.try_ask(
        "session.open",
        json!({"cwd": "/w", "tools": [], "resume": fork_id}),
    );
    assert_eq!(busy.unwrap_err()["data"]["reason"], "busy");
    client.ask("session.close", json!({"session_id": fork_id}));
    assert_eq!(
        id_of(&client.open(json!({"resume": fork_id})))[..8],
        fork_id[..8]
    );
}

#[test]
fn a_rewind_can_leave_a_summary_of_what_it_cut() {
    let (_dir, mut client, id) = start(json!({"replies": {
        "main": [{"text": "A1"}, {"text": "A2"}, {"text": "A3"}],
        "compact": [], "side": [],
    }}));
    client.turn(&id, "One");
    client.turn(&id, "Two");
    let prompts = client.ask("session.prompts", json!({"session_id": id}))["prompts"].clone();
    let back = client.ask(
        "session.rewind",
        json!({"session_id": id, "prompt_id": prompts[1]["id"], "summarize": true}),
    );
    let shown = back["history"].as_array().unwrap().last().unwrap().clone();
    assert_eq!(shown["kind"], "compaction", "{shown}");
    client.turn(&id, "Three");
    let sent = client.requests("main").pop().unwrap()["messages"].to_string();
    assert!(sent.contains("took the conversation back"), "{sent}");
}

#[test]
fn questions_and_plans_reach_the_person() {
    let (_dir, mut client, id) = start(json!({"replies": {"main": [
        {"tools": [{"name": "AskUser", "input": {"questions": [
            {"header": "DB", "question": "Which one?", "options": [
                {"label": "SQLite", "description": "a file"}, {"label": "Postgres", "description": "a server"}]}]}}]},
        {"expect": "Which one?\\n-> SQLite; only for tests", "tools": [{"name": "TodoWrite", "input": {"items": [
            {"text": "Add the table", "active_text": "Adding the table", "status": "in_progress"}]}}]},
        {"text": "Good."}]}}));
    client.send(&id, "Store it");
    let question = client.until(|m| m["method"] == "question.ask");
    assert_eq!(question["params"]["questions"][0]["multi"], false);
    let answer = json!({"answers": [{"selected": ["SQLite"], "custom": "only for tests"}]});
    client.reply(&question, answer);
    let todos = client.event("todos.changed");
    assert_eq!(
        todos["items"],
        json!([{"text": "Add the table",
        "active_text": "Adding the table", "status": "active"}])
    );
    assert_eq!(client.event("turn.ended")["outcome"], "completed");

    let alone = client.open(json!({"headless": true}));
    client.turn(&id_of(&alone), "Hello");
    let request = client.requests("main").pop().unwrap();
    assert!(!request["tools"].to_string().contains("AskUser"));
}

#[test]
fn a_helper_works_in_its_own_memory_and_shows_its_calls() {
    let (_dir, mut client, id) = start(json!({"replies": {
        "main": [{"text": "I will ask.", "tools": [{"name": "Task", "id": "t1", "input":
                {"description": "Find it", "prompt": "Find the parser"}}]},
            {"text": "Found.", "expect": "src/parse.rs:10"}],
        "task": [{"tools": [{"name": "Read", "input": {"path": "src"}}]}, {"text": "src/parse.rs:10"}],
    }}));
    let ended = client.turn(&id, "Where is the parser? Secret word: mango");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    assert_eq!(
        (
            ended["usage"]["requests"].clone(),
            ended["usage"]["steps"].clone()
        ),
        (json!(4), json!(2))
    );
    assert_eq!(client.calls[0]["params"]["parent"], "t1");
    let task = client.requests("task");
    assert!(!task[0]["messages"].to_string().contains("mango"));
    assert!(!task[0]["tools"].to_string().contains("TodoWrite"));
    let states: Vec<Value> = client
        .events()
        .into_iter()
        .filter(|(kind, _)| kind == "subagent.changed")
        .map(|(_, p)| p["state"].clone())
        .collect();
    assert_eq!(
        (states.first(), states.last()),
        (Some(&json!("running")), Some(&json!("done")))
    );

    client.ask("session.close", json!({"session_id": id}));
    let opened = client.open(json!({"resume": id}));
    let inner: Vec<&Value> = opened["history"]
        .as_array()
        .unwrap()
        .iter()
        .filter(|event| event["payload"]["parent"] == "t1")
        .collect();
    assert_eq!(inner.len(), 2, "{opened}");
}

#[test]
fn an_interrupted_helper_does_not_look_as_if_it_ran() {
    let (_dir, mut client, id) = start(json!({"replies": {
        "main": [{"tools": [{"name": "Task", "input": {"description": "d", "prompt": "p"}}]}],
        "task": [{"tools": [{"name": "Read", "input": {"path": "slow"}}]}],
    }}));
    client.answer = false;
    client.send(&id, "Begin");
    client.until(|m| m["method"] == "tool.call");
    client.ask("turn.interrupt", json!({"session_id": id}));
    client.until(|m| m["method"] == "$/cancel");
    client.until(|m| m["params"]["payload"]["state"] == "stopped");
    assert_eq!(client.event("turn.ended")["outcome"], "interrupted");
    let count = |kind: &str| client.events().iter().filter(|(k, _)| k == kind).count();
    assert_eq!(count("tool.started"), count("tool.finished"));
}

#[test]
fn work_in_the_background_wakes_the_agent() {
    let (_dir, mut client, id) = start(json!({"replies": {
        "main": [{"tools": [{"name": "Task", "input":
                {"description": "dig", "prompt": "p", "background": true}}]},
            {"text": "It runs."}, {"text": "The report came.", "expect": "gold"},
            {"text": "The build failed.", "expect": "exit status 2"}],
        "task": [{"text": "gold", "delay_ms": 150}],
    }}));
    assert_eq!(client.turn(&id, "Dig")["outcome"], "completed");
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    client.notify(
        "job.changed",
        json!({"session_id": id, "job_id": "j1", "command": "make",
        "state": "failed", "exit_code": 2, "tail": "error: no rule"}),
    );
    assert_eq!(
        client.event("jobs.changed"),
        json!({"id": "j1", "state": "failed", "exit_code": 2})
    );
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    assert!(last_message(&client).contains("no rule"));
}

#[test]
fn headless_turns_wait_for_their_helpers() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {
            "main": [{"tools": [{"name": "Task", "input":
                    {"description": "dig", "prompt": "p", "background": true}}]},
                {"text": "It runs."}, {"text": "The report came.", "expect": "gold"}],
            "task": [{"text": "gold", "delay_ms": 150}],
        }}),
    );
    let id = id_of(&client.open(json!({"headless": true, "ephemeral": true})));
    let ended = client.turn(&id, "Dig");
    assert_eq!(ended["usage"]["steps"], 3, "{ended}");
    assert_eq!(client.ask("session.list", json!({}))["sessions"], json!([]));
}

#[test]
fn a_headless_run_does_not_wait_for_a_helper_longer_than_it_has_time() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {
            "main": [{"tools": [{"name": "Task", "input":
                    {"description": "dig", "prompt": "p", "background": true}}]},
                {"text": "It runs."}, {"text": "No report yet.", "expect": "will not be waited for"}],
            "task": [{"text": "gold", "delay_ms": 60_000}],
        }}),
    );
    let deadline = common::now_ms() + 4_000;
    let id = id_of(&client.open(json!({"headless": true, "deadline_ms": deadline})));
    let ended = client.turn(&id, "Dig");
    assert_eq!(ended["outcome"], "limit", "{ended}");
    assert!(common::now_ms() < deadline);
    assert_eq!(client.requests("main").len(), 3);
}

#[test]
fn an_answer_for_a_program_fits_its_schema_or_the_turn_fails() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [
            {"text": "All is fine.", "expect": "one JSON value that fits this JSON schema"},
            {"text": "{\"failed\": \"none\"}", "expect": "not one JSON value"},
            {"text": "```json\n{\"failed\": []}\n```", "expect": "at /failed"},
            {"text": "no"}, {"text": "no"}, {"text": "no"}, {"text": "no"}, {"text": "never asked for"},
        ]}}),
    );
    let schema = json!({"type": "object", "required": ["failed"],
        "properties": {"failed": {"type": "array", "items": {"type": "string"}}}});
    let id = id_of(&client.open(json!({"headless": true, "answer_schema": schema})));
    let ended = client.turn(&id, "Which tests fail?");
    assert_eq!(ended["outcome"], "completed");
    assert_eq!(ended["structured_output"], json!({"failed": []}));
    let ended = client.turn(&id, "And now?");
    assert_eq!(ended["error"]["reason"], "unfit_answer", "{ended}");
    assert_eq!(client.requests("main").len(), 7);
    common::check(&client);
    let wrong = json!({"cwd": "/w", "tools": [], "answer_schema": {"type": "nothing"}});
    let error = client.try_ask("session.open", wrong).unwrap_err();
    assert_eq!(error["data"]["reason"], "invalid");
}

/// Whoever runs a headless session counts one turn for each message.
#[test]
fn a_headless_session_begins_no_turn_by_itself() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [{"text": "One."}, {"text": "Two.", "expect": "The background job j1 ended"}]}}),
    );
    let id = id_of(&client.open(json!({"headless": true})));
    client.turn(&id, "First");
    let job = json!({"session_id": id, "job_id": "j1", "command": "make", "state": "exited"});
    client.notify("job.changed", job);
    assert_eq!(client.turn(&id, "Second")["outcome"], "completed");
    let begun = client
        .events()
        .iter()
        .filter(|(kind, _)| kind == "turn.started")
        .count();
    assert_eq!(begun, 2);
}

#[test]
fn another_model_takes_over_with_its_own_tools() {
    let (_dir, mut client, id) = start(json!({"replies": {"main": [
        {"tools": [{"name": "Read", "input": {"path": "a"}}]}, {"text": "Taken over."}]}}));
    client.answer = false;
    client.send(&id, "Begin");
    let call = client.until(|m| m["method"] == "tool.call");
    let set = client.ask(
        "session.set_model",
        json!({"session_id": id, "model": "script/gpt-scripted", "effort": "high"}),
    );
    assert_eq!(
        set,
        json!({"model": "script/gpt-scripted", "effort": "high"})
    );
    client.reply(
        &call,
        json!({"content": [{"type": "text", "text": "x"}], "is_error": false}),
    );
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    let requests = client.requests("main");
    let offers = |index: usize, name: &str| {
        requests[index]["tools"]
            .as_array()
            .unwrap()
            .iter()
            .any(|tool| tool["name"] == name)
    };
    assert!(offers(0, "Edit") && !offers(0, "ApplyPatch"));
    assert!(
        offers(1, "ApplyPatch") && !offers(1, "Edit"),
        "{}",
        requests[1]["tools"]
    );
    assert_eq!(requests[1]["extra"]["reasoning_effort"], "high");
    let usage = client.ask("session.usage", json!({"session_id": id}));
    assert_eq!(usage["by_model"].as_array().unwrap().len(), 2);
    let unknown = client.try_ask(
        "session.set_model",
        json!({"session_id": id, "model": "no/such"}),
    );
    assert_eq!(unknown.unwrap_err()["data"]["reason"], "unknown_model");
}

#[test]
fn limits_end_in_a_last_answer() {
    let dir = tempfile::tempdir().unwrap();
    let call = json!({"tools": [{"name": "Read", "input": {"path": "a"}}]});
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [
        call, call, {"text": "As far as I got.", "expect": "limit on the number of steps"},
        call, {"text": "Out of time.", "expect": "time limit"},
        {"text": "x", "usage": {"input_tokens": 100, "output_tokens": 64000}},
        {"text": "Out of money.", "expect": "cost limit"}]}}),
    );
    let id = id_of(&client.open(json!({"max_turns": 3})));
    let ended = client.turn(&id, "Begin");
    assert_eq!(
        (ended["outcome"].clone(), ended["usage"]["steps"].clone()),
        (json!("limit"), json!(3))
    );

    // The tool never answers: it is cut in time for the answer.
    client.answer = false;
    let soon = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap();
    let id = id_of(&client.open(json!({"deadline_ms": soon.as_millis() as i64 + 3_000})));
    let ended = client.turn(&id, "Begin");
    assert_eq!(
        (ended["outcome"].clone(), ended["usage"]["steps"].clone()),
        (json!("limit"), json!(2)),
        "{ended}"
    );
    assert!(ended["duration_ms"].as_i64().unwrap() < 3_000);

    let id = id_of(&client.open(json!({"max_cost_usd": 1.0})));
    assert_eq!(client.turn(&id, "Begin")["outcome"], "completed");
    let ended = client.turn(&id, "More");
    assert_eq!(ended["outcome"], "limit", "{ended}");
}

#[test]
fn an_untried_change_is_asked_about_once() {
    let edit =
        json!({"tools": [{"name": "Edit", "input": {"path": "a.rs", "old": "1", "new": "2"}}]});
    let run = |command: &str| json!({"tools": [{"name": "Bash", "input": {"command": command}}]});
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [
        edit, {"text": "Done."}, run("cargo test"), {"text": "Done and tested."},
        edit, run("cargo test"), {"text": "Done at once."}]}});
    let mut client = Client::start(dir.path(), script.clone());
    let id = id_of(&client.open(json!({})));
    assert_eq!(client.turn(&id, "Change it")["usage"]["steps"], 4);
    assert_eq!(client.turn(&id, "Change it again")["usage"]["steps"], 3);

    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start_with(
        dir.path(),
        &mut script.clone(),
        json!({"finish_check": false}),
    );
    let id = id_of(&client.open(json!({})));
    assert_eq!(client.turn(&id, "Change it")["usage"]["steps"], 2);
}

#[test]
fn the_same_call_again_and_again_is_remarked_on() {
    let same = json!({"tools": [{"name": "Read", "input": {"path": "a"}}]});
    let (_dir, mut client, id) = start(json!({"replies": {"main":
        [same, same, same, same, {"text": "Enough."}]}}));
    client.turn(&id, "Look");
    let sent = client.requests("main").pop().unwrap()["messages"].to_string();
    assert_eq!(
        sent.matches("same call for the 3rd time").count(),
        1,
        "{sent}"
    );
    assert_eq!(sent.matches("time in a row").count(), 1);
}

#[test]
fn bad_requests_are_answered_not_survived_in_silence() {
    let (_dir, mut client, id) = start(json!({"replies": {}}));
    let reason = |answer: Result<Value, Value>| answer.unwrap_err()["data"]["reason"].clone();
    assert_eq!(reason(client.try_ask("no.such", json!({}))), "invalid");
    assert_eq!(
        reason(client.try_ask("turn.send", json!({"session_id": id}))),
        "invalid"
    );
    assert_eq!(
        reason(client.try_ask("turn.send", json!({"session_id": "x", "text": "y"}))),
        "unknown_session"
    );
    assert_eq!(
        reason(client.try_ask(
            "session.open",
            json!({"cwd": "/w", "tools": [], "resume": "../x"})
        )),
        "unknown_session"
    );
    assert_eq!(
        reason(client.try_ask(
            "session.open",
            json!({"cwd": "/w", "tools": [], "model": "a/b"})
        )),
        "unknown_model"
    );
    // Named by the settings, it keeps nobody out but a run that no one watches.
    let wrong = |headless: bool| json!({"cwd": "/w", "tools": [], "headless": headless, "settings": {"model": "a/b"}});
    let opened = client.ask("session.open", wrong(false));
    let said = opened["history"].as_array().unwrap().last().unwrap();
    let text = said["payload"]["text"].as_str().unwrap();
    assert!(text.starts_with("there is no model a/b: "), "{text}");
    assert_eq!(
        reason(client.try_ask("session.open", wrong(true))),
        "unknown_model"
    );
    client.ask("shutdown", json!({}));
    client.end();
}

#[test]
fn a_tool_with_a_time_limit_is_cancelled_after_it() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {"main": [
        {"tools": [{"name": "Slow", "input": {}}]},
        {"text": "Too slow.", "expect": "took longer than 50 ms"}]}}),
    );
    client.answer = false;
    let id = id_of(
        &client.open(json!({"tools": [{"name": "Slow", "description": "Slow.",
        "input_schema": {"type": "object"}, "timeout_ms": 50}]})),
    );
    client.send(&id, "Go");
    let call = client.until(|m| m["method"] == "tool.call");
    assert_eq!(
        client.until(|m| m["method"] == "$/cancel")["params"]["id"],
        call["id"]
    );
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
}

#[test]
fn a_resumed_session_knows_whether_plan_mode_is_on() {
    let dir = tempfile::tempdir().unwrap();
    let replies = json!({"replies": {"main": [{"text": "One."}, {"text": "Two."}]}});
    let mut client = Client::start(dir.path(), replies.clone());
    let id = id_of(&client.open(json!({})));
    client.ask(
        "session.set_guard",
        json!({"session_id": id, "guard": "plan"}),
    );
    client.turn(&id, "Plan it");
    client.end();

    let mut client = Client::start(dir.path(), replies);
    client.open(json!({"resume": id}));
    client.ask(
        "session.set_guard",
        json!({"session_id": id, "guard": "plan"}),
    );
    client.turn(&id, "More");
    assert!(!last_message(&client).contains("Plan mode"));
    client.ask(
        "session.set_guard",
        json!({"session_id": id, "guard": "ask"}),
    );
    client.turn(&id, "Do it");
    assert!(last_message(&client).contains("Plan mode is off"));
}

#[test]
fn the_next_prompt_is_predicted_where_it_costs_next_to_nothing() {
    let dir = tempfile::tempdir().unwrap();
    let model = |id: &str, input: f64| {
        json!({"id": id, "label": id, "context_window": 200_000, "max_output_tokens": 8_000,
               "price": {"input": input, "output": input * 5.0}})
    };
    let mut script = json!({
        "models": [model("script/claude-big", 5.0), model("script/claude-small", 0.05)],
        "replies": {
            "main": [
                {"text": "Fixed. Shall I run the tests?"}, {"text": "They pass."},
                {"text": "Yes."}, {"text": "Fine."},
            ],
            "suggest": [{"text": "\"yes, run the tests\""}, {"text": "NONE"},
                        {"text": "a", "usage": {"input_tokens": 900_000, "output_tokens": 1}}],
        },
    });
    let config = json!({"small_model": "script/claude-small"});
    let mut client = Client::start_with(dir.path(), &mut script, config);
    let session = client.open(json!({}));
    let id = session["session"]["id"].as_str().unwrap().to_owned();
    let next = |client: &mut Client, prompt: &str| {
        client.turn(&id, prompt);
        let found = client.ask("prompt.suggest", json!({"session_id": id}));
        found["text"].as_str().unwrap().to_owned()
    };
    // A turn has to have cost something before there is a hundredth of it.
    let long = "the whole file is here ".repeat(400);
    assert_eq!(next(&mut client, &long), "yes, run the tests");
    assert_eq!(next(&mut client, &long), "");
    assert_eq!(next(&mut client, &long), "a");
    // That one was dear, so the next is not asked for.
    assert_eq!(next(&mut client, &long), "");
    let asked = client.requests("suggest");
    assert_eq!(asked.len(), 3);
    let said = asked[0].to_string();
    assert!(
        said.contains("Shall I run the tests?") && said.len() < 4_000,
        "{said}"
    );
    let spent = client.ask("session.usage", json!({"session_id": id}));
    let rows = spent["by_model"].as_array().unwrap();
    let small = rows
        .iter()
        .find(|row| row["model"] == "script/claude-small");
    assert!(small.unwrap()["cost_usd"].as_f64().unwrap() > 0.0);
    common::check(&client);
}
