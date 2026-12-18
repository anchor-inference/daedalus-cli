//! A client for the engine's tests: it starts the engine with a script, answers the engine's
//! requests and keeps everything that was said.

// Each test file is a program of its own and uses its own part of this.
#![allow(dead_code)]

use std::collections::{HashMap, VecDeque};
use std::ffi::OsStr;
use std::io::{BufRead, BufReader, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, Command, Stdio};
use std::sync::mpsc::{Receiver, channel};
use std::time::{Duration, Instant};

use serde_json::{Value, json};

const PATIENCE: Duration = Duration::from_secs(20);

pub struct Client {
    child: Child,
    stdin: Option<ChildStdin>,
    lines: Receiver<Value>,
    next: u64,
    /// Everything received and not yet waited for, in order.
    pub seen: Vec<Value>,
    waiting: VecDeque<Value>,
    pub dir: PathBuf,
    /// Whether `tool.call` is answered as soon as it arrives.
    pub answer: bool,
    /// Whether `permission.request` is allowed as soon as it arrives.
    pub allow: bool,
    pub calls: Vec<Value>,
    /// What `text.clean` takes out.
    pub secret: String,
}

pub fn now_ms() -> i64 {
    let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH);
    now.unwrap().as_millis() as i64
}

pub fn tools() -> Value {
    json!([
        {"name": "Read", "description": "Read a file.", "read_only": true, "parallel": true,
         "input_schema": {"type": "object", "properties": {
            "path": {"type": "string"}, "limit": {"type": "integer"}}, "required": ["path"]}},
        {"name": "Edit", "description": "Change a file.", "families": ["anthropic", "other"],
         "input_schema": {"type": "object", "properties": {
            "path": {"type": "string"}, "old": {"type": "string"}, "new": {"type": "string"}}}},
        {"name": "ApplyPatch", "description": "Change files.", "families": ["openai"],
         "input_schema": {"type": "object", "properties": {"input": {"type": "string"}}}},
        {"name": "Bash", "description": "Run a command.",
         "input_schema": {"type": "object", "properties": {"command": {"type": "string"}}}},
    ])
}

impl Client {
    /// Start the engine in `dir` with `script`; requests are recorded to `dir/requests.jsonl`.
    pub fn start(dir: &Path, mut script: Value) -> Self {
        Self::start_with(dir, &mut script, json!({}))
    }

    pub fn start_with(dir: &Path, script: &mut Value, config: Value) -> Self {
        script["record"] = json!(dir.join("requests.jsonl"));
        let path = dir.join("script.json");
        std::fs::write(&path, script.to_string()).unwrap();
        Self::begin(
            dir,
            &["--script".as_ref(), path.as_os_str()],
            &config,
            &json!({}),
        )
    }

    /// Start the engine as a person has it, with the providers of `config`.
    pub fn start_real(dir: &Path, config: &Value, credentials: &Value) -> Self {
        Self::begin(dir, &[], config, credentials)
    }

    fn begin(dir: &Path, arguments: &[&OsStr], config: &Value, credentials: &Value) -> Self {
        std::fs::write(dir.join("config.json"), config.to_string()).unwrap();
        // The hooks, skills and keys of whoever runs the tests stay out of them.
        let home = dir.join("home");
        std::fs::create_dir_all(&home).unwrap();
        let mut command = Command::new(env!("CARGO_BIN_EXE_dae-engine"));
        command.args(arguments).env_clear();
        // Windows finds its sockets through this one: without it no connection can be made.
        if let Some(root) = std::env::var_os("SystemRoot") {
            command.env("SystemRoot", root);
        }
        let mut child = command
            .env("PATH", std::env::var_os("PATH").unwrap_or_default())
            .env("HOME", home)
            .env("SHELL", "/bin/sh")
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .unwrap();
        let stdout = child.stdout.take().unwrap();
        let (tx, lines) = channel();
        std::thread::spawn(move || {
            for line in BufReader::new(stdout).lines() {
                let Ok(line) = line else { return };
                let message = serde_json::from_str(&line).expect("stdout carries messages only");
                if tx.send(message).is_err() {
                    return;
                }
            }
        });
        let mut client = Self {
            stdin: child.stdin.take(),
            child,
            lines,
            next: 0,
            seen: Vec::new(),
            waiting: VecDeque::new(),
            dir: dir.to_owned(),
            answer: true,
            allow: false,
            calls: Vec::new(),
            secret: "hunter2".to_owned(),
        };
        let answer = client.ask(
            "initialize",
            json!({
                "protocol": 1, "client": {"name": "a test", "version": "0", "pid": 4711},
                "config_dir": dir, "data_dir": dir.join("data"), "log_file": dir.join("log"),
                "credentials": credentials,
            }),
        );
        assert_eq!(answer["protocol"], 1);
        client
    }

