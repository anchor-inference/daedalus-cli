//! Hooks: commands and addresses a person has called at set moments, with Claude Code's names and
//! its contract of JSON in, JSON or an exit code out.
//!
//! All hooks of a moment run beside each other and the outcome is what they say together: one that
//! blocks outweighs one that asks, and asking outweighs allowing.

use std::collections::{BTreeMap, HashSet};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use fancy_regex::Regex;
use serde::Serialize;
use serde_json::{Map, Value, json};

use crate::inspect;
use crate::packages::Origin;
use crate::process::Program;
use crate::roots::{Env, Scope};
use crate::rules;

/// The moments a hook can be called at.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize)]
pub enum Event {
    PreToolUse,
    PostToolUse,
    PostToolUseFailure,
    PermissionRequest,
    UserPromptSubmit,
    SessionStart,
    SessionEnd,
    Stop,
    SubagentStart,
    SubagentStop,
    PreCompact,
    Notification,
}

impl Event {
    const ALL: [Self; 12] = [
        Self::PreToolUse,
        Self::PostToolUse,
        Self::PostToolUseFailure,
        Self::PermissionRequest,
        Self::UserPromptSubmit,
        Self::SessionStart,
        Self::SessionEnd,
        Self::Stop,
        Self::SubagentStart,
        Self::SubagentStop,
        Self::PreCompact,
        Self::Notification,
    ];

    pub fn name(self) -> &'static str {
        match self {
            Self::PreToolUse => "PreToolUse",
            Self::PostToolUse => "PostToolUse",
            Self::PostToolUseFailure => "PostToolUseFailure",
            Self::PermissionRequest => "PermissionRequest",
            Self::UserPromptSubmit => "UserPromptSubmit",
            Self::SessionStart => "SessionStart",
            Self::SessionEnd => "SessionEnd",
            Self::Stop => "Stop",
            Self::SubagentStart => "SubagentStart",
            Self::SubagentStop => "SubagentStop",
            Self::PreCompact => "PreCompact",
            Self::Notification => "Notification",
        }
    }

    fn named(name: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|event| event.name() == name)
    }

    /// Whether what happens next can still be stopped, or at least objected to.
    fn can_block(self) -> bool {
        use Event::*;
        matches!(
            self,
            PreToolUse
                | PostToolUse
                | UserPromptSubmit
                | Stop
                | SubagentStop
                | PreCompact
                | PermissionRequest
        )
    }

    fn timeout(self) -> Duration {
        match self {
            // The person has pressed a key and waits.
            Self::UserPromptSubmit => Duration::from_secs(30),
            // The program is closing.
            Self::SessionEnd => Duration::from_millis(1500),
            _ => Duration::from_secs(600),
        }
    }
}

/// What every hook is told, whatever the moment.
#[derive(Clone, Debug, Default)]
pub struct Moment {
    pub session_id: String,
    pub transcript_path: PathBuf,
    pub cwd: PathBuf,
    /// `default`, `plan`, `acceptEdits`, `bypassPermissions`: the client's guard.
    pub permission_mode: String,
    pub prompt_id: Option<String>,
    pub effort: Option<String>,
    /// The subagent it happens in: its id and its name.
    pub agent: Option<(String, String)>,
}

/// A moment and what is particular to it.
#[derive(Clone, Debug)]
pub enum HookEvent {
    PreToolUse {
        name: String,
        input: Map<String, Value>,
        call_id: String,
    },
    PostToolUse {
        name: String,
        input: Map<String, Value>,
        call_id: String,
        response: Value,
        duration_ms: u64,
    },
    PostToolUseFailure {
        name: String,
        input: Map<String, Value>,
        call_id: String,
        error: String,
        interrupted: bool,
        duration_ms: u64,
    },
    PermissionRequest {
        name: String,
        input: Map<String, Value>,
    },
    UserPromptSubmit {
        prompt: String,
    },
    /// `source`: `startup`, `resume`, `clear` or `compact`.
    SessionStart {
        source: String,
        model: String,
    },
    /// `reason`: `clear`, `logout`, `prompt_input_exit` or `other`.
    SessionEnd {
        reason: String,
    },
    /// `again`: a hook has already kept this turn from ending. One that does not look at it never
    /// lets the turn end.
    Stop {
        again: bool,
        last_message: String,
    },
    SubagentStart {
        id: String,
        agent: String,
    },
    SubagentStop {
        id: String,
        agent: String,
        again: bool,
        last_message: String,
        transcript_path: PathBuf,
    },
    /// `trigger`: `manual` or `auto`.
    PreCompact {
        trigger: String,
        focus: String,
    },
    Notification {
        kind: String,
        title: Option<String>,
        message: String,
    },
}

impl HookEvent {
    pub fn event(&self) -> Event {
        match self {
            Self::PreToolUse { .. } => Event::PreToolUse,
            Self::PostToolUse { .. } => Event::PostToolUse,
            Self::PostToolUseFailure { .. } => Event::PostToolUseFailure,
            Self::PermissionRequest { .. } => Event::PermissionRequest,
            Self::UserPromptSubmit { .. } => Event::UserPromptSubmit,
            Self::SessionStart { .. } => Event::SessionStart,
            Self::SessionEnd { .. } => Event::SessionEnd,
            Self::Stop { .. } => Event::Stop,
            Self::SubagentStart { .. } => Event::SubagentStart,
            Self::SubagentStop { .. } => Event::SubagentStop,
            Self::PreCompact { .. } => Event::PreCompact,
            Self::Notification { .. } => Event::Notification,
        }
    }

    /// What a matcher is compared with; `None` where the moment has nothing to choose by.
    fn subject(&self) -> Option<&str> {
        match self {
            Self::PreToolUse { name, .. }
            | Self::PostToolUse { name, .. }
            | Self::PostToolUseFailure { name, .. }
            | Self::PermissionRequest { name, .. } => Some(rules::known_as(name)),
            Self::SessionStart { source, .. } => Some(source),
            Self::SessionEnd { reason } => Some(reason),
            Self::SubagentStart { agent, .. } | Self::SubagentStop { agent, .. } => Some(agent),
            Self::PreCompact { trigger, .. } => Some(trigger),
            Self::Notification { kind, .. } => Some(kind),
            Self::UserPromptSubmit { .. } | Self::Stop { .. } => None,
        }
    }

