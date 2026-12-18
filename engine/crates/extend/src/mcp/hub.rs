//! The servers of a session: one task keeps each of them connected.

use std::collections::{BTreeMap, HashMap};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use reqwest::header::{AUTHORIZATION, HeaderName, HeaderValue};
use rmcp::model::{
    ClientCapabilities, ClientConfig, GetPromptRequestParams, Implementation, Prompt,
};
use rmcp::service::{NotificationContext, RequestContext};
use rmcp::transport::auth::AuthClient;
use rmcp::transport::streamable_http_client::StreamableHttpClientTransportConfig;
use rmcp::transport::{StreamableHttpClientTransport, TokioChildProcess};
use rmcp::{ClientHandler, ErrorData, Peer, RoleClient, ServiceError, ServiceExt};
use serde::Serialize;
use serde_json::{Map, Value};
use tokio::io::AsyncReadExt;
use tokio::process::ChildStderr;
use tokio::sync::{mpsc, watch};

use super::config::{ServerConfig, Transport};
use super::oauth::{Login, TokenFile, signed_in};
use super::schema::{parameters, plain, tool_name};
use super::tools::Offered;
use crate::config::Config;
use crate::process::{Program, wrapped};
use crate::roots::{Roots, Scope};
use crate::switches::Switches;
use crate::{CommandInfo, held};

/// A package runner downloads the server the first time. `MCP_TIMEOUT` says otherwise.
const STARTUP: Duration = Duration::from_secs(60);
/// A call without a limit of its own. Long, because a server may well work for minutes, and finite,
/// because nobody may be there to interrupt one that hangs.
const CALL: Duration = Duration::from_secs(30 * 60);
const LISTING: Duration = Duration::from_secs(30);
/// Between the attempts to get a remote server back.
const PAUSES: [u64; 5] = [1, 2, 4, 8, 16];
/// A connection that lasted this long was a good one: the next loss starts counting anew.
const STEADY: Duration = Duration::from_secs(60);
/// The longest description and the longest instructions taken from a server, as in Claude Code.
const LONGEST_TEXT: usize = 4096;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum ServerState {
    Connecting,
    Connected,
    Failed,
    Disabled,
}

/// A server as `mcp.list` shows it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct ServerInfo {
    pub name: String,
    pub scope: Scope,
    pub state: ServerState,
    /// Names of its tools, without the prefix.
    pub tools: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
    /// It waits for the person to sign in; `state` is then `failed`.
    pub needs_auth: bool,
}

/// All servers of a session.
pub struct McpHub {
    servers: Mutex<Vec<Arc<Server>>>,
    changes: watch::Sender<u64>,
    project: PathBuf,
    data_dir: PathBuf,
    switches: Switches,
    startup: Duration,
    patience: Duration,
    variables: Vec<(String, String)>,
    logins: Mutex<HashMap<String, tokio::task::AbortHandle>>,
    tasks: Mutex<Vec<tokio::task::AbortHandle>>,
}

pub(super) struct Server {
    pub config: ServerConfig,
    /// The name as part of a tool's name.
    pub key: String,
    now: Mutex<Now>,
    orders: mpsc::UnboundedSender<Order>,
    inbox: Mutex<Option<mpsc::UnboundedReceiver<Order>>>,
    startup: Duration,
    /// How long one call may take.
    pub patience: Duration,
    /// Shared by all servers: somebody waits for any of them.
    changes: watch::Sender<u64>,
}

/// How a server stands at this moment.
struct Now {
    state: ServerState,
    error: Option<String>,
    needs_auth: bool,
    /// What the server said when it refused, which tells where to sign in.
    challenge: Option<String>,
    peer: Option<Peer<RoleClient>>,
    /// Counts the connections.
    connection: u64,
    offer: Offer,
}

/// What a connected server has.
#[derive(Clone, Default)]
pub(super) struct Offer {
    pub tools: Vec<Arc<Offered>>,
    pub prompts: Vec<Prompt>,
    pub instructions: Option<String>,
    pub resources: bool,
}

#[derive(Debug)]
enum Order {
    Enable(bool),
    /// With the number of the connection that has shown itself to be broken; `None` when the
    /// person asks.
    Restart(Option<u64>),
    /// The server says its lists are others now.
    Relist,
}

