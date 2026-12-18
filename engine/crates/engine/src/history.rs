//! Looking into past conversations.
//!
//! The session files themselves are searched: there is no index to build, to keep true and to repair.
//! A file is read whole and thrown away at once unless every word occurs in its bytes, and the files
//! are shared out among threads. Only what is left is read as a conversation, so that what the person
//! went back on is not found again and a message has the number it is read by.

use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};

use protocore::contracts::types::{Message, MessageRole};
use regex::{Regex, RegexBuilder};
use serde::Serialize;

use crate::compact::WORDS;
use crate::journal::{self, Entry};
use crate::secrets;
use crate::tools::{call_tool, history as tools};
use crate::transcript::{arguments, calls, results};
use crate::tuning;

/// What is looked for, and where.
#[derive(Default)]
pub struct Search {
    pub words: Words,
    /// This folder and those below it.
    pub folder: Option<String>,
    pub after: Option<i64>,
    pub before: Option<i64>,
    /// A conversation to pass over: the one that asks.
    pub except: Option<String>,
    pub limit: usize,
    /// Keys never to be shown, whatever they look like.
    pub keys: Vec<String>,
}

/// Words that must all occur, in any order and in whatever case; what stands in quotes is one.
#[derive(Default)]
pub struct Words(Vec<Word>);

struct Word {
    whole: Regex,
    /// Its longest part that stands in a file as it is, where quotes and line ends are escaped.
    raw: Option<regex::bytes::Regex>,
}

impl Words {
    pub fn new(query: &str) -> Self {
        let mut words = Vec::new();
        for (at, part) in query.split('"').enumerate() {
            if at % 2 == 1 {
                words.push(part.trim());
            } else {
                words.extend(part.split_whitespace());
            }
        }
        let words = words.into_iter().filter(|word| !word.is_empty());
        Self(words.filter_map(Word::new).collect())
    }

    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    fn within(&self, text: &str) -> usize {
        self.0
            .iter()
            .filter(|word| word.whole.is_match(text))
            .count()
    }

    fn may_be_in(&self, file: &[u8]) -> bool {
        let mut raw = self.0.iter().filter_map(|word| word.raw.as_ref());
        raw.all(|raw| raw.is_match(file))
    }
}

impl Word {
    fn new(word: &str) -> Option<Self> {
        let pattern = |text: &str| format!("(?i){}", regex::escape(text));
        let parts = word.split(|c: char| !c.is_alphanumeric());
        let longest = parts.max_by_key(|part| part.len()).unwrap_or_default();
        let raw = (!longest.is_empty()).then(|| regex::bytes::Regex::new(&pattern(longest)).ok());
        Some(Self {
            whole: RegexBuilder::new(&pattern(word)).build().ok()?,
            raw: raw.flatten(),
        })
    }
}

/// Who says a message, for whoever reads it here.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Who {
    Person,
    Agent,
    /// What the agent did: a call, or what it returned.
    Tool,
}

#[derive(Clone, Debug, Serialize)]
pub struct Piece {
    /// The number of the message, from 1.
    pub message: usize,
    pub who: Who,
    /// How many of the words stand in it.
    pub words: usize,
    pub text: String,
}

#[derive(Debug, Serialize)]
pub struct Found {
    #[serde(flatten)]
    pub session: Entry,
    /// The messages that fit best, in their order.
    pub pieces: Vec<Piece>,
    /// How good the best of them is: the words stand together in something said, in something done,
    /// or are spread over the conversation.
    #[serde(skip)]
    rank: usize,
}

