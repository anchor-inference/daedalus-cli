//! A goal goes on from turn to turn until its judge, the person or a limit ends it.

mod common;

use common::{Client, check};
use serde_json::{Value, json};

fn go_on(step: &str) -> Value {
    verdict(&json!({"verdict": "continue", "next_step": step, "progress": "half of it"}))
}

fn done() -> Value {
    verdict(&json!({"verdict": "done", "summary": "The tests pass."}))
}

fn verdict(verdict: &Value) -> Value {
    json!({"text": verdict.to_string(), "usage": {"input_tokens": 1_000, "output_tokens": 50}})
}

fn work(text: &str) -> [Value; 2] {
    [
        json!({"tools": [{"name": "Bash", "input": {"command": "make test"}}]}),
        json!({"text": text}),
    ]
}

/// A session of scripted replies, `main` and `goal`.
fn start(dir: &tempfile::TempDir, main: &[Value], goal: &[Value]) -> (Client, String) {
    let mut client = Client::start(dir.path(), json!({"replies": {"main": main, "goal": goal}}));
    let id = open(&mut client, json!({}));
    (client, id)
}

fn open(client: &mut Client, more: Value) -> String {
    let opened = client.open(more);
    opened["session"]["id"].as_str().unwrap().to_owned()
}

fn set(client: &mut Client, id: &str, limits: Value) -> Value {
    let asked = json!({"session_id": id, "text": "Make the tests pass", "limits": limits, "client_id": "g"});
    client.ask("goal.set", asked)["goal"].clone()
}

/// The goal once it is in `state`.
fn until(client: &mut Client, state: &str) -> Value {
    let found = client.until(|message| {
        message["params"]["kind"] == "goal.changed"
            && message["params"]["payload"]["goal"]["state"] == state
    });
    found["params"]["payload"]["goal"].clone()
}

fn phase(client: &mut Client, phase: &str) {
    client.until(|message| message["params"]["payload"]["goal"]["phase"] == phase);
}

fn notes(client: &Client) -> Vec<String> {
    let notes = client.events().into_iter();
    notes
        .filter(|(kind, _)| kind == "goal.note")
        .map(|(_, note)| note["state"].as_str().unwrap().to_owned())
        .collect()
}

fn last_request(client: &Client, purpose: &str) -> String {
    client.requests(purpose).pop().unwrap()["messages"].to_string()
}

