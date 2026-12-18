//! The part of `config.json` the engine itself reads. The file belongs to the person: unknown keys
//! are other programs' business, and a file that cannot be read is told, not guessed at.

use std::collections::BTreeMap;
use std::path::Path;

use serde::Deserialize;

use crate::models::ProviderSettings;
use crate::protocol::Problem;

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Config {
    /// `<provider>/<model>`.
    pub model: Option<String>,
    /// For titles, and for the subagents that ask for it.
    pub small_model: Option<String>,
    pub effort: Option<String>,
    pub providers: BTreeMap<String, ProviderSettings>,
    /// Ask once, before a turn ends, for a check of files changed and not tried since.
    pub finish_check: Option<bool>,
}

impl Config {
    pub fn read(dir: &Path) -> Result<Self, Problem> {
        let path = dir.join("config.json");
        let text = match std::fs::read_to_string(&path) {
            Ok(text) => text,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
                return Ok(Self::default());
            }
            Err(error) => return Err(Problem::invalid(format!("{}: {error}", path.display()))),
        };
        serde_json::from_str(&text)
            .map_err(|error| Problem::invalid(format!("{}: {error}", path.display())))
    }
}
