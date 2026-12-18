//! The question before a turn ends: was what changed ever tried?
//!
//! Asked once in a turn at most and only with facts, because it costs a request. It can be switched
//! off with `finish_check` in the configuration.

use protocore::contracts::types::Message;
use serde_json::Value;

use crate::prompt;
use crate::transcript::user_message;

/// Programs that only look. A command made of nothing else proves nothing about a change.
const LOOKS: [&str; 27] = [
    "ls", "cat", "head", "tail", "grep", "rg", "find", "fd", "wc", "sed", "awk", "cut", "sort",
    "uniq", "echo", "printf", "pwd", "cd", "tree", "stat", "file", "which", "diff", "git", "mkdir",
    "export", "true",
];

#[derive(Debug, Default)]
pub struct Check {
    off: bool,
    asked: bool,
    /// Files changed since something was last run with success.
    changed: Vec<String>,
    last: Option<(String, i64)>,
}

impl Check {
    pub fn new(on: bool) -> Self {
        Self {
            off: !on,
            ..Self::default()
        }
    }

    /// Take in a finished call, from what its `meta` says of it.
    pub fn observe(&mut self, input: &Value, meta: Option<&Value>) {
        let Some(meta) = meta else { return };
        for path in meta["changed_files"].as_array().into_iter().flatten() {
            let path = path.as_str().unwrap_or_default();
            if !is_prose(path) && !self.changed.iter().any(|known| known == path) {
                self.changed.push(path.to_owned());
            }
        }
        let (Some(status), Some(command)) = (meta["exit_code"].as_i64(), input["command"].as_str())
        else {
            return;
        };
        if only_looks(command) {
            return;
        }
        self.last = Some((command.to_owned(), status));
        if status == 0 {
            self.changed.clear();
        }
    }

    pub fn before_the_end(&mut self) -> Option<Message> {
        if self.off || self.asked || self.changed.is_empty() {
            return None;
        }
        self.asked = true;
        let files = self
            .changed
            .iter()
            .take(8)
            .cloned()
            .collect::<Vec<_>>()
            .join(", ");
        let more = match self.changed.len() {
            count if count > 8 => format!(" and {} more", count - 8),
            _ => String::new(),
        };
        let ran = match &self.last {
            None => "No command that could test them was run in this turn.".to_owned(),
            Some((command, status)) => {
                let command: String = command.chars().take(200).collect();
                format!("The last command run was `{command}`, with exit status {status}.")
            }
        };
        let text = format!(
            "These files were changed and nothing was run successfully since: {files}{more}. {ran} If something can show whether the change works, run it now and then give your answer. If nothing can, or you decided against it, answer in one sentence that says so; the person has already read your last message."
        );
        Some(user_message(prompt::note(&text)))
    }
}

fn is_prose(path: &str) -> bool {
    [".md", ".txt", ".rst", ".adoc"]
        .iter()
        .any(|end| path.to_lowercase().ends_with(end))
}

fn only_looks(command: &str) -> bool {
    let parts = command.split(['\n', ';', '|', '&']).map(str::trim);
    let mut programs = parts
        .filter_map(|part| part.split_whitespace().find(|word| !word.contains('=')))
        .map(|program| program.rsplit('/').next().unwrap_or(program));
    programs.all(|program| LOOKS.contains(&program))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn ran(check: &mut Check, command: &str, status: i64) {
        check.observe(
            &json!({"command": command}),
            Some(&json!({"exit_code": status})),
        );
    }

    fn edited(check: &mut Check, path: &str) {
        check.observe(&json!({}), Some(&json!({"changed_files": [path]})));
    }

    #[test]
    fn asks_once_when_a_change_was_never_tried() {
        let mut check = Check::new(true);
        edited(&mut check, "src/a.rs");
        ran(&mut check, "cd src && ls -l | head -3", 0);
        let asked = check.before_the_end().expect("a question").text();
        assert!(
            asked.contains("src/a.rs") && asked.contains("No command"),
            "{asked}"
        );
        assert!(check.before_the_end().is_none());
    }

    #[test]
    fn a_failed_run_is_not_a_check_and_a_good_one_is() {
        let mut check = Check::new(true);
        edited(&mut check, "src/a.rs");
        ran(&mut check, "cargo test", 101);
        let asked = check.before_the_end().expect("a question").text();
        assert!(
            asked.contains("`cargo test`, with exit status 101"),
            "{asked}"
        );

        let mut check = Check::new(true);
        edited(&mut check, "src/a.rs");
        ran(&mut check, "RUST_LOG=debug cargo test 2>&1 | tail -5", 0);
        assert!(check.before_the_end().is_none());
    }

    #[test]
    fn nothing_is_asked_about_prose_or_when_switched_off() {
        let mut check = Check::new(true);
        edited(&mut check, "README.md");
        assert!(check.before_the_end().is_none());
        let mut check = Check::new(false);
        edited(&mut check, "src/a.rs");
        assert!(check.before_the_end().is_none());
    }
}
