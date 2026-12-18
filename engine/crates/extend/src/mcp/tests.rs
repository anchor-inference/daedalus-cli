//! The hub, its tools and the sign-in against a real server process and a real HTTP server.

#[allow(dead_code)]
#[path = "../../examples/mcp_server.rs"]
mod server;

use std::sync::{Arc, Mutex};
use std::time::Duration;

use protocore::contracts::types::records::ToolResult;
use serde_json::{Value, json};
use wiremock::matchers::{body_string_contains, method, path};
use wiremock::{Match, Mock, MockServer, Request, Respond, ResponseTemplate};

use super::tools::{McpTool, ResourceTool};
use super::{McpHub, ServerState, Toolbox};
use crate::Extensions;
use crate::host::Call;
use crate::testing::{Asked, Folder, ScriptedHost};

/// Where cargo puts the examples, which it builds before it runs the tests.
fn program() -> String {
    let tests = std::env::current_exe().unwrap();
    let name = format!("mcp_server{}", std::env::consts::EXE_SUFFIX);
    let path = tests
        .parent()
        .unwrap()
        .parent()
        .unwrap()
        .join("examples")
        .join(name);
    assert!(
        path.is_file(),
        "run `cargo build --examples` first: {} is missing",
        path.display()
    );
    path.to_string_lossy().into_owned()
}

fn folder(servers: Value) -> Folder {
    let folder = Folder::new();
    folder.write(
        "config/config.json",
        &json!({"mcp_servers": servers}).to_string(),
    );
    folder
}

struct Session {
    extensions: Arc<Extensions>,
    hub: Arc<McpHub>,
    toolbox: Arc<Toolbox>,
    host: Arc<ScriptedHost>,
    folder: Folder,
}

/// A session with these servers, not started.
fn session(servers: Value) -> Session {
    let folder = folder(servers);
    let host = ScriptedHost::allowing();
    let extensions = Extensions::load(folder.roots("repo"), true);
    let (hub, toolbox) = (extensions.mcp(), extensions.toolbox(host.clone()));
    Session {
        extensions,
        hub,
        toolbox,
        host,
        folder,
    }
}

async fn started(servers: Value) -> Session {
    let session = session(servers);
    session.hub.start();
    session.hub.settled(Duration::from_secs(20)).await;
    session
}

impl Session {
    fn tool(&self, name: &str) -> Option<Arc<McpTool>> {
        self.toolbox
            .of_servers()
            .into_iter()
            .find(|it| it.offered.definition.name == name)
    }

    async fn call(&self, name: &str, input: Value) -> ToolResult {
        let Value::Object(input) = input else {
            panic!("an object")
        };
        let (hub, host) = (self.hub.clone(), self.host.clone());
        match name {
            "ToolSearch" => self.toolbox.search().run(call(), input).await,
            "ListMcpResourcesTool" => {
                ResourceTool {
                    hub,
                    host,
                    reads: false,
                }
                .run(call(), input)
                .await
            }
            "ReadMcpResourceTool" => {
                ResourceTool {
                    hub,
                    host,
                    reads: true,
                }
                .run(call(), input)
                .await
            }
            _ => {
                let tool = self.tool(name).unwrap_or_else(|| panic!("no tool {name}"));
                tool.run(call(), input).await
            }
        }
    }

    /// Names of the servers' tools the model has in its list.
    fn listed(&self) -> Vec<String> {
        let listed = self
            .toolbox
            .of_servers()
            .into_iter()
            .filter(|tool| tool.listed);
        listed
            .map(|tool| tool.offered.definition.name.clone())
            .collect()
    }

    async fn until(&self, done: impl Fn(&McpHub) -> bool) {
        let mut changes = self.hub.changes();
        let waiting = async {
            while !done(&self.hub) {
                changes.changed().await.unwrap();
            }
        };
        let waited = tokio::time::timeout(Duration::from_secs(20), waiting).await;
        assert!(waited.is_ok(), "{:?}", self.hub.list());
    }
}

fn call() -> Call {
    Call {
        session_id: "s1".to_owned(),
        call_id: "c1".to_owned(),
    }
}

