//! The tools a model is offered, whoever does the work: the client, the engine or an extension.

pub mod ask;
pub mod call_tool;
mod client;
pub mod dispatch;
mod extension;
pub mod form;
pub mod history;
pub mod questions;
pub mod task;
pub mod todo;

use std::path::Path;
use std::sync::Arc;

use async_trait::async_trait;
use base64::Engine as _;
use protocore::contracts::types::{ToolDefinition, ToolResultImage};
use protocore::ports::CallCx;
use protocore::ports::contract::ToolContext;
use serde_json::{Map, Value, json};

use dae_extend::{AgentDefinition, Permission};

use crate::agent::Agent;
use crate::models::Model;
use crate::protocol::{Problem, ToolSpec};
use crate::tuning;

pub use client::ClientTool;
pub use extension::ExtensionTool;

/// One call, with everything a tool may need to answer it.
pub struct Call {
    pub id: String,
    pub input: Map<String, Value>,
    /// Who makes it.
    pub agent: Arc<Agent>,
    pub cx: CallCx,
    pub context: ToolContext,
    /// What a hook said of it: no question, or one in any case.
    pub hook: Option<Permission>,
    /// The input as the model gave it, when a hook put another in its place.
    pub asked: Option<Map<String, Value>>,
    /// The permission rules the skills in use bring.
    pub granted: Vec<String>,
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
    /// Whether it is offered to this model.
    fn fits(&self, _: &Model) -> bool {
        true
    }
    /// Whether a path in its arguments is a file of the project it works on.
    fn touches_files(&self) -> bool {
        false
    }
    /// Dropping the future is the cancellation: a tool gives up what it holds then.
    async fn call(&self, call: Call) -> Outcome;
}

/// What only the main agent has: helpers of its own, the person to ask, a plan to show.
const MAIN_ONLY: [&str; 5] = [
    task::NAME,
    ask::NAME,
    todo::NAME,
    questions::ASK,
    questions::DROP,
];

/// Whether a subagent may have the tool, where its definition admits it.
pub fn for_helpers(name: &str) -> bool {
    !MAIN_ONLY.contains(&name)
}

/// The tools of one session, by name as the core sends them: they are the beginning of the prompt a
/// provider caches, so their order must never change.
#[derive(Clone, Default)]
pub struct Toolbox {
    hands: Vec<Arc<dyn Hand>>,
}

impl Toolbox {
    /// Of two tools with one name the first counts: the client's hands come first.
    pub fn new(mut hands: Vec<Arc<dyn Hand>>) -> Self {
        hands.sort_by(|a, b| a.definition().name.cmp(&b.definition().name));
        hands.dedup_by(|a, b| a.definition().name == b.definition().name);
        Self { hands }
    }

    pub fn client(specs: Vec<ToolSpec>) -> Result<Vec<Arc<dyn Hand>>, Problem> {
        specs
            .into_iter()
            .map(|spec| Ok(Arc::new(ClientTool::new(spec)?) as Arc<dyn Hand>))
            .collect()
    }

    /// The tools this model sees.
    pub fn offered<'a>(&'a self, model: &'a Model) -> impl Iterator<Item = &'a Arc<dyn Hand>> {
        self.hands.iter().filter(move |hand| hand.fits(model))
    }

    pub fn get(&self, name: &str) -> Option<&Arc<dyn Hand>> {
        self.hands
            .iter()
            .find(|hand| hand.definition().name == name)
    }

    /// The tools a subagent gets: no helpers of its own, nobody to ask, no plan to show.
    pub fn for_task(&self, agent: &AgentDefinition) -> Self {
        // The two ways to the tools outside the list, for an agent that may use some of them.
        let reaches = agent.tools.as_ref().is_none_or(|tools| {
            let mut tools = tools.iter();
            tools.any(|tool| tool == "*" || self.get(tool).is_none())
        });
        let hands = self.hands.iter().filter(|hand| {
            let name = hand.definition().name.as_str();
            match name {
                call_tool::NAME | "ToolSearch" => reaches,
                _ => for_helpers(name) && agent.admits(name),
            }
        });
        Self::new(hands.cloned().collect())
    }
}

/// The files a call names: in the arguments of the client's tools, in a patch, and in what the tool
/// says it changed.
pub fn files(input: &Map<String, Value>, meta: Option<&Value>) -> Vec<String> {
    let named = ["file_path", "path", "notebook_path"].iter();
    let mut files: Vec<String> = named
        .filter_map(|key| input.get(*key)?.as_str().map(str::to_owned))
        .collect();
    let patch = input
        .get("input")
        .and_then(Value::as_str)
        .unwrap_or_default();
    files.extend(patch.lines().filter_map(|line| {
        let (verb, path) = line.strip_prefix("*** ")?.split_once(" File: ")?;
        ["Add", "Update", "Delete"]
            .contains(&verb)
            .then(|| path.trim().to_owned())
    }));
    let changed = meta.and_then(|meta| meta["changed_files"].as_array());
    for path in changed.into_iter().flatten().filter_map(Value::as_str) {
        if !files.iter().any(|file| file == path) {
            files.push(path.to_owned());
        }
    }
    files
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

/// An image of a result as the messages carry it: its bytes in its address.
pub fn picture(mime: &str, data: &str) -> Option<ToolResultImage> {
    let valid = base64::engine::general_purpose::STANDARD
        .decode(data)
        .is_ok();
    (valid && mime.starts_with("image/"))
        .then(|| ToolResultImage::stored(format!("data:{mime};base64,{data}"), mime))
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
