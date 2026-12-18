//! What the person turned on or off in a folder, whatever the files there say: MCP servers and
//! skills, each in a file of its own in the data folder.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use crate::host::write_private;

/// Folder, then name, then whether it is on there.
type Folders = BTreeMap<String, BTreeMap<String, bool>>;

/// Stands for every folder: what is the person's everywhere is switched everywhere.
const EVERYWHERE: &str = "*";

pub(crate) struct Switches {
    file: PathBuf,
    folder: String,
}

impl Switches {
    /// `kind` is `mcp` or `skills`.
    pub(crate) fn new(data_dir: &Path, kind: &str, project: &Path) -> Self {
        Self {
            file: data_dir.join(kind).join("enabled.json"),
            folder: project.to_string_lossy().into_owned(),
        }
    }

    fn folders(&self) -> Folders {
        let text = std::fs::read(&self.file).unwrap_or_default();
        serde_json::from_slice(&text).unwrap_or_default()
    }

    pub(crate) fn read(&self) -> BTreeMap<String, bool> {
        let mut folders = self.folders();
        let mut on = folders.remove(EVERYWHERE).unwrap_or_default();
        on.extend(folders.remove(&self.folder).unwrap_or_default());
        on
    }

    /// The file is read again first: another session may have written it since.
    pub(crate) fn set(&self, name: &str, on: bool) -> Result<(), String> {
        let mut folders = self.folders();
        let folder = folders.entry(self.folder.clone()).or_default();
        folder.insert(name.to_owned(), on);
        self.write(&folders)
    }

    /// The same for every folder. What was said here before would otherwise outweigh it.
    pub(crate) fn set_everywhere(&self, name: &str, on: bool) -> Result<(), String> {
        let mut folders = self.folders();
        if let Some(folder) = folders.get_mut(&self.folder) {
            folder.remove(name);
        }
        let all = folders.entry(EVERYWHERE.to_owned()).or_default();
        all.insert(name.to_owned(), on);
        self.write(&folders)
    }

    fn write(&self, folders: &Folders) -> Result<(), String> {
        let text = serde_json::to_vec_pretty(folders).map_err(|error| error.to_string())?;
        std::fs::create_dir_all(self.file.parent().unwrap_or(&self.file))
            .and_then(|()| write_private(&self.file, &text))
            .map_err(|error| format!("{} cannot be written: {error}", self.file.display()))
    }
}
