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
use crate::agent::Agent;
use crate::tuning;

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

/// The tool a call through `CallTool` means, with its own arguments: it is run under its own name, so
/// that hooks, rules and the screen see what is really done. An outcome is the answer to a call that
/// reaches no tool.
pub fn reach(agent: &Agent, input: &mut Map<String, Value>) -> Result<Arc<dyn Hand>, Box<Outcome>> {
    let name = input.get("name").and_then(Value::as_str);
    let name = name.unwrap_or_default().to_owned();
    let Some(tool) = agent.reach(&name) else {
        let others = agent.deferred();
        let names = others.iter().map(|tool| tool.definition().name.as_str());
        let names: Vec<&str> = names.take(tuning::NAMED_TOOLS).collect();
        let known = match others.len() {
            0 => "There are none at the moment.".to_owned(),
            all if all > names.len() => {
                format!("Some of the {all} there are: {}.", names.join(", "))
            }
            _ => format!("There are: {}.", names.join(", ")),
        };
        let text = format!("There is no such tool to call this way. {known}");
        return Err(Box::new(Outcome::error(text)));
    };
    let definition = tool.definition();
    let Some(Value::Object(mut arguments)) = input.remove("arguments") else {
        return Err(Box::new(Outcome::text(describe(definition))));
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
        let text = format!("Missing: {missing}.\n{}", describe(definition));
        return Err(Box::new(Outcome::error(text)));
    }
    *input = arguments;
    Ok(tool)
}

#[async_trait]
impl Hand for CallTool {
    fn definition(&self) -> &ToolDefinition {
        &self.0
    }

    /// A turn looks for the tool itself (see [`reach`]), so that the hooks are asked about that one.
    async fn call(&self, mut call: Call) -> Outcome {
        match reach(&call.agent, &mut call.input) {
            Ok(tool) => tool.call(call).await,
            Err(outcome) => *outcome,
        }
    }
}
