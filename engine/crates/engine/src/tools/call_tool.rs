//! `CallTool`: the way to the tools that are not in the model's list.
//!
//! The list is the beginning of the cached prompt, so a server that connects late cannot add to it.
//! Its tools are announced in a message and called through this one; the schema is told on request,
//! or with the error when the arguments do not fit.

use std::sync::Arc;

use async_trait::async_trait;
use protocore::contracts::types::ToolDefinition;
use serde_json::{Map, Value, json};

use super::{Call, Hand, Outcome, definition, form};

pub const NAME: &str = "CallTool";

pub struct CallTool(ToolDefinition);

impl CallTool {
    pub fn new() -> Self {
        let description = "Reach a tool that is not in your list. The names of such tools are announced in the conversation. With only `name` it answers with the tool's description and arguments; with `arguments` it calls the tool.";
        let schema = json!({
            "properties": {
                "name": {"type": "string", "description": "The announced name."},
                "arguments": {"type": "object", "description": "The tool's own arguments."},
            },
            "required": ["name"],
        });
        Self(definition(NAME, description, &schema).expect("a valid schema"))
    }
}

/// The call as a person should see it: the tool that was meant, with its arguments.
pub fn shown(name: &str, input: &Map<String, Value>) -> (String, Value) {
    if name == NAME
        && let (Some(Value::String(inner)), Some(arguments)) =
            (input.get("name"), input.get("arguments"))
    {
        return (inner.clone(), arguments.clone());
    }
    (name.to_owned(), Value::Object(input.clone()))
}

pub fn describe(definition: &ToolDefinition) -> String {
    let schema = json!({
        "properties": definition.parameters.properties,
        "required": definition.parameters.required,
    });
    format!(
        "{}: {}\nArguments: {schema}",
        definition.name, definition.description
    )
}

#[async_trait]
impl Hand for CallTool {
    fn definition(&self) -> &ToolDefinition {
        &self.0
    }

    async fn call(&self, mut call: Call) -> Outcome {
        let name = call
            .input
            .get("name")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let others = call.session.deferred();
        let Some(tool) = others.iter().find(|tool| tool.definition().name == name) else {
            let names: Vec<&str> = others
                .iter()
                .map(|tool| tool.definition().name.as_str())
                .collect();
            let known = match names.as_slice() {
                [] => "There are none at the moment.".to_owned(),
                names => format!("There are: {}.", names.join(", ")),
            };
            return Outcome::error(format!("There is no such tool to call this way. {known}"));
        };
        let tool: Arc<dyn Hand> = Arc::clone(tool);
        let definition = tool.definition();
        let Some(Value::Object(mut arguments)) = call.input.remove("arguments") else {
            return Outcome::text(describe(definition));
        };
        form::correct(&definition.parameters.properties, &mut arguments);
        let missing: Vec<&str> = definition
            .parameters
            .required
            .iter()
            .filter(|name| !arguments.contains_key(*name))
            .map(String::as_str)
            .collect();
        if !missing.is_empty() {
            let missing = missing.join(", ");
            return Outcome::error(format!("Missing: {missing}.\n{}", describe(definition)));
        }
        call.input = arguments;
        tool.call(call).await
    }
}