/// The conversations that fit, the best ones first and of those the latest. Without words, the latest.
pub fn search(data_dir: &Path, search: &Search) -> Vec<Found> {
    let files = journal::files(data_dir);
    let threads = std::thread::available_parallelism().map_or(4, |count| count.get().min(8));
    let mut found: Vec<Found> = Vec::new();
    // Newest first, and no further than it takes to have enough of the best ones: a few files to begin
    // with, and more of them each time that was not enough.
    let (mut rest, mut size) = (files.as_slice(), tuning::SEARCH_FILES);
    while !rest.is_empty() {
        let (files, later) = rest.split_at(size.min(rest.len()));
        (rest, size) = (later, size * 2);
        let next = AtomicUsize::new(0);
        let mut some: Vec<(usize, Found)> = std::thread::scope(|scope| {
            let work = || {
                let mut some = Vec::new();
                while let Some((at, (changed, path))) = {
                    let at = next.fetch_add(1, Ordering::Relaxed);
                    files.get(at).map(|file| (at, file))
                } {
                    some.extend(look(path, *changed, search).map(|found| (at, found)));
                }
                some
            };
            let threads: Vec<_> = (0..threads).map(|_| scope.spawn(work)).collect();
            let threads = threads.into_iter();
            threads
                .flat_map(|thread| thread.join().unwrap_or_default())
                .collect()
        });
        some.sort_by_key(|(at, _)| *at);
        found.extend(some.into_iter().map(|(_, found)| found));
        if found.iter().filter(|found| found.rank == 0).count() >= search.limit {
            break;
        }
    }
    found.sort_by_key(|found| found.rank);
    found.truncate(search.limit);
    found
}

fn look(path: &PathBuf, changed: i64, search: &Search) -> Option<Found> {
    if search.after.is_some_and(|after| changed < after) {
        return None;
    }
    let file = std::fs::read(path).ok()?;
    let header = journal::header(&file)?;
    let below = |folder: &String| Path::new(&header.cwd).starts_with(folder);
    if search.except.as_ref() == Some(&header.id)
        || search
            .before
            .is_some_and(|before| header.created_at > before)
        || !search.folder.as_ref().is_none_or(below)
        || !search.words.may_be_in(&file)
    {
        return None;
    }
    let transcript = journal::transcript(file.as_slice(), path).ok()?.0;
    let title = secrets::without(&transcript.title, &search.keys);
    let (mut rank, pieces) =
        pieces(&transcript.log, &search.words, &search.keys).unwrap_or((usize::MAX, Vec::new()));
    if search.words.within(&title) == search.words.0.len() {
        rank = 0;
    }
    if rank == usize::MAX {
        return None;
    }
    let last = transcript.prompts.last().map(|prompt| prompt.text.clone());
    Some(Found {
        session: Entry {
            id: header.id,
            title,
            cwd: header.cwd,
            branch: header.branch,
            created_at: header.created_at,
            updated_at: changed,
            messages: transcript.prompts.len(),
            last_prompt: secrets::without(&last.unwrap_or_default(), &search.keys),
            cost_usd: transcript.usage.cost_usd,
            untouched: transcript.imported.as_ref().is_some_and(|it| it.untouched),
            origin: transcript.imported.map(|it| it.origin),
        },
        pieces,
        rank,
    })
}

/// The messages of one conversation that have the words, each cut to the place where they stand.
pub fn pieces(log: &[Arc<Message>], words: &Words, keys: &[String]) -> Option<(usize, Vec<Piece>)> {
    if words.is_empty() {
        return Some((0, Vec::new()));
    }
    let mut seen = vec![false; words.0.len()];
    let mut fitting = Vec::new();
    for (message, who, text) in spoken(log) {
        // Most messages have none of them, and need not be searched for keys.
        if words.within(&text) == 0 {
            continue;
        }
        // The keys first: a search must not say whether a key was right.
        let text = secrets::without(&text, keys);
        let mut has = 0;
        for (seen, word) in seen.iter_mut().zip(&words.0) {
            if word.whole.is_match(&text) {
                *seen = true;
                has += 1;
            }
        }
        if has > 0 {
            fitting.push((has, who, message, text));
        }
    }
    if !seen.iter().all(|seen| *seen) {
        return None;
    }
    // Most words first, then what was said before what was done, then the latest.
    fitting.sort_by_key(|(has, who, message, _)| {
        (words.0.len() - has, *who == Who::Tool, usize::MAX - message)
    });
    let (best, who, ..) = fitting.first()?;
    let rank = match (*best == words.0.len(), *who == Who::Tool) {
        (true, false) => 0,
        (true, true) => 1,
        _ => 2,
    };
    let best = fitting.into_iter().take(tuning::SEARCH_PIECES);
    let mut pieces: Vec<Piece> = best
        .map(|(has, who, message, text)| Piece {
            message,
            who,
            words: has,
            text: around(&text, words),
        })
        .collect();
    pieces.sort_by_key(|piece| piece.message);
    Some((rank, pieces))
}

