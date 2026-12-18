//! `TodoWrite`: the agent's plan, which the person sees.

use async_trait::async_trait;
use protocore::contracts::types::ToolDefinition;
use serde_json::{Value, json};

use super::{Call, Hand, Outcome, definition};
use crate::protocol::{Todo, TodoStatus};

pub const NAME: &str = "TodoWrite";

pub struct TodoWrite(ToolDefinition);

impl TodoWrite {
    pub fn new() -> Self {
        let description = "Write the plan of a task with several parts; the person sees it. Each call replaces the whole list. Keep exactly one item active while you work, and mark an item done as soon as it is. Send it together with the calls of the next step, not alone.";
        let schema = json!({
            "properties": {"items": {"type": "array", "items": {
                "type": "object",
                "properties": {
                    "text": {"type": "string", "description": "What is to be done: \"Fix the parser\"."},
                    "active_text": {"type": "string", "description": "The same while it is being done: \"Fixing the parser\"."},
                    "status": {"type": "string", "enum": ["pending", "active", "done"]},
                },
                "required": ["text", "status"],
            }}},
            "required": ["items"],
        });
        Self(definition(NAME, description, &schema).expect("a valid schema"))
    }
}

#[async_trait]
impl Hand for TodoWrite {
    fn definition(&self) -> &ToolDefinition {
        &self.0
    }

    async fn call(&self, call: Call) -> Outcome {
        let Some(sent) = call.input.get("items").and_then(Value::as_array) else {
            return Outcome::error("`items` is a list of {text, active_text, status}");
        };
        let mut items = Vec::new();
        for item in sent {
            let text = item["text"].as_str().unwrap_or_default().trim().to_owned();
            if text.is_empty() {
                return Outcome::error("an item needs a `text`");
            }
            let status = match item["status"].as_str() {
                Some("active" | "in_progress") => TodoStatus::Active,
                Some("done" | "completed") => TodoStatus::Done,
                _ => TodoStatus::Pending,
            };
            let active = item["active_text"]
                .as_str()
                .filter(|text| !text.trim().is_empty());
            items.push(Todo {
                active_text: active.unwrap_or(&text).to_owned(),
                text,
                status,
            });
        }
        call.agent.session.set_todos(items);
        Outcome::text("ok")
    }
}

/// The list as a message tells it.
pub fn told(items: &[Todo]) -> String {
    let line = |item: &Todo| {
        let mark = match item.status {
            TodoStatus::Pending => " ",
            TodoStatus::Active => ">",
            TodoStatus::Done => "x",
        };
        format!("[{mark}] {}", item.text)
    };
    items.iter().map(line).collect::<Vec<_>>().join("\n")
}
