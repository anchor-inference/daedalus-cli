//! Session files: `<data_dir>/sessions/<folder slug>/<id>.jsonl`, append-only.
//!
//! A line that a crash cut is dropped when the file is opened, and the file is cut back to the last
//! whole line before anything is added, or the next line would be glued to the torn one.
//!
//! A conversation belongs to one process at a time, the one that holds the lock of its file. Beside it
//! that process writes `<id>.holder`, which says who it is. The lock alone decides: a holder file that
//! a killed process left behind means nothing.

use std::fs::{File, OpenOptions};
use std::io::{BufRead, BufReader, Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};
use std::sync::OnceLock;

use serde::de::IgnoredAny;
use serde::{Deserialize, Serialize};

use crate::import::Origin;
use crate::protocol::{Problem, Reason};
use crate::transcript::{Header, Prompt, Record, Transcript};
use crate::usage::Spent;

/// Who speaks to this engine, as the one who is refused a session reads it.
static CLIENT: OnceLock<Client> = OnceLock::new();

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct Client {
    /// `dae`, or what a person calls a run nobody sits at.
    pub name: String,
    pub pid: u32,
    since: i64,
}

/// An engine has one client for all its life.
pub fn introduce(client: Client) {
    let _ = CLIENT.set(client);
}

pub struct Journal {
    path: PathBuf,
    /// Absent until the conversation has something worth keeping.
    file: Option<File>,
}

impl Journal {
    pub fn new(data_dir: &Path, header: &Header) -> Self {
        let path = folder(data_dir, &header.cwd).join(format!("{}.jsonl", header.id));
        Self { path, file: None }
    }

    /// Where the long outputs of this session are kept.
    pub fn outputs(&self) -> PathBuf {
        self.path.with_extension("files")
    }

    pub fn started(&self) -> bool {
        self.file.is_some()
    }

    pub fn start(&mut self) -> Result<(), Problem> {
        let dir = self.path.parent().expect("a session file has a folder");
        private_dir(dir).map_err(|error| failed(dir, &error))?;
        let mut options = OpenOptions::new();
        options.append(true).create_new(true);
        private(&mut options);
        self.file = Some(hold(&mut options, &self.path)?);
        Ok(())
    }

    pub fn write(&mut self, record: &Record) -> Result<(), Problem> {
        let Some(file) = &mut self.file else {
            return Ok(());
        };
        let mut line = serde_json::to_vec(record)
            .map_err(|error| Problem::internal(format!("a record cannot be written: {error}")))?;
        line.push(b'\n');
        // One write, so that another reader never sees half of two lines.
        file.write_all(&line)
            .map_err(|error| failed(&self.path, &error))
    }

    /// Let go of the file. Nothing is written to it from here any more.
    pub fn release(&mut self) {
        // Before the lock goes with the file: afterwards it may be another's.
        if self.file.is_some() {
            let _ = std::fs::remove_file(holder_of(&self.path));
        }
        self.file = None;
    }

    pub fn path(&self) -> &Path {
        &self.path
    }

    /// Open the file of session `id` and read it through.
    pub fn resume(data_dir: &Path, id: &str) -> Result<(Self, Transcript), Problem> {
        let path = find(data_dir, id)?;
        let mut options = OpenOptions::new();
        options.read(true).append(true);
        let mut file = hold(&mut options, &path)?;
        let (transcript, whole) = transcript(&file, &path)?;
        file.set_len(whole)
            .and_then(|()| file.seek(SeekFrom::End(0)))
            .map_err(|error| failed(&path, &error))?;
        let journal = Self {
            path,
            file: Some(file),
        };
        Ok((journal, transcript))
    }

    /// The conversation of session `id` as it stands, without taking the session up: it may be open
    /// somewhere, and nothing is changed.
    pub fn look(data_dir: &Path, id: &str) -> Result<Transcript, Problem> {
        let path = find(data_dir, id)?;
        let file = File::open(&path).map_err(|error| failed(&path, &error))?;
        transcript(&file, &path).map(|(transcript, _)| transcript)
    }

