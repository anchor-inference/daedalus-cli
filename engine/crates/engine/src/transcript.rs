//! A conversation: what the model is sent, and what the screen showed of it.
//!
//! There is one way to change it, `apply` with a `Record`. A live session applies a record and writes
//! it down; a session taken up again applies the records it reads. So what is on disk and what was in
//! memory cannot differ by more than the last line.

use std::collections::HashMap;
use std::sync::Arc;

use dae_extend::Compaction;
use protocore::contracts::types::{
    ContentBlock, IMAGE_REFS_METADATA_KEY, ImageRefBlock, Message, MessageRole, TextBlock,
    ToolResultBlock, ToolUseBlock,
};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};

use crate::goal::Goal;
use crate::import::Origin;
use crate::protocol::{Event, Image, Todo};
use crate::questions::Questions;
use crate::tools::call_tool;
use crate::usage::{Spent, Usage};

pub type Messages = Vec<Arc<Message>>;

/// What the model reads for a call nobody answered.
pub const INTERRUPTED: &str = "[interrupted before it returned: part of its work may be done]";

/// What a person sent, beside the message made of it.
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Prompt {
    pub id: String,
    pub client_id: String,
    pub text: String,
    /// The line typed, when `text` was expanded from a command.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub display: Option<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub images: Vec<ImageName>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct ImageName {
    pub mime: String,
    pub name: String,
}

impl ImageName {
    pub fn of(image: &Image) -> Self {
        Self {
            mime: image.mime.clone(),
            name: image.name.clone(),
        }
    }
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Header {
    pub id: String,
    pub cwd: String,
    pub branch: String,
    pub created_at: i64,
    /// The environment as the system prompt tells it, fixed here so the prompt's bytes are.
    pub environment: String,
}

/// A line of a session file. `prompt` stands before `message`, and the kinds that are read for a
/// listing are small: a list of sessions is made without parsing their messages.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum Record {
    Session(Header),
    Message {
        at: i64,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        prompt: Option<Prompt>,
        message: Arc<Message>,
    },
    /// Beside a tool's result, which is in a message: what only the screen needs.
    Tool {
        id: String,
        duration_ms: i64,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        meta: Option<Value>,
        /// The arguments as they were run, when they had to be put right.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        input: Option<Value>,
    },
    /// A subagent's event.
    Child {
        event: Event,
    },
    /// Everything but the last `keep` messages gave way to `head`.
    Compacted {
        at: i64,
        head: Messages,
        keep: usize,
        event: Value,
    },
    /// Old tool results replaced by the text beside their call's id.
    Evicted {
        results: Vec<(String, String)>,
    },
    /// Back to before a prompt; `head` is the summary of what was cut, if one was asked for.
    Rewound {
        at: i64,
        prompt_id: String,
        head: Messages,
        /// The summary as the screen shows it.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        event: Option<Value>,
    },
    Title {
        title: String,
    },
    Model {
        model: String,
        effort: Option<String>,
    },
    /// When the conversation is to be summed up by itself, or `None` for the configuration's word.
    Compaction {
        chosen: Option<Compaction>,
    },
    Spent(Spent),
    /// How long a turn took.
    Worked {
        ms: i64,
    },
    Todos {
        items: Vec<Todo>,
    },
    /// Everything before it comes from another program. `note` says so on the screen.
    Imported {
        at: i64,
        origin: Origin,
        note: String,
    },
    /// The questions left for the person, as they are from now on.
    Questions {
        questions: Questions,
        /// The answers that were just given, as the screen shows them.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        event: Option<Value>,
    },
    /// The goal as it stands from here on, or that there is none.
    Goal {
        goal: Option<Goal>,
        /// What the screen shows of the change, where it is worth a line.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        note: Option<Value>,
    },
}

impl Record {
    /// Whether it changes what was said. What is merely set, such as the model, does not.
    fn goes_on(&self) -> bool {
        matches!(
            self,
            Self::Message { .. } | Self::Compacted { .. } | Self::Rewound { .. }
        )
    }
}