impl McpHub {
    pub(crate) fn new(config: &Config, roots: &Roots, project: &Path) -> Arc<Self> {
        let switches = Switches::new(&roots.data_dir, "mcp", project);
        // Set in the configuration's `env` as often as in the shell, in milliseconds.
        let time = |name: &str| {
            let text = config
                .env
                .get(name)
                .map(String::as_str)
                .or(roots.env.get(name))?;
            text.trim()
                .parse()
                .ok()
                .filter(|it| *it > 0)
                .map(Duration::from_millis)
        };
        let startup = time("MCP_TIMEOUT").unwrap_or(STARTUP);
        let patience = time("MCP_TOOL_TIMEOUT").unwrap_or(CALL);
        let this = Self {
            servers: Mutex::default(),
            changes: watch::Sender::new(0),
            project: project.to_owned(),
            switches,
            data_dir: roots.data_dir.clone(),
            startup,
            patience,
            variables: config.env.clone().into_iter().collect(),
            logins: Mutex::default(),
            tasks: Mutex::default(),
        };
        this.add(&config.mcp_servers);
        Arc::new(this)
    }

    fn add(&self, configs: &[ServerConfig]) {
        let switched = self.switches.read();
        let mut servers = held(&self.servers);
        for config in configs {
            let switched = switched.get(&config.name).copied();
            let enabled = switched.unwrap_or(config.enabled);
            // `a.b` and `a b` are the same name to a provider.
            let mut key = plain(&config.name);
            while servers.iter().any(|it| it.key == key) {
                key.push('_');
            }
            let (orders, inbox) = mpsc::unbounded_channel();
            servers.push(Arc::new(Server {
                config: config.clone(),
                key,
                now: Mutex::new(Now {
                    state: match enabled {
                        true => ServerState::Connecting,
                        false => ServerState::Disabled,
                    },
                    error: None,
                    needs_auth: false,
                    challenge: None,
                    peer: None,
                    connection: 0,
                    offer: Offer::default(),
                }),
                orders,
                inbox: Mutex::new(Some(inbox)),
                startup: self.startup,
                patience: config.timeout.unwrap_or(self.patience),
                changes: self.changes.clone(),
            }));
        }
    }

    /// Puts these in the place of the servers of packages: one was installed, changed or switched
    /// off. A server that stays the same goes on as it is, the others end at once.
    pub(crate) fn replace_packaged(&self, configs: &[ServerConfig]) {
        let packaged = configs.iter().filter(|it| it.scope == Scope::Package);
        let mut new: Vec<ServerConfig> = packaged.cloned().collect();
        held(&self.servers).retain(|server| {
            if server.config.scope != Scope::Package {
                return true;
            }
            let stays = new.iter().position(|it| *it == server.config);
            match stays {
                Some(at) => {
                    new.remove(at);
                }
                None => server.order(Order::Enable(false)),
            }
            stays.is_some()
        });
        self.add(&new);
        self.start();
        self.changes.send_modify(|it| *it += 1);
    }

    /// Starts the servers in the background. A second call does nothing.
    pub fn start(&self) {
        for server in self.servers() {
            let Some(inbox) = held(&server.inbox).take() else {
                continue;
            };
            let keeper = Keeper {
                server: server.clone(),
                inbox,
                project: self.project.clone(),
                data_dir: self.data_dir.clone(),
                startup: self.startup,
                variables: self.variables.clone(),
            };
            held(&self.tasks).push(tokio::spawn(keeper.run()).abort_handle());
        }
    }

    /// Ends every server. Each gets a moment to end by itself before it is killed.
    pub async fn stop(&self) {
        held(&self.logins)
            .drain()
            .for_each(|(_, login)| login.abort());
        let servers = self.servers();
        servers
            .iter()
            .for_each(|server| server.order(Order::Enable(false)));
        let mut changes = self.changes.subscribe();
        let gone = async {
            while servers
                .iter()
                .any(|server| held(&server.now).peer.is_some())
            {
                if changes.changed().await.is_err() {
                    break;
                }
            }
        };
        let _ = tokio::time::timeout(Duration::from_secs(5), gone).await;
        held(&self.tasks).drain(..).for_each(|task| task.abort());
    }

    /// Fires whenever a server's state or list changes: the moment for `mcp.changed`.
    pub fn changes(&self) -> watch::Receiver<u64> {
        self.changes.subscribe()
    }

    pub fn list(&self) -> Vec<ServerInfo> {
        let info = |server: &Arc<Server>| {
            let now = held(&server.now);
            ServerInfo {
                name: server.config.name.clone(),
                scope: server.config.scope,
                state: now.state,
                tools: now
                    .offer
                    .tools
                    .iter()
                    .map(|tool| tool.own_name.clone())
                    .collect(),
                error: now.error.clone(),
                needs_auth: now.needs_auth,
            }
        };
        self.servers().iter().map(info).collect()
    }