    pub fn open(&mut self, more: Value) -> Value {
        let mut params = json!({"cwd": "/work/project", "trusted": true, "tools": tools()});
        for (key, value) in more.as_object().unwrap() {
            params[key] = value.clone();
        }
        self.ask("session.open", params)
    }

    pub fn write(&mut self, message: &Value) {
        let mut line = message.to_string();
        line.push('\n');
        self.stdin
            .as_mut()
            .unwrap()
            .write_all(line.as_bytes())
            .unwrap();
    }

    pub fn request(&mut self, method: &str, params: Value) -> u64 {
        self.next += 1;
        let id = self.next;
        self.write(&json!({"jsonrpc": "2.0", "id": id, "method": method, "params": params}));
        id
    }

    pub fn notify(&mut self, method: &str, params: Value) {
        self.write(&json!({"jsonrpc": "2.0", "method": method, "params": params}));
    }

    pub fn try_ask(&mut self, method: &str, params: Value) -> Result<Value, Value> {
        let id = self.request(method, params);
        let answer = self.until(|message| message["id"] == id && message.get("method").is_none());
        match answer.get("error") {
            Some(error) => Err(error.clone()),
            None => Ok(answer["result"].clone()),
        }
    }

    pub fn ask(&mut self, method: &str, params: Value) -> Value {
        self.try_ask(method, params)
            .unwrap_or_else(|error| panic!("{method}: {error}"))
    }

    pub fn reply(&mut self, call: &Value, result: Value) {
        self.write(&json!({"jsonrpc": "2.0", "id": call["id"], "result": result}));
    }

    fn receive(&mut self) -> Value {
        let message = self
            .lines
            .recv_timeout(PATIENCE)
            .unwrap_or_else(|_| self.give_up("nothing more came"));
        self.seen.push(message.clone());
        if message["method"] == "tool.call" {
            self.calls.push(message.clone());
            if self.answer {
                let result = hands(&message["params"]);
                self.reply(&message, result);
            }
        }
        if message["method"] == "text.clean" {
            let value = message["params"].to_string().replace(&self.secret, "«»");
            self.reply(&message, serde_json::from_str(&value).unwrap());
        }
        if message["method"] == "permission.request" && self.allow {
            self.reply(&message, json!({"decision": "allow"}));
        }
        message
    }

    /// The next message that fits; what came before it stays for the next wait.
    pub fn until(&mut self, fits: impl Fn(&Value) -> bool) -> Value {
        if let Some(at) = self.waiting.iter().position(&fits) {
            return self.waiting.remove(at).unwrap();
        }
        let end = Instant::now() + PATIENCE;
        while Instant::now() < end {
            let message = self.receive();
            if fits(&message) {
                return message;
            }
            self.waiting.push_back(message);
        }
        self.give_up("it did not come in time")
    }

    /// Leave out of the next waits what has come so far.
    pub fn forget(&mut self) {
        self.waiting.clear();
    }

    fn give_up(&self, what: &str) -> ! {
        let tail = &self.seen[self.seen.len().saturating_sub(12)..];
        panic!("{what}; the last messages were {tail:#?}")
    }

    pub fn event(&mut self, kind: &str) -> Value {
        self.until(|message| message["params"]["kind"] == kind)["params"]["payload"].clone()
    }