    fn call(&self) -> Option<(&str, &Map<String, Value>)> {
        match self {
            Self::PreToolUse { name, input, .. }
            | Self::PostToolUse { name, input, .. }
            | Self::PostToolUseFailure { name, input, .. }
            | Self::PermissionRequest { name, input } => Some((rules::known_as(name), input)),
            _ => None,
        }
    }

    fn fields(&self) -> Value {
        let known = |name: &str| rules::known_as(name).to_owned();
        match self {
            Self::PreToolUse {
                name,
                input,
                call_id,
            } => {
                json!({"tool_name": known(name), "tool_input": input, "tool_use_id": call_id})
            }
            Self::PostToolUse {
                name,
                input,
                call_id,
                response,
                duration_ms,
            } => json!({
                "tool_name": known(name), "tool_input": input, "tool_use_id": call_id,
                "tool_response": response, "duration_ms": duration_ms,
            }),
            Self::PostToolUseFailure {
                name,
                input,
                call_id,
                error,
                interrupted,
                duration_ms,
            } => {
                json!({
                    "tool_name": known(name), "tool_input": input, "tool_use_id": call_id,
                    "error": error, "is_interrupt": interrupted, "duration_ms": duration_ms,
                })
            }
            Self::PermissionRequest { name, input } => {
                json!({"tool_name": known(name), "tool_input": input})
            }
            Self::UserPromptSubmit { prompt } => json!({ "prompt": prompt }),
            Self::SessionStart { source, model } => json!({"source": source, "model": model}),
            Self::SessionEnd { reason } => json!({ "reason": reason }),
            Self::Stop {
                again,
                last_message,
            } => {
                json!({"stop_hook_active": again, "last_assistant_message": last_message})
            }
            Self::SubagentStart { id, agent } => json!({"agent_id": id, "agent_type": agent}),
            Self::SubagentStop {
                id,
                agent,
                again,
                last_message,
                transcript_path,
            } => json!({
                "agent_id": id, "agent_type": agent, "stop_hook_active": again,
                "last_assistant_message": last_message, "agent_transcript_path": transcript_path,
            }),
            Self::PreCompact { trigger, focus } => {
                json!({"trigger": trigger, "custom_instructions": focus})
            }
            Self::Notification {
                kind,
                title,
                message,
            } => {
                let mut fields = json!({"notification_type": kind, "message": message});
                if let Some(title) = title {
                    fields["title"] = json!(title);
                }
                fields
            }
        }
    }
}

/// What the hooks of one moment said together.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Outcome {
    /// The reason it must not go on. Who reads it depends on the moment: the model for a tool call,
    /// a finished tool, `Stop` and `SubagentStop` (which then go on working), the person for a
    /// prompt or a compaction.
    pub blocked: Option<String>,
    /// `PreToolUse` and `PermissionRequest`: an answer to the question the person would be asked.
    pub permission: Option<Permission>,
    /// The tool's arguments, rewritten. All of them, not a patch.
    pub updated_input: Option<Map<String, Value>>,
    /// `PostToolUse`: what the model reads in place of the result.
    pub updated_output: Option<Value>,
    /// Texts for the model to read.
    pub context: Vec<String>,
    /// The whole turn must end, with this said to the person.
    pub halt: Option<String>,
    /// `SessionStart` and `UserPromptSubmit`: a title for the session.
    pub session_title: Option<String>,
    /// One for each hook that ran, in the order they are written down.
    pub reports: Vec<Report>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Permission {
    Allow,
    Ask,
}

/// How one hook went, for the `hook` event.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct Report {
    pub event: Event,
    pub command: String,
    pub outcome: Went,
    /// For the person: a failure in words, or what the hook itself wanted shown.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub message: Option<String>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Went {
    Ok,
    Blocked,
    Failed,
    Timeout,
}

/// Hooks as they are written down, before anything runs them.
#[derive(Clone, Default, PartialEq)]
pub struct HookTable(Vec<Handler>);

#[derive(Clone, PartialEq)]
struct Handler {
    event: Event,
    matcher: Matcher,
    action: Action,
    /// A permission rule the call must fit.
    condition: Option<String>,
    timeout: Option<Duration>,
    /// Started and not waited for: it can decide nothing.
    background: bool,
    /// A hook that could not say anything counts as one that blocks.
    strict: bool,
    /// Forgotten after it ran well once.
    once: bool,
    path: PathBuf,
    scope: Scope,
    /// The package that brought it.
    origin: Option<Arc<Origin>>,
}

#[derive(Clone, PartialEq)]
enum Action {
    Command {
        command: String,
        args: Option<Vec<String>>,
        shell: Option<String>,
    },
    Http {
        url: String,
        headers: BTreeMap<String, String>,
        variables: Vec<String>,
    },
}

impl Action {
    fn title(&self) -> String {
        match self {
            Self::Command { command, args, .. } => {
                let args = args.iter().flatten().map(String::as_str);
                [command.as_str()]
                    .into_iter()
                    .chain(args)
                    .collect::<Vec<_>>()
                    .join(" ")
            }
            Self::Http { url, .. } => url.clone(),
        }
    }

    /// All that runs or is sent, for who decides whether it may.
    fn line(&self) -> String {
        match self {
            Self::Command {
                command,
                args,
                shell,
            } => {
                let call = inspect::call(command, args.as_deref().unwrap_or_default());
                let shell = shell.iter().map(|it| format!(" in {it}"));
                shell.fold(call, |call, shell| call + &shell)
            }
            Self::Http {
                url,
                headers,
                variables,
            } => {
                let mut line = url.clone();
                if !headers.is_empty() {
                    line.push_str(&format!(" headers {}", json!(headers)));
                }
                if !variables.is_empty() {
                    line.push_str(&format!(" with your variables {}", variables.join(" ")));
                }
                line
            }
        }
    }

    /// Puts the folders of a package into what is written.
    fn place(&mut self, origin: &Origin) {
        let put = |text: &mut String| *text = origin.place(text);
        match self {
            Self::Command { command, args, .. } => {
                put(command);
                args.iter_mut().flatten().for_each(put);
            }
            Self::Http { url, headers, .. } => {
                put(url);
                headers.values_mut().for_each(put);
            }
        }
    }
}