    pub fn restart(&self, name: &str) -> Result<(), String> {
        let server = self.server(name)?;
        if held(&server.now).state == ServerState::Disabled {
            return Err(format!("`{name}` is turned off."));
        }
        server.order(Order::Restart(None));
        Ok(())
    }

    /// Turns a server on or off, for this folder and from now on.
    pub fn set_enabled(&self, name: &str, enabled: bool) -> Result<(), String> {
        let server = self.server(name)?;
        self.switches.set(&server.config.name, enabled)?;
        server.order(Order::Enable(enabled));
        Ok(())
    }

    /// Begins a sign-in and gives the address the person has to open. The rest happens when their
    /// browser comes back: the server connects, or its `error` says why not.
    pub async fn login(&self, name: &str) -> Result<String, String> {
        let server = self.server(name)?;
        let Transport::Http { url, oauth, .. } = &server.config.transport else {
            return Err(format!("`{name}` runs on this machine and has no sign-in."));
        };
        let challenge = held(&server.now).challenge.clone();
        // The one before would hold on to the port.
        if let Some(before) = held(&self.logins).remove(name) {
            before.abort();
        }
        let file = TokenFile::new(&self.data_dir, name, url);
        let own = !matches!(server.config.scope, Scope::Project | Scope::Package);
        let login = Login::start(url, &file, oauth, own, challenge.as_deref())
            .await
            .map_err(|why| format!("The sign-in to `{name}` could not begin: {why}."))?;
        let address = login.url.clone();
        let server = server.clone();
        let task = tokio::spawn(async move {
            match login.finish().await {
                Ok(()) => server.order(Order::Restart(None)),
                Err(why) => {
                    held(&server.now).error = Some(format!("the sign-in did not work: {why}"));
                    server.changed();
                }
            }
        });
        held(&self.logins).insert(name.to_owned(), task.abort_handle());
        Ok(address)
    }

    /// The prompts of the connected servers as commands.
    pub(crate) fn prompts(&self) -> Vec<CommandInfo> {
        let mut commands = Vec::new();
        for server in self.servers() {
            for prompt in &held(&server.now).offer.prompts {
                let arguments =
                    prompt
                        .arguments
                        .iter()
                        .flatten()
                        .map(|argument| match argument.required {
                            Some(true) => format!("<{}>", argument.name),
                            _ => format!("[{}]", argument.name),
                        });
                commands.push(CommandInfo {
                    name: tool_name(&server.key, &prompt.name),
                    description: prompt.description.clone().unwrap_or_default(),
                    args: arguments.collect::<Vec<_>>().join(" "),
                    source: "mcp",
                    scope: server.config.scope,
                });
            }
        }
        commands
    }

    /// The text of a prompt; `None` when there is none of that name.
    pub(crate) async fn prompt(&self, name: &str, args: &str) -> Option<Result<String, String>> {
        let (server, prompt) = self.servers().iter().find_map(|server| {
            let now = held(&server.now);
            let fits = |prompt: &&Prompt| tool_name(&server.key, &prompt.name) == name;
            now.offer
                .prompts
                .iter()
                .find(fits)
                .map(|prompt| (server.clone(), prompt.clone()))
        })?;
        let words = crate::expand::words(args);
        let names: Vec<_> = prompt.arguments.iter().flatten().collect();
        if let Some(missing) = names
            .iter()
            .skip(words.len())
            .find(|argument| argument.required == Some(true))
        {
            return Some(Err(format!("/{name} needs `{}`.", missing.name)));
        }
        let last = names.len().saturating_sub(1);
        let given = names.iter().enumerate().filter_map(|(at, argument)| {
            // The last one takes whatever is left, so that a sentence needs no quotes.
            let value = match at == last {
                true => words.get(at..).filter(|rest| !rest.is_empty())?.join(" "),
                false => words.get(at)?.clone(),
            };
            Some((argument.name.clone(), Value::String(value)))
        });
        let given: Map<String, Value> = given.collect();
        let mut request = GetPromptRequestParams::new(&prompt.name);
        request.arguments = (!given.is_empty()).then_some(given);
        let (peer, _) = match server.peer().await {
            Ok(found) => found,
            Err(why) => return Some(Err(why)),
        };
        Some(
            match tokio::time::timeout(LISTING, peer.get_prompt(request)).await {
                Ok(Ok(result)) => {
                    let texts = result
                        .messages
                        .iter()
                        .map(|it| super::tools::text_of(&it.content));
                    Ok(texts.collect::<Vec<_>>().join("\n\n"))
                }
                Ok(Err(error)) => Err(format!("{} refused: {error}", server.config.name)),
                Err(_) => Err(format!("{} did not answer in time.", server.config.name)),
            },
        )
    }