    pub fn send(&mut self, session: &str, text: &str) -> Value {
        let sent = json!({"session_id": session, "text": text, "client_id": text, "mode": "auto"});
        self.ask("turn.send", sent)
    }

    /// Send a message and wait for the turn's end.
    pub fn turn(&mut self, session: &str, text: &str) -> Value {
        self.send(session, text);
        self.event("turn.ended")
    }

    pub fn events(&self) -> Vec<(String, Value)> {
        let events = self
            .seen
            .iter()
            .filter(|message| message["method"] == "event");
        events
            .map(|message| &message["params"])
            .map(|event| {
                (
                    event["kind"].as_str().unwrap().to_owned(),
                    event["payload"].clone(),
                )
            })
            .collect()
    }

    /// The requests the models got, for one purpose or for all.
    pub fn requests(&self, purpose: &str) -> Vec<Value> {
        let text = std::fs::read_to_string(self.dir.join("requests.jsonl")).unwrap_or_default();
        let all = text
            .lines()
            .map(|line| serde_json::from_str::<Value>(line).unwrap());
        all.filter(|request| purpose.is_empty() || request["purpose"] == purpose)
            .collect()
    }

    /// Close stdin, as the client's end does, and wait for the engine's.
    pub fn end(&mut self) {
        self.stdin = None;
        let end = Instant::now() + PATIENCE;
        while Instant::now() < end {
            if let Some(status) = self.child.try_wait().unwrap() {
                assert!(status.success(), "{status}");
                return;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
        panic!("the engine did not end with its stdin");
    }

    pub fn kill(&mut self) {
        self.child.kill().unwrap();
        self.child.wait().unwrap();
    }
}

impl Drop for Client {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

/// The parts of a request in the order a provider reads them.
pub fn parts(request: &Value) -> Vec<String> {
    let mut parts = vec![request["model"].to_string(), request["tools"].to_string()];
    for message in request["messages"].as_array().unwrap() {
        let mut message = message.clone();
        message.as_object_mut().unwrap().remove("created_at");
        parts.push(message.to_string());
    }
    parts
}

pub fn assert_begins_with(before: &Value, request: &Value, what: &str) {
    let (before, request) = (parts(before), parts(request));
    for (index, part) in before.iter().enumerate() {
        let now = request.get(index);
        assert_eq!(
            now,
            Some(part),
            "{what}: part {index} of {} changed",
            before.len()
        );
    }
}

/// Check every conversation on its own, and give back how many requests were looked at.
pub fn check(client: &Client) -> usize {
    let mut last: HashMap<String, Value> = HashMap::new();
    let requests = client.requests("");
    for request in &requests {
        let key = request["session_key"].as_str().unwrap().to_owned();
        let purpose = request["purpose"].as_str().unwrap();
        if let Some(before) = last.get(&key) {
            assert_begins_with(before, request, &format!("{purpose} of {key}"));
        }
        // What is asked beside the conversation is not part of what comes next.
        if ["main", "task"].contains(&purpose) {
            last.insert(key, request.clone());
        }
    }
    requests.len()
}

/// What the client's tools do in these tests.
fn hands(call: &Value) -> Value {
    let input = &call["input"];
    let text = |text: String| json!([{"type": "text", "text": text}]);
    match call["name"].as_str().unwrap() {
        "Read" => {
            let path = input["path"].as_str().unwrap_or_default();
            let size = input["limit"].as_u64().unwrap_or(0) as usize;
            json!({"content": text(format!("contents of {path}{}", " line".repeat(size))), "is_error": false})
        }
        "Edit" => json!({"content": text("edited".into()), "is_error": false,
            "meta": {"changed_files": [input["path"]], "added": 1}}),
        "Bash" => {
            let command = input["command"].as_str().unwrap_or_default();
            let status = i64::from(command.contains("fail"));
            json!({"content": text(format!("ran {command}")), "is_error": status != 0,
                "meta": {"exit_code": status}})
        }
        _ => json!({"content": text("done".into()), "is_error": false}),
    }
}