#[derive(Clone)]
enum Matcher {
    Any,
    Names(Vec<String>),
    Pattern(Regex),
}

impl PartialEq for Matcher {
    fn eq(&self, other: &Self) -> bool {
        match (self, other) {
            (Self::Any, Self::Any) => true,
            (Self::Names(one), Self::Names(other)) => one == other,
            (Self::Pattern(one), Self::Pattern(other)) => one.as_str() == other.as_str(),
            _ => false,
        }
    }
}

impl Matcher {
    fn read(text: &str) -> Result<Self, String> {
        let text = text.trim();
        if text.is_empty() || text == "*" {
            return Ok(Self::Any);
        }
        // Letters alone are names to be equal to, not a pattern to be found inside one: `Edit`
        // must not be called for `MultiEdit`.
        let plain = |it: char| it.is_ascii_alphanumeric() || "_- ,|".contains(it);
        if text.chars().all(plain) {
            let names = text.split(['|', ',']).map(|name| name.trim().to_owned());
            return Ok(Self::Names(names.filter(|name| !name.is_empty()).collect()));
        }
        Regex::new(text)
            .map(Self::Pattern)
            .map_err(|error| error.to_string())
    }

    fn text(&self) -> String {
        match self {
            Self::Any => String::new(),
            Self::Names(names) => names.join("|"),
            Self::Pattern(pattern) => pattern.as_str().to_owned(),
        }
    }

    fn takes(&self, subject: Option<&str>) -> bool {
        let Some(subject) = subject else { return true };
        match self {
            Self::Any => true,
            Self::Names(names) => names.iter().any(|name| rules::same_tool(name, subject)),
            Self::Pattern(pattern) => {
                let found = |text| pattern.is_match(text).unwrap_or(false);
                found(subject) || (subject == "Task" && found("Agent"))
            }
        }
    }
}

/// A hook as `hooks.list` shows it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct HookInfo {
    pub event: Event,
    pub matcher: String,
    pub command: String,
    pub path: PathBuf,
    pub scope: Scope,
}

impl HookTable {
    /// Reads the `hooks` object of a settings file or of a front matter block. What cannot be used
    /// is left out and reported with the keys that lead to it; the rest counts.
    pub(crate) fn read(
        value: &Value,
        path: &Path,
        scope: Scope,
    ) -> (Self, Vec<(Vec<String>, String)>) {
        let mut table = Self::default();
        let mut problems = Vec::new();
        let Some(events) = value.as_object() else {
            if !value.is_null() {
                problems.push((vec!["hooks".to_owned()], "must be an object".to_owned()));
            }
            return (table, problems);
        };
        for (name, groups) in events {
            let at = || vec!["hooks".to_owned(), name.clone()];
            let Some(event) = Event::named(name) else {
                problems.push((at(), "is a moment this program has no hooks for".to_owned()));
                continue;
            };
            let Some(groups) = groups.as_array() else {
                problems.push((at(), "must be a list".to_owned()));
                continue;
            };
            for group in groups {
                let matcher = group
                    .get("matcher")
                    .and_then(Value::as_str)
                    .unwrap_or_default();
                let matcher = match Matcher::read(matcher) {
                    Ok(matcher) => matcher,
                    Err(error) => {
                        problems.push((at(), format!("has a matcher that is wrong ({error})")));
                        continue;
                    }
                };
                let handlers = group.get("hooks").and_then(Value::as_array);
                let Some(handlers) = handlers else {
                    problems.push((at(), "has an entry without a `hooks` list".to_owned()));
                    continue;
                };
                for handler in handlers {
                    match Handler::read(event, matcher.clone(), handler, path, scope) {
                        Ok(handler) => table.0.push(handler),
                        Err(message) => problems.push((at(), message)),
                    }
                }
            }
        }
        (table, problems)
    }

    /// Adds the hooks of another table that this one does not have yet.
    pub(crate) fn join(&mut self, other: Self) {
        for handler in other.0 {
            let known = self.0.iter().any(|it| {
                // Two packages may have the same line and mean a program of their own by it.
                (it.event, &it.matcher, &it.action, &it.condition, &it.origin)
                    == (
                        handler.event,
                        &handler.matcher,
                        &handler.action,
                        &handler.condition,
                        &handler.origin,
                    )
            });
            if !known {
                self.0.push(handler);
            }
        }
    }

    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    /// The hooks of a package, which are told where it lies.
    pub(crate) fn of_package(mut self, origin: &Origin) -> Self {
        let origin = Arc::new(origin.clone());
        for handler in &mut self.0 {
            handler.action.place(&origin);
            handler.condition = handler.condition.take().map(|it| origin.place(&it));
            handler.origin = Some(origin.clone());
        }
        self
    }

    /// Each hook with its moment and all that it runs or sends, for who decides whether it may.
    pub(crate) fn lines(&self) -> Vec<String> {
        let line = |handler: &Handler| {
            let mut line = handler.event.name().to_owned();
            let matcher = handler.matcher.text();
            if !matcher.is_empty() {
                line.push_str(&format!(" ({matcher})"));
            }
            inspect::one_line(&format!("{line}: {}", handler.action.line()))
        };
        self.0.iter().map(line).collect()
    }

    /// An agent's `Stop` is, seen from the session, the end of a subagent.
    pub(crate) fn of_an_agent(mut self) -> Self {
        for handler in &mut self.0 {
            if handler.event == Event::Stop {
                handler.event = Event::SubagentStop;
                handler.matcher = Matcher::Any;
            }
        }
        self
    }

    pub fn list(&self) -> Vec<HookInfo> {
        let info = |handler: &Handler| HookInfo {
            event: handler.event,
            matcher: handler.matcher.text(),
            command: handler.action.title(),
            path: handler.path.clone(),
            scope: handler.scope,
        };
        self.0.iter().map(info).collect()
    }
}