    /// Waits until no server is still starting, at most this long.
    pub async fn settled(&self, most: Duration) {
        let mut changes = self.changes.subscribe();
        let waiting = async {
            while self
                .servers()
                .iter()
                .any(|server| held(&server.now).state == ServerState::Connecting)
            {
                if changes.changed().await.is_err() {
                    break;
                }
            }
        };
        let _ = tokio::time::timeout(most, waiting).await;
    }

    pub(super) fn servers(&self) -> Vec<Arc<Server>> {
        held(&self.servers).clone()
    }

    fn server(&self, name: &str) -> Result<Arc<Server>, String> {
        let found = self
            .servers()
            .into_iter()
            .find(|server| server.config.name == name);
        found.ok_or_else(|| format!("There is no MCP server `{name}`."))
    }
}

impl Drop for McpHub {
    fn drop(&mut self) {
        held(&self.logins)
            .drain()
            .for_each(|(_, login)| login.abort());
        held(&self.tasks).drain(..).for_each(|task| task.abort());
    }
}

impl Server {
    fn order(&self, order: Order) {
        let _ = self.orders.send(order);
    }

    fn changed(&self) {
        self.changes.send_modify(|it| *it += 1);
    }

    #[cfg(test)]
    pub(super) fn connections(&self) -> u64 {
        held(&self.now).connection
    }

    pub(super) fn offer(&self) -> Offer {
        held(&self.now).offer.clone()
    }

    /// Why nothing can be had from it now, in words for the model; `None` when it is connected.
    pub(super) fn trouble(&self) -> Option<String> {
        let now = held(&self.now);
        let name = &self.config.name;
        match now.state {
            ServerState::Connected => None,
            ServerState::Connecting => Some(format!("{name} is still starting")),
            ServerState::Disabled => Some(format!("{name} is turned off")),
            ServerState::Failed if now.needs_auth => {
                Some(format!("{name} needs the person to sign in, with /mcp"))
            }
            ServerState::Failed => Some(format!(
                "{name} is not available ({})",
                now.error.as_deref().unwrap_or("it ended")
            )),
        }
    }

    /// The way to the server, once it is there, and the number of the connection for
    /// [`Server::judge`]. One that has ended is started again first: a local server may well end
    /// between two calls, and the next call is the sign that it is wanted.
    pub(super) async fn peer(&self) -> Result<(Peer<RoleClient>, u64), String> {
        let deadline = Instant::now() + self.startup;
        let mut changes = self.changes.subscribe();
        let mut asked = false;
        loop {
            {
                let mut now = held(&self.now);
                match (now.state, &now.peer) {
                    (ServerState::Connected, Some(peer)) if !peer.is_transport_closed() => {
                        return Ok((peer.clone(), now.connection));
                    }
                    (ServerState::Failed, _) if !asked && !now.needs_auth => {
                        asked = true;
                        self.order(Order::Restart(Some(now.connection)));
                        // The keeper takes the order a moment later, and until then nobody is to
                        // read that it failed.
                        now.state = ServerState::Connecting;
                    }
                    (ServerState::Failed | ServerState::Disabled, _) => {
                        drop(now);
                        return Err(format!("{}.", self.trouble().unwrap_or_default()));
                    }
                    _ => {}
                }
            }
            let waiting = tokio::time::timeout_at(deadline.into(), changes.changed());
            if waiting.await.is_err() {
                return Err(format!("{} did not start in time.", self.config.name));
            }
        }
    }

    /// Tells the keeper what a failed call has shown about its connection.
    pub(super) fn judge(&self, error: &ServiceError, connection: u64) {
        if error.is_authorization_required() {
            held(&self.now).challenge = error.auth_challenge().map(str::to_owned);
        }
        if matches!(
            error,
            ServiceError::TransportClosed | ServiceError::TransportSend(_)
        ) {
            self.order(Order::Restart(Some(connection)));
        }
    }
}

/// What a server may ask the client.
#[derive(Clone)]
struct Client {
    root: Option<String>,
    orders: mpsc::UnboundedSender<Order>,
}

