//! What the person turned on or off in a folder, whatever the files there say: MCP servers and
//! skills, each in a file of its own in the data folder.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use crate::host::write_private;

/// Folder, then name, then whether it is on there.
type Folders = BTreeMap<String, BTreeMap<String, bool>>;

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
        self.folders().remove(&self.folder).unwrap_or_default()
    }

    /// The file is read again first: another session may have written it since.
    pub(crate) fn set(&self, name: &str, on: bool) -> Result<(), String> {
        let mut folders = self.folders();
        let folder = folders.entry(self.folder.clone()).or_default();
        folder.insert(name.to_owned(), on);
        let text = serde_json::to_vec_pretty(&folders).map_err(|error| error.to_string())?;
        std::fs::create_dir_all(self.file.parent().unwrap_or(&self.file))
            .and_then(|()| write_private(&self.file, &text))
            .map_err(|error| format!("{} cannot be written: {error}", self.file.display()))
    }
}
