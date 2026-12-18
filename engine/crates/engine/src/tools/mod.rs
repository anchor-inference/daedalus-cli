//! The tools a model is offered, whoever does the work: the client, the engine or an extension.

pub mod ask;
pub mod call_tool;
mod client;
mod extension;
pub mod form;
pub mod task;
pub mod todo;

use std::path::Path;
use std::sync::Arc;

use async_trait::async_trait;
use protocore::contracts::types::{ToolDefinition, ToolResultImage};
use protocore::ports::CallCx;
use protocore::ports::contract::ToolContext;
use serde_json::{Map, Value, json};

use crate::protocol::{Problem, ToolSpec};
use crate::session::Session;
use crate::tuning;

pub use client::ClientTool;
pub use extension::ExtensionTool;

/// One call, with everything a tool may need to answer it.
pub struct Call {
    pub id: String,
    pub input: Map<String, Value>,
    pub session: Arc<Session>,
    /// The `Task` call this one is made under.
    pub parent: Option<String>,
    pub cx: CallCx,
    pub context: ToolContext,
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Outcome {
    pub text: String,
    pub is_error: bool,
    pub meta: Option<Value>,
    pub images: Vec<ToolResultImage>,
}

impl Outcome {
    pub fn text(text: impl Into<String>) -> Self {
        Self {
            text: text.into(),
            ..Self::default()
        }
    }

    pub fn error(text: impl Into<String>) -> Self {
        Self {
            text: text.into(),
            is_error: true,
            ..Self::default()
        }
    }
}

#[async_trait]
pub trait Hand: Send + Sync {
    fn definition(&self) -> &ToolDefinition;
    /// Whether calls of one reply may run together.
    fn parallel(&self) -> bool {
        false
    }
    /// Whether the result can be had again by asking again.
    fn read_only(&self) -> bool {
        false
    }
    /// The most characters of a result.
    fn ceiling(&self) -> usize {
        tuning::RESULT_CHARS
    }
    fn families(&self) -> Option<&[String]> {
        None
    }
    /// Dropping the future is the cancellation: a tool gives up what it holds then.
    async fn call(&self, call: Call) -> Outcome;
}

/// The tools of one session, by name as the core sends them: they are the beginning of the prompt a
/// provider caches, so their order must never change.
#[derive(Clone, Default)]
pub struct Toolbox {
    hands: Vec<Arc<dyn Hand>>,
}

impl Toolbox {
    pub fn new(mut hands: Vec<Arc<dyn Hand>>) -> Self {
        hands.sort_by(|a, b| a.definition().name.cmp(&b.definition().name));
        Self { hands }
    }

    pub fn client(specs: Vec<ToolSpec>) -> Result<Vec<Arc<dyn Hand>>, Problem> {
        specs
            .into_iter()
            .map(|spec| Ok(Arc::new(ClientTool::new(spec)?) as Arc<dyn Hand>))
            .collect()
    }

    /// The tools a model of `family` sees.
    pub fn offered<'a>(&'a self, family: &'a str) -> impl Iterator<Item = &'a Arc<dyn Hand>> {
        self.hands.iter().filter(move |hand| {
            hand.families()
                .is_none_or(|families| families.iter().any(|name| name == family))
        })
    }

    pub fn get(&self, name: &str) -> Option<&Arc<dyn Hand>> {
        self.hands
            .iter()
            .find(|hand| hand.definition().name == name)
    }

    /// The tools a subagent gets: no helpers of its own, nobody to ask, no plan to show.
    pub fn for_task(&self, only: Option<&[String]>) -> Self {
        const MAIN_ONLY: [&str; 3] = [task::NAME, ask::NAME, todo::NAME];
        let hands = self.hands.iter().filter(|hand| {
            let name = hand.definition().name.as_str();
            !MAIN_ONLY.contains(&name)
                && only.is_none_or(|only| only.iter().any(|allowed| allowed == name))
        });
        Self::new(hands.cloned().collect())
    }
}

/// A definition from a JSON schema. The core keeps `properties` and `required` only, so what the
/// schema refers to by `$ref` is written out in place.
pub fn definition(
    name: &str,
    description: &str,
    schema: &Value,
) -> Result<ToolDefinition, Problem> {
    let defs = ["$defs", "definitions"]
        .iter()
        .find_map(|key| schema.get(key));
    let mut properties = schema
        .get("properties")
        .cloned()
        .unwrap_or_else(|| json!({}));
    if let Some(defs) = defs {
        write_out(&mut properties, defs, 0);
    }
    let required = schema.get("required").cloned().unwrap_or_else(|| json!([]));
    let definition = json!({
        "name": name,
        "description": description,
        "parameters": {"type": "object", "properties": properties, "required": required},
    });
    serde_json::from_value(definition)
        .map_err(|error| Problem::invalid(format!("the tool {name}: {error}")))
}

fn write_out(value: &mut Value, defs: &Value, depth: usize) {
    // A type that contains itself cannot be written out to its end.
    if depth > 12 {
        *value = json!({});
        return;
    }
    if let Some(name) = value.get("$ref").and_then(Value::as_str) {
        let name = name.rsplit('/').next().unwrap_or_default();
        *value = defs.get(name).cloned().unwrap_or_else(|| json!({}));
        return write_out(value, defs, depth + 1);
    }
    match value {
        Value::Object(map) => map.values_mut().for_each(|v| write_out(v, defs, depth + 1)),
        Value::Array(list) => list.iter_mut().for_each(|v| write_out(v, defs, depth + 1)),
        _ => {}
    }
}

/// Cut `text` to `limit` characters, half from each end, with the whole of it in a file. The end of
/// an output is where a command says how it went.
pub fn cut(text: String, limit: usize, dir: Option<&Path>, call_id: &str) -> String {
    let length = text.chars().count();
    if length <= limit {
        return text;
    }
    let saved = dir.and_then(|dir| save(dir, call_id, &text));
    let place = match &saved {
        Some(path) => format!("The whole output is in {path}; read the part you need from there."),
        None => "The middle is gone; ask for less at a time.".to_owned(),
    };
    let half = limit / 2;
    let head: String = text.chars().take(half).collect();
    let tail: String = text.chars().skip(length - half).collect();
    let left_out = length - 2 * half;
    format!("{head}\n\n[… {left_out} of {length} characters left out here. {place} …]\n\n{tail}")
}

/// Keep `text` beside the session.
pub fn save(dir: &Path, call_id: &str, text: &str) -> Option<String> {
    let name: String = call_id
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || c == '-' {
                c
            } else {
                '_'
            }
        })
        .take(80)
        .collect();
    let path = dir.join(format!("{name}.txt"));
    let written = crate::journal::private_dir(dir).and_then(|()| {
        let mut options = std::fs::OpenOptions::new();
        options.write(true).create(true).truncate(true);
        crate::journal::private(&mut options);
        std::io::Write::write_all(&mut options.open(&path)?, text.as_bytes())
    });
    match written {
        Ok(()) => Some(path.display().to_string()),
        Err(error) => {
            tracing::warn!(%error, "an output could not be saved");
            None
        }
    }
}