#[test]
fn a_goal_goes_on_until_it_is_reached_and_keeps_the_cache() {
    let dir = tempfile::tempdir().unwrap();
    let mut main = work("I think it is done.").to_vec();
    main.extend(work("Better now."));
    main.extend(work("One left."));
    main.extend(work("All green."));
    let steps = [
        go_on("Run the tests."),
        go_on("Fix the second."),
        go_on("And the third."),
        done(),
    ];
    let (mut client, id) = start(&dir, &main, &steps);
    let goal = set(&mut client, &id, json!({}));
    assert_eq!(
        (goal["state"].clone(), goal["limits"]["turns"].clone()),
        (json!("running"), json!(20))
    );
    assert_eq!(
        client.event("user.message")["display"],
        "/goal Make the tests pass"
    );
    let goal = until(&mut client, "reached");
    assert_eq!(
        (goal["turns"].clone(), goal["reason"].clone()),
        (json!(4), json!("The tests pass."))
    );
    assert_eq!(
        goal["verdict"],
        json!({"verdict": "done", "summary": "The tests pass."})
    );
    assert_eq!(
        notes(&client),
        ["continue", "continue", "continue", "reached"]
    );

    // The judge costs, and what it costs is the goal's as what the turns cost is.
    let usage = client.ask("session.usage", json!({"session_id": id}));
    assert_eq!(usage["requests"], 12);
    let (cost, all) = (
        goal["cost_usd"].as_f64().unwrap(),
        usage["cost_usd"].as_f64().unwrap(),
    );
    assert!(cost > 0.0 && (cost - all).abs() < 1e-9, "{cost} {all}");

    // Every step is at the end of the conversation, and the judge is beside it.
    assert_eq!(check(&client), 12);
    let missed = client.events().into_iter();
    let mut missed =
        missed.filter(|(kind, usage)| kind == "usage.changed" && !usage["cache_miss"].is_null());
    assert!(missed.next().is_none());
    let sent = last_request(&client, "main");
    for told in ["You have a goal", "Run the tests.", "And the third."] {
        assert!(sent.contains(told), "{told}");
    }
    assert!(!sent.contains("half of it"));
    let judged = last_request(&client, "goal");
    for read in [
        "Make the tests pass",
        "Goal step, from the judge:",
        "Agent called Bash",
        "All green.",
    ] {
        assert!(judged.contains(read), "{read}: {judged}");
    }
    assert_eq!(
        client.requests("goal")[0]["session_key"],
        format!("{id}-goal")
    );

    // Reached is the end of it: what the person says next is a message like any other.
    assert!(
        client
            .try_ask("goal.resume", json!({"session_id": id}))
            .is_err()
    );
    client.ask("goal.clear", json!({"session_id": id}));
    client.ask("session.close", json!({"session_id": id}));
    let opened = client.open(json!({"resume": id}));
    assert_eq!(opened["goal"], Value::Null);
    let history = opened["history"].as_array().unwrap().iter();
    let kept: Vec<&Value> = history
        .filter(|event| event["kind"] == "goal.note")
        .collect();
    assert_eq!(kept.len(), 4);
    assert_eq!(kept[0]["payload"]["next_step"], "Run the tests.");
}

#[test]
fn a_goal_that_cannot_be_reached_ends_and_says_why() {
    let dir = tempfile::tempdir().unwrap();
    let verdict = verdict(&json!({"verdict": "impossible", "reason": "There is no such server."}));
    let (mut client, id) = start(&dir, &work("It does not answer."), &[verdict]);
    set(&mut client, &id, json!({}));
    let goal = until(&mut client, "impossible");
    assert_eq!(goal["reason"], "There is no such server.");
    assert_eq!(client.requests("main").len(), 2);
}

#[test]
fn what_only_the_person_knows_is_asked_and_the_answer_goes_on() {
    let dir = tempfile::tempdir().unwrap();
    let ask = verdict(&json!({"verdict": "ask", "question": "May the table be dropped?"}));
    let mut main = work("The old table is in the way.").to_vec();
    main.extend(work("Dropped."));
    let (mut client, id) = start(&dir, &main, &[ask, done()]);
    set(&mut client, &id, json!({}));
    assert_eq!(
        until(&mut client, "asking")["reason"],
        "May the table be dropped?"
    );
    client.send(&id, "Yes, drop it");
    assert_eq!(until(&mut client, "reached")["turns"], 2);
}

#[test]
fn an_unreadable_verdict_is_asked_for_once_more_and_then_pauses() {
    let dir = tempfile::tempdir().unwrap();
    let babble = json!({"text": "Looks good to me!"});
    let mut main = work("Done.").to_vec();
    main.extend(work("Done again."));
    let (mut client, id) = start(
        &dir,
        &main,
        &[babble.clone(), go_on("Check it."), babble.clone(), babble],
    );
    set(&mut client, &id, json!({}));
    let goal = until(&mut client, "paused");
    assert!(
        goal["reason"]
            .as_str()
            .unwrap()
            .contains("could not be read"),
        "{goal}"
    );
    assert_eq!(
        (goal["turns"].clone(), client.requests("goal").len()),
        (json!(2), 4)
    );
}