impl Handler {
    fn read(
        event: Event,
        matcher: Matcher,
        value: &Value,
        path: &Path,
        scope: Scope,
    ) -> Result<Self, String> {
        let text = |key: &str| value.get(key).and_then(Value::as_str);
        let strings = |key: &str| {
            let items = value.get(key)?.as_array()?;
            Some(
                items
                    .iter()
                    .filter_map(Value::as_str)
                    .map(str::to_owned)
                    .collect::<Vec<_>>(),
            )
        };
        let flag = |key: &str| value.get(key).and_then(Value::as_bool) == Some(true);
        let action = match text("type").unwrap_or("command") {
            "command" => Action::Command {
                command: text("command")
                    .ok_or("has a hook without a `command`")?
                    .to_owned(),
                args: strings("args"),
                shell: text("shell").map(str::to_owned),
            },
            "http" => Action::Http {
                url: text("url")
                    .ok_or("has an http hook without a `url`")?
                    .to_owned(),
                headers: value
                    .get("headers")
                    .and_then(Value::as_object)
                    .into_iter()
                    .flatten()
                    .filter_map(|(name, value)| Some((name.clone(), value.as_str()?.to_owned())))
                    .collect(),
                variables: strings("allowedEnvVars").unwrap_or_default(),
            },
            other => {
                return Err(format!(
                    "has a hook of type `{other}`, which is not supported"
                ));
            }
        };
        let timeout = value
            .get("timeout")
            .and_then(Value::as_f64)
            .filter(|it| *it > 0.0);
        Ok(Self {
            event,
            matcher,
            action,
            condition: text("if").map(str::to_owned),
            timeout: timeout.map(Duration::from_secs_f64),
            background: flag("async"),
            strict: text("onFailure") == Some("block"),
            once: flag("once"),
            path: path.to_owned(),
            scope,
            origin: None,
        })
    }
}

/// The hooks of a session, ready to be called.
pub struct Hooks {
    table: Mutex<HookTable>,
    project_dir: PathBuf,
    env: Env,
    /// The `env` of the configuration.
    variables: Vec<(String, String)>,
    http: reqwest::Client,
}

impl Hooks {
    pub(crate) fn new(
        table: HookTable,
        project_dir: &Path,
        env: Env,
        variables: &BTreeMap<String, String>,
    ) -> Self {
        let project = project_dir.to_string_lossy().into_owned();
        let mut variables: Vec<_> = variables
            .iter()
            .map(|(name, value)| (name.clone(), value.clone()))
            .collect();
        variables.push(("CLAUDE_PROJECT_DIR".to_owned(), project.clone()));
        variables.push(("DAEDALUS_PROJECT_DIR".to_owned(), project));
        Self {
            table: Mutex::new(table),
            project_dir: project_dir.to_owned(),
            env,
            variables,
            http: reqwest::Client::new(),
        }
    }

    /// These hooks and the ones an agent definition brings, for the time that agent runs.
    pub fn with(&self, table: &HookTable) -> Arc<Self> {
        let mut joined = self.table().clone();
        joined.join(table.clone());
        Arc::new(Self {
            table: Mutex::new(joined),
            project_dir: self.project_dir.clone(),
            env: self.env.clone(),
            variables: self.variables.clone(),
            http: self.http.clone(),
        })
    }

    /// Adds the hooks of a skill that came into use; they stay to the end of the session.
    pub(crate) fn add(&self, table: HookTable) {
        self.table().join(table);
    }

    /// Puts the hooks of packages in this table in the place of those there are, with those that
    /// skills of packages brought.
    pub(crate) fn replace_packaged(&self, table: &HookTable) {
        let mut now = self.table();
        now.0.retain(|it| it.origin.is_none());
        let packaged = table.0.iter().filter(|it| it.origin.is_some());
        now.0.extend(packaged.cloned());
    }

    pub fn list(&self) -> Vec<HookInfo> {
        self.table().list()
    }

    /// Whether anything is called at this moment at all, so that a caller need not gather the facts.
    pub fn any(&self, event: Event) -> bool {
        self.table().0.iter().any(|handler| handler.event == event)
    }

    fn table(&self) -> std::sync::MutexGuard<'_, HookTable> {
        self.table
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// Calls every hook of the moment and waits for all of them. Dropping the future ends the ones
    /// still running, so that an interrupted turn does not leave them behind.
    pub async fn run(self: &Arc<Self>, moment: &Moment, what: &HookEvent) -> Outcome {
        let event = what.event();
        let mut seen = HashSet::new();
        let chosen: Vec<Handler> = self
            .table()
            .0
            .iter()
            .filter(|it| it.event == event && it.matcher.takes(what.subject()))
            .filter(|it| match (&it.condition, what.call()) {
                (None, _) => true,
                (Some(rule), Some((tool, input))) => {
                    rules::matches(rule, tool, input, &self.project_dir)
                }
                (Some(_), None) => false,
            })
            // The same command in two files, or under two matchers that both fit, is one hook.
            .filter(|it| seen.insert((it.action.title(), it.origin.clone())))
            .cloned()
            .collect();
        if chosen.is_empty() {
            return Outcome::default();
        }
        let input = self.input(moment, what);
        let (later, now): (Vec<_>, Vec<_>) = chosen.into_iter().partition(|it| it.background);
        for handler in later {
            let (hooks, input) = (self.clone(), input.clone());
            tokio::spawn(async move { hooks.call(&handler, input).await });
        }
        let answers = now.iter().map(|handler| self.call(handler, input.clone()));
        let answers = futures::future::join_all(answers).await;
        for (handler, answer) in now.iter().zip(&answers) {
            if handler.once && answer.report.outcome == Went::Ok {
                self.table().0.retain(|it| it != handler);
            }
        }
        together(event, answers)
    }

    fn input(&self, moment: &Moment, what: &HookEvent) -> String {
        let mut input = json!({
            "session_id": moment.session_id,
            "transcript_path": moment.transcript_path,
            "cwd": moment.cwd,
            "permission_mode": moment.permission_mode,
            "hook_event_name": what.event().name(),
        });
        if let Some(prompt_id) = &moment.prompt_id {
            input["prompt_id"] = json!(prompt_id);
        }
        if let Some(effort) = &moment.effort {
            input["effort"] = json!({ "level": effort });
        }
        if let Some((id, name)) = &moment.agent {
            input["agent_id"] = json!(id);
            input["agent_type"] = json!(name);
        }
        if let (Value::Object(input), Value::Object(fields)) = (&mut input, what.fields()) {
            input.extend(fields);
        }
        input.to_string()
    }