impl ClientHandler for Client {
    fn get_info(&self) -> ClientConfig {
        let mut capabilities = ClientCapabilities::default();
        capabilities.roots = Some(Default::default());
        let mut client = Implementation::new("dae", env!("CARGO_PKG_VERSION"));
        client.title = Some("Daedalus".to_owned());
        ClientConfig::new(capabilities, client)
    }

    // On its way out of the protocol, and still how servers of files learn where they are.
    #[allow(deprecated)]
    async fn list_roots(
        &self,
        _: RequestContext<RoleClient>,
    ) -> Result<rmcp::model::ListRootsResult, ErrorData> {
        let roots = self.root.iter().map(rmcp::model::Root::new).collect();
        Ok(rmcp::model::ListRootsResult::new(roots))
    }

    async fn on_tool_list_changed(&self, _: NotificationContext<RoleClient>) {
        let _ = self.orders.send(Order::Relist);
    }

    async fn on_prompt_list_changed(&self, _: NotificationContext<RoleClient>) {
        let _ = self.orders.send(Order::Relist);
    }
}

type Running = rmcp::service::RunningService<RoleClient, Client>;

/// Why a server could not be connected to.
enum Trouble {
    /// The person must sign in; with the server's challenge.
    Auth(Option<String>),
    /// Trying again may help.
    Passing(String),
    Lasting(String),
}

/// The task that looks after one server.
struct Keeper {
    server: Arc<Server>,
    inbox: mpsc::UnboundedReceiver<Order>,
    project: PathBuf,
    data_dir: PathBuf,
    startup: Duration,
    variables: Vec<(String, String)>,
}

impl Keeper {
    async fn run(mut self) {
        let mut enabled = held(&self.server.now).state != ServerState::Disabled;
        let remote = matches!(self.server.config.transport, Transport::Http { .. });
        let mut losses = 0;
        loop {
            if !enabled {
                self.set(ServerState::Disabled, None);
                enabled = matches!(self.inbox.recv().await, Some(Order::Enable(true)));
                losses = 0;
                continue;
            }
            self.set(ServerState::Connecting, None);
            match self.connect_patiently(remote && losses == 0).await {
                Ok(connected) => {
                    let began = Instant::now();
                    match self.serve(connected).await {
                        End::Order(on) => {
                            enabled = on;
                            losses = 0;
                            continue;
                        }
                        End::Lost(why) => {
                            if began.elapsed() > STEADY {
                                losses = 0;
                            }
                            self.set(ServerState::Failed, Some(why));
                        }
                    }
                }
                Err(Some(on)) => {
                    enabled = on;
                    continue;
                }
                // It never was connected, or it waits for a person: trying on would change
                // nothing.
                Err(None) if losses == 0 || held(&self.server.now).needs_auth => {
                    losses = PAUSES.len();
                }
                Err(None) => {}
            }
            // A remote one is called back. A local one that ended is started by the next call: it
            // may have ended because it does so when nobody needs it.
            let pause = PAUSES.get(losses).filter(|_| remote);
            let order = match pause {
                Some(pause) => {
                    self.set(ServerState::Connecting, None);
                    tokio::time::timeout(Duration::from_secs(*pause), self.order())
                        .await
                        .ok()
                }
                None => Some(self.order().await),
            };
            match order {
                Some(on) => (enabled, losses) = (on, 0),
                None => losses += 1,
            }
        }
    }

    /// The next order that says whether the server is wanted.
    async fn order(&mut self) -> bool {
        loop {
            match self.inbox.recv().await {
                Some(Order::Enable(on)) => return on,
                Some(Order::Restart(_)) => return true,
                Some(Order::Relist) => {}
                None => return false,
            }
        }
    }

    fn set(&self, state: ServerState, error: Option<String>) {
        let mut now = held(&self.server.now);
        if state == ServerState::Connecting && now.state == state && now.peer.is_none() {
            return;
        }
        now.state = state;
        now.error = error;
        now.needs_auth = false;
        now.peer = None;
        if state == ServerState::Disabled {
            now.offer = Offer::default();
        }
        drop(now);
        self.server.changed();
    }