#[test]
fn a_limit_pauses_and_letting_it_go_on_counts_anew() {
    let dir = tempfile::tempdir().unwrap();
    let main: Vec<Value> = (0..6).flat_map(|_| work("Going.")).collect();
    let (mut client, id) = start(&dir, &main, &[go_on("a"), go_on("b"), go_on("c"), done()]);
    set(&mut client, &id, json!({"turns": 2}));
    let goal = until(&mut client, "paused");
    assert_eq!(goal["reason"], "The limit of 2 turns is reached");
    assert_eq!(notes(&client), ["continue", "continue", "paused"]);
    let goal = client.ask("goal.resume", json!({"session_id": id}))["goal"].clone();
    assert_eq!(
        (goal["state"].clone(), goal["turns"].clone()),
        (json!("running"), json!(3))
    );
    // The step the limit stood in the way of.
    client.event("turn.ended");
    client.event("turn.ended");
    client.event("turn.ended");
    assert!(last_request(&client, "main").contains("lets the goal go on.\\nb"));
    assert_eq!(until(&mut client, "reached")["turns"], 4);
    check(&client);
}

#[test]
fn money_and_time_end_the_turn_that_uses_them_up() {
    let dir = tempfile::tempdir().unwrap();
    let dear = json!({"tools": [{"name": "Bash", "input": {"command": "x"}}],
        "usage": {"input_tokens": 100, "output_tokens": 64_000}});
    let last = json!({"text": "As far as I got.", "expect": "The limit of $0.50 is reached"});
    let (mut client, id) = start(&dir, &[dear.clone(), last], &[go_on("more")]);
    set(&mut client, &id, json!({"cost_usd": 0.5}));
    let goal = until(&mut client, "paused");
    assert_eq!(goal["reason"], "The limit of $0.50 is reached");
    assert_eq!(client.requests("main").len(), 2);

    let dir = tempfile::tempdir().unwrap();
    let slow = json!({"tools": [{"name": "Bash", "input": {"command": "x"}}], "delay_ms": 400});
    // What the last of the time came to may be the goal all the same.
    let last = json!({"text": "It passes.", "expect": "minutes is reached"});
    let (mut client, id) = start(&dir, &[slow, last], &[done()]);
    set(&mut client, &id, json!({"minutes": 0.005}));
    assert_eq!(until(&mut client, "reached")["turns"], 1);
}

#[test]
fn turns_that_only_talk_end_the_goal() {
    let dir = tempfile::tempdir().unwrap();
    let mut main = work("Begun.").to_vec();
    main.extend((0..9).map(|_| json!({"text": "I will do it next."})));
    let steps: Vec<Value> = (0..9).map(|_| go_on("Do it.")).collect();
    let (mut client, id) = start(&dir, &main, &steps);
    set(&mut client, &id, json!({}));
    let goal = until(&mut client, "paused");
    assert_eq!(goal["reason"], "3 turns in a row called no tool");
    assert_eq!(goal["turns"], 4);
}

#[test]
fn what_the_person_types_steers_and_does_not_end_the_goal() {
    let dir = tempfile::tempdir().unwrap();
    let main = [
        json!({"tools": [{"name": "Bash", "input": {"command": "make"}}]}),
        json!({"text": "With tabs.", "expect": "use tabs"}),
        json!({"text": "Looked at it.", "expect": "look at b too"}),
    ];
    let slow = json!({"text": go_on("never heard")["text"], "delay_ms": 5_000});
    let (mut client, id) = start(&dir, &main, &[slow, done()]);
    client.answer = false;
    set(&mut client, &id, json!({}));
    let call = client.until(|m| m["method"] == "tool.call");
    client.send(&id, "use tabs");
    client.reply(
        &call,
        json!({"content": [{"type": "text", "text": "ok"}], "is_error": false}),
    );
    client.event("turn.ended");
    // While the judge thinks: its word is about a conversation that has gone on.
    phase(&mut client, "judging");
    client.send(&id, "look at b too");
    let goal = until(&mut client, "reached");
    assert_eq!(goal["turns"], 2);
    assert!(!last_request(&client, "main").contains("never heard"));
    assert_eq!(notes(&client), ["reached"]);
}

