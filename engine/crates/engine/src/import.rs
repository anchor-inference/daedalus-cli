//! A conversation another program kept, written down as a session of this one.
//!
//! The client reads the foreign files and says what was said in a neutral form: the engine makes its
//! own records of it, and from then on nothing tells the session apart but the `Imported` record. A
//! call carries its result with it, so a call and a result that do not belong together cannot arrive
//! here, and every call is given an id of ours: what other programs call theirs no provider has to
//! take.

use std::io::{BufRead as _, BufReader};
use std::path::{Path, PathBuf};
use std::sync::Arc;

use protocore::contracts::types::{
    ContentBlock, Message, MessageRole, TextBlock, ToolResultBlock, ToolUseBlock,
};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};

use crate::compact;
use crate::journal::Journal;
use crate::models::{self, Catalogue};
use crate::prompt;
use crate::protocol::{Image, Problem, now_ms};
use crate::session::{new_id, shortened};
use crate::tools::{cut, picture};
use crate::transcript::{
    Header, INTERRUPTED, ImageName, Prompt, Record, Transcript, interrupted, result_message, show,
    user_message,
};
use crate::tuning;

/// Which conversation of which program a session was made from.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Origin {
    /// The program, for programs: `claude`.
    pub agent: String,
    /// The program, for people: `Claude Code`.
    pub name: String,
    /// Its own id of the conversation.
    pub id: String,
    /// Changes whenever the original does. The client's word, not read here.
    pub mark: String,
}

#[derive(Debug, Deserialize)]
pub struct Import {
    cwd: String,
    #[serde(default)]
    branch: String,
    #[serde(default)]
    title: String,
    #[serde(default)]
    created_at: i64,
    #[serde(default)]
    updated_at: i64,
    /// The model as the other program named it.
    #[serde(default)]
    model: String,
    origin: Origin,
    /// For the person: where it came from and what was left out.
    note: String,
    /// The file with the messages, one JSON object a line. A conversation may be longer than a line
    /// of the protocol is allowed to be.
    messages: PathBuf,
    /// The session made from the same conversation before, to be written anew.
    #[serde(default)]
    replace: Option<String>,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "snake_case")]
enum Speaker {
    User,
    Assistant,
    /// The other program's own summary of everything before it.
    Summary,
}

#[derive(Debug, Deserialize)]
struct Said {
    role: Speaker,
    #[serde(default)]
    at: i64,
    #[serde(default)]
    text: String,
    #[serde(default)]
    images: Vec<Image>,
    #[serde(default)]
    calls: Vec<Called>,
}

#[derive(Debug, Deserialize)]
struct Called {
    name: String,
    #[serde(default)]
    input: Map<String, Value>,
    /// Absent when the other program never wrote one down.
    #[serde(default)]
    output: Option<String>,
    #[serde(default)]
    is_error: bool,
    #[serde(default)]
    images: Vec<Image>,
}

/// Write the session and give back its id.
pub fn import(
    data_dir: &Path,
    catalogue: &dyn Catalogue,
    asked: &Import,
) -> Result<String, Problem> {
    let (held, old) = match &asked.replace {
        Some(id) => {
            let (journal, old) = Journal::resume(data_dir, id)?;
            check(&old, &asked.origin)?;
            (Some(journal), old)
        }
        None => (None, Transcript::default()),
    };
    let header = Header {
        id: old.header.map_or_else(new_id, |header| header.id),
        cwd: asked.cwd.clone(),
        environment: prompt::environment(&asked.cwd, &asked.branch),
        branch: asked.branch.clone(),
        created_at: Some(asked.created_at)
            .filter(|at| *at > 0)
            .unwrap_or_else(now_ms),
    };
    // What the person set on the copy since stays with it.
    let renamed = old.imported.is_some_and(|before| before.title != old.title);
    let title = if renamed { &old.title } else { &asked.title };
    let model = match old.model.as_str() {
        "" => models::alike(catalogue, &asked.model),
        model => Some(model.to_owned()),
    };
    let updated_at = asked.updated_at.max(header.created_at);
    Journal::compose(data_dir, &header, held, updated_at, |journal| {
        journal.write(&Record::Session(header.clone()))?;
        if let Some(model) = model {
            let effort = old.effort;
            journal.write(&Record::Model { model, effort })?;
        }
        let first = messages(journal, &asked.messages)?;
        let Some(first) = first else {
            let text = "there is nothing in this conversation to go on from";
            return Err(Problem::invalid(text));
        };
        let title = match title.as_str() {
            "" => shortened(&first),
            title => title.to_owned(),
        };
        journal.write(&Record::Title { title })?;
        journal.write(&Record::Imported {
            at: now_ms(),
            origin: asked.origin.clone(),
            note: asked.note.clone(),
        })
    })?;
    Ok(header.id)
}

/// Whether `old` may be written anew: a copy of the same conversation that nobody went on with.
fn check(old: &Transcript, origin: &Origin) -> Result<(), Problem> {
    let before = old
        .imported
        .as_ref()
        .filter(|before| before.origin.agent == origin.agent && before.origin.id == origin.id);
    match before {
        Some(before) if before.untouched => Ok(()),
        Some(_) => Err(Problem::invalid(
            "this conversation went on here since it was imported",
        )),
        None => Err(Problem::invalid(
            "the session to replace was not made from this conversation",
        )),
    }
}

