//! A small MCP server for the tests of this crate: over stdin and stdout when it is run, and
//! behind an HTTP test server through [`Server::handle`].
//!
//! It speaks the protocol by hand and not through the library the client uses, so that the two
//! cannot agree on a mistake.

use std::io::{BufRead, Write};

use serde_json::{Value, json};

#[derive(Default)]
pub struct Server {
    grown: bool,
}

impl Server {
    /// The messages that answer one message, in order.
    pub fn handle(&mut self, message: &Value) -> Vec<Value> {
        let Some(id) = message.get("id") else {
            return Vec::new();
        };
        let params = &message["params"];
        let mut before = Vec::new();
        let result = match message["method"].as_str().unwrap_or_default() {
            "initialize" => json!({
                "protocolVersion": "2025-06-18",
                "capabilities": {"tools": {"listChanged": true}, "prompts": {}, "resources": {}},
                "serverInfo": {"name": "test", "version": "1"},
                "instructions": "Call echo before anything else.",
            }),
            "ping" => json!({}),
            "tools/list" => json!({"tools": self.tools()}),
            "tools/call" => {
                let given = &params["arguments"];
                let text = |text: String| json!({"content": [{"type": "text", "text": text}]});
                match params["name"].as_str().unwrap_or_default() {
                    "echo" => text(format!("echo: {}", given["text"].as_str().unwrap_or("?"))),
                    "variable" => {
                        let name = given["name"].as_str().unwrap_or_default();
                        text(std::env::var(name).unwrap_or_else(|_| "not set".to_owned()))
                    }
                    "long" => text("all work and no play\n".repeat(4_000)),
                    "picture" => json!({"content": [
                        {"type": "image", "data": "iVBORw0KGgo=", "mimeType": "image/png"}
                    ]}),
                    "broken" => {
                        json!({"content": [{"type": "text", "text": "it broke"}], "isError": true})
                    }
                    "structured" => json!({"content": [], "structuredContent": {"degrees": 21}}),
                    "grow" => {
                        self.grown = true;
                        before.push(json!({
                            "jsonrpc": "2.0", "method": "notifications/tools/list_changed",
                        }));
                        text("grown".to_owned())
                    }
                    "end" => std::process::exit(0),
                    other => {
                        return vec![json!({"jsonrpc": "2.0", "id": id, "error": {
                            "code": -32602, "message": format!("no tool {other}"),
                        }})];
                    }
                }
            }
            "prompts/list" => json!({"prompts": [{
                "name": "review", "description": "Reviews a file",
                "arguments": [{"name": "file", "required": true}, {"name": "focus"}],
            }]}),
            "prompts/get" => {
                let given = &params["arguments"];
                let text = format!("Review {} for {}", given["file"], given["focus"]);
                json!({"messages": [{"role": "user", "content": {"type": "text", "text": text}}]})
            }
            "resources/list" => json!({"resources": [
                {"uri": "notes://today", "name": "Today", "description": "What was noted today"}
            ]}),
            "resources/read" => json!({"contents": [
                {"uri": params["uri"], "mimeType": "text/plain", "text": "Buy milk"}
            ]}),
            other => {
                return vec![json!({"jsonrpc": "2.0", "id": id, "error": {
                    "code": -32601, "message": format!("no method {other}"),
                }})];
            }
        };
        before.push(json!({"jsonrpc": "2.0", "id": id, "result": result}));
        before
    }

    fn tools(&self) -> Vec<Value> {
        let plain = |name: &str, about: &str| json!({"name": name, "description": about, "inputSchema": {"type": "object"}});
        let mut tools = vec![
            json!({
                "name": "echo", "description": "Says the text again",
                "annotations": {"readOnlyHint": true},
                "inputSchema": {"type": "object", "required": ["text"],
                                "properties": {"text": {"type": "string"}}},
            }),
            json!({
                "name": "variable", "description": "Gives a variable of the environment",
                "inputSchema": {"type": "object", "properties": {"name": {"type": "string"}}},
            }),
            plain("long", "Writes a very long text"),
            plain("picture", "Draws a picture"),
            plain("broken", "Never works"),
            plain("structured", "Measures the temperature of the room"),
            plain("grow", "Adds one more tool to the server"),
            plain("end", "Ends the server"),
        ];
        if self.grown {
            tools.push(plain("grown", "Deletes a calendar entry"));
        }
        tools
    }
}

/// `--fail <text>` writes the text to stderr and ends, as a server that is set up wrongly does;
/// `--wait <file>` starts to answer when the file exists.
pub fn main() {
    let given: Vec<String> = std::env::args().skip(1).collect();
    match given.first().map(String::as_str) {
        Some("--fail") => {
            eprintln!("{}", given[1]);
            std::process::exit(3);
        }
        Some("--wait") => {
            let file = std::path::Path::new(&given[1]);
            while !file.exists() {
                // The test is over, and whoever started this may have been killed.
                if !file.parent().is_some_and(std::path::Path::exists) {
                    return;
                }
                std::thread::sleep(std::time::Duration::from_millis(5));
            }
        }
        _ => {}
    }
    let mut server = Server::default();
    let mut out = std::io::stdout().lock();
    for line in std::io::stdin().lock().lines().map_while(Result::ok) {
        let Ok(message) = serde_json::from_str(&line) else {
            continue;
        };
        for answer in server.handle(&message) {
            writeln!(out, "{answer}")
                .and_then(|()| out.flush())
                .expect("the client reads");
        }
    }
}