fn local() -> Value {
    json!({"test": {"command": program()}})
}

fn state(hub: &McpHub) -> ServerState {
    hub.list()[0].state
}

#[tokio::test]
async fn a_local_server_gives_tools_prompts_and_resources() {
    let session = started(json!({"my server": {
        "command": program(), "env": {"GREETING": "hello ${NAME:-you}"},
        "disabled_tools": ["end"],
    }}))
    .await;
    let info = &session.hub.list()[0];
    assert_eq!(
        (info.state, info.needs_auth),
        (ServerState::Connected, false),
        "{info:?}"
    );
    assert!(info.tools.contains(&"echo".to_owned()) && !info.tools.contains(&"end".to_owned()));

    let result = session
        .call("mcp__my_server__echo", json!({"text": "one"}))
        .await;
    assert_eq!(
        (result.content.as_str(), result.is_error),
        ("echo: one", false)
    );
    let Some(Asked::Permit(ask)) = session.host.asked().pop() else {
        panic!("not asked")
    };
    assert_eq!(
        (ask.name.as_str(), ask.read_only),
        ("mcp__my_server__echo", true)
    );

    let result = session
        .call("mcp__my_server__variable", json!({"name": "GREETING"}))
        .await;
    assert_eq!(result.content, "hello you");
    let result = session.call("mcp__my_server__broken", json!({})).await;
    assert_eq!(
        (result.content.as_str(), result.is_error),
        ("it broke", true)
    );
    let result = session.call("mcp__my_server__structured", json!({})).await;
    assert_eq!(result.content, r#"{"degrees":21}"#);
    let result = session.call("mcp__my_server__picture", json!({})).await;
    assert_eq!((result.images.len(), result.content.as_str()), (1, ""));

    let commands = session.extensions.commands();
    let prompt = commands.iter().find(|it| it.source == "mcp").unwrap();
    assert_eq!(prompt.name, "mcp__my_server__review");
    assert_eq!(prompt.args, "<file> [focus]");
    let text = session
        .hub
        .prompt(&prompt.name, "a.rs speed and size")
        .await
        .unwrap()
        .unwrap();
    assert_eq!(text, r#"Review "a.rs" for "speed and size""#);
    assert!(session.hub.prompt(&prompt.name, "").await.unwrap().is_err());

    let listed = session.call("ListMcpResourcesTool", json!({})).await;
    assert!(
        listed.content.contains("my server: notes://today"),
        "{}",
        listed.content
    );
    let input = json!({"server": "my server", "uri": "notes://today"});
    assert_eq!(
        session.call("ReadMcpResourceTool", input).await.content,
        "Buy milk"
    );
}

#[tokio::test]
async fn a_long_answer_is_kept_in_a_file() {
    let session = started(local()).await;
    let result = session.call("mcp__test__long", json!({})).await;
    assert!(result.content.len() < 6_000);
    let path = session.folder.path("data/outputs/s1/c1.txt");
    assert!(result.content.contains(&*path.to_string_lossy()));
    assert_eq!(
        std::fs::read_to_string(&path).unwrap().lines().count(),
        4_000
    );
}

#[tokio::test]
async fn a_refused_call_does_not_reach_the_server() {
    let folder = folder(local());
    let extensions = Extensions::load(folder.roots("repo"), true);
    let toolbox = extensions.toolbox(ScriptedHost::refusing("Not today."));
    extensions.mcp().start();
    extensions.mcp().settled(Duration::from_secs(20)).await;
    let tools = toolbox.of_servers();
    let end = tools
        .iter()
        .find(|it| it.offered.own_name == "end")
        .unwrap();
    let result = end.run(call(), Default::default()).await;
    assert_eq!(
        (result.content.as_str(), result.is_error),
        ("Not today.", true)
    );
    assert_eq!(state(&extensions.mcp()), ServerState::Connected);
}

#[tokio::test]
async fn a_server_that_starts_late_does_not_change_the_list() {
    let gate = Folder::new();
    let open = gate.path("open");
    let session = session(json!({"late": {"command": program(), "args": ["--wait", open]}}));
    session.hub.start();
    session.toolbox.begin(200_000);
    let before = session.listed();
    assert!(before.is_empty());
    assert_eq!(
        session.toolbox.tools().len(),
        3,
        "WebFetch, WebSearch and ToolSearch"
    );

    std::fs::write(&open, "").unwrap();
    // It is found although it was still starting when the model began to look.
    let found = session
        .call("ToolSearch", json!({"query": "say the text again"}))
        .await;
    assert!(
        found.content.starts_with("mcp__late__echo: Says"),
        "{}",
        found.content
    );
    assert!(
        found.content.contains(r#""text":{"type":"string"}"#),
        "{}",
        found.content
    );
    assert_eq!(session.listed(), before);
    assert!(
        session
            .tool("mcp__late__echo")
            .is_some_and(|tool| !tool.listed)
    );
    assert!(session.toolbox.find("mcp__late__echo").is_some());
    assert!(session.toolbox.find("ReadMcpResourceTool").is_some());
    assert!(session.toolbox.find("mcp__late__other").is_none());
    assert!(
        session
            .toolbox
            .take_instructions()
            .unwrap()
            .contains("Call echo before")
    );
    assert_eq!(session.toolbox.take_instructions(), None);

    // A conversation that begins now has them in its list.
    session.toolbox.begin(200_000);
    assert!(session.listed().contains(&"mcp__late__echo".to_owned()));
    let found = session
        .call("ToolSearch", json!({"select": ["mcp__late__echo"]}))
        .await;
    assert!(
        found
            .content
            .ends_with("(In your list: call it by itself.)"),
        "{}",
        found.content
    );
}

#[tokio::test]
async fn schemas_that_take_too_much_room_wait_until_they_are_wanted() {
    let mut servers = local();
    servers["always"] =
        json!({"command": program(), "alwaysLoad": true, "enabled_tools": ["echo"]});
    let session = started(servers).await;
    session.toolbox.begin(1_000);
    assert_eq!(session.listed(), ["mcp__always__echo"]);
    let result = session
        .call(
            "ToolSearch",
            json!({"query": "select:mcp__test__long,nothing"}),
        )
        .await;
    assert!(
        result.content.contains("mcp__test__long: Writes"),
        "{}",
        result.content
    );
    assert!(
        result.content.contains("There is no nothing."),
        "{}",
        result.content
    );
    let group = session.call("ToolSearch", json!({"group": "test"})).await;
    assert_eq!(group.content.matches("Arguments: ").count(), 8);
}

#[tokio::test]
async fn a_tool_that_is_added_later_can_be_found() {
    let session = started(local()).await;
    session.toolbox.begin(200_000);
    let before = session.listed();
    session.call("mcp__test__grow", json!({})).await;
    session
        .until(|hub| hub.list()[0].tools.contains(&"grown".to_owned()))
        .await;
    assert_eq!(session.listed(), before);
    let found = session
        .call("ToolSearch", json!({"query": "remove calendar entry"}))
        .await;
    assert!(
        found.content.starts_with("mcp__test__grown"),
        "{}",
        found.content
    );
}

#[tokio::test]
async fn a_local_server_that_ended_is_started_by_the_next_call() {
    let session = started(local()).await;
    session.toolbox.begin(200_000);
    let result = session.call("mcp__test__end", json!({})).await;
    assert!(result.is_error);
    session
        .until(|hub| state(hub) != ServerState::Connecting)
        .await;
    let result = session
        .call("mcp__test__echo", json!({"text": "back"}))
        .await;
    assert_eq!(result.content, "echo: back");
}

#[tokio::test]
async fn a_server_that_fails_says_why_in_its_own_words() {
    let session = started(json!({
        "bad": {"command": program(), "args": ["--fail", "API_KEY is not set"]},
        "gone": {"command": "/nowhere/server", "env": {"KEY": "${NOWHERE_KEY}"}},
        "lost": {"type": "http", "url": format!("{}/lost", remote().await.uri())},
        "silent": {"command": "true"},
    }))
    .await;
    let list = session.hub.list();
    assert_eq!(list[0].state, ServerState::Failed);
    assert_eq!(list[0].error.as_deref(), Some("API_KEY is not set"));
    assert!(
        list[1]
            .error
            .as_deref()
            .unwrap()
            .contains("`/nowhere/server` could not be started")
    );
    assert!(
        list[1]
            .error
            .as_deref()
            .unwrap()
            .ends_with("(NOWHERE_KEY is not set)")
    );
    assert_eq!(
        list[2].error.as_deref(),
        Some("it answered HTTP 404 Not Found")
    );
    assert!(
        list[3]
            .error
            .as_deref()
            .unwrap()
            .starts_with("it ended or spoke no MCP")
    );
    let found = session
        .call("ToolSearch", json!({"query": "anything"}))
        .await;
    assert!(
        found.content.contains("Not searched: bad is not available"),
        "{}",
        found.content
    );
}

#[tokio::test]
async fn a_server_is_turned_off_for_its_folder_and_stays_off() {
    let session = started(local()).await;
    session.hub.set_enabled("test", false).unwrap();
    session
        .until(|hub| state(hub) == ServerState::Disabled)
        .await;
    assert!(session.tool("mcp__test__echo").is_none());
    assert!(session.hub.restart("test").is_err());

    let again = Extensions::load(session.folder.roots("repo"), true);
    assert_eq!(state(&again.mcp()), ServerState::Disabled);
    let elsewhere = Extensions::load(session.folder.roots("other"), true);
    assert_eq!(state(&elsewhere.mcp()), ServerState::Connecting);

    session.hub.set_enabled("test", true).unwrap();
    session
        .until(|hub| state(hub) == ServerState::Connected)
        .await;
}

#[cfg(unix)]
#[tokio::test]
async fn servers_end_with_the_session() {
    let folder = Folder::new();
    let note = folder.path("pid");
    let script = format!("echo $$ > '{}'; exec '{}'", note.display(), program());
    let session = started(json!({"test": {"command": "/bin/sh", "args": ["-c", script]}})).await;
    let pid = std::fs::read_to_string(&note).unwrap();
    let process = std::path::Path::new("/proc").join(pid.trim());
    if !std::path::Path::new("/proc/self").exists() {
        return;
    }
    assert!(process.exists());
    session.hub.stop().await;
    assert!(!process.exists());
}

/// Puts the test server behind HTTP, one answer to each request and no stream.
struct Web(Arc<Mutex<server::Server>>);

impl Respond for Web {
    fn respond(&self, request: &Request) -> ResponseTemplate {
        let message: Value = serde_json::from_slice(&request.body).unwrap();
        match self.0.lock().unwrap().handle(&message).pop() {
            Some(answer) => ResponseTemplate::new(200).set_body_json(answer),
            None => ResponseTemplate::new(202),
        }
    }
}

/// No header `Authorization: Bearer good`.
struct Stranger;

impl Match for Stranger {
    fn matches(&self, request: &Request) -> bool {
        request
            .headers
            .get("authorization")
            .is_none_or(|it| it != "Bearer good")
    }
}

async fn remote() -> MockServer {
    let web = MockServer::start().await;
    Mock::given(method("POST"))
        .and(path("/mcp"))
        .respond_with(Web(Arc::default()))
        .with_priority(9)
        .mount(&web)
        .await;
    Mock::given(method("GET"))
        .and(path("/mcp"))
        .respond_with(ResponseTemplate::new(405))
        .mount(&web)
        .await;
    web
}

async fn locked() -> MockServer {
    let web = remote().await;
    let metadata = format!("{}/.well-known/oauth-protected-resource", web.uri());
    let challenge = format!("Bearer resource_metadata=\"{metadata}\"");
    Mock::given(path("/mcp"))
        .and(Stranger)
        .respond_with(ResponseTemplate::new(401).insert_header("WWW-Authenticate", &*challenge))
        .with_priority(1)
        .mount(&web)
        .await;
    web
}

#[tokio::test]
async fn a_remote_server_gets_the_headers() {
    let web = locked().await;
    let servers = json!({"web": {
        "type": "http", "url": format!("{}/mcp", web.uri()),
        "headers": {"Authorization": "Bearer ${KEY:-good}"},
    }});
    let session = started(servers).await;
    assert_eq!(
        state(&session.hub),
        ServerState::Connected,
        "{:?}",
        session.hub.list()
    );
    let result = session.call("mcp__web__echo", json!({"text": "far"})).await;
    assert_eq!(result.content, "echo: far");
}

#[tokio::test]
async fn a_refused_key_is_not_answered_with_a_browser() {
    let web = locked().await;
    let servers = json!({"web": {
        "type": "http", "url": format!("{}/mcp", web.uri()),
        "headers": {"Authorization": "Bearer old"},
    }});
    let info = started(servers).await.hub.list().remove(0);
    assert_eq!((info.state, info.needs_auth), (ServerState::Failed, false));
    assert_eq!(info.error.as_deref(), Some("refused the configured key"));
}

#[cfg(unix)]
#[tokio::test]
async fn headers_may_come_from_a_command() {
    let web = locked().await;
    let servers = json!({"web": {
        "type": "http", "url": format!("{}/mcp", web.uri()),
        "headersHelper": r#"echo '{"Authorization": "Bearer good"}'"#,
    }});
    let session = started(servers).await;
    assert_eq!(
        state(&session.hub),
        ServerState::Connected,
        "{:?}",
        session.hub.list()
    );
}

/// Puts up a place to sign in. `first` is what the browser's code is exchanged for.
async fn authority(web: &MockServer, first: Value) {
    let at = web.uri();
    let resource = json!({"resource": format!("{at}/mcp"), "authorization_servers": [at]});
    let about = json!({
        "issuer": at, "authorization_endpoint": format!("{at}/authorize"),
        "token_endpoint": format!("{at}/token"), "registration_endpoint": format!("{at}/register"),
        "response_types_supported": ["code"], "code_challenge_methods_supported": ["S256"],
    });
    let client = json!({"client_id": "client", "redirect_uris": ["http://localhost/callback"]});
    for (place, answer) in [
        ("/.well-known/oauth-protected-resource", resource),
        ("/.well-known/oauth-authorization-server", about),
        ("/register", client),
    ] {
        Mock::given(path(place))
            .respond_with(ResponseTemplate::new(200).set_body_json(answer))
            .mount(web)
            .await;
    }
    Mock::given(path("/token"))
        .and(body_string_contains("code_verifier="))
        .and(body_string_contains("code=given"))
        .respond_with(ResponseTemplate::new(200).set_body_json(first))
        .expect(1)
        .mount(web)
        .await;
}

/// Signs in as the browser would.
async fn sign_in(hub: &McpHub) {
    let address = reqwest::Url::parse(&hub.login("web").await.unwrap()).unwrap();
    let asked = |name: &str| {
        let mut pairs = address.query_pairs();
        pairs.find(|(key, _)| key == name).unwrap().1.into_owned()
    };
    assert_eq!(asked("code_challenge_method"), "S256");
    let (back, state) = (asked("redirect_uri"), asked("state"));
    let browser = reqwest::Client::builder().no_proxy().build().unwrap();
    // Somebody else on the machine knocks first, and the sign-in goes on.
    let wrong = browser.get(format!("{back}?code=evil&state=guess"));
    assert_eq!(wrong.send().await.unwrap().status(), 400);
    let right = browser.get(format!("{back}?code=given&state={state}"));
    assert_eq!(right.send().await.unwrap().status(), 200);
}

#[tokio::test]
async fn a_sign_in_connects_the_server_and_is_kept() {
    let web = locked().await;
    let at = web.uri();
    let token = json!({"access_token": "good", "token_type": "Bearer", "expires_in": 3600});
    authority(&web, token).await;
    let servers = json!({"web": {"type": "http", "url": format!("{at}/mcp")}});
    let session = started(servers).await;
    let info = &session.hub.list()[0];
    assert_eq!(
        (info.state, info.needs_auth),
        (ServerState::Failed, true),
        "{info:?}"
    );
    let found = session.call("ToolSearch", json!({"query": "echo"})).await;
    assert!(
        found.content.contains("web needs the person to sign in"),
        "{}",
        found.content
    );

    sign_in(&session.hub).await;
    session
        .until(|hub| state(hub) == ServerState::Connected)
        .await;
    assert_eq!(
        session
            .call("mcp__web__echo", json!({"text": "in"}))
            .await
            .content,
        "echo: in"
    );

    #[cfg(unix)]
    {
        let tokens = session.folder.path("data/mcp/tokens");
        let file = std::fs::read_dir(&tokens)
            .unwrap()
            .next()
            .unwrap()
            .unwrap()
            .path();
        use std::os::unix::fs::PermissionsExt;
        assert_eq!(
            std::fs::metadata(&file).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert_eq!(
            std::fs::metadata(&tokens).unwrap().permissions().mode() & 0o777,
            0o700
        );
    }

    // The next session is signed in already.
    let next = Extensions::load(session.folder.roots("repo"), true);
    next.mcp().start();
    next.mcp().settled(Duration::from_secs(20)).await;
    assert_eq!(
        state(&next.mcp()),
        ServerState::Connected,
        "{:?}",
        next.mcp().list()
    );
}

#[tokio::test]
async fn a_remote_server_that_went_away_is_tried_again() {
    let web = remote().await;
    Mock::given(method("POST"))
        .and(body_string_contains("initialize"))
        .respond_with(ResponseTemplate::new(503))
        .up_to_n_times(1)
        .with_priority(1)
        .mount(&web)
        .await;
    let servers = json!({"web": {"type": "http", "url": format!("{}/mcp", web.uri())}});
    let session = started(servers).await;
    assert_eq!(
        state(&session.hub),
        ServerState::Connected,
        "{:?}",
        session.hub.list()
    );
}

/// A token that ends at once, and what asking for a new one is answered with.
async fn after_the_token_ended(again: ResponseTemplate) -> Session {
    let web = locked().await;
    let first = json!({
        "access_token": "ends", "token_type": "Bearer", "expires_in": 0, "refresh_token": "again",
    });
    authority(&web, first).await;
    Mock::given(path("/token"))
        .and(body_string_contains("refresh_token=again"))
        .respond_with(again)
        .expect(1..)
        .mount(&web)
        .await;
    let servers = json!({"web": {"type": "http", "url": format!("{}/mcp", web.uri())}});
    let session = started(servers).await;
    sign_in(&session.hub).await;
    // Asked for while it connects; only what comes after that is the outcome.
    let renewed = async {
        let is_it = |it: &Request| String::from_utf8_lossy(&it.body).contains("refresh_token=");
        while !web.received_requests().await.unwrap().iter().any(is_it) {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    };
    tokio::time::timeout(Duration::from_secs(20), renewed)
        .await
        .unwrap();
    session
        .until(|hub| state(hub) != ServerState::Connecting)
        .await;
    session
}

#[tokio::test]
async fn a_token_that_ended_is_renewed_without_the_person() {
    let token = json!({"access_token": "good", "token_type": "Bearer", "expires_in": 3600});
    let session = after_the_token_ended(ResponseTemplate::new(200).set_body_json(token)).await;
    assert_eq!(
        state(&session.hub),
        ServerState::Connected,
        "{:?}",
        session.hub.list()
    );
}

#[tokio::test]
async fn a_token_that_cannot_be_renewed_needs_the_person_again() {
    let refused = ResponseTemplate::new(400).set_body_json(json!({"error": "invalid_grant"}));
    let session = after_the_token_ended(refused).await;
    let info = &session.hub.list()[0];
    assert_eq!(
        (info.state, info.needs_auth),
        (ServerState::Failed, true),
        "{info:?}"
    );
}

#[tokio::test]
async fn calls_that_fail_together_start_the_server_once() {
    let session = started(local()).await;
    session.call("mcp__test__end", json!({})).await;
    let calls = (0..4).map(|_| session.call("mcp__test__echo", json!({"text": "back"})));
    for result in futures::future::join_all(calls).await {
        assert_eq!(result.content, "echo: back");
    }
    assert_eq!(session.hub.servers()[0].connections(), 2);
}
