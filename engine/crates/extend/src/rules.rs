//! The condition of a hook, written as a permission rule: `Bash(git *)`, `Edit(src/**)`.
//!
//! It decides only whether a hook is started, and where it cannot tell it starts it. What a tool is
//! allowed to do is decided by the client, never by this.

use std::path::Path;

use serde_json::{Map, Value};

use crate::roots::{relative, tidy};

/// Whether `rule` speaks of this call.
pub(crate) fn matches(rule: &str, tool: &str, input: &Map<String, Value>, project: &Path) -> bool {
    let rule = rule.trim();
    let (name, wanted) = match rule.split_once('(') {
        Some((name, rest)) => (name.trim(), rest.strip_suffix(')').unwrap_or(rest).trim()),
        None => (rule, ""),
    };
    let edits = ["Edit", "Write", "MultiEdit", "NotebookEdit"];
    let named = name == tool
        || same_tool(name, tool)
        || (name == "Edit" && edits.contains(&tool))
        || (name.contains('*') && wild(name, tool));
    if !named || wanted.is_empty() || wanted == "*" {
        return named;
    }
    let text = |key: &str| input.get(key).and_then(Value::as_str);
    match tool {
        "Bash" | "PowerShell" => text("command").is_none_or(|command| any_command(wanted, command)),
        "WebFetch" => match (wanted.strip_prefix("domain:"), text("url")) {
            (Some(domain), Some(url)) => host(url).is_some_and(|host| wild(domain, &host)),
            _ => true,
        },
        "Skill" => text("skill").is_none_or(|skill| wild(wanted, skill)),
        "Agent" | "Task" => text("subagent_type").is_none_or(|agent| wild(wanted, agent)),
        _ => match ["file_path", "notebook_path", "path"]
            .iter()
            .find_map(|key| text(key))
        {
            Some(path) => path_matches(wanted, path, project),
            None => true,
        },
    }
}

/// The tool that starts a subagent has had two names in Claude Code, and hooks are written for both.
pub(crate) fn same_tool(one: &str, other: &str) -> bool {
    let subagent = ["Task", "Agent"];
    one == other || (subagent.contains(&one) && subagent.contains(&other))
}

/// The name hooks and lists of tools know a tool by. A check and a program that is kept running are
/// commands like any other: what was written to look at commands, or to keep an agent from running
/// them, has to see them too.
pub(crate) fn known_as(tool: &str) -> &str {
    match tool {
        "Verify" | "Service" => "Bash",
        _ => tool,
    }
}

fn host(url: &str) -> Option<String> {
    Some(
        reqwest::Url::parse(url)
            .ok()?
            .host_str()?
            .trim_end_matches('.')
            .to_lowercase(),
    )
}

fn path_matches(pattern: &str, path: &str, project: &Path) -> bool {
    let path = tidy(&project.join(path));
    let (pattern, path) = match pattern.strip_prefix("//") {
        Some(absolute) => (absolute, relative(&path, Path::new("/"))),
        None => (
            pattern.trim_start_matches("./").trim_start_matches('/'),
            relative(&path, project),
        ),
    };
    let Some(path) = path else {
        return pattern.starts_with("~/");
    };
    let pattern = if pattern.contains('/') {
        pattern.to_owned()
    } else {
        format!("**/{pattern}")
    };
    match globset::GlobBuilder::new(&pattern)
        .literal_separator(true)
        .build()
    {
        Ok(glob) => glob.compile_matcher().is_match(&path),
        Err(_) => true,
    }
}

/// Whether any of the commands a shell line is made of fits the pattern.
fn any_command(pattern: &str, line: &str) -> bool {
    let pattern = match pattern.strip_suffix(":*") {
        Some(start) => format!("{start} *"),
        None => pattern.to_owned(),
    };
    // What a substitution or a variable turns into is not known here. A pattern of one word is
    // still compared with the commands inside; a longer one starts the hook to be safe.
    let one_word = pattern.trim_end_matches(" *").split_whitespace().count() == 1;
    if !one_word && line.contains(['$', '`']) {
        return true;
    }
    let mut commands = Vec::new();
    split(line, &mut commands);
    commands.iter().any(|command| {
        let command = without_assignments(command);
        wild(&pattern, command)
            || pattern
                .strip_suffix(" *")
                .is_some_and(|bare| !bare.contains('*') && bare == command)
    })
}