#[test]
fn an_interruption_pauses_in_the_turn_and_at_the_judge() {
    let dir = tempfile::tempdir().unwrap();
    let mut main = vec![json!({"tools": [{"name": "Bash", "input": {"command": "make"}}]})];
    main.extend(work("Done."));
    main.push(json!({"text": "Two.", "expect": "The goal is paused"}));
    let slow = json!({"text": done()["text"], "delay_ms": 5_000});
    let (mut client, id) = start(&dir, &main, &[slow]);
    client.answer = false;
    set(&mut client, &id, json!({}));
    client.until(|m| m["method"] == "tool.call");
    client.ask("turn.interrupt", json!({"session_id": id}));
    assert_eq!(client.event("turn.ended")["outcome"], "interrupted");
    assert_eq!(until(&mut client, "paused")["reason"], "Interrupted");
    client.answer = true;
    client.ask("goal.resume", json!({"session_id": id}));
    phase(&mut client, "judging");
    client.ask("turn.interrupt", json!({"session_id": id}));
    assert_eq!(until(&mut client, "paused")["reason"], "Interrupted");
    // The agent knows that it is to do what is asked, and nobody judges it.
    assert_eq!(
        client.turn(&id, "What is one and one?")["outcome"],
        "completed"
    );
    // Whether the judge's one request was out already is a matter of luck.
    assert!(client.requests("goal").len() <= 1);
    assert_eq!(notes(&client), ["paused", "paused"]);
    check(&client);
}

#[test]
fn a_goal_of_a_resumed_conversation_waits_for_the_person() {
    let dir = tempfile::tempdir().unwrap();
    let (mut client, id) = start(&dir, &work("Begun.")[..1], &[]);
    client.answer = false;
    set(&mut client, &id, json!({"turns": 7}));
    client.until(|m| m["method"] == "tool.call");
    client.kill();

    let replies = json!({"main": work("Done."), "goal": [done()]});
    let mut client = Client::start(dir.path(), json!({"replies": replies}));
    let opened = client.open(json!({"resume": id}));
    let goal = &opened["goal"];
    assert_eq!(
        (
            goal["state"].clone(),
            goal["reason"].clone(),
            goal["limits"]["turns"].clone()
        ),
        (
            json!("paused"),
            json!("The conversation was opened again"),
            json!(7)
        )
    );
    let shown = opened["history"]
        .as_array()
        .unwrap()
        .last()
        .unwrap()
        .clone();
    assert_eq!(
        (shown["kind"].clone(), shown["payload"]["state"].clone()),
        (json!("goal.note"), json!("paused"))
    );
    client.ask("goal.resume", json!({"session_id": id}));
    until(&mut client, "reached");
    // Once from the beginning and once because this engine had not told it yet.
    assert!(last_request(&client, "main").contains("You have a goal"));
}

#[test]
fn the_judge_waits_for_what_works_in_the_background() {
    let dir = tempfile::tempdir().unwrap();
    let mut client = Client::start(
        dir.path(),
        json!({"replies": {
            "main": [{"tools": [{"name": "Task", "input":
                    {"description": "dig", "prompt": "p", "background": true}}]},
                {"text": "It runs."}, {"text": "The report came.", "expect": "gold"},
                {"text": "The build went through.", "expect": "The background job j1 ended"}],
            "task": [{"text": "gold", "delay_ms": 400}],
            "goal": [done()],
        }}),
    );
    // Nobody is there: without a goal such a session begins no turn by itself.
    let id = open(&mut client, json!({"headless": true}));
    let job = |state: &str| json!({"session_id": id, "job_id": "j1", "command": "make", "state": state, "exit_code": 0});
    client.notify("job.changed", job("running"));
    set(&mut client, &id, json!({}));
    phase(&mut client, "waiting");
    assert_eq!(client.requests("goal").len(), 0);
    client.notify("job.changed", job("exited"));
    let goal = until(&mut client, "reached");
    assert_eq!(goal["turns"], 2);
    assert_eq!(client.requests("goal").len(), 1);
    check(&client);
}