/// Where a session came from, when another program wrote its beginning.
#[derive(Clone, Debug)]
pub struct Imported {
    pub origin: Origin,
    /// Its title as it was brought over.
    pub title: String,
    /// Nobody has gone on with it here.
    pub untouched: bool,
}

/// The state before a prompt.
#[derive(Clone, Debug)]
pub struct Checkpoint {
    pub id: String,
    pub text: String,
    pub at: i64,
    history: Messages,
    screen: usize,
    log: usize,
    todos: Vec<Todo>,
    questions: Questions,
}

#[derive(Debug, Default)]
pub struct Transcript {
    pub header: Option<Header>,
    /// What the model is sent.
    pub history: Messages,
    /// Every message of the conversation as it stands, summarised or not.
    pub log: Messages,
    pub screen: Vec<Event>,
    pub prompts: Vec<Checkpoint>,
    pub todos: Vec<Todo>,
    pub questions: Questions,
    pub title: String,
    pub model: String,
    pub effort: Option<String>,
    pub compaction: Option<Compaction>,
    pub imported: Option<Imported>,
    pub usage: Usage,
    pub goal: Option<Goal>,
    /// Messages ever added: names them on the screen.
    count: u64,
    calls: HashMap<String, Value>,
    beside: HashMap<String, (i64, Option<Value>)>,
}

impl Transcript {
    /// The name the next assistant message will have on the screen.
    pub fn next_message_id(&self) -> String {
        format!("m{}", self.count + 1)
    }

    /// Take `record` in and give back what it adds to the screen.
    pub fn apply(&mut self, record: &Record) -> Vec<Event> {
        if let (Some(imported), true) = (&mut self.imported, record.goes_on()) {
            imported.untouched = false;
        }
        match record {
            Record::Session(header) => self.header = Some(header.clone()),
            Record::Message {
                at,
                prompt,
                message,
            } => return self.message(*at, prompt.as_ref(), message),
            Record::Tool {
                id,
                duration_ms,
                meta,
                input,
            } => {
                self.beside.insert(id.clone(), (*duration_ms, meta.clone()));
                if let Some(input) = input {
                    self.correct_input(id, input);
                }
            }
            Record::Child { event } => self.screen.push(event.clone()),
            Record::Compacted {
                head, keep, event, ..
            } => {
                let cut = self.history.len().saturating_sub(*keep);
                let tail = self.history.split_off(cut);
                self.history = head.iter().cloned().chain(tail).collect();
                let event = Event::new("compaction", event.clone());
                self.screen.push(event.clone());
                return vec![event];
            }
            Record::Evicted { results } => self.evict(results),
            Record::Rewound {
                prompt_id,
                head,
                event,
                ..
            } => {
                self.rewind(prompt_id, head);
                let event = event.clone().map(|event| Event::new("compaction", event));
                self.screen.extend(event);
            }
            Record::Title { title } => self.title.clone_from(title),
            Record::Model { model, effort } => {
                self.model.clone_from(model);
                self.effort.clone_from(effort);
            }
            Record::Compaction { chosen } => self.compaction.clone_from(chosen),
            Record::Spent(spent) => {
                self.usage.add(spent);
                if let Some(goal) = self.goal.as_mut().filter(|goal| goal.runs()) {
                    goal.pay(spent.cost_usd);
                }
            }
            Record::Worked { ms } => self.usage.duration_ms += ms,
            Record::Todos { items } => self.todos.clone_from(items),
            Record::Imported { origin, note, .. } => {
                self.imported = Some(Imported {
                    origin: origin.clone(),
                    title: self.title.clone(),
                    untouched: true,
                });
                let notice = Event::new("notice", json!({"level": "info", "text": note}));
                self.screen.push(notice.clone());
                return vec![notice];
            }
            Record::Questions { questions, event } => {
                self.questions.clone_from(questions);
                let event = event.clone();
                let event = event.map(|event| Event::new("questions.answered", event));
                self.screen.extend(event.clone());
                return event.into_iter().collect();
            }
            Record::Goal { goal, note } => {
                self.goal.clone_from(goal);
                let note = note.clone().map(|note| Event::new("goal.note", note));
                self.screen.extend(note.clone());
                return note.into_iter().collect();
            }
        }
        Vec::new()
    }