/// Cuts a line at its operators, its substitutions included, quotes respected.
fn split(line: &str, commands: &mut Vec<String>) {
    let mut current = String::new();
    let mut quote = None;
    let mut letters = line.chars().peekable();
    while let Some(letter) = letters.next() {
        match (quote, letter) {
            (Some('\''), _) | (Some('"'), '"') => {
                if Some(letter) == quote {
                    quote = None;
                }
                current.push(letter);
            }
            (_, '\\') => {
                current.push(letter);
                current.extend(letters.next());
            }
            (None, '\'' | '"') => {
                quote = Some(letter);
                current.push(letter);
            }
            // Inside double quotes a substitution still runs.
            (_, '`') => commands.push(std::mem::take(&mut current)),
            (_, '$') if letters.peek() == Some(&'(') => {
                letters.next();
                commands.push(std::mem::take(&mut current));
            }
            (None, ';' | '|' | '&' | '\n' | '(' | ')') | (Some('"'), ')') => {
                commands.push(std::mem::take(&mut current));
            }
            _ => current.push(letter),
        }
    }
    commands.push(current);
    commands.retain(|command| !command.trim().is_empty());
}

fn without_assignments(command: &str) -> &str {
    let mut rest = command.trim();
    while let Some((word, after)) = rest.split_once(char::is_whitespace) {
        let assigned = word.split_once('=').is_some_and(|(name, _)| {
            !name.is_empty() && name.chars().all(|it| it.is_alphanumeric() || it == '_')
        });
        if !assigned {
            break;
        }
        rest = after.trim_start();
    }
    rest
}

/// `*` stands for anything, spaces and slashes included; everything else for itself.
pub(crate) fn wild(pattern: &str, text: &str) -> bool {
    let mut parts = pattern.split('*');
    let first = parts.next().unwrap_or_default();
    let Some(mut rest) = text.strip_prefix(first) else {
        return false;
    };
    let mut parts: Vec<&str> = parts.collect();
    let Some(last) = parts.pop() else {
        return rest.is_empty();
    };
    for part in parts {
        match rest.find(part) {
            Some(at) => rest = &rest[at + part.len()..],
            None => return false,
        }
    }
    rest.ends_with(last)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn bash(rule: &str, command: &str) -> bool {
        let input = json!({ "command": command });
        matches(rule, "Bash", input.as_object().unwrap(), Path::new("/repo"))
    }

    #[test]
    fn each_command_of_a_line_is_compared() {
        assert!(bash("Bash(git *)", "FOO=bar git push"));
        assert!(bash("Bash(git *)", "npm test && git push"));
        assert!(bash("Bash(git:*)", "git"));
        assert!(bash("Bash(rm *)", "echo $(rm -rf x)"));
        assert!(bash("Bash(rm *)", "echo \"$(rm -rf x)\""));
        assert!(!bash("Bash(rm *)", "echo $(date)"));
        assert!(!bash("Bash(rm *)", "echo 'a; rm b'"));
        assert!(bash("Bash(git push *)", "echo $(date)"));
        assert!(!bash("Bash(git push *)", "git status"));
    }

    #[test]
    fn a_path_is_compared_from_the_project() {
        let edit = |rule: &str, tool: &str, path: &str| {
            let input = json!({ "file_path": path });
            matches(rule, tool, input.as_object().unwrap(), Path::new("/repo"))
        };
        assert!(edit("Edit(*.ts)", "Write", "/repo/src/a.ts"));
        assert!(edit("Edit(src/**)", "Edit", "/repo/src/deep/a.ts"));
        assert!(!edit("Edit(src/**)", "Edit", "/repo/lib/src/a.ts"));
        assert!(!edit("Edit(src/**)", "Read", "/repo/src/a.ts"));
        assert!(edit("Read(//etc/*)", "Read", "/etc/hosts"));
    }

    #[test]
    fn a_domain_is_compared_with_the_host() {
        let fetch = |rule: &str| {
            let input = json!({ "url": "https://Docs.Example.com/x" });
            matches(
                rule,
                "WebFetch",
                input.as_object().unwrap(),
                Path::new("/repo"),
            )
        };
        assert!(fetch("WebFetch(domain:*.example.com)"));
        assert!(!fetch("WebFetch(domain:example.com)"));
        assert!(fetch("WebFetch"));
    }
}