    /// A copy of session `id` under a new name, written at once.
    pub fn fork(data_dir: &Path, id: &str, new_id: &str) -> Result<(), Problem> {
        let path = find(data_dir, id)?;
        let copy = path.with_file_name(format!("{new_id}.jsonl"));
        let source = File::open(&path).map_err(|error| failed(&path, &error))?;
        let mut options = OpenOptions::new();
        options.write(true).create_new(true);
        private(&mut options);
        let target = options.open(&copy).map_err(|error| failed(&copy, &error))?;
        let mut target = std::io::BufWriter::new(target);
        let mut result = Ok(());
        read(&source, &path, |line| {
            let own_name = serde_json::from_slice::<Record>(line)
                .ok()
                .and_then(|record| {
                    let Record::Session(mut header) = record else {
                        return None;
                    };
                    new_id.clone_into(&mut header.id);
                    header.created_at = crate::protocol::now_ms();
                    serde_json::to_vec(&Record::Session(header)).ok()
                });
            if result.is_ok() {
                let line = own_name.as_deref().unwrap_or(line);
                result = target
                    .write_all(line)
                    .and_then(|()| target.write_all(b"\n"));
            }
        })?;
        result
            .and_then(|()| target.flush())
            .map_err(|error| failed(&copy, &error))
    }

    /// Remove a session nobody has open: whoever has would go on writing into a file that is gone.
    pub fn delete(data_dir: &Path, id: &str) -> Result<(), Problem> {
        let path = find(data_dir, id)?;
        let mut options = OpenOptions::new();
        options.read(true).append(true);
        let held = hold(&mut options, &path)?;
        let _ = std::fs::remove_file(holder_of(&path));
        let _ = std::fs::remove_dir_all(path.with_extension("files"));
        let removed = std::fs::remove_file(&path).map_err(|error| failed(&path, &error));
        drop(held);
        removed
    }

    /// Write a whole session with `write`, or write the one of `held` anew, as if it had last changed
    /// at `changed_at`. Nobody sees it before it is whole.
    pub fn compose(
        data_dir: &Path,
        header: &Header,
        held: Option<Self>,
        changed_at: i64,
        write: impl FnOnce(&mut Self) -> Result<(), Problem>,
    ) -> Result<(), Problem> {
        let path = match &held {
            Some(held) => held.path.clone(),
            None => Self::new(data_dir, header).path.clone(),
        };
        let part = path.with_extension("part");
        let dir = path.parent().expect("a session file has a folder");
        private_dir(dir).map_err(|error| failed(dir, &error))?;
        let mut options = OpenOptions::new();
        options.write(true).create(true).truncate(true);
        private(&mut options);
        let file = options.open(&part).map_err(|error| failed(&part, &error))?;
        let mut journal = Self {
            path: path.clone(),
            file: Some(file),
        };
        let written = write(&mut journal).and_then(|()| {
            let changed = std::time::Duration::from_millis(changed_at.max(0) as u64);
            let file = journal.file.take().expect("it was opened above");
            file.set_modified(std::time::UNIX_EPOCH + changed)
                .map_err(|error| failed(&part, &error))
        });
        // The old file is held until the new one is in its place, so nobody opens it in between.
        let placed = written
            .and_then(|()| std::fs::rename(&part, &path).map_err(|error| failed(&path, &error)));
        if placed.is_err() {
            let _ = std::fs::remove_file(&part);
            if held.is_none() {
                let _ = std::fs::remove_dir_all(journal.outputs());
            }
        }
        placed
    }

    /// Add one record to a session that is not open here.
    pub fn amend(data_dir: &Path, id: &str, record: &Record) -> Result<(), Problem> {
        let (mut journal, _) = Self::resume(data_dir, id)?;
        journal.write(record)
    }
}