    /// Connects, trying a first connection up to three times when the trouble may pass. The error
    /// is an order that came meanwhile, or `None` when it failed; `now` then says how.
    async fn connect_patiently(&mut self, again: bool) -> Result<Running, Option<bool>> {
        let mut tries = if again { 3 } else { 1 };
        loop {
            tries -= 1;
            let outcome = {
                let connecting = self.connect();
                tokio::pin!(connecting);
                tokio::time::timeout(self.startup, &mut connecting).await
            };
            let trouble = match outcome {
                Ok(Ok(connected)) => return Ok(connected),
                Ok(Err(trouble)) => trouble,
                Err(_) => {
                    Trouble::Lasting(format!("no answer within {} s", self.startup.as_secs()))
                }
            };
            match trouble {
                Trouble::Passing(_) if tries > 0 => {
                    let pause = tokio::time::timeout(Duration::from_secs(1), self.order());
                    if let Ok(on) = pause.await {
                        return Err(Some(on));
                    }
                }
                Trouble::Passing(mut why) | Trouble::Lasting(mut why) => {
                    let missing = &self.server.config.missing;
                    if !missing.is_empty() {
                        why.push_str(&format!(" ({} is not set)", missing.join(", ")));
                    }
                    self.set(ServerState::Failed, Some(why));
                    return Err(None);
                }
                Trouble::Auth(challenge) => {
                    self.set(ServerState::Failed, Some("needs a sign-in".to_owned()));
                    let mut now = held(&self.server.now);
                    now.needs_auth = true;
                    now.challenge = challenge;
                    drop(now);
                    self.server.changed();
                    return Err(None);
                }
            }
        }
    }

    async fn connect(&self) -> Result<Running, Trouble> {
        let config = &self.server.config;
        let client = Client {
            root: reqwest::Url::from_directory_path(&self.project)
                .ok()
                .map(|url| url.to_string()),
            orders: self.server.orders.clone(),
        };
        match &config.transport {
            Transport::Unusable(why) => Err(Trouble::Lasting(why.clone())),
            Transport::Stdio {
                command,
                args,
                env,
                cwd,
            } => {
                let cwd = cwd.as_ref().map(|cwd| self.project.join(cwd));
                let program = on_windows_found(command);
                let command = wrapped(&program, |command| {
                    let pairs = |(name, value): &(String, String)| (name.clone(), value.clone());
                    command
                        .args(args)
                        .envs(self.variables.iter().map(pairs))
                        .env("CLAUDE_PROJECT_DIR", &self.project)
                        .env("DAEDALUS_PROJECT_DIR", &self.project)
                        .envs(env.iter().map(pairs))
                        .current_dir(cwd.as_ref().unwrap_or(&self.project));
                });
                let started = TokioChildProcess::builder(command)
                    .stderr(std::process::Stdio::piped())
                    .spawn()
                    .map_err(|error| {
                        Trouble::Lasting(format!("`{program}` could not be started: {error}"))
                    })?;
                let (transport, stderr) = started;
                let said = LastWords::of(stderr);
                match client.serve(transport).await {
                    Ok(running) => Ok(running),
                    Err(error) => Err(Trouble::Lasting(match said.line().await {
                        Some(line) => line,
                        None => format!("it ended or spoke no MCP ({})", plainly(&error)),
                    })),
                }
            }
            Transport::Http {
                url,
                headers,
                headers_helper,
                oauth,
            } => {
                let mut pairs = headers.clone();
                if let Some(helper) = headers_helper {
                    pairs.extend(self.helped(helper, url).await.map_err(Trouble::Lasting)?);
                }
                let mut headers = HashMap::new();
                for (name, value) in &pairs {
                    let name = name.parse::<HeaderName>();
                    let value = value.trim().parse::<HeaderValue>();
                    let (Ok(name), Ok(mut value)) = (name, value) else {
                        return Err(Trouble::Lasting("has a header that cannot be sent".into()));
                    };
                    value.set_sensitive(true);
                    headers.insert(name, value);
                }
                let own_key = headers.contains_key(&AUTHORIZATION);
                let settings = StreamableHttpClientTransportConfig::with_uri(url.as_str())
                    .custom_headers(headers);
                let http = reqwest::Client::builder()
                    .connect_timeout(Duration::from_secs(30))
                    .user_agent(crate::web::USER_AGENT)
                    .build()
                    .map_err(|error| Trouble::Lasting(error.to_string()))?;
                let manager = match own_key {
                    true => None,
                    false => {
                        let file = TokenFile::new(&self.data_dir, &config.name, url);
                        let own = !matches!(config.scope, Scope::Project | Scope::Package);
                        signed_in(url, &file, oauth, own).await.unwrap_or_else(|error| {
                            tracing::warn!(server = config.name, %error, "the kept tokens are not used");
                            None
                        })
                    }
                };
                let connected = match manager {
                    Some(manager) => {
                        let http = AuthClient::new(http, manager);
                        let transport = StreamableHttpClientTransport::with_client(http, settings);
                        client.serve(transport).await
                    }
                    None => {
                        let transport = StreamableHttpClientTransport::with_client(http, settings);
                        client.serve(transport).await
                    }
                };
                connected.map_err(|error| {
                    if error.is_authorization_required() {
                        // A key the person gave and the server refused is not cured by a browser.
                        return match own_key {
                            true => Trouble::Lasting("refused the configured key".to_owned()),
                            false => Trouble::Auth(error.auth_challenge().map(str::to_owned)),
                        };
                    }
                    let text = plainly(&error);
                    let gone = ["404", "405", "400", "410"]
                        .iter()
                        .any(|code| text.contains(code));
                    if gone {
                        Trouble::Lasting(text)
                    } else {
                        Trouble::Passing(text)
                    }
                })
            }
        }
    }