#[test]
fn a_goal_can_be_changed_paused_and_taken_back() {
    let dir = tempfile::tempdir().unwrap();
    let mut main = vec![json!({"tools": [{"name": "Bash", "input": {"command": "make"}}]})];
    main.push(json!({"text": "Stopped there.", "expect": "The goal is paused"}));
    main.push(json!({"text": "Fine.", "expect": "Something else"}));
    let (mut client, id) = start(&dir, &main, &[done()]);
    assert!(
        client
            .try_ask("goal.pause", json!({"session_id": id}))
            .is_err()
    );
    client.answer = false;
    set(&mut client, &id, json!({}));
    let call = client.until(|m| m["method"] == "tool.call");
    let limits = json!({"session_id": id, "limits": {"turns": 0, "cost_usd": 1.5}});
    let goal = client.ask("goal.set", limits)["goal"].clone();
    assert_eq!(
        goal["limits"],
        json!({"turns": 0, "minutes": 180.0, "cost_usd": 1.5, "quiet_turns": 3})
    );
    let paused = client.ask("goal.pause", json!({"session_id": id}));
    assert_eq!(paused["goal"]["reason"], "Paused by you");
    client.reply(
        &call,
        json!({"content": [{"type": "text", "text": "ok"}], "is_error": false}),
    );
    // It is not cut off: the turn comes to its end, and none follows.
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    let other = json!({"session_id": id, "text": "Something else", "client_id": "h"});
    assert_eq!(client.ask("goal.set", other)["goal"]["turns"], 1);
    until(&mut client, "reached");
    assert_eq!(
        client.ask("goal.clear", json!({"session_id": id}))["goal"],
        Value::Null
    );
    check(&client);
}

/// The goal that waits in the queue, by its id. A message sent as the turn before ends may wait there
/// for a moment as well.
fn queued(client: &mut Client) -> Value {
    let goal = |message: &Value| {
        let item = &message["params"]["payload"]["items"][0];
        let text = item["text"].as_str().unwrap_or_default();
        text.starts_with("/goal").then(|| item["id"].clone())
    };
    let waiting = client
        .until(|message| message["params"]["kind"] == "queue.changed" && goal(message).is_some());
    goal(&waiting).unwrap()
}

#[test]
fn a_goal_set_in_the_middle_of_another_turn_survives_its_interruption() {
    let dir = tempfile::tempdir().unwrap();
    let other = json!({"tools": [{"name": "Bash", "input": {"command": "sleep 100"}}]});
    let mut main = vec![other.clone()];
    main.extend(work("They pass."));
    main.push(other);
    let (mut client, id) = start(&dir, &main, &[done()]);
    client.answer = false;
    client.send(&id, "Wait a while");
    client.until(|m| m["method"] == "tool.call");
    set(&mut client, &id, json!({}));
    queued(&mut client);
    client.ask("turn.interrupt", json!({"session_id": id}));
    client.answer = true;
    let goal = until(&mut client, "reached");
    assert_eq!(
        (&goal["turns"], notes(&client)),
        (&json!(1), vec!["reached".to_owned()])
    );

    // Taken out of the queue, it is no goal: the agent never heard of it.
    // The call that was interrupted must not be taken for that of this turn.
    client.forget();
    client.answer = false;
    client.send(&id, "Wait again");
    client.until(|m| m["method"] == "tool.call");
    set(&mut client, &id, json!({}));
    let queued = queued(&mut client);
    let withdrawn = client.ask("queue.withdraw", json!({"session_id": id, "id": queued}));
    assert_eq!(withdrawn["text"], "/goal Make the tests pass");
    client.until(|m| {
        m["params"]["kind"] == "goal.changed" && m["params"]["payload"]["goal"].is_null()
    });
    check(&client);
}