/// The first line of a session file.
pub fn header(file: &[u8]) -> Option<Header> {
    let line = file.split(|byte| *byte == b'\n').next()?;
    match serde_json::from_slice(line).ok()? {
        Record::Session(header) => Some(header),
        _ => None,
    }
}

impl Drop for Journal {
    fn drop(&mut self) {
        self.release();
    }
}

fn holder_of(path: &Path) -> PathBuf {
    path.with_extension("holder")
}

/// The conversation a file holds, and where its last whole line ends.
pub fn transcript(file: impl Read, path: &Path) -> Result<(Transcript, u64), Problem> {
    let mut transcript = Transcript::default();
    let whole = read(file, path, |line| {
        match serde_json::from_slice::<Record>(line) {
            Ok(record) => {
                transcript.apply(&record);
            }
            Err(error) => tracing::warn!(path = %path.display(), %error, "a damaged line"),
        }
    })?;
    if transcript.header.is_none() {
        let message = format!("{} is not a session file", path.display());
        return Err(Problem::new(Reason::UnknownSession, message));
    }
    Ok((transcript, whole))
}

/// Call `take` with every whole line, and give back where the last one ends.
fn read(file: impl Read, path: &Path, mut take: impl FnMut(&[u8])) -> Result<u64, Problem> {
    let mut reader = BufReader::with_capacity(256 << 10, file);
    let mut whole = 0;
    let mut line = Vec::new();
    loop {
        line.clear();
        let length = reader.read_until(b'\n', &mut line);
        let length = length.map_err(|error| failed(path, &error))?;
        if line.pop() != Some(b'\n') {
            return Ok(whole);
        }
        whole += length as u64;
        take(&line);
    }
}

/// Open a session file to add to it, alone: two processes adding to one conversation would weave two
/// histories into one. Others may still read it.
fn hold(options: &mut OpenOptions, path: &Path) -> Result<File, Problem> {
    let file = lock(options, path)?;
    if let Some(client) = CLIENT.get() {
        let holder = Client {
            since: crate::protocol::now_ms(),
            ..client.clone()
        };
        // Only a name for an error message: the session opens without it.
        let mut options = OpenOptions::new();
        options.write(true).create(true).truncate(true);
        private(&mut options);
        let _ = options
            .open(holder_of(path))
            .and_then(|mut file| file.write_all(&serde_json::to_vec(&holder).unwrap_or_default()));
    }
    Ok(file)
}

#[cfg(unix)]
fn lock(options: &mut OpenOptions, path: &Path) -> Result<File, Problem> {
    let file = options.open(path).map_err(|error| failed(path, &error))?;
    match file.try_lock() {
        Ok(()) => Ok(file),
        Err(std::fs::TryLockError::WouldBlock) => Err(busy(path)),
        Err(std::fs::TryLockError::Error(error)) => Err(failed(path, &error)),
    }
}

/// The same on Windows, where a lock would also keep others from reading, and so from listing the
/// session; a file that is not shared for writing does not. A file opened to append could not be cut
/// there, so it is opened to write, and the one who holds it stays at its end.
#[cfg(windows)]
fn lock(options: &mut OpenOptions, path: &Path) -> Result<File, Problem> {
    use std::os::windows::fs::OpenOptionsExt;
    const GENERIC_READ_WRITE: u32 = 0xC000_0000;
    const SHARE_READ_DELETE: u32 = 0x1 | 0x4;
    const SHARING_VIOLATION: i32 = 32;
    options
        .access_mode(GENERIC_READ_WRITE)
        .share_mode(SHARE_READ_DELETE)
        .open(path)
        .map_err(|error| match error.raw_os_error() {
            Some(SHARING_VIOLATION) => busy(path),
            _ => failed(path, &error),
        })
}

