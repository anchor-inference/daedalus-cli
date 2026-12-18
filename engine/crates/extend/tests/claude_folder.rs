//! A folder that is set up for Claude Code and knows nothing of this program, used through the
//! crate's interface from the first prompt to the end of the session.
#![cfg(unix)]

use std::path::Path;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
use dae_extend::{
    Ask, Env, Event, Expand, Extensions, Fork, Gate, HookEvent, Host, Moment, Permission, Roots,
    Scope, Search, ServerState, Verdict,
};
use serde_json::{Value, json};

/// Allows everything and writes down what it ran.
#[derive(Default)]
struct Engine {
    ran: Mutex<Vec<String>>,
}

#[async_trait]
impl Gate for Engine {
    async fn permit(&self, _: Ask) -> Verdict {
        Verdict::Allow
    }
}

#[async_trait]
impl Host for Engine {
    async fn ask_small(&self, _: &str, _: String) -> Result<String, String> {
        Err("no small model".to_owned())
    }

    async fn shell(&self, _: &str, command: &str, _: &[String]) -> Result<String, String> {
        self.ran.lock().unwrap().push(command.to_owned());
        Ok("M main.rs\n".to_owned())
    }

    async fn read(&self, _: &str, path: &Path) -> Result<String, String> {
        std::fs::read_to_string(path).map_err(|error| error.to_string())
    }

    async fn search(&self, _: &str, _: Search) -> Result<Option<String>, String> {
        Err("no search".to_owned())
    }

    fn notice(&self, _: &str) {}

    async fn fork(&self, _: Fork) -> Result<String, String> {
        Err("no subagents".to_owned())
    }
}

/// The test server that cargo has built beside this test.
fn server() -> String {
    let test = std::env::current_exe().unwrap();
    let built = test
        .parent()
        .unwrap()
        .parent()
        .unwrap()
        .join("examples/mcp_server");
    built.to_string_lossy().into_owned()
}

fn fill(root: &Path) {
    let settings = json!({
        "permissions": {"allow": ["Bash(npm run *)"], "deny": ["Read(./.env)"]},
        "env": {"STAGE": "test"},
        "enableAllProjectMcpServers": true,
        "hooks": {
            "PreToolUse": [{"matcher": "Edit|Write", "hooks": [{
                "type": "command",
                "command": "\"$CLAUDE_PROJECT_DIR\"/.claude/hooks/protect.sh",
            }]}],
            "PostToolUse": [{"matcher": "Write", "hooks": [{
                "type": "command", "command": "echo \"{\\\"hookSpecificOutput\\\": {\\\"hookEventName\\\": \\\"PostToolUse\\\", \\\"additionalContext\\\": \\\"stage $STAGE\\\"}}\"",
            }]}],
            "SessionStart": [{"hooks": [{"type": "command", "command": "echo 'Branch: main'"}]}],
        },
        "statusLine": {"type": "command", "command": "something of its own"},
    });
    let mcp = json!({"mcpServers": {"notes": {"command": "${SERVER}", "args": []}}});
    let hook = "#!/bin/sh\npath=$(sed 's/.*\"file_path\":\"\\([^\"]*\\)\".*/\\1/')\n\
                case \"$path\" in *.lock) echo \"$path is written by a program\" >&2; exit 2;; esac\n";
    let files = [
        ("repo/CLAUDE.md", "Use tabs.\n@docs/style.md\n"),
        ("repo/docs/style.md", "Short names."),
        ("repo/web/CLAUDE.md", "In web/ use spaces."),
        (
            "repo/.claude/rules/tests.md",
            "---\npaths: '**/*_test.rs'\n---\nName tests well.",
        ),
        ("repo/.claude/settings.json", &settings.to_string()),
        ("repo/.claude/hooks/protect.sh", hook),
        (
            "repo/.claude/commands/commit.md",
            "---\ndescription: Commits\nargument-hint: [message]\nallowed-tools: Bash(git *)\n---\n\
          Changes:\n!`git status --short`\nCommit as \"$ARGUMENTS\".",
        ),
        (
            "repo/.claude/skills/release/SKILL.md",
            "---\nname: release\ndescription: Cuts a release\n---\nTag it.",
        ),
        (
            "repo/.claude/agents/reviewer.md",
            "---\nname: reviewer\ndescription: Reviews\ntools: Read, Grep\nmodel: sonnet\n---\nBe strict.",
        ),
        ("repo/.mcp.json", &mcp.to_string()),
        (".claude/CLAUDE.md", "Answer briefly."),
    ];
    for (path, text) in files {
        let path = root.join(path);
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, text).unwrap();
    }
    std::fs::create_dir_all(root.join("repo/.git")).unwrap();
    use std::os::unix::fs::PermissionsExt;
    let hook = root.join("repo/.claude/hooks/protect.sh");
    std::fs::set_permissions(hook, std::fs::Permissions::from_mode(0o755)).unwrap();
}

