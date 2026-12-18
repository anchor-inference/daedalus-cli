//! Where a session's extensions are looked for, and how their files are read.

use std::collections::BTreeMap;
use std::fmt;
use std::path::{Component, Path, PathBuf};
use std::sync::{Arc, PoisonError, RwLock};

use serde_json::{Map, Value};

/// The places everything is found in. Nothing in the crate asks the process for its folder, its home
/// or its variables: a test, or a second session in another folder, sees exactly what is here.
#[derive(Clone, Debug)]
pub struct Roots {
    pub cwd: PathBuf,
    pub config_dir: PathBuf,
    pub data_dir: PathBuf,
    /// `None` when the account has no home: then nothing is read from `~/.claude`.
    pub home: Option<PathBuf>,
    pub env: Env,
    pub credentials: Keys,
    pub command_line: CommandLine,
}

/// What the client handed over: the keys of providers by their id, those of search services as
/// `search:<id>`. Every copy is the same one, so a key given in the middle of a conversation counts
/// from the next request on.
#[derive(Clone, Default)]
pub struct Keys(Arc<RwLock<BTreeMap<String, String>>>);

impl Keys {
    pub fn get(&self, name: &str) -> Option<String> {
        let keys = self.0.read().unwrap_or_else(PoisonError::into_inner);
        keys.get(name).cloned()
    }

    /// `None` forgets it.
    pub fn set(&self, name: &str, key: Option<String>) {
        let mut keys = self.0.write().unwrap_or_else(PoisonError::into_inner);
        match key {
            Some(key) => keys.insert(name.to_owned(), key),
            None => keys.remove(name),
        };
    }

    pub fn all(&self) -> BTreeMap<String, String> {
        let keys = self.0.read().unwrap_or_else(PoisonError::into_inner);
        keys.clone()
    }
}

impl From<BTreeMap<String, String>> for Keys {
    fn from(keys: BTreeMap<String, String>) -> Self {
        Self(Arc::new(RwLock::new(keys)))
    }
}

/// The names only, as with the others.
impl fmt::Debug for Keys {
    fn fmt(&self, out: &mut fmt::Formatter<'_>) -> fmt::Result {
        out.debug_set().entries(self.all().keys()).finish()
    }
}

/// What the person gave for this one run. It outweighs every file, and it is their own word: it
/// counts in a folder nobody vouched for as well.
#[derive(Clone, Default)]
pub struct CommandLine {
    /// Settings, with the keys of the files.
    pub settings: Map<String, Value>,
    /// Servers, in the shape of `.mcp.json`.
    pub mcp_servers: Map<String, Value>,
}

/// Not the values: they hold keys, and a debug print ends up in a log.
impl fmt::Debug for CommandLine {
    fn fmt(&self, out: &mut fmt::Formatter<'_>) -> fmt::Result {
        out.debug_set()
            .entries(self.settings.keys().chain(self.mcp_servers.keys()))
            .finish()
    }
}

/// The variables of the process, as they were when the session was opened.
#[derive(Clone, Default)]
pub struct Env(BTreeMap<String, String>);

impl Env {
    pub fn of_process() -> Self {
        Self(
            std::env::vars_os()
                .filter_map(|(name, value)| {
                    Some((name.into_string().ok()?, value.into_string().ok()?))
                })
                .collect(),
        )
    }

    pub fn get(&self, name: &str) -> Option<&str> {
        self.0.get(name).map(String::as_str)
    }

    /// A variable that is set and not blank.
    pub fn filled(&self, name: &str) -> Option<&str> {
        self.get(name)
            .map(str::trim)
            .filter(|value| !value.is_empty())
    }
}

/// The names only: the values hold keys, and a debug print ends up in a log.
impl fmt::Debug for Env {
    fn fmt(&self, out: &mut fmt::Formatter<'_>) -> fmt::Result {
        out.debug_set().entries(self.0.keys()).finish()
    }
}

impl<K: Into<String>, V: Into<String>> FromIterator<(K, V)> for Env {
    fn from_iter<I: IntoIterator<Item = (K, V)>>(pairs: I) -> Self {
        Self(
            pairs
                .into_iter()
                .map(|(name, value)| (name.into(), value.into()))
                .collect(),
        )
    }
}

/// Whose a file is. The order is the order of trust: a person's own files are always read, a
/// project's only as far as the folder is trusted.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, serde::Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Scope {
    /// Comes with the program.
    Builtin,
    /// The person's, in every project.
    User,
    /// Of a package the person installed, after they saw what it brings.
    Package,
    /// Checked in with the project.
    Project,
    /// The person's own, for this project alone.
    Local,
}

/// Something wrong with a file, for a person to read. It never stops the session.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Notice {
    pub path: PathBuf,
    /// Counted from one; `None` when the whole file is meant.
    pub line: Option<usize>,
    pub message: String,
}

impl Notice {
    pub(crate) fn new(path: &Path, line: Option<usize>, message: impl Into<String>) -> Self {
        Self {
            path: path.to_owned(),
            line,
            message: message.into(),
        }
    }
}

impl fmt::Display for Notice {
    fn fmt(&self, out: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self.line {
            Some(line) => write!(out, "{}:{line}: {}", self.path.display(), self.message),
            None => write!(out, "{}: {}", self.path.display(), self.message),
        }
    }
}

/// The folders from the repository's root down to `cwd`, both included; `cwd` alone outside a
/// repository. Everything that is inherited from parent folders is inherited along this list, so a
/// stray file in a home folder above the repository is not.
pub(crate) fn folders(cwd: &Path) -> Vec<PathBuf> {
    let root = cwd
        .ancestors()
        .find(|folder| folder.join(".git").exists())
        .unwrap_or(cwd);
    let mut found: Vec<PathBuf> = cwd
        .ancestors()
        .take_while(|folder| folder.starts_with(root))
        .map(Path::to_owned)
        .collect();
    found.reverse();
    found
}

