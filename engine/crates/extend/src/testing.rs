//! What the tests of several modules share.

use std::collections::VecDeque;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use async_trait::async_trait;

use crate::host::{Ask, Fork, Gate, Host, Search, Verdict};
use crate::roots::{Env, Roots};

/// A home folder of its own with files in it. `repo` is a repository.
pub(crate) struct Folder(tempfile::TempDir);

impl Folder {
    pub(crate) fn new() -> Self {
        let folder = Self(tempfile::tempdir().unwrap());
        std::fs::create_dir_all(folder.path("repo/.git")).unwrap();
        folder
    }

    /// The real path: the folder for temporary files is itself a link on some systems.
    pub(crate) fn path(&self, path: &str) -> PathBuf {
        self.0.path().canonicalize().unwrap().join(path)
    }

    pub(crate) fn write(&self, path: &str, text: &str) {
        let path = self.path(path);
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, text).unwrap();
    }

    /// Roots with no variables, so that what the machine has set cannot decide a test.
    pub(crate) fn roots(&self, cwd: &str) -> Roots {
        let cwd: &Path = &self.path(cwd);
        std::fs::create_dir_all(cwd).unwrap();
        Roots {
            cwd: cwd.to_owned(),
            config_dir: self.path("config"),
            data_dir: self.path("data"),
            home: Some(self.path("")),
            env: Env::default(),
            credentials: Default::default(),
            command_line: Default::default(),
        }
    }
}

/// What the host was asked, in order.
#[derive(Clone, Debug, PartialEq)]
pub(crate) enum Asked {
    Permit(Ask),
    Small(String),
    Shell(String, Vec<String>),
    Read(PathBuf),
    Search(Search),
    Notice(String),
    Fork(Fork),
}

/// An engine that answers from a script and remembers the questions. A command it is to run
/// answers with `<command>`, and `false` fails.
pub(crate) struct ScriptedHost {
    verdict: Mutex<Verdict>,
    small: Mutex<VecDeque<Result<String, String>>>,
    asked: Mutex<Vec<Asked>>,
    searches: AtomicBool,
}

impl ScriptedHost {
    fn new(verdict: Verdict) -> Arc<Self> {
        Arc::new(Self {
            verdict: Mutex::new(verdict),
            small: Mutex::default(),
            asked: Mutex::default(),
            searches: AtomicBool::new(true),
        })
    }

    pub(crate) fn allowing() -> Arc<Self> {
        Self::new(Verdict::Allow)
    }

    pub(crate) fn refusing(why: &str) -> Arc<Self> {
        Self::new(Verdict::Deny(Some(why.to_owned())))
    }

    /// From now on the provider of the model has no search.
    pub(crate) fn without_search(&self) {
        self.searches.store(false, Ordering::Relaxed);
    }

    pub(crate) fn small(&self, answer: Result<String, String>) {
        self.small.lock().unwrap().push_back(answer);
    }

    pub(crate) fn asked(&self) -> Vec<Asked> {
        self.asked.lock().unwrap().clone()
    }

    fn note(&self, asked: Asked) {
        self.asked.lock().unwrap().push(asked);
    }
}

#[async_trait]
impl Gate for ScriptedHost {
    async fn permit(&self, ask: Ask) -> Verdict {
        self.note(Asked::Permit(ask));
        self.verdict.lock().unwrap().clone()
    }
}

#[async_trait]
impl Host for ScriptedHost {
    async fn ask_small(&self, _: &str, prompt: String) -> Result<String, String> {
        self.note(Asked::Small(prompt));
        self.small
            .lock()
            .unwrap()
            .pop_front()
            .unwrap_or_else(|| Err("not scripted".into()))
    }

    async fn shell(&self, _: &str, command: &str, allowed: &[String]) -> Result<String, String> {
        self.note(Asked::Shell(command.to_owned(), allowed.to_vec()));
        if command == "false" {
            Err("exit code 1".into())
        } else {
            Ok(format!("<{command}>\n"))
        }
    }

    async fn read(&self, _: &str, path: &Path) -> Result<String, String> {
        self.note(Asked::Read(path.to_owned()));
        std::fs::read_to_string(path).map_err(|error| error.to_string())
    }

    async fn search(&self, _: &str, search: Search) -> Result<Option<String>, String> {
        self.note(Asked::Search(search));
        let searches = self.searches.load(Ordering::Relaxed);
        Ok(searches.then(|| "found".into()))
    }

    fn notice(&self, text: &str) {
        self.note(Asked::Notice(text.to_owned()));
    }

    async fn fork(&self, fork: Fork) -> Result<String, String> {
        self.note(Asked::Fork(fork));
        Ok("forked".into())
    }
}