    fn message(&mut self, at: i64, prompt: Option<&Prompt>, message: &Arc<Message>) -> Vec<Event> {
        if let Some(prompt) = prompt {
            self.prompts.push(Checkpoint {
                id: prompt.id.clone(),
                text: prompt
                    .display
                    .clone()
                    .unwrap_or_else(|| prompt.text.clone()),
                at,
                history: self.history.clone(),
                screen: self.screen.len(),
                log: self.log.len(),
                todos: self.todos.clone(),
                questions: self.questions.clone(),
            });
        }
        self.count += 1;
        let mut events = Vec::new();
        match message.role {
            MessageRole::User => {
                if let Some(prompt) = prompt {
                    let mut payload = json!(prompt);
                    payload["images"] = json!(prompt.images);
                    payload["at"] = json!(at);
                    events.push(Event::new("user.message", payload));
                }
            }
            MessageRole::Assistant => {
                let id = format!("m{}", self.count);
                let said = |channel: &str, text: String| {
                    let payload = json!({"message_id": id, "channel": channel, "text": text});
                    Event::new("message.done", payload)
                };
                let thoughts = thoughts(message);
                if !thoughts.trim().is_empty() {
                    events.push(said("thinking", thoughts));
                }
                let text = message.text();
                if !text.trim().is_empty() {
                    events.push(said("text", text));
                }
                for call in calls(message) {
                    let (name, input) = call_tool::shown(&call.name, &arguments(call));
                    self.calls.insert(call.tool_call_id.clone(), json!(name));
                    let payload =
                        json!({"id": call.tool_call_id, "name": name, "input": input, "at": at});
                    events.push(Event::new("tool.started", payload));
                }
            }
            MessageRole::Tool => {
                for result in results(message) {
                    let id = &result.tool_call_id;
                    let (duration, meta) = self.beside.remove(id).unwrap_or_default();
                    let mut payload = json!({
                        "id": id,
                        "name": self.calls.remove(id).unwrap_or_default(),
                        "output": result.content,
                        "is_error": result.is_error,
                        "at": at,
                        "duration_ms": duration,
                    });
                    if let Some(meta) = meta {
                        payload["meta"] = meta;
                    }
                    events.push(Event::new("tool.finished", payload));
                }
            }
            MessageRole::System => {}
        }
        self.history.push(Arc::clone(message));
        self.log.push(Arc::clone(message));
        self.screen.extend(events.iter().cloned());
        events
    }

    fn correct_input(&mut self, id: &str, input: &Value) {
        let started = self
            .screen
            .iter_mut()
            .rev()
            .find(|event| event.kind == "tool.started" && event.payload["id"] == id);
        if let Some(event) = started {
            event.payload["input"] = input.clone();
        }
    }

    fn evict(&mut self, results: &[(String, String)]) {
        let gone: HashMap<&str, &str> = results
            .iter()
            .map(|(id, text)| (id.as_str(), text.as_str()))
            .collect();
        for message in &mut self.history {
            let touched = results_of(message).any(|r| gone.contains_key(r.tool_call_id.as_str()));
            if !touched {
                continue;
            }
            let mut copy = Message::clone(message);
            for block in &mut copy.content_blocks {
                if let ContentBlock::ToolResult(result) = block
                    && let Some(text) = gone.get(result.tool_call_id.as_str())
                {
                    result.content = (*text).to_owned();
                    result.images.clear();
                }
            }
            *message = Arc::new(copy);
        }
    }

    fn rewind(&mut self, prompt_id: &str, head: &Messages) {
        let Some(at) = self
            .prompts
            .iter()
            .position(|prompt| prompt.id == prompt_id)
        else {
            return;
        };
        let checkpoint = self.prompts.swap_remove(at);
        self.prompts.truncate(at);
        self.history = checkpoint.history;
        self.history.extend(head.iter().cloned());
        self.screen.truncate(checkpoint.screen);
        self.log.truncate(checkpoint.log);
        self.log.extend(head.iter().cloned());
        self.todos = checkpoint.todos;
        self.questions.items = checkpoint.questions.items;
    }

