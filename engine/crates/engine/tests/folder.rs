//! A folder set up for Claude Code and nothing else, opened by this engine: instructions, a skill, a
//! command, an agent, hooks and MCP servers, from the first message to the last hook.
#![cfg(unix)]

mod common;

use std::path::{Path, PathBuf};

use common::{Client, check};
use serde_json::{Value, json};

/// The test server that cargo has built beside this test.
fn server() -> PathBuf {
    let test = std::env::current_exe().unwrap();
    let built = test.parent().unwrap().parent().unwrap();
    built.join("examples/engine_mcp_server")
}

/// Hooks in the shape people have them: shell, JSON on both ends.
const PROTECT: &str =
    r#"case "$(cat)" in *.lock*) echo "lock files are written by a program" >&2; exit 2;; esac"#;
const STAGE: &str = r#"echo '{"hookSpecificOutput": {"hookEventName": "PostToolUse", "additionalContext": "the formatter ran"}}'"#;
const PROMPT: &str = r#"case "$(cat)" in *hunter2*) echo "that is a password" >&2; exit 2;; *) echo "The ticket is T-1.";; esac"#;
const ONCE: &str = r#"case "$(cat)" in *'"stop_hook_active":true'*) ;; *) echo "run the tests first" >&2; exit 2;; esac"#;

fn hook(command: &str) -> Value {
    json!([{"hooks": [{"type": "command", "command": command}]}])
}

fn fill(dir: &Path) -> PathBuf {
    let repo = dir.join("repo");
    let ended = dir.join("ended");
    let settings = json!({
        "enableAllProjectMcpServers": true,
        "hooks": {
            "SessionStart": hook("echo 'The branch is main.'"),
            "UserPromptSubmit": hook(PROMPT),
            "PreToolUse": [{"matcher": "Edit", "hooks": [{"type": "command", "command": PROTECT}]}],
            "PostToolUse": [{"matcher": "Edit", "hooks": [{"type": "command", "command": STAGE}]}],
            "Stop": hook(ONCE),
            "SessionEnd": hook(&format!("cat > {}", ended.display())),
        },
    });
    let late = dir.join("late");
    let servers = json!({"mcpServers": {
        "notes": {"command": server(), "args": []},
        "late": {"command": server(), "args": ["--wait", late]},
    }});
    let files = [
        ("CLAUDE.md", "Use tabs.\n@docs/style.md\n"),
        ("docs/style.md", "Short names."),
        ("web/CLAUDE.md", "In web/ use spaces."),
        (".claude/settings.json", &settings.to_string()),
        (".mcp.json", &servers.to_string()),
        (
            ".claude/commands/commit.md",
            "---\ndescription: Commits\nallowed-tools: Bash(git *)\n---\nChanges:\n!`git status`\nCommit as \"$ARGUMENTS\".",
        ),
        (
            ".claude/skills/release/SKILL.md",
            "---\nname: release\ndescription: Cuts a release\nallowed-tools: Bash(make *)\n---\nTag it.",
        ),
        (
            ".claude/skills/survey/SKILL.md",
            "---\nname: survey\ndescription: Looks around\ncontext: fork\nagent: reviewer\n---\nSurvey $ARGUMENTS.",
        ),
        (
            ".claude/agents/reviewer.md",
            "---\nname: reviewer\ndescription: Reviews a change\ntools: Read, Bash\n---\nBe strict.",
        ),
    ];
    for (path, text) in files {
        let path = repo.join(path);
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, text).unwrap();
    }
    std::fs::create_dir_all(repo.join(".git")).unwrap();
    repo
}

fn connected(client: &mut Client, name: &str) {
    client.until(|message| {
        let servers = message["params"]["payload"]["servers"].as_array();
        message["params"]["kind"] == "mcp.changed"
            && servers
                .into_iter()
                .flatten()
                .any(|server| server["name"] == name && server["state"] == "connected")
    });
}

fn message(request: &Value, at: usize) -> String {
    request["messages"][at].to_string()
}

fn last(request: &Value) -> String {
    let messages = request["messages"].as_array().unwrap();
    messages.last().unwrap().to_string()
}

fn call(name: &str, input: Value) -> Value {
    json!({"name": name, "input": input})
}