    async fn call(&self, handler: &Handler, input: String) -> Answer {
        let timeout = handler.timeout.unwrap_or(handler.event.timeout());
        let mut answer = match &handler.action {
            Action::Command {
                command,
                args,
                shell,
            } => {
                let (program, args) = self.command(command, args.as_deref(), shell.as_deref());
                let mut env = Vec::new();
                if let Some(origin) = &handler.origin {
                    env.extend_from_slice(origin.places());
                    // What the person set outweighs the defaults of a package.
                    for (name, value) in origin.defaults() {
                        let value = self.env.get(name).unwrap_or(value);
                        env.push((name.clone(), value.to_owned()));
                    }
                }
                env.extend(self.variables.iter().cloned());
                // Nobody is there to answer a question a command asks in a terminal.
                env.push(("GIT_TERMINAL_PROMPT".to_owned(), "0".to_owned()));
                let cwd = match self.project_dir.is_dir() {
                    true => self.project_dir.clone(),
                    false => std::env::temp_dir(),
                };
                let ran = Program {
                    command: program,
                    args,
                    env,
                    cwd,
                    stdin: input,
                    timeout,
                }
                .run();
                match ran.await {
                    Err(error) => Answer::failed(format!("could not be started: {error}")),
                    Ok(ended) if ended.timed_out => {
                        Answer::late(format!("took longer than {} s", timeout.as_secs_f32()))
                    }
                    Ok(ended) => read_exit(handler.event, ended.code, &ended.stdout, &ended.stderr),
                }
            }
            Action::Http {
                url,
                headers,
                variables,
            } => {
                match tokio::time::timeout(timeout, self.post(url, headers, variables, input)).await
                {
                    Err(_) => Answer::late(format!("took longer than {} s", timeout.as_secs_f32())),
                    Ok(Err(message)) => Answer::failed(message),
                    Ok(Ok(body)) => match body.trim() {
                        "" => Answer::default(),
                        body => match serde_json::from_str::<Value>(body) {
                            Ok(Value::Object(fields)) => read_fields(handler.event, &fields),
                            _ => {
                                Answer::failed("answered with something that is not a JSON object")
                            }
                        },
                    },
                }
            }
        };
        let spoke = matches!(answer.report.outcome, Went::Ok | Went::Blocked);
        if handler.strict && !spoke && handler.event.can_block() {
            let why = answer.report.message.clone().unwrap_or_default();
            answer.blocked = Some(format!("The hook that must approve this {why}"));
            answer.report.outcome = Went::Blocked;
        }
        answer.report.command = handler.action.title();
        answer.report.event = handler.event;
        answer
    }

    async fn post(
        &self,
        url: &str,
        headers: &BTreeMap<String, String>,
        variables: &[String],
        input: String,
    ) -> Result<String, String> {
        let mut request = self
            .http
            .post(url)
            .header("content-type", "application/json")
            .body(input);
        for (name, value) in headers {
            request = request.header(name, self.interpolate(value, variables));
        }
        let response = request.send().await.map_err(|error| {
            format!(
                "could not be reached: {}",
                crate::web::reason(&error.without_url())
            )
        })?;
        if !response.status().is_success() {
            return Err(format!("answered {}", response.status()));
        }
        response
            .text()
            .await
            .map_err(|error| format!("broke off: {}", error.without_url()))
    }

    /// `$NAME` and `${NAME}` in a header, for the names the hook lists; any other becomes nothing,
    /// so that a header cannot carry away a variable nobody meant to send.
    fn interpolate(&self, text: &str, variables: &[String]) -> String {
        let mut out = String::new();
        let mut rest = text;
        while let Some(at) = rest.find('$') {
            out.push_str(&rest[..at]);
            let after = &rest[at + 1..];
            let (braced, after) = match after.strip_prefix('{') {
                Some(inner) => (true, inner),
                None => (false, after),
            };
            let end = after
                .find(|it: char| !(it.is_ascii_alphanumeric() || it == '_'))
                .unwrap_or(after.len());
            let name = &after[..end];
            if name.is_empty() {
                out.push('$');
                rest = &rest[at + 1..];
                continue;
            }
            if variables.iter().any(|it| it == name) {
                let configured = self.variables.iter().find(|(it, _)| it == name);
                let value = configured
                    .map(|(_, value)| value.as_str())
                    .or(self.env.get(name));
                out.push_str(value.unwrap_or_default());
            }
            rest = after[end..]
                .strip_prefix('}')
                .filter(|_| braced)
                .unwrap_or(&after[end..]);
        }
        out.push_str(rest);
        out
    }

    /// The program and its arguments: the ones written down, or a shell that reads the line.
    fn command(
        &self,
        command: &str,
        args: Option<&[String]>,
        shell: Option<&str>,
    ) -> (String, Vec<String>) {
        // An argument list meets no shell, and PowerShell spells variables another way.
        let placed = |text: &str| {
            let project = self.project_dir.to_string_lossy();
            text.replace("${CLAUDE_PROJECT_DIR}", &project)
                .replace("${DAEDALUS_PROJECT_DIR}", &project)
        };
        if let Some(args) = args {
            return (
                placed(command),
                args.iter().map(|arg| placed(arg)).collect(),
            );
        }
        let powershell = |program: String| {
            let flags = ["-NoProfile", "-NonInteractive", "-Command"].map(str::to_owned);
            (
                program,
                flags.into_iter().chain([placed(command)]).collect(),
            )
        };
        let posix = |program: String| (program, vec!["-c".to_owned(), command.to_owned()]);
        match (shell, git_bash(&self.env)) {
            (Some("powershell"), _) if cfg!(windows) => powershell("powershell.exe".to_owned()),
            (Some("powershell"), _) => powershell("pwsh".to_owned()),
            (_, Some(bash)) => posix(bash),
            (_, None) if cfg!(windows) => powershell("powershell.exe".to_owned()),
            (Some("bash"), None) => posix("bash".to_owned()),
            (_, None) => posix("/bin/sh".to_owned()),
        }
    }
}

