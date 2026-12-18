//! `SideQuestion` and `DropSideQuestion`: to leave the person a question and work on, and to take it
//! back. The list itself is the session's (`crate::questions`).

use async_trait::async_trait;
use protocore::contracts::types::ToolDefinition;
use serde_json::{Value, json};

use super::{Call, Hand, Outcome, definition};

pub const ASK: &str = "SideQuestion";
pub const DROP: &str = "DropSideQuestion";

pub struct SideQuestion(ToolDefinition);

impl SideQuestion {
    pub fn new() -> Self {
        let description = "Leave the person a question that can wait, and go on working: a name, a preference, what may go.\nIt answers at once with the question's id. The person answers when they like, and the answer reaches you as a message later, even after you have finished. Use it for what you can go on without, on an assumption you name in `why`. AskUser is for what you cannot go on without: it stops the work until it is answered. Do not ask what the files can tell you, and take a question back with DropSideQuestion as soon as you have settled it yourself.";
        let schema = json!({
            "properties": {
                "question": {"type": "string", "description": "One sentence that can be read without the conversation."},
                "why": {"type": "string", "description": "What hangs on it, or what you assume until it is answered."},
                "options": {"type": "array", "items": {"type": "string"}, "description": "Answers to choose from, the one you recommend first. The person can write another."},
            },
            "required": ["question"],
        });
        Self(definition(ASK, description, &schema).expect("a valid schema"))
    }
}

#[async_trait]
impl Hand for SideQuestion {
    fn definition(&self) -> &ToolDefinition {
        &self.0
    }

    async fn call(&self, call: Call) -> Outcome {
        let text = |key: &str| call.input.get(key).and_then(Value::as_str);
        let asked = call.agent.session.ask_aside(
            text("question").unwrap_or_default(),
            text("why").unwrap_or_default(),
            &strings(call.input.get("options")),
        );
        match asked {
            Ok(id) => Outcome::text(format!(
                "Left for the person as [{id}]. Go on with your work; the answer comes as a message. Take it back with {DROP} if you settle it yourself."
            )),
            Err(why) => Outcome::error(format!("Not asked: {why}")),
        }
    }
}

pub struct DropSideQuestion(ToolDefinition);

impl DropSideQuestion {
    pub fn new() -> Self {
        let description = "Take back side questions that you have settled yourself, so that nobody answers them for nothing.";
        let schema = json!({
            "properties": {
                "ids": {"type": "array", "items": {"type": "string"}, "description": "Their ids, such as q1."},
                "reason": {"type": "string", "description": "A few words for the person: found it in the README."},
            },
            "required": ["ids", "reason"],
        });
        Self(definition(DROP, description, &schema).expect("a valid schema"))
    }
}

#[async_trait]
impl Hand for DropSideQuestion {
    fn definition(&self) -> &ToolDefinition {
        &self.0
    }

    async fn call(&self, call: Call) -> Outcome {
        let ids = strings(call.input.get("ids"));
        match call.agent.session.drop_questions(&ids) {
            Ok(text) => Outcome::text(text),
            Err(why) => Outcome::error(format!("Nothing was taken back: {why}")),
        }
    }
}

fn strings(value: Option<&Value>) -> Vec<String> {
    let items = value.and_then(Value::as_array).into_iter().flatten();
    items
        .filter_map(|item| item.as_str().map(str::to_owned))
        .collect()
}