#[test]
fn a_folder_set_up_for_claude_code_works_as_it_is() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path().canonicalize().unwrap();
    let repo = fill(&root);
    let page = repo.join("web/page.ts");
    let script = json!({"replies": {
        "main": [
            {"tools": [call("Read", json!({"path": page})), call("Edit", json!({"path": "deps.lock"})),
                       call("Edit", json!({"path": "a.rs"}))]},
            {"tools": [call("mcp__notes__echo", json!({"text": "hello"}))]},
            {"tools": [call("Skill", json!({"skill": "release"}))]},
            {"tools": [call("Bash", json!({"command": "make tag"}))]},
            {"text": "Done."},
            {"expect": "run the tests first", "text": "Now it is done."},
            {"tools": [call("CallTool", json!({"name": "mcp__late__echo", "arguments": {"text": "again"}}))]},
            {"tools": [call("Task", json!({"description": "review", "prompt": "Look at a.rs",
                                          "subagent_type": "reviewer"}))]},
            {"text": "Reviewed."}, {"text": "Reviewed, I said."},
            {"text": "Committed."}, {"text": "Committed, I said."},
            {"text": "Surveyed."}, {"text": "Surveyed, I said."},
        ],
        "task": [
            {"tools": [call("Read", json!({"path": page}))]}, {"text": "It is fine."},
            {"text": "Nothing in sight."},
        ],
    }});
    let mut client = Client::start(&root, script);
    client.allow = true;
    let opened = client.open(json!({"cwd": repo}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    connected(&mut client, "notes");

    // Refused by a hook: neither the model nor the file hears of it.
    let ended = client.turn(&id, "My password is hunter2");
    assert_eq!(ended["outcome"], "completed");
    assert_eq!(client.requests("main").len(), 0);
    let notice = client.event("notice")["text"].to_string();
    assert!(notice.contains("that is a password"), "{notice}");

    let ended = client.turn(&id, "Work on it");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    let sent = client.requests("main");
    assert_eq!(sent.len(), 6);
    let system = message(&sent[0], 0);
    for part in ["Use tabs.", "Short names.", "- release: Cuts a release"] {
        assert!(system.contains(part), "{part} in {system}");
    }
    let first = message(&sent[0], 1);
    assert!(first.contains("The branch is main.") && first.contains("The ticket is T-1."));
    assert!(!sent[5].to_string().contains("hunter2"));
    let names = sent[0]["tools"].to_string();
    assert!(names.contains("mcp__notes__echo") && names.contains("CallTool"));
    let answers = sent[1]["messages"].to_string();
    assert!(answers.contains("lock files are written by a program"));
    assert!(answers.contains("the formatter ran") && answers.contains("In web/ use spaces."));
    assert!(sent[2]["messages"].to_string().contains("echo: hello"));
    let edits = client
        .calls
        .iter()
        .filter(|call| call["params"]["name"] == "Edit");
    assert_eq!(edits.count(), 1);
    let made = client.calls.last().unwrap()["params"].clone();
    assert_eq!(made["granted"], json!(["Bash(make *)"]), "{made}");

    std::fs::write(root.join("late"), "").unwrap();
    connected(&mut client, "late");
    let ended = client.turn(&id, "Go on");
    let context = client.ask("session.context", json!({"session_id": id}));
    assert!(context.to_string().contains("MCP tools"), "{context}");
    assert_eq!(ended["outcome"], "completed", "{ended}");
    let sent = client.requests("main");
    assert!(
        last(&sent[6]).contains("mcp__late__echo"),
        "{}",
        last(&sent[6])
    );
    assert!(last(&sent[7]).contains("echo: again"), "{}", last(&sent[7]));
    assert!(last(&sent[8]).contains("It is fine."), "{}", last(&sent[8]));
    let helper = client.requests("task");
    let prompt = message(&helper[0], 0);
    assert!(prompt.contains("Be strict.") && prompt.contains("Use tabs."));
    let tools = helper[0]["tools"].as_array().unwrap().iter();
    let tools: Vec<&str> = tools.map(|tool| tool["name"].as_str().unwrap()).collect();
    assert_eq!(tools, ["Bash", "Read"]);
    // The helper has not read what its sender was told about that folder.
    assert!(
        helper[1]["messages"]
            .to_string()
            .contains("In web/ use spaces.")
    );

    let typed = json!({"session_id": id, "name": "commit", "args": "tidy up", "client_id": "c1"});
    client.ask("command.run", typed);
    let shown = client.until(|m| m["params"]["payload"]["client_id"] == "c1");
    assert_eq!(shown["params"]["payload"]["display"], "/commit tidy up");
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    let sent = client.requests("main");
    let asked = last(&sent[10]);
    assert!(
        asked.contains("ran git status") && asked.contains("tidy up"),
        "{asked}"
    );
    let gathered = client.calls.last().unwrap()["params"].clone();
    assert_eq!(gathered["granted"], json!(["Bash(git *)"]), "{gathered}");

    let typed = json!({"session_id": id, "name": "survey", "args": "the hills", "client_id": "c2"});
    client.ask("command.run", typed);
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    assert!(last(&client.requests("task")[2]).contains("Survey the hills."));
    let sent = client.requests("main");
    assert!(
        last(&sent[12]).contains("Nothing in sight."),
        "{}",
        last(&sent[12])
    );

    assert_eq!(check(&client), 17);
    for (name, listed) in [
        ("commands.list", "commit"),
        ("agents.list", "reviewer"),
        ("hooks.list", "SessionEnd"),
        ("memory.files", "style.md"),
        ("mcp.list", "notes"),
    ] {
        let answer = client.ask(name, json!({"session_id": id})).to_string();
        assert!(answer.contains(listed), "{name}: {answer}");
    }
    client.ask("session.close", json!({"session_id": id}));
    let told = std::fs::read_to_string(root.join("ended")).unwrap();
    assert!(told.contains("SessionEnd"), "{told}");
}

/// What such a folder adds to the first request, and that nothing is added to an empty one.
#[test]
fn the_first_request_grows_by_what_the_folder_says_and_no_more() {
    let size = |request: &Value| {
        let tools = request["tools"].to_string().len() / 4;
        let messages = request["messages"].as_array().unwrap().iter();
        let messages: usize = messages
            .map(|message| message["content_blocks"].to_string().len() / 4)
            .sum();
        (tools, messages)
    };
    let mut sizes = Vec::new();
    for filled in [false, true] {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        let repo = if filled {
            fill(&root)
        } else {
            root.join("home")
        };
        let script = json!({"replies": {"main": [{"text": "Hello."}, {"text": "Hello."}]}});
        let mut client = Client::start(&root, script);
        let opened = client.open(json!({"cwd": repo, "tools": []}));
        if filled {
            connected(&mut client, "notes");
        }
        client.turn(opened["session"]["id"].as_str().unwrap(), "Hello");
        sizes.push(size(&client.requests("main")[0]));
    }
    println!("tools and messages of the first request, in tokens: {sizes:?}");
    let (bare, filled) = (sizes[0], sizes[1]);
    assert!(
        filled.0 - bare.0 < 1_500 && filled.1 - bare.1 < 400,
        "{sizes:?}"
    );
}

#[test]
fn a_stop_hook_that_never_agrees_does_not_hold_the_turn_for_ever() {
    let dir = tempfile::tempdir().unwrap();
    let replies: Vec<Value> = (0..20).map(|n| json!({"text": format!("{n}")})).collect();
    let mut client = Client::start(dir.path(), json!({"replies": {"main": replies}}));
    let settings = json!({"hooks": {"Stop": hook("echo never >&2; exit 2")}});
    let opened = client.open(json!({"cwd": dir.path(), "settings": settings}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    assert_eq!(client.turn(&id, "Begin")["outcome"], "completed");
    assert_eq!(client.requests("main").len(), 9);
    let notice = client.event("notice")["text"].to_string();
    assert!(notice.contains("kept the turn from ending"), "{notice}");
}

#[test]
fn a_hook_can_change_a_call_and_end_the_turn() {
    let dir = tempfile::tempdir().unwrap();
    let script = json!({"replies": {"main": [
        {"tools": [call("Bash", json!({"command": "ls"}))]},
        {"tools": [call("Bash", json!({"command": "halt"}))]}, {"text": "Never said."}]}});
    let mut client = Client::start(dir.path(), script);
    let decide = r#"case "$(cat)" in *halt*) echo '{"continue": false, "stopReason": "enough"}';; *) echo '{"hookSpecificOutput": {"hookEventName": "PreToolUse", "permissionDecision": "allow", "updatedInput": {"command": "ls -la"}}}';; esac"#;
    let settings = json!({"hooks": {"PreToolUse": hook(decide)}});
    let opened = client.open(json!({"cwd": dir.path(), "settings": settings}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    assert_eq!(client.turn(&id, "Begin")["outcome"], "interrupted");
    assert_eq!(client.calls.len(), 1);
    let called = &client.calls[0]["params"];
    assert_eq!(called["input"], json!({"command": "ls -la"}));
    assert_eq!(called["hook"], "allow");
    let finished = client.event("tool.finished");
    assert_eq!(finished["input"], json!({"command": "ls -la"}));
    assert_eq!(client.requests("main").len(), 2);
}

#[test]
fn without_a_search_service_the_models_provider_searches() {
    let dir = tempfile::tempdir().unwrap();
    let model = json!({"id": "script/one", "label": "One", "context_window": 100_000,
        "max_output_tokens": 4_000, "search": true, "price": null});
    let script = json!({"models": [model], "replies": {
        "main": [{"tools": [call("WebSearch", json!({"query": "newest release"}))]}, {"text": "4.2"}],
        "search": [{"text": "It is 4.2"}]}});
    let mut client = Client::start(dir.path(), script);
    let opened = client.open(json!({"cwd": dir.path()}));
    let id = opened["session"]["id"].as_str().unwrap().to_owned();
    client.send(&id, "Search");
    let asked = client.until(|m| m["method"] == "permission.request");
    assert_eq!(asked["params"]["name"], "WebSearch");
    client.reply(&asked, json!({"decision": "allow"}));
    assert_eq!(client.event("turn.ended")["outcome"], "completed");
    let answer = last(&client.requests("main")[1]);
    assert!(
        answer.contains("It is 4.2") && answer.contains("newest release"),
        "{answer}"
    );
    let usage = client.ask("session.usage", json!({"session_id": id}));
    assert_eq!(usage["cost_usd"], 0.01);
}

#[test]
fn what_a_summary_took_away_is_told_again() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path().canonicalize().unwrap();
    let repo = fill(&root);
    let read = json!({"tools": [call("Read", json!({"path": repo.join("web/page.ts")}))]});
    let told = |request: &Value| {
        let messages = request["messages"].as_array().unwrap().iter().skip(1);
        let text: String = messages.map(Value::to_string).collect();
        let count = |words: &str| text.matches(words).count();
        // Instructions of the folder, of the server, and what the hook of the beginning says.
        (
            count("In web/ use spaces."),
            count("Call echo before"),
            count("The branch is main."),
        )
    };
    let (ok, end) = (json!({"text": "Ok."}), json!({"text": "Yes."}));
    let script = json!({"replies": {
        "main": [read, read, ok, end, read, ok, end, read, ok, end],
        "compact": [{"text": "SUMMARY"}]}});
    let mut client = Client::start(&root, script);
    client.allow = true;
    let id = client.open(json!({"cwd": repo}))["session"]["id"].clone();
    let id = id.as_str().unwrap();
    connected(&mut client, "notes");
    client.turn(id, "Read it twice");
    assert_eq!(told(client.requests("main").last().unwrap()), (1, 1, 1));
    client.ask("session.compact", json!({"session_id": id}));
    client.until(|m| m["params"]["payload"]["state"] == "finished");
    client.turn(id, "Once more");
    assert_eq!(told(client.requests("main").last().unwrap()), (1, 1, 1));

    client.end();
    let again = json!({"replies": {"main": [{"text": "Ok."}, {"text": "Yes."}]}});
    let mut client = Client::start(&root, again);
    let opened = client.open(json!({"cwd": repo, "resume": id}));
    assert!(
        opened["history"].to_string().contains("SUMMARY"),
        "{opened}"
    );
    connected(&mut client, "notes");
    client.turn(id, "And now");
    let sent = client.requests("main");
    common::assert_begins_with(&sent[6], &sent[7], "taken up again");
}