/// Write the messages of the file at `path`, and give back the first thing the person said, if they
/// said anything.
fn messages(journal: &mut Journal, path: &Path) -> Result<Option<String>, Problem> {
    let unreadable = |error| Problem::invalid(format!("{}: {error}", path.display()));
    let file = std::fs::File::open(path).map_err(unreadable)?;
    let mut writer = Writer {
        journal,
        written: Transcript::default(),
        reply: None,
        calls: 0,
    };
    for line in BufReader::new(file).lines() {
        let said = serde_json::from_str(&line.map_err(unreadable)?)
            .map_err(|error| Problem::invalid(format!("a message to import: {error}")))?;
        writer.take(said)?;
    }
    writer.answer()?;
    let first = writer.written.prompts.into_iter().next();
    Ok(first.map(|prompt| prompt.text))
}

struct Writer<'a> {
    journal: &'a mut Journal,
    /// What is written so far, for a summary to stand in its place.
    written: Transcript,
    /// A reply without calls yet. Other programs write one reply as several, and a request with two
    /// replies in a row is refused by some.
    reply: Option<(i64, String)>,
    calls: usize,
}

impl Writer<'_> {
    fn write(&mut self, record: &Record) -> Result<(), Problem> {
        self.journal.write(record)?;
        self.written.apply(record);
        Ok(())
    }

    fn message(
        &mut self,
        at: i64,
        prompt: Option<Prompt>,
        message: Message,
    ) -> Result<(), Problem> {
        self.write(&Record::Message {
            at,
            prompt,
            message: Arc::new(message),
        })
    }

    fn take(&mut self, said: Said) -> Result<(), Problem> {
        match said.role {
            Speaker::User => self.person(said),
            Speaker::Assistant => self.agent(said),
            Speaker::Summary => self.summary(&said),
        }
    }

    fn person(&mut self, said: Said) -> Result<(), Problem> {
        if said.text.trim().is_empty() && said.images.is_empty() {
            return Ok(());
        }
        self.answer()?;
        let mut message = user_message(said.text.clone());
        message
            .metadata
            .insert(compact::WORDS.into(), json!(said.text));
        show(&mut message, &said.images);
        let prompt = Prompt {
            id: new_id(),
            text: said.text,
            images: said.images.iter().map(ImageName::of).collect(),
            ..Prompt::default()
        };
        self.message(said.at, Some(prompt), message)
    }

    fn agent(&mut self, said: Said) -> Result<(), Problem> {
        if self.written.history.is_empty() {
            // Every provider wants the first word to be the person's.
            let text = "The beginning of this conversation is missing.";
            self.message(said.at, None, user_message(prompt::note(text)))?;
        }
        let (at, mut text) = self.reply.take().unwrap_or((said.at, String::new()));
        if !text.is_empty() && !said.text.is_empty() {
            text.push_str("\n\n");
        }
        text.push_str(&said.text);
        self.reply = Some((at, text));
        if said.calls.is_empty() {
            return Ok(());
        }
        self.reply_with(said.at, said.calls)
    }

    /// The reply that is open, when it says anything.
    fn answer(&mut self) -> Result<(), Problem> {
        match &self.reply {
            Some((at, _)) => self.reply_with(*at, Vec::new()),
            None => Ok(()),
        }
    }

    fn reply_with(&mut self, answered_at: i64, calls: Vec<Called>) -> Result<(), Problem> {
        let (at, text) = self.reply.take().unwrap_or_default();
        let mut blocks = Vec::new();
        if !text.is_empty() {
            blocks.push(ContentBlock::Text(TextBlock::new(text)));
        }
        let mut results = Vec::new();
        for call in calls {
            self.calls += 1;
            let id = format!("import_{}", self.calls);
            blocks.push(ContentBlock::ToolUse(ToolUseBlock {
                tool_call_id: id.clone(),
                name: call.name,
                arguments_json: Value::Object(call.input).to_string(),
            }));
            results.push(match call.output {
                None => interrupted(&id, INTERRUPTED),
                Some(output) => {
                    let dir = self.journal.outputs();
                    let output = cut(output, tuning::RESULT_CHARS, Some(&dir), &id);
                    let mut result = ToolResultBlock::new(&id, output);
                    result.is_error = call.is_error;
                    let images = call.images.iter();
                    let images = images.filter_map(|image| picture(&image.mime, &image.data_b64));
                    result.images = images.collect();
                    result
                }
            });
        }
        if blocks.is_empty() {
            return Ok(());
        }
        self.message(at, None, Message::new(MessageRole::Assistant, blocks))?;
        for result in results {
            self.write(&Record::Message {
                at: answered_at,
                prompt: None,
                message: result_message(result),
            })?;
        }
        Ok(())
    }

    /// What came before a summary stays on the screen, and the model reads the summary.
    fn summary(&mut self, said: &Said) -> Result<(), Problem> {
        self.answer()?;
        let head = compact::head(&self.written.history, &[], &said.text);
        self.write(&Record::Compacted {
            at: said.at,
            head: vec![Arc::new(head)],
            keep: 0,
            event: json!({"state": "finished", "reason": "auto", "summary": said.text}),
        })
    }
}