    /// Runs the command that prints headers as JSON: for keys that change by the hour.
    async fn helped(&self, helper: &str, url: &str) -> Result<Vec<(String, String)>, String> {
        let (command, flag) = if cfg!(windows) {
            ("cmd.exe", "/C")
        } else {
            ("/bin/sh", "-c")
        };
        let mut env = self.variables.clone();
        env.push((
            "CLAUDE_CODE_MCP_SERVER_NAME".into(),
            self.server.config.name.clone(),
        ));
        env.push(("CLAUDE_CODE_MCP_SERVER_URL".into(), url.to_owned()));
        let program = Program {
            command: command.to_owned(),
            args: vec![flag.to_owned(), helper.to_owned()],
            env,
            cwd: self.project.clone(),
            stdin: String::new(),
            timeout: Duration::from_secs(10),
        };
        let ended = program
            .run()
            .await
            .map_err(|error| format!("its headersHelper: {error}"))?;
        if ended.code != Some(0) {
            return Err("its headersHelper failed".to_owned());
        }
        let headers: BTreeMap<String, String> = serde_json::from_str(ended.stdout.trim())
            .map_err(|_| "its headersHelper printed no JSON object of strings".to_owned())?;
        Ok(headers.into_iter().collect())
    }

    /// Lists what the server has and stays with it until it goes or is told to.
    async fn serve(&mut self, running: Running) -> End {
        let peer = running.peer().clone();
        let stop = running.cancellation_token();
        let offer = match self.offer_of(&peer).await {
            Ok(offer) => offer,
            Err(why) => {
                let _ = running.cancel().await;
                return End::Lost(why);
            }
        };
        let number = {
            let mut now = held(&self.server.now);
            now.connection += 1;
            now.connection
        };
        self.connected(&peer, offer);
        let waiting = running.waiting();
        tokio::pin!(waiting);
        loop {
            tokio::select! {
                _ = &mut waiting => return End::Lost("it ended".to_owned()),
                order = self.inbox.recv() => match order {
                    // Two calls that failed together ask for the same thing.
                    Some(Order::Restart(Some(asked))) if asked != number => {}
                    Some(Order::Relist) => {
                        // Servers that change many things say so many times.
                        tokio::time::sleep(Duration::from_millis(100)).await;
                        if let Ok(offer) = self.offer_of(&peer).await {
                            self.connected(&peer, offer);
                        }
                    }
                    Some(Order::Enable(true)) => {}
                    order => {
                        let on = !matches!(order, Some(Order::Enable(false)) | None);
                        stop.cancel();
                        let _ = tokio::time::timeout(Duration::from_secs(5), &mut waiting).await;
                        held(&self.server.now).peer = None;
                        return End::Order(on);
                    }
                },
            }
        }
    }

    fn connected(&self, peer: &Peer<RoleClient>, offer: Offer) {
        let mut now = held(&self.server.now);
        now.state = ServerState::Connected;
        now.error = None;
        now.needs_auth = false;
        now.challenge = None;
        now.peer = Some(peer.clone());
        now.offer = offer;
        drop(now);
        self.server.changed();
    }

