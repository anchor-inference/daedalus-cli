//! `ToolSearch`: finds tools that are not in the model's list, and gives their schemas.
//!
//! As text, and nothing is added to the list: the list is the beginning of the cached prompt. The
//! model calls what it found through the engine's `CallTool`.

use std::sync::{Arc, Mutex};
use std::time::Duration;

use protocore::contracts::tool_retrieval::ToolDocument;
use protocore::contracts::tools::ToolContext;
use protocore::contracts::types::records::{ToolDefinition, ToolResult};
use protocore::ports::tools::Tool;
use protocore::ports::{CallCx, PortError, PortFuture};
use protocore::runtime::tool_registry::{LexiconChoice, RegistryCore, tool_document};
use protocore::tools::tool_search::{TOOL_SEARCH_TOOL_NAME, check_input, load_input};
use serde_json::{Map, Value, json};

use super::hub::McpHub;
use super::toolbox::Settled;
use super::tools::Offered;
use crate::host::{Call, definition};

/// A server that is about to connect may have the very tool that is looked for.
const PATIENCE: Duration = Duration::from_secs(10);
/// With their schemas, for a search in words. Names that were given are all answered.
const SHOWN: i64 = 5;
const NAMED: i64 = 15;

pub(super) struct ToolSearch {
    pub hub: Arc<McpHub>,
    pub settled: Arc<Mutex<Settled>>,
}

const DESCRIPTION: &str = "\
Finds tools of connected servers that are not in your list, and gives their descriptions and \
arguments. Say in `query` what the tool should do, or give exact names in `select`, or a server's \
name in `group` for all of its tools. What you find you call with `CallTool`. Look here before you \
tell the person that something cannot be done, and before you work around a missing tool with the \
shell.";

impl ToolSearch {
    pub(super) async fn run(&self, call: Call, input: Map<String, Value>) -> ToolResult {
        let mut input = input;
        // `select:Name1,Name2` in the query is how models have learned to write it.
        if let Some(names) = input
            .get("query")
            .and_then(Value::as_str)
            .and_then(|query| query.trim().strip_prefix("select:").map(str::to_owned))
        {
            input.shift_remove("query");
            input.entry("select").or_insert(Value::String(names));
        }
        let asked = load_input(Value::Object(input)).and_then(|asked| {
            check_input(&asked)?;
            Ok(asked)
        });
        let asked = match asked {
            Ok(asked) => asked,
            Err(why) => return call.fail(format!("The arguments are wrong: {why}.")),
        };
        let all_there = {
            let tools = self.tools();
            !asked.select.is_empty()
                && asked
                    .select
                    .iter()
                    .all(|name| tools.iter().any(|(_, it)| it.is(name)))
        };
        if !all_there {
            self.hub.settled(PATIENCE).await;
        }
        let tools = self.tools();
        let mut found: Vec<Arc<Offered>> = Vec::new();
        let mut also: Vec<Arc<Offered>> = Vec::new();
        let mut missing = Vec::new();
        for name in &asked.select {
            match tools.iter().find(|(_, tool)| tool.is(name)) {
                Some((_, tool)) => found.push(tool.clone()),
                None => missing.push(name.as_str()),
            }
        }
        let group = asked.group.trim();
        if !group.is_empty() {
            let of: Vec<_> = tools
                .iter()
                .filter(|(key, _)| key == group || *key == super::schema::plain(group))
                .map(|(_, tool)| tool.clone())
                .collect();
            if of.is_empty() {
                missing.push(group);
            }
            found.extend(of);
        }
        if !asked.query.trim().is_empty() {
            for (at, tool) in ranked(&tools, &asked.query).into_iter().enumerate() {
                if (at as i64) < SHOWN {
                    found.push(tool)
                } else {
                    also.push(tool)
                }
            }
        }
        let mut names: Vec<String> = Vec::new();
        found.retain(|tool| {
            let new = !names.contains(&tool.definition.name);
            if new {
                names.push(tool.definition.name.clone());
            }
            new
        });
        also.retain(|tool| !names.contains(&tool.definition.name));
        let mut parts: Vec<String> = {
            let settled = crate::held(&self.settled);
            let one = |tool: &Arc<Offered>| {
                let text = described(tool);
                match settled.lists(&tool.definition.name) {
                    true => format!(
                        "{text}
(In your list: call it by itself.)"
                    ),
                    false => text,
                }
            };
            found.iter().map(one).collect()
        };
        if !also.is_empty() {
            let lines = also.iter().map(|tool| {
                let about = tool
                    .definition
                    .description
                    .lines()
                    .next()
                    .unwrap_or_default();
                let about: String = about.chars().take(120).collect();
                format!("- {}: {about}", tool.definition.name)
            });
            parts.push(format!(
                "Less likely:\n{}",
                lines.collect::<Vec<_>>().join("\n")
            ));
        }
        if !missing.is_empty() {
            parts.push(format!("There is no {}.", missing.join(", ")));
        }
        if parts.is_empty() {
            parts.push("No tool fits.".to_owned());
        }
        let trouble: Vec<String> = self
            .hub
            .servers()
            .iter()
            .filter_map(|server| server.trouble())
            .collect();
        if !trouble.is_empty() {
            parts.push(format!("Not searched: {}.", trouble.join("; ")));
        }
        call.answer(parts.join("\n\n"))
    }