fn busy(path: &Path) -> Problem {
    let holder = std::fs::read(holder_of(path)).ok();
    let holder = holder.and_then(|raw| serde_json::from_slice::<Client>(&raw).ok());
    let holder = holder.filter(|holder| holder.pid != 0).unwrap_or_default();
    let who = match holder.name.as_str() {
        "" | "dae" => "another dae",
        name => name,
    };
    let mut message = format!("this session is open in {who}");
    if let Ok(since) = jiff::Timestamp::from_millisecond(holder.since)
        && holder.pid != 0
    {
        let since = since.to_zoned(jiff::tz::TimeZone::system());
        let today = since.date() == jiff::Zoned::now().date();
        let since = since.strftime(if today { "%H:%M" } else { "%F %H:%M" });
        message += &format!(" (process {}, since {since})", holder.pid);
    }
    Problem::new(Reason::Busy, message)
}

fn failed(path: &Path, error: &std::io::Error) -> Problem {
    Problem::internal(format!("{}: {error}", path.display()))
}

#[cfg(unix)]
pub fn private(options: &mut OpenOptions) {
    use std::os::unix::fs::OpenOptionsExt;
    options.mode(0o600);
}

#[cfg(not(unix))]
pub fn private(_: &mut OpenOptions) {}

#[cfg(unix)]
pub fn private_dir(dir: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::DirBuilderExt;
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(dir)
}

#[cfg(not(unix))]
pub fn private_dir(dir: &Path) -> std::io::Result<()> {
    std::fs::create_dir_all(dir)
}

fn folder(data_dir: &Path, cwd: &str) -> PathBuf {
    data_dir.join("sessions").join(slug(cwd))
}

/// The folder's path as one file name. Two folders may share a slug: whoever lists sessions reads the
/// folder from the header.
fn slug(cwd: &str) -> String {
    let name: String = cwd
        .chars()
        .map(|c| {
            if c.is_alphanumeric() || c == '.' || c == '_' {
                c
            } else {
                '-'
            }
        })
        .collect();
    let tail: Vec<char> = name.trim_matches('-').chars().rev().take(60).collect();
    let tail: String = tail.into_iter().rev().collect();
    if tail.is_empty() { "root".into() } else { tail }
}

fn find(data_dir: &Path, id: &str) -> Result<PathBuf, Problem> {
    let unknown = || Problem::new(Reason::UnknownSession, format!("there is no session {id}"));
    // The id becomes part of a path.
    if id.is_empty() || !id.chars().all(|c| c.is_ascii_alphanumeric() || c == '-') {
        return Err(unknown());
    }
    let name = format!("{id}.jsonl");
    let mut places = folders(data_dir)
        .into_iter()
        .map(|folder| folder.join(&name));
    places.find(|path| path.is_file()).ok_or_else(unknown)
}

fn folders(data_dir: &Path) -> Vec<PathBuf> {
    let entries = std::fs::read_dir(data_dir.join("sessions"))
        .into_iter()
        .flatten();
    entries.flatten().map(|entry| entry.path()).collect()
}

#[derive(Clone, Debug, Serialize)]
pub struct Entry {
    pub id: String,
    pub title: String,
    pub cwd: String,
    pub branch: String,
    pub created_at: i64,
    pub updated_at: i64,
    /// What the person wrote, not what the agent did.
    pub messages: usize,
    pub last_prompt: String,
    pub cost_usd: f64,
    /// The conversation of another program it was made from.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub origin: Option<Origin>,
    /// It was brought over and nobody has gone on with it here.
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub untouched: bool,
}

/// Every session file with the time it changed last, newest first.
pub fn files(data_dir: &Path) -> Vec<(i64, PathBuf)> {
    files_in(&folders(data_dir))
}