/// Some words of `text` about the first place where one of `words` stands.
fn around(text: &str, words: &Words) -> String {
    let places = words.0.iter().filter_map(|word| word.whole.find(text));
    let at = places.map(|place| place.start()).min().unwrap_or(0);
    let before: Vec<char> = text[..at]
        .chars()
        .rev()
        .take(tuning::SEARCH_PIECE_CHARS / 3)
        .collect();
    let start: String = before.iter().rev().collect();
    let rest: String = text[at..]
        .chars()
        .take(tuning::SEARCH_PIECE_CHARS - before.len())
        .collect();
    let cut = |is: bool| if is { "…" } else { "" };
    let text = format!(
        "{}{start}{rest}{}",
        cut(start.len() < at),
        cut(at + rest.len() < text.len())
    );
    text.split_whitespace().collect::<Vec<_>>().join(" ")
}

/// A conversation as a person or a model reads it, each message with its number: what was said, the
/// calls and what they returned. Neither thoughts nor the notes of this program, which are nobody's
/// words, and no earlier look into the history, or every search would find the ones before it.
pub fn spoken(log: &[Arc<Message>]) -> Vec<(usize, Who, String)> {
    let mut spoken = Vec::new();
    let mut looks = Vec::new();
    for (at, message) in log.iter().enumerate() {
        let number = at + 1;
        match message.role {
            MessageRole::User => {
                let words = match message.metadata.get(WORDS) {
                    Some(serde_json::Value::String(words)) => words.clone(),
                    _ => continue,
                };
                spoken.push((number, Who::Person, words));
            }
            MessageRole::Assistant => {
                let text = message.text();
                if !text.trim().is_empty() {
                    spoken.push((number, Who::Agent, text));
                }
                for call in calls(message) {
                    let (name, input) = call_tool::shown(&call.name, &arguments(call));
                    if tools::is_one(&name) {
                        looks.push(call.tool_call_id.clone());
                        continue;
                    }
                    let input = input.as_object().into_iter().flatten().map(|(key, value)| {
                        match value.as_str() {
                            Some(text) => format!("{key}: {text}"),
                            None => format!("{key}: {value}"),
                        }
                    });
                    let input = input.collect::<Vec<_>>().join("\n");
                    spoken.push((number, Who::Tool, format!("{name}\n{input}")));
                }
            }
            MessageRole::Tool => {
                for result in results(message) {
                    if !looks.contains(&result.tool_call_id) && !result.content.is_empty() {
                        spoken.push((number, Who::Tool, result.content.clone()));
                    }
                }
            }
            MessageRole::System => {}
        }
    }
    spoken
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::transcript::user_message;
    use serde_json::json;

    fn said(text: &str) -> Arc<Message> {
        let mut message = user_message(format!("<note>secret plan</note>{text}"));
        message.metadata.insert(WORDS.into(), json!(text));
        Arc::new(message)
    }

    #[test]
    fn words_are_found_in_any_case_and_order_and_cut_to_their_place() {
        let long = format!(
            "{} Парсер ломается на \"пустой строке\" {}",
            "а ".repeat(300),
            "б ".repeat(300)
        );
        let log = [said("something else"), said(&long)];
        let words = Words::new("СТРОКЕ парсер \"на \"");
        let (rank, pieces) = pieces(&log, &words, &[]).unwrap();
        assert_eq!((rank, pieces.len(), pieces[0].message), (0, 1, 2));
        let text = &pieces[0].text;
        assert!(text.starts_with('…') && text.ends_with('…'), "{text}");
        assert!(text.contains("Парсер ломается"), "{text}");
        assert!(text.chars().count() <= tuning::SEARCH_PIECE_CHARS + 2);
        assert!(
            super::pieces(&log, &Words::new("secret"), &[]).is_none(),
            "notes are not said"
        );
        assert!(super::pieces(&log, &Words::new("парсер nothing"), &[]).is_none());
    }
}