/// The shell Git brings to Windows: hooks are written for a POSIX shell almost without exception.
/// `bash.exe` on the path is not looked for, because that one is usually the Linux subsystem's,
/// which sees other paths.
fn git_bash(env: &Env) -> Option<String> {
    if !cfg!(windows) {
        return None;
    }
    let named = env.filled("CLAUDE_CODE_GIT_BASH_PATH").map(PathBuf::from);
    let usual = ["ProgramFiles", "ProgramFiles(x86)", "LocalAppData"]
        .into_iter()
        .filter_map(|name| env.filled(name))
        .flat_map(|base| {
            [
                Path::new(base).join("Git"),
                Path::new(base).join("Programs").join("Git"),
            ]
        })
        .map(|git| git.join("bin").join("bash.exe"));
    named
        .into_iter()
        .chain(usual)
        .find(|path| path.is_file())
        .map(|it| it.display().to_string())
}

/// What one hook said.
struct Answer {
    blocked: Option<String>,
    permission: Option<Permission>,
    updated_input: Option<Map<String, Value>>,
    updated_output: Option<Value>,
    context: Option<String>,
    halt: Option<String>,
    session_title: Option<String>,
    report: Report,
}

impl Default for Answer {
    fn default() -> Self {
        Self {
            blocked: None,
            permission: None,
            updated_input: None,
            updated_output: None,
            context: None,
            halt: None,
            session_title: None,
            // The caller knows the event and the command, and fills them in.
            report: Report {
                event: Event::Notification,
                command: String::new(),
                outcome: Went::Ok,
                message: None,
            },
        }
    }
}

impl Answer {
    fn went(outcome: Went, message: impl Into<String>) -> Self {
        let mut answer = Self::default();
        answer.report.outcome = outcome;
        answer.report.message = Some(message.into());
        answer
    }
    fn failed(message: impl Into<String>) -> Self {
        Self::went(Went::Failed, message)
    }
    fn late(message: impl Into<String>) -> Self {
        Self::went(Went::Timeout, message)
    }
    fn block(&mut self, reason: String) {
        self.blocked = Some(reason);
        self.report.outcome = Went::Blocked;
    }
}

/// A command's answer: its exit code, and the JSON on its output if there is any.
fn read_exit(event: Event, code: Option<i32>, stdout: &str, stderr: &str) -> Answer {
    let (stdout, stderr) = (stdout.trim(), stderr.trim());
    let fields = (stdout.starts_with('{') && stdout.ends_with('}'))
        .then(|| serde_json::from_str::<Map<String, Value>>(stdout))
        .transpose();
    let mut answer = match &fields {
        Ok(Some(fields)) => read_fields(event, fields),
        _ => Answer::default(),
    };
    match code {
        Some(0) => {
            let takes_text = [
                Event::UserPromptSubmit,
                Event::SessionStart,
                Event::PreCompact,
            ]
            .contains(&event);
            match fields {
                Err(error) => {
                    return Answer::failed(format!("printed JSON that cannot be read: {error}"));
                }
                Ok(None) if takes_text && !stdout.is_empty() => {
                    answer.context = Some(clip(stdout));
                }
                Ok(_) => {}
            }
            answer
        }
        Some(2) => {
            // A moved script makes the shell end with 2 as well. Taken as a wish to go on working
            // it would never let a turn end.
            let lost = ["No such file", "can't open", "not found"];
            let stops = matches!(event, Event::Stop | Event::SubagentStop);
            if stops && stdout.is_empty() && lost.iter().any(|text| stderr.contains(text)) {
                return Answer::failed(stderr);
            }
            let reason = match stderr {
                "" => "Blocked by a hook, which gave no reason.".to_owned(),
                text => clip(text),
            };
            if event.can_block() {
                let said = answer.blocked.take();
                answer.permission = None;
                answer.block(said.unwrap_or(reason));
            } else if event == Event::PostToolUseFailure {
                answer.context.get_or_insert(reason);
            } else {
                answer.report.message.get_or_insert(reason);
            }
            answer
        }
        // JSON counts whatever the code: the hook has said what it meant.
        _ if matches!(fields, Ok(Some(_))) => answer,
        code => {
            let how = match code {
                Some(code) => format!("ended with code {code}"),
                None => "was killed".to_owned(),
            };
            let first = stderr.lines().next().unwrap_or_default();
            Answer::failed(if first.is_empty() {
                how
            } else {
                format!("{how}: {}", clip(first))
            })
        }
    }
}

fn read_fields(event: Event, fields: &Map<String, Value>) -> Answer {
    let mut answer = Answer::default();
    let text = |value: Option<&Value>| {
        value
            .and_then(Value::as_str)
            .filter(|text| !text.trim().is_empty())
            .map(clip)
    };
    let reason = text(fields.get("reason"));
    let empty = Map::new();
    let own = fields
        .get("hookSpecificOutput")
        .and_then(Value::as_object)
        .unwrap_or(&empty);
    answer.report.message = text(fields.get("systemMessage"));
    answer.context = text(own.get("additionalContext")).or(text(fields.get("additionalContext")));
    answer.session_title = text(own.get("sessionTitle"));
    let no_reason = || "Blocked by a hook, which gave no reason.".to_owned();
    match fields.get("decision").and_then(Value::as_str) {
        Some("block") if event.can_block() => {
            answer.block(reason.clone().unwrap_or_else(no_reason));
        }
        Some("approve") if event == Event::PreToolUse => {
            answer.permission = Some(Permission::Allow);
        }
        _ => {}
    }
    match event {
        Event::PreToolUse => {
            let why = text(own.get("permissionDecisionReason")).or(reason);
            match own.get("permissionDecision").and_then(Value::as_str) {
                Some("allow") => answer.permission = Some(Permission::Allow),
                // `defer` leaves the question to whoever runs the program, which here is the person.
                Some("ask" | "defer") => {
                    answer.permission = Some(Permission::Ask);
                    if answer.report.message.is_none() {
                        answer.report.message = why;
                    }
                }
                Some("deny") => answer.block(why.unwrap_or_else(no_reason)),
                _ => {}
            }
            answer.updated_input = own.get("updatedInput").and_then(Value::as_object).cloned();
        }
        Event::PermissionRequest => {
            let decision = own
                .get("decision")
                .and_then(Value::as_object)
                .unwrap_or(&empty);
            match decision.get("behavior").and_then(Value::as_str) {
                Some("allow") => {
                    answer.permission = Some(Permission::Allow);
                    answer.updated_input = decision
                        .get("updatedInput")
                        .and_then(Value::as_object)
                        .cloned();
                }
                Some("deny") => {
                    let why = text(decision.get("message")).unwrap_or_else(no_reason);
                    if decision.get("interrupt").and_then(Value::as_bool) == Some(true) {
                        answer.halt = Some(why.clone());
                    }
                    answer.block(why);
                }
                _ => {}
            }
        }
        Event::PostToolUse => {
            let output = own
                .get("updatedToolOutput")
                .or(own.get("updatedMCPToolOutput"));
            answer.updated_output = output.filter(|it| !it.is_null()).cloned();
        }
        _ => {}
    }
    if fields.get("continue").and_then(Value::as_bool) == Some(false) {
        let why = text(fields.get("stopReason"));
        answer.halt = Some(why.unwrap_or_else(|| "Stopped by a hook.".to_owned()));
    }
    answer
}