/// `path` without `.` and `..`, by the letters alone: the file need not exist.
pub(crate) fn tidy(path: &Path) -> PathBuf {
    let mut clean = PathBuf::new();
    for part in path.components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => {
                clean.pop();
            }
            other => clean.push(other),
        }
    }
    clean
}

/// `path` relative to `base` with forward slashes on every system: how globs and names see it.
pub(crate) fn relative(path: &Path, base: &Path) -> Option<String> {
    let rest = path.strip_prefix(base).ok()?;
    let parts: Vec<_> = rest.iter().map(|part| part.to_string_lossy()).collect();
    Some(parts.join("/"))
}

/// Reads text files on the model's behalf, and keeps an untrusted project inside its own folder.
///
/// A folder nobody vouched for may hold an `AGENTS.md` that is a link to a private key, or imports
/// one: reading it would send the key to a model provider with the first prompt.
#[derive(Clone, Debug)]
pub(crate) struct Reader {
    /// The real path of the project when it is not trusted.
    fence: Option<PathBuf>,
}

/// No instruction, skill or agent is this long; a file that is must be something else.
const LARGEST_FILE: u64 = 4 * 1024 * 1024;

#[derive(Debug, PartialEq, Eq)]
pub(crate) enum Unread {
    /// Not there, or not a file: for a file that was only looked for, nothing to say.
    Missing,
    Refused(String),
}

impl Reader {
    pub(crate) fn new(project_root: &Path, trusted: bool) -> Self {
        let fence = (!trusted).then(|| {
            project_root
                .canonicalize()
                .unwrap_or_else(|_| project_root.to_owned())
        });
        Self { fence }
    }

    /// The reader for what turns up while the agent works: it may have written the file itself a
    /// moment ago, and an import in it must not reach what the agent has to ask for. So the project
    /// has a fence here even when it is trusted, and only a text is imported.
    pub(crate) fn while_working(&self, project_root: &Path) -> Self {
        match self.fence {
            Some(_) => self.clone(),
            None => Self::new(project_root, false),
        }
    }

    /// The text of a file and its real path, which is what tells one file under two names.
    pub(crate) fn read(&self, path: &Path, scope: Scope) -> Result<(String, PathBuf), Unread> {
        let real = path.canonicalize().map_err(|_| Unread::Missing)?;
        if let Some(fence) = &self.fence
            && scope >= Scope::Project
            && !real.starts_with(fence)
        {
            return Err(Unread::Refused(
                "lies outside this folder: it is not read when the folder is not trusted, nor when \
                 it turns up in the middle of a session"
                    .to_owned(),
            ));
        }
        let facts = real
            .metadata()
            .map_err(|error| Unread::Refused(error.to_string()))?;
        if !facts.is_file() {
            return Err(Unread::Missing);
        }
        if facts.len() > LARGEST_FILE {
            return Err(Unread::Refused(format!(
                "is {} MiB, too large to load: not read",
                facts.len() / (1024 * 1024)
            )));
        }
        let bytes = std::fs::read(&real).map_err(|error| Unread::Refused(error.to_string()))?;
        let text = String::from_utf8_lossy(&bytes);
        // A file saved by an editor that marks UTF-8 would otherwise not start with `---`.
        Ok((
            text.trim_start_matches('\u{feff}').replace("\r\n", "\n"),
            real,
        ))
    }
}

/// Every file below `folder` with this extension, sorted, links followed. A loop of links ends at
/// the depth.
pub(crate) fn files_below(folder: &Path, extension: &str, depth: usize) -> Vec<PathBuf> {
    let Ok(entries) = std::fs::read_dir(folder) else {
        return Vec::new();
    };
    let mut paths: Vec<PathBuf> = entries.flatten().map(|entry| entry.path()).collect();
    paths.sort();
    let mut found = Vec::new();
    for path in paths {
        if path.is_dir() {
            if depth > 0 {
                found.extend(files_below(&path, extension, depth - 1));
            }
        } else if path.extension().is_some_and(|it| it == extension) {
            found.push(path);
        }
    }
    found
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn folders_go_from_the_repository_down_and_no_further_up() {
        let home = tempfile::tempdir().unwrap();
        let deep = home.path().join("repo/a/b");
        std::fs::create_dir_all(&deep).unwrap();
        assert_eq!(folders(&deep), vec![deep.clone()]);
        std::fs::create_dir(home.path().join("repo/.git")).unwrap();
        let repo = home.path().join("repo");
        assert_eq!(folders(&deep), vec![repo.clone(), repo.join("a"), deep]);
    }

    #[cfg(unix)]
    #[test]
    fn an_untrusted_project_cannot_reach_outside_itself_through_a_link() {
        let home = tempfile::tempdir().unwrap();
        let repo = home.path().join("repo");
        std::fs::create_dir(&repo).unwrap();
        std::fs::write(home.path().join("key"), "private").unwrap();
        std::os::unix::fs::symlink(home.path().join("key"), repo.join("AGENTS.md")).unwrap();
        let path = repo.join("AGENTS.md");
        assert!(matches!(
            Reader::new(&repo, false).read(&path, Scope::Project),
            Err(Unread::Refused(_))
        ));
        assert_eq!(
            Reader::new(&repo, true)
                .read(&path, Scope::Project)
                .unwrap()
                .0,
            "private"
        );
    }
}
