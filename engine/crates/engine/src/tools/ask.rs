//! `AskUser`: a question only the person can answer.

use async_trait::async_trait;
use protocore::contracts::types::ToolDefinition;
use serde_json::{Value, json};

use super::{Call, Hand, Outcome, definition};

pub const NAME: &str = "AskUser";

pub struct AskUser(ToolDefinition);

impl AskUser {
    pub fn new() -> Self {
        let description = "Ask the person and wait for the answer, when it changes what you do and cannot be found in the files. The work stands still until they answer, so leave a question you can go on without with SideQuestion instead. Put everything you need to know into one call. Offer two to four options each, the one you recommend first; the person can always write an answer of their own.";
        let schema = json!({
            "properties": {"questions": {"type": "array", "items": {
                "type": "object",
                "properties": {
                    "header": {"type": "string", "description": "One or two words naming the subject."},
                    "question": {"type": "string"},
                    "options": {"type": "array", "items": {
                        "type": "object",
                        "properties": {
                            "label": {"type": "string"},
                            "description": {"type": "string", "description": "What choosing it means."},
                            "preview": {"type": "string", "description": "Code or a sketch to compare, when it helps."},
                        },
                        "required": ["label", "description"],
                    }},
                    "multi": {"type": "boolean", "description": "Several options may be chosen."},
                },
                "required": ["header", "question", "options"],
            }}},
            "required": ["questions"],
        });
        Self(definition(NAME, description, &schema).expect("a valid schema"))
    }
}

#[async_trait]
impl Hand for AskUser {
    fn definition(&self) -> &ToolDefinition {
        &self.0
    }

    async fn call(&self, call: Call) -> Outcome {
        let mut questions = match call.input.get("questions") {
            Some(Value::Array(questions)) if !questions.is_empty() => questions.clone(),
            _ => return Outcome::error("`questions` is a list of {header, question, options}"),
        };
        for question in &mut questions {
            let Some(question) = question.as_object_mut() else {
                return Outcome::error("a question is {header, question, options}");
            };
            question.entry("header").or_insert_with(|| json!(""));
            question.entry("options").or_insert_with(|| json!([]));
            question.entry("multi").or_insert_with(|| json!(false));
        }
        let params = json!({
            "session_id": call.agent.session.id,
            "call_id": call.id,
            "questions": questions,
        });
        match call
            .agent
            .session
            .engine
            .peer
            .request("question.ask", params)
            .await
        {
            Ok(answer) if answer["declined"] == true => Outcome::text(
                "The person did not answer. Go on with your best judgement, and say what you assumed; if you cannot, stop and say what you need.",
            ),
            Ok(answer) => Outcome {
                text: told(&questions, &answer),
                meta: Some(answer),
                ..Outcome::default()
            },
            Err(problem) => Outcome::error(problem.message),
        }
    }
}

fn told(questions: &[Value], answer: &Value) -> String {
    let mut lines = Vec::new();
    for (index, question) in questions.iter().enumerate() {
        let answer = &answer["answers"][index];
        let mut said: Vec<&str> = answer["selected"]
            .as_array()
            .into_iter()
            .flatten()
            .filter_map(Value::as_str)
            .collect();
        let custom = answer["custom"].as_str().unwrap_or_default().trim();
        if !custom.is_empty() {
            said.push(custom);
        }
        let said = if said.is_empty() {
            "(no answer)".into()
        } else {
            said.join("; ")
        };
        lines.push(format!(
            "{}\n-> {said}",
            question["question"].as_str().unwrap_or_default()
        ));
    }
    lines.join("\n\n")
}