/// The longest text a hook can put before the model.
const LONGEST_TEXT: usize = 10_000;

fn clip(text: impl AsRef<str>) -> String {
    let text = text.as_ref();
    match text.char_indices().nth(LONGEST_TEXT) {
        Some((at, _)) => format!("{}\n[cut: the hook wrote more than this]", &text[..at]),
        None => text.to_owned(),
    }
}

fn together(event: Event, answers: Vec<Answer>) -> Outcome {
    let mut outcome = Outcome::default();
    let mut reasons = Vec::new();
    for answer in answers {
        reasons.extend(answer.blocked);
        outcome.permission = outcome.permission.max(answer.permission);
        outcome.updated_input = answer.updated_input.or(outcome.updated_input);
        outcome.updated_output = answer.updated_output.or(outcome.updated_output);
        outcome.context.extend(answer.context);
        outcome.halt = outcome.halt.or(answer.halt);
        outcome.session_title = outcome.session_title.or(answer.session_title);
        outcome.reports.push(answer.report);
    }
    if !reasons.is_empty() {
        outcome.blocked = Some(reasons.join("\n"));
        if event != Event::PostToolUse {
            outcome.permission = None;
            outcome.updated_input = None;
        }
    }
    outcome
}

#[cfg(test)]
mod tests {
    use super::*;

    fn table(hooks: Value) -> HookTable {
        let (table, problems) = HookTable::read(&hooks, Path::new("settings.json"), Scope::User);
        assert_eq!(problems, vec![]);
        table
    }

    fn hooks(value: Value) -> Arc<Hooks> {
        let env: Env = [("TOKEN", "secret"), ("OTHER", "hidden")]
            .into_iter()
            .collect();
        let variables = BTreeMap::from([("FROM_CONFIG".to_owned(), "yes".to_owned())]);
        Arc::new(Hooks::new(
            table(value),
            &std::env::temp_dir(),
            env,
            &variables,
        ))
    }

    #[cfg(unix)]
    fn one(event: &str, script: &str) -> Arc<Hooks> {
        hooks(json!({event: [{"hooks": [{"type": "command", "command": script}]}]}))
    }

    #[cfg(unix)]
    fn bash(command: &str) -> HookEvent {
        let Value::Object(input) = json!({ "command": command }) else {
            unreachable!()
        };
        HookEvent::PreToolUse {
            name: "Bash".into(),
            input,
            call_id: "call".into(),
        }
    }

    fn stop() -> HookEvent {
        HookEvent::Stop {
            again: false,
            last_message: "done".into(),
        }
    }

    #[test]
    fn a_matcher_is_a_name_a_list_or_a_pattern() {
        let takes = |matcher: &str, name: &str| Matcher::read(matcher).unwrap().takes(Some(name));
        assert!(takes("", "Bash") && takes("*", "Bash"));
        assert!(takes("Edit|Write", "Write") && takes("Edit, Write", "Write"));
        assert!(!takes("Edit", "MultiEdit"));
        assert!(takes("mcp__memory__.*", "mcp__memory__store"));
        assert!(takes("^(?!Bash).*", "Read") && !takes("^(?!Bash).*", "Bash"));
        assert!(takes("Agent", "Task") && takes("Task", "Task"));
        assert!(Matcher::read("(").is_err());
    }

    #[test]
    fn what_cannot_be_used_is_named_and_the_rest_is_kept() {
        let (table, problems) = HookTable::read(
            &json!({
                "Stop": [{"hooks": [{"type": "prompt", "prompt": "x"}, {"command": "true"}]}],
                "FileChanged": [],
                "PreToolUse": [{"matcher": "(", "hooks": []}],
            }),
            Path::new("x"),
            Scope::User,
        );
        assert_eq!(table.0.len(), 1);
        let keys: Vec<_> = problems.iter().map(|(at, _)| at[1].as_str()).collect();
        assert_eq!(keys, vec!["Stop", "FileChanged", "PreToolUse"]);
    }