    /// The part of the history a rewind to `prompt_id` would cut.
    pub fn after(&self, prompt_id: &str) -> Option<Messages> {
        let checkpoint = self.prompts.iter().find(|prompt| prompt.id == prompt_id)?;
        Some(self.log[checkpoint.log..].to_vec())
    }

    /// Where a prompt stands in what the model is sent, for a summary of what came before it.
    pub fn place_of(&self, prompt_id: &str) -> Result<usize, &'static str> {
        let prompt = self.prompts.iter().find(|prompt| prompt.id == prompt_id);
        let prompt = prompt.ok_or("there is no such prompt")?;
        let message = &self.log[prompt.log];
        let mut history = self.history.iter();
        match history.position(|other| Arc::ptr_eq(other, message)) {
            Some(0) => Err("there is nothing before this prompt"),
            Some(at) => Ok(at),
            None => Err("this prompt is part of a summary already"),
        }
    }
}

pub fn last_answer(history: &[Arc<Message>]) -> Option<String> {
    let mut said = history
        .iter()
        .rev()
        .filter(|message| message.role == MessageRole::Assistant)
        .map(|message| message.text());
    said.find(|text| !text.trim().is_empty())
}

pub fn calls(message: &Message) -> impl Iterator<Item = &ToolUseBlock> {
    message
        .content_blocks
        .iter()
        .filter_map(|block| match block {
            ContentBlock::ToolUse(call) => Some(call),
            _ => None,
        })
}

pub fn results(message: &Message) -> impl Iterator<Item = &ToolResultBlock> {
    results_of(message)
}

fn results_of(message: &Message) -> impl Iterator<Item = &ToolResultBlock> {
    message
        .content_blocks
        .iter()
        .filter_map(|block| match block {
            ContentBlock::ToolResult(result) => Some(result),
            _ => None,
        })
}

pub fn thoughts(message: &Message) -> String {
    if let Some(text) = &message.reasoning_content {
        return text.clone();
    }
    let blocks = message.content_blocks.iter();
    let texts = blocks.filter_map(|block| match block {
        ContentBlock::Thinking(thought) => Some(thought.text.as_str()),
        _ => None,
    });
    texts.collect()
}

pub fn arguments(call: &ToolUseBlock) -> Map<String, Value> {
    serde_json::from_str(&call.arguments_json).unwrap_or_default()
}

/// The calls at the end of `history` that have no result: what a crash or an interruption left.
pub fn unanswered(history: &[Arc<Message>]) -> Vec<ToolUseBlock> {
    let asked = history
        .iter()
        .rposition(|message| message.role == MessageRole::Assistant);
    let Some(asked) = asked else {
        return Vec::new();
    };
    let answered: Vec<&str> = history[asked + 1..]
        .iter()
        .flat_map(|message| results(message))
        .map(|result| result.tool_call_id.as_str())
        .collect();
    calls(&history[asked])
        .filter(|call| !answered.contains(&call.tool_call_id.as_str()))
        .cloned()
        .collect()
}

pub fn result_message(result: ToolResultBlock) -> Arc<Message> {
    Arc::new(Message::new(
        MessageRole::Tool,
        vec![ContentBlock::ToolResult(result)],
    ))
}

pub fn interrupted(call_id: &str, why: &str) -> ToolResultBlock {
    let mut result = ToolResultBlock::new(call_id, why);
    result.is_error = true;
    result
}

pub fn user_message(text: impl Into<String>) -> Message {
    Message::new(
        MessageRole::User,
        vec![ContentBlock::Text(TextBlock::new(text))],
    )
}

/// Put the pictures a person sent into their message, with their bytes in their addresses.
pub fn show(message: &mut Message, images: &[Image]) {
    if images.is_empty() {
        return;
    }
    let images = images.iter().map(|image| ImageRefBlock {
        blob_ref: format!("data:{};base64,{}", image.mime, image.data_b64),
        mime_type: image.mime.clone(),
    });
    let images: Vec<ImageRefBlock> = images.collect();
    message
        .metadata
        .insert(IMAGE_REFS_METADATA_KEY.into(), json!(images));
}