fn roots(root: &Path) -> Roots {
    let mut env: Vec<(String, String)> = vec![("SERVER".to_owned(), server())];
    env.push(("PATH".to_owned(), std::env::var("PATH").unwrap()));
    Roots {
        cwd: root.join("repo"),
        config_dir: root.join("config"),
        data_dir: root.join("data"),
        home: Some(root.to_owned()),
        env: env.into_iter().collect::<Env>(),
        credentials: Default::default(),
        command_line: Default::default(),
    }
}

#[tokio::test]
async fn it_works_as_it_is() {
    let folder = tempfile::tempdir().unwrap();
    let root = folder.path().canonicalize().unwrap();
    fill(&root);
    let extensions = Extensions::load(roots(&root), true);
    assert_eq!(extensions.notices(), []);
    let host = Arc::new(Engine::default());
    let toolbox = extensions.toolbox(host.clone());
    let mcp = extensions.mcp();
    mcp.start();
    mcp.settled(Duration::from_secs(20)).await;
    toolbox.begin(200_000);

    // The system prompt.
    let text = extensions.instructions_text();
    for part in ["Answer briefly.", "Use tabs.", "Short names."] {
        assert!(text.contains(part), "{part} is not in {text}");
    }
    assert!(!text.contains("spaces") && !text.contains("Name tests"));
    assert_eq!(
        extensions.skill_index(1_000).unwrap(),
        "- release: Cuts a release\n- commit: Commits"
    );

    // Settings.
    let config = extensions.config();
    assert_eq!(config.permissions.allow, ["Bash(npm run *)"]);
    assert_eq!(config.permissions.deny, ["Read(./.env)"]);

    // The hooks, with the environment and the folder they expect.
    let hooks = extensions.hooks();
    let moment = Moment {
        session_id: "s1".to_owned(),
        transcript_path: root.join("data/s1.jsonl"),
        cwd: root.join("repo"),
        permission_mode: "default".to_owned(),
        prompt_id: None,
        effort: None,
        agent: None,
    };
    let start = HookEvent::SessionStart {
        source: "startup".into(),
        model: "m".into(),
    };
    assert_eq!(hooks.run(&moment, &start).await.context, ["Branch: main"]);
    let input = |path: &str| json!({"file_path": path}).as_object().unwrap().clone();
    let before = |path: &str| HookEvent::PreToolUse {
        name: "Write".into(),
        input: input(path),
        call_id: "c1".into(),
    };
    let stopped = hooks.run(&moment, &before("Cargo.lock")).await;
    assert_eq!(
        stopped.blocked.as_deref(),
        Some("Cargo.lock is written by a program")
    );
    let passed = hooks.run(&moment, &before("main.rs")).await;
    assert_eq!(
        (passed.blocked, passed.permission),
        (None, None::<Permission>)
    );
    let after = HookEvent::PostToolUse {
        name: "Write".into(),
        input: input("main.rs"),
        call_id: "c1".into(),
        response: Value::Null,
        duration_ms: 1,
    };
    assert_eq!(hooks.run(&moment, &after).await.context, ["stage test"]);
    assert!(!hooks.any(Event::Stop));

    // What a touched file brings.
    let told = extensions.touched(Path::new("web/a.ts")).unwrap();
    assert!(told.contains("In web/ use spaces."));
    let told = extensions.touched(Path::new("src/a_test.rs")).unwrap();
    assert!(told.contains("Name tests well.") && !told.contains("spaces"));

    // A command, an agent, a server.
    let request = Expand {
        session_id: "s1",
        name: "commit",
        args: "fix it",
        effort: "",
        host: &*host,
    };
    let sent = extensions.expand(request).await.unwrap();
    assert_eq!(sent.text, "Changes:\nM main.rs\nCommit as \"fix it\".");
    assert_eq!(sent.skill.unwrap().allowed_tools, ["Bash(git *)"]);
    assert_eq!(*host.ran.lock().unwrap(), ["git status --short"]);
    let reviewer = extensions.agent("reviewer").unwrap();
    assert!(reviewer.admits("Read") && !reviewer.admits("Bash"));
    assert!(extensions.agent("Explore").is_some());
    let server = &mcp.list()[0];
    assert_eq!((&*server.name, server.scope), ("notes", Scope::Project));
    assert_eq!(server.state, ServerState::Connected, "{server:?}");
    assert!(
        toolbox
            .tools()
            .iter()
            .filter(|tool| tool.always_load())
            .count()
            > 8
    );
    let names: Vec<String> = extensions
        .commands()
        .into_iter()
        .map(|it| it.name)
        .collect();
    assert_eq!(names, ["release", "commit", "mcp__notes__review"]);
    mcp.stop().await;
}

/// The same folder before the person has vouched for it: its words and none of its programs.
#[tokio::test]
async fn a_strange_folder_starts_nothing() {
    let folder = tempfile::tempdir().unwrap();
    let root = folder.path().canonicalize().unwrap();
    fill(&root);
    let extensions = Extensions::load(roots(&root), false);
    assert!(extensions.instructions_text().contains("Use tabs."));
    assert!(extensions.mcp().list().is_empty());
    assert!(extensions.hooks().list().is_empty());
    assert!(extensions.config().env.is_empty());
    assert!(extensions.config().permissions.allow.is_empty());
}