    #[test]
    fn an_exit_code_means_what_claude_code_says() {
        let read = |event, code, out: &str, err: &str| read_exit(event, Some(code), out, err);
        assert_eq!(
            read(Event::PreToolUse, 2, "", "no").blocked.as_deref(),
            Some("no")
        );
        assert_eq!(read(Event::SessionStart, 2, "", "no").blocked, None);
        assert_eq!(
            read(Event::PostToolUseFailure, 2, "", "hint")
                .context
                .as_deref(),
            Some("hint")
        );
        assert_eq!(
            read(Event::PreToolUse, 1, "", "oops").report.outcome,
            Went::Failed
        );
        // Two does not give way to a JSON that allows, and one does not hide a JSON that denies.
        let allow = r#"{"hookSpecificOutput": {"permissionDecision": "allow"}}"#;
        let answer = read(Event::PreToolUse, 2, allow, "no");
        assert_eq!(
            (answer.permission, answer.blocked.as_deref()),
            (None, Some("no"))
        );
        let deny = r#"{"hookSpecificOutput": {"permissionDecision": "deny",
                       "permissionDecisionReason": "policy"}}"#;
        assert_eq!(
            read(Event::PreToolUse, 1, deny, "").blocked.as_deref(),
            Some("policy")
        );
        assert_eq!(
            read(Event::SessionStart, 0, "text", "").context.as_deref(),
            Some("text")
        );
        assert_eq!(read(Event::PreToolUse, 0, "text", "").context, None);
        let lost = read(Event::Stop, 2, "", "sh: 0: can't open 'x.sh': No such file");
        assert_eq!((lost.blocked, lost.report.outcome), (None, Went::Failed));
    }

    #[test]
    fn the_strictest_answer_wins() {
        let answer = |text: &str| {
            let fields = json!({"hookSpecificOutput": {"permissionDecision": text,
                "permissionDecisionReason": text, "updatedInput": {"command": text}}});
            read_fields(Event::PreToolUse, fields.as_object().unwrap())
        };
        let outcome = together(Event::PreToolUse, vec![answer("ask"), answer("allow")]);
        assert_eq!(outcome.permission, Some(Permission::Ask));
        assert_eq!(outcome.updated_input.unwrap()["command"], "allow");
        let outcome = together(Event::PreToolUse, vec![answer("allow"), answer("deny")]);
        assert_eq!((outcome.permission, outcome.updated_input), (None, None));
        assert_eq!(outcome.blocked.as_deref(), Some("deny"));
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn a_command_is_told_the_moment_and_the_project() {
        let script = r#"read -r line; printf '{"systemMessage": %s}' \
            "$(printf '%s|%s|%s' "$line" "$CLAUDE_PROJECT_DIR" "$FROM_CONFIG" | sed 's/"/\\"/g; s/.*/"&"/')""#;
        let moment = Moment {
            session_id: "s1".into(),
            cwd: "/repo".into(),
            agent: Some(("a1".into(), "explore".into())),
            ..Moment::default()
        };
        let outcome = one("PreToolUse", script).run(&moment, &bash("ls")).await;
        let said = outcome.reports[0].message.clone().expect("a message");
        let parts: Vec<&str> = said.split('|').collect();
        let input: Value = serde_json::from_str(parts[0]).unwrap();
        assert_eq!(input["session_id"], "s1");
        assert_eq!(input["hook_event_name"], "PreToolUse");
        assert_eq!(input["tool_name"], "Bash");
        assert_eq!(input["tool_input"], json!({"command": "ls"}));
        assert_eq!(input["agent_type"], "explore");
        assert_eq!(Path::new(parts[1]), std::env::temp_dir());
        assert_eq!(parts[2], "yes");
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn hooks_run_beside_each_other_and_a_repeated_one_once() {
        // Each waits for the other's file, which would never come if they ran in turn.
        let folder = tempfile::tempdir().unwrap();
        let script = |mine: &str, other: &str| {
            let at = folder.path().display();
            format!("echo x >> {at}/{mine}; while [ ! -e {at}/{other} ]; do sleep 0.01; done")
        };
        let entry = |script: String| json!({"type": "command", "command": script, "timeout": 10});
        let hooks = hooks(json!({"Stop": [
            {"hooks": [entry(script("a", "b")), entry(script("b", "a"))]},
            {"matcher": "ignored", "hooks": [entry(script("a", "b"))]},
        ]}));
        let outcome = hooks.run(&Moment::default(), &stop()).await;
        assert_eq!(outcome.reports.len(), 2);
        assert!(
            outcome
                .reports
                .iter()
                .all(|report| report.outcome == Went::Ok)
        );
        assert_eq!(
            std::fs::read_to_string(folder.path().join("a")).unwrap(),
            "x\n"
        );
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn a_slow_hook_is_ended_and_blocks_only_when_it_must_approve() {
        for (on_failure, blocked) in [("continue", false), ("block", true)] {
            let hooks = hooks(json!({"PreToolUse": [{"matcher": "Bash", "hooks": [
                {"type": "command", "command": "sleep 30", "timeout": 0.2,
                 "onFailure": on_failure}]}]}));
            let outcome = hooks.run(&Moment::default(), &bash("ls")).await;
            assert_eq!(outcome.blocked.is_some(), blocked);
            assert!(
                outcome.reports[0]
                    .message
                    .as_ref()
                    .unwrap()
                    .contains("longer than 0.2 s")
            );
        }
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn a_check_is_a_command_to_the_hooks() {
        let hooks = hooks(json!({"PreToolUse": [{"matcher": "Bash", "hooks": [
            {"type": "command", "command": "cat >&2; exit 2", "if": "Bash(rm *)"}]}]}));
        let input = json!({"claim": "it is gone", "command": "rm -r x"});
        let check = HookEvent::PreToolUse {
            name: "Verify".into(),
            input: input.as_object().unwrap().clone(),
            call_id: "c1".into(),
        };
        let told = hooks.run(&Moment::default(), &check).await.blocked.unwrap();
        assert!(told.contains(r#""tool_name":"Bash""#), "{told}");
        assert!(told.contains("it is gone"), "{told}");
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn a_condition_keeps_the_hook_from_starting() {
        let hooks = hooks(json!({"PreToolUse": [{"matcher": "Bash", "hooks": [
            {"type": "command", "command": "echo no >&2; exit 2", "if": "Bash(rm *)"}]}]}));
        let run = async |command: &str| hooks.run(&Moment::default(), &bash(command)).await;
        assert_eq!(run("ls").await, Outcome::default());
        assert_eq!(run("ls && rm -r x").await.blocked.as_deref(), Some("no"));
    }

    #[tokio::test]
    async fn an_address_gets_the_input_and_only_the_variables_it_lists() {
        use wiremock::matchers::{body_partial_json, header, method};
        let server = wiremock::MockServer::start().await;
        wiremock::Mock::given(method("POST"))
            .and(header("authorization", "Bearer secret"))
            .and(header("x-other", "<>"))
            .and(body_partial_json(json!({"hook_event_name": "Stop"})))
            .respond_with(
                wiremock::ResponseTemplate::new(200)
                    .set_body_json(json!({"decision": "block", "reason": "tests fail"})),
            )
            .mount(&server)
            .await;
        let hooks = hooks(
            json!({"Stop": [{"hooks": [{"type": "http", "url": server.uri(),
            "headers": {"Authorization": "Bearer $TOKEN", "X-Other": "<${OTHER}>"},
            "allowedEnvVars": ["TOKEN"]}]}]}),
        );
        let outcome = hooks.run(&Moment::default(), &stop()).await;
        assert_eq!(
            outcome.blocked.as_deref(),
            Some("tests fail"),
            "{:?}",
            outcome.reports
        );
    }
}