    async fn offer_of(&self, peer: &Peer<RoleClient>) -> Result<Offer, String> {
        let config = &self.server.config;
        let info = peer.peer_info();
        let can = info
            .as_ref()
            .map(|info| info.capabilities.clone())
            .unwrap_or_default();
        let listed = async {
            let tools = match can.tools.is_some() {
                true => peer
                    .list_all_tools()
                    .await
                    .map_err(|error| error.to_string())?,
                false => Vec::new(),
            };
            // A server whose prompts cannot be listed still has its tools.
            let prompts = match can.prompts.is_some() {
                true => peer.list_all_prompts().await.unwrap_or_default(),
                false => Vec::new(),
            };
            Ok::<_, String>((tools, prompts))
        };
        let (tools, prompts) = tokio::time::timeout(LISTING, listed)
            .await
            .map_err(|_| "its tools could not be listed in time".to_owned())?
            .map_err(|error| format!("its tools could not be listed: {error}"))?;
        let mut offered: Vec<Arc<Offered>> = Vec::new();
        for tool in tools.into_iter().filter(|tool| config.takes(&tool.name)) {
            let name = tool_name(&self.server.key, &tool.name);
            match parameters(&tool.input_schema) {
                Ok(parameters) if offered.iter().all(|it| it.definition.name != name) => {
                    offered.push(Arc::new(Offered::new(name, tool, parameters)));
                }
                Ok(_) => {}
                Err(why) => {
                    tracing::warn!(server = config.name, tool = %tool.name, "a tool {why}");
                }
            }
        }
        // The order servers answer in is not always the same, and the list is part of the prompt.
        offered.sort_by(|one, other| one.definition.name.cmp(&other.definition.name));
        let instructions = info.as_ref().and_then(|info| info.instructions.clone());
        Ok(Offer {
            tools: offered,
            prompts,
            instructions: instructions
                .map(|it| clipped(&it))
                .filter(|it| !it.is_empty()),
            resources: can.resources.is_some(),
        })
    }
}

enum End {
    /// By itself, with the reason.
    Lost(String),
    /// By an order; whether it is to come back.
    Order(bool),
}

pub(super) fn clipped(text: &str) -> String {
    let text = text.trim();
    match text.char_indices().nth(LONGEST_TEXT) {
        Some((at, _)) => format!("{}…", &text[..at]),
        None => text.to_owned(),
    }
}

/// On Windows the runners people write down, `npx` and `uvx`, are scripts with an ending, and only
/// a full path starts one.
fn on_windows_found(command: &str) -> String {
    #[cfg(windows)]
    if let Ok(found) = rmcp::transport::which_command(command) {
        return found.as_std().get_program().to_string_lossy().into_owned();
    }
    command.to_owned()
}

/// The error in words for a person: the library puts its own type names around the one part that
/// says what happened.
fn plainly(error: &(dyn std::error::Error + 'static)) -> String {
    let mut text = error.to_string();
    let mut cause = error;
    while let Some(next) = cause.source() {
        text = next.to_string();
        cause = next;
    }
    let line = text.lines().next().unwrap_or_default();
    let line = line
        .rsplit_once(">] error: ")
        .map_or(line, |(_, rest)| rest);
    let line = line.split(", when ").next().unwrap_or(line);
    let line = line.strip_prefix("Client error: ").unwrap_or(line);
    if let Some(url) = line.strip_prefix("error sending request for url (") {
        return format!("{} could not be reached", url.trim_end_matches(')'));
    }
    if let Some(answer) = line.strip_prefix("unexpected server response: ") {
        // The body after the status is a page more often than a reason.
        return format!(
            "it answered {}",
            answer.split(": ").next().unwrap_or(answer)
        );
    }
    line.chars().take(300).collect()
}

/// The end of what a server writes beside the protocol: its own word on why it does not start.
struct LastWords {
    kept: Arc<Mutex<Vec<u8>>>,
    reading: tokio::task::JoinHandle<()>,
}

impl LastWords {
    fn of(stderr: Option<ChildStderr>) -> Self {
        let kept = Arc::new(Mutex::new(Vec::new()));
        let words = kept.clone();
        // Read for as long as the server lives, not only while somebody asks: one whose pipe is
        // full stands still.
        let reading = tokio::spawn(async move {
            let Some(mut stderr) = stderr else { return };
            let mut buffer = [0u8; 4096];
            while let Ok(count @ 1..) = stderr.read(&mut buffer).await {
                let mut kept = held(&words);
                kept.extend_from_slice(&buffer[..count]);
                let extra = kept.len().saturating_sub(8192);
                kept.drain(..extra);
            }
        });
        Self { kept, reading }
    }

    /// The last line. The protocol's pipe closes a moment before this one has been read.
    async fn line(self) -> Option<String> {
        let _ = tokio::time::timeout(Duration::from_millis(500), self.reading).await;
        let text = String::from_utf8_lossy(&held(&self.kept)).into_owned();
        let line = text.lines().map(str::trim).rfind(|line| !line.is_empty())?;
        Some(line.chars().take(300).collect())
    }
}