fn files_in(places: &[PathBuf]) -> Vec<(i64, PathBuf)> {
    let mut files = Vec::new();
    for entry in places
        .iter()
        .flat_map(std::fs::read_dir)
        .flatten()
        .flatten()
    {
        let path = entry.path();
        let changed = entry.metadata().and_then(|metadata| metadata.modified());
        if let (true, Ok(changed)) = (path.extension().is_some_and(|e| e == "jsonl"), changed) {
            let since = changed
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap_or_default();
            files.push((since.as_millis() as i64, path));
        }
    }
    files.sort_by(|a, b| b.cmp(a));
    files
}

/// The sessions on disk, newest first; `limit` counts after the filters.
pub fn list(data_dir: &Path, cwd: Option<&str>, query: &str, limit: usize) -> Vec<Entry> {
    let places = match cwd {
        Some(cwd) => vec![folder(data_dir, cwd)],
        None => folders(data_dir),
    };
    let query = query.to_lowercase();
    let wanted = |entry: &Entry| {
        cwd.is_none_or(|cwd| entry.cwd == cwd)
            && (query.is_empty()
                || entry.title.to_lowercase().contains(&query)
                || entry.last_prompt.to_lowercase().contains(&query)
                || entry.cwd.to_lowercase().contains(&query))
    };
    files_in(&places)
        .into_iter()
        .filter_map(|(updated_at, path)| glance(&path, updated_at))
        .filter(wanted)
        .take(limit)
        .collect()
}

/// What a listing says of one file, with the messages themselves passed over.
fn glance(path: &Path, updated_at: i64) -> Option<Entry> {
    #[derive(Deserialize)]
    #[serde(tag = "type", rename_all = "snake_case")]
    enum Glimpse {
        Session(Header),
        Message {
            #[serde(default)]
            prompt: Option<Prompt>,
            #[serde(rename = "message")]
            _message: IgnoredAny,
        },
        Title {
            title: String,
        },
        Spent(Spent),
        Rewound {
            prompt_id: String,
        },
        Imported {
            origin: Origin,
        },
        #[serde(other)]
        Other,
    }

    let file = File::open(path).ok()?;
    let mut entry: Option<Entry> = None;
    // Going back takes the prompts after that point out of the conversation again.
    let mut prompts: Vec<(String, String)> = Vec::new();
    read(&file, path, |line| {
        let glimpse = serde_json::from_slice(line);
        if let (Ok(Glimpse::Message { .. } | Glimpse::Rewound { .. }), Some(entry)) =
            (&glimpse, &mut entry)
        {
            entry.untouched = false;
        }
        match (glimpse, &mut entry) {
            (Ok(Glimpse::Session(header)), _) => {
                entry = Some(Entry {
                    id: header.id,
                    title: String::new(),
                    cwd: header.cwd,
                    branch: header.branch,
                    created_at: header.created_at,
                    updated_at,
                    messages: 0,
                    last_prompt: String::new(),
                    cost_usd: 0.0,
                    origin: None,
                    untouched: false,
                });
            }
            (
                Ok(Glimpse::Message {
                    prompt: Some(prompt),
                    ..
                }),
                _,
            ) => prompts.push((prompt.id, prompt.display.unwrap_or(prompt.text))),
            (Ok(Glimpse::Rewound { prompt_id }), _) => {
                let at = prompts.iter().rposition(|(id, _)| *id == prompt_id);
                prompts.truncate(at.unwrap_or(prompts.len()));
            }
            (Ok(Glimpse::Title { title }), Some(entry)) => entry.title = title,
            (Ok(Glimpse::Imported { origin }), Some(entry)) => {
                entry.origin = Some(origin);
                entry.untouched = true;
            }
            (Ok(Glimpse::Spent(spent)), Some(entry)) => {
                entry.cost_usd += spent.cost_usd.unwrap_or(0.0);
            }
            _ => {}
        }
    })
    .ok()?;
    let mut entry = entry?;
    entry.messages = prompts.len();
    entry.last_prompt = prompts.pop().map(|(_, text)| text).unwrap_or_default();
    Some(entry)
}