    /// Every tool with the key of its server.
    fn tools(&self) -> Vec<(String, Arc<Offered>)> {
        let of = |server: &Arc<super::hub::Server>| {
            let tools = server.offer().tools;
            tools
                .into_iter()
                .map(|tool| (server.key.clone(), tool))
                .collect::<Vec<_>>()
        };
        self.hub.servers().iter().flat_map(of).collect()
    }
}

impl Offered {
    /// Its full name, or the one its server uses.
    fn is(&self, name: &str) -> bool {
        self.definition.name == name || self.own_name == name
    }
}

/// The tools that fit the words, the best first. The core's index is made for this: it knows that
/// "delete" and "remove" are close, and it weighs a name above a description.
fn ranked(tools: &[(String, Arc<Offered>)], query: &str) -> Vec<Arc<Offered>> {
    let index: RegistryCore<(String, Arc<Offered>)> = RegistryCore::new(LexiconChoice::Bundled);
    for (key, tool) in tools {
        index.register(tool.definition.name.clone(), (key.clone(), tool.clone()));
    }
    let document = |name: &str, (key, tool): &(String, Arc<Offered>)| {
        Ok::<ToolDocument, ()>(tool_document(
            name,
            &tool.definition,
            &format!("{key} {}", tool.title),
        ))
    };
    let found = index.search(query, NAMED, None, None, None, &document, None);
    found
        .unwrap_or_default()
        .into_iter()
        .map(|(_, (_, tool))| tool)
        .collect()
}

fn described(tool: &Offered) -> String {
    let schema = json!({
        "properties": tool.definition.parameters.properties,
        "required": tool.definition.parameters.required,
    });
    format!(
        "{}: {}\nArguments: {schema}",
        tool.definition.name, tool.definition.description
    )
}

impl Tool for ToolSearch {
    fn name(&self, _: &CallCx) -> Result<String, PortError> {
        Ok(TOOL_SEARCH_TOOL_NAME.to_owned())
    }

    fn definition(&self, _: &CallCx) -> Result<ToolDefinition, PortError> {
        let schema = json!({
            "type": "object",
            "properties": {
                "query": {"type": "string", "description": "What the tool should do, in a few words"},
                "select": {"type": "array", "items": {"type": "string"}, "description": "Exact tool names"},
                "group": {"type": "string", "description": "The name of a server"},
            },
            "additionalProperties": false,
        });
        Ok(definition(TOOL_SEARCH_TOOL_NAME, DESCRIPTION, schema))
    }

    fn always_load(&self) -> bool {
        true
    }

    fn untrusted(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn is_concurrent_safe(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn invoke<'a>(
        &'a self,
        _: &CallCx,
        context: ToolContext,
        arguments: Map<String, Value>,
    ) -> PortFuture<'a, ToolResult> {
        protocore::ports::native(async move { Ok(self.run(Call::of(&context), arguments).await) })
    }
}
