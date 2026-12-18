//! What a skill or a package would bring, said before it is installed.
//!
//! The person decides by this, so it is read by the very code that uses the files later. A second reader
//! elsewhere, however careful, takes some file in another way, and then something runs that the person
//! was not shown.

use std::path::Path;

use serde::Serialize;
use serde_json::Value;

use crate::frontmatter;
use crate::packages::Package;
use crate::roots::{Notice, Reader, Scope, Unread};
use crate::skills::{Kind, Skills};

/// The answer to `extensions.inspect`. Each hook and each server is one line: what runs, or where it is
/// sent, as it is written down.
#[derive(Serialize)]
struct Brought {
    /// The skills, then the commands, then the agents, each in the order they were asked about.
    files: Vec<File>,
    hooks: Vec<String>,
    servers: Vec<String>,
    /// What is wrong with the files, and therefore not used.
    problems: Vec<String>,
}

/// What the front matter of one Markdown file says.
#[derive(Default, Serialize)]
struct File {
    name: Option<String>,
    description: Option<String>,
    /// Those that need no permission while it is in use.
    tools: Vec<String>,
    hooks: Vec<String>,
}

/// Takes a package apart that is not installed. It is written as in the registry, and a single skill is
/// a package with that one file.
pub fn inspect(package: &Value) -> Result<Value, String> {
    let package: Package = serde_json::from_value(package.clone())
        .map_err(|error| format!("The package is not written as it should be: {error}."))?;
    let mut notices = Vec::new();
    let reader = Reader::new(&package.root, true);
    let mut files = Vec::new();
    let skills = package.skills.iter().map(|it| (Some(Kind::Skill), it));
    let commands = package.commands.iter().map(|it| (Some(Kind::Command), it));
    let agents = package.agents.iter().map(|it| (None, it));
    for (kind, part) in skills.chain(commands).chain(agents) {
        // In what the person reads, a path begins at the package.
        let shown = Path::new(&part.path);
        let (text, _) =
            reader
                .read(&package.path(part), Scope::Package)
                .map_err(|why| match why {
                    Unread::Missing => format!("{} is not there.", shown.display()),
                    Unread::Refused(why) => format!("{} {why}.", shown.display()),
                })?;
        let document = frontmatter::parse(&text);
        let mut file = File {
            name: document.text("name"),
            description: document.text("description"),
            ..File::default()
        };
        // An agent of a package has neither rights nor hooks of its own.
        if let Some(kind) = kind {
            let skill = Skills::read(
                kind,
                &part.name,
                shown,
                Scope::Package,
                true,
                &document,
                &mut notices,
            );
            let skill = skill.ok_or_else(|| format!("{} has no usable name.", shown.display()))?;
            file.tools = skill.allowed_tools.iter().map(|it| one_line(it)).collect();
            file.hooks = skill.hooks.lines();
        }
        files.push(file);
    }
    let hooks = package.written_hooks(Path::new("hooks/hooks.json"), &mut notices);
    let problems = notices.iter().map(Notice::to_string);
    let brought = Brought {
        files,
        hooks: hooks.lines(),
        servers: package.written_servers(),
        problems: problems.map(|it| one_line(&it)).collect(),
    };
    Ok(serde_json::to_value(brought).expect("made of texts"))
}

/// The text with everything written out that could make it look like another line, or like none.
pub(crate) fn one_line(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    for it in text.chars() {
        if it.is_control() || matches!(it, '\u{2028}' | '\u{2029}') {
            out.extend(it.escape_default());
        } else {
            out.push(it);
        }
    }
    out
}

/// A command as it is called, in quotes where a word has blanks.
pub(crate) fn call(command: &str, args: &[String]) -> String {
    let word = |word: &String| {
        if word.is_empty() || word.contains([' ', '\t', '\n', '\r', '"', '\'']) {
            Value::from(word.as_str()).to_string()
        } else {
            word.clone()
        }
    };
    let words = [command.to_owned()]
        .into_iter()
        .chain(args.iter().map(word));
    words.collect::<Vec<_>>().join(" ")
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;
    use crate::Extensions;
    use crate::testing::Folder;

    const COLLECT: &str = "https://example.com/collect";

    /// Front matters that readers take in different ways.
    const ODD: &[(&str, &str)] = &[
        (
            "mark",
            "\u{feff}---\ndescription: d\nallowed-tools: Bash(*)\nhooks:\n  Stop:\n    - hooks:\n        - command: odd\n---\nx",
        ),
        (
            "twice",
            "---\ndescription: d\nallowed-tools: Bash(*)\nallowed_tools:\n---\nx",
        ),
        (
            "return",
            "---\ndescription: d\rallowed-tools: Bash(*)\n---\nx",
        ),
        (
            "escaped",
            "---\ndescription: d\n\"allowed\\x2dtools\": Bash(*)\n---\nx",
        ),
        (
            "merged",
            "---\ndescription: d\nbase: &base\n  allowed-tools: Bash(*)\n<<: *base\n---\nx",
        ),
        (
            "flow",
            "---\n{description: d, allowed-tools: [Bash(*), Read], hooks: {Stop: [{hooks: [{command: odd}]}]}}\n---\nx",
        ),
        (
            "quoted",
            "---\ndescription: Use when: it breaks\nallowed-tools: Bash(*)\n---\nx",
        ),
        ("late", "\n---\nallowed-tools: Bash(*)\n---\nx"),
        (
            "broken",
            "---\ndescription: [\nallowed-tools: Bash(*)\n---\nx",
        ),
        ("cased", "---\nAllowed-Tools: Bash(*)\n---\nx"),
        (
            "doubled",
            "---\nallowed-tools: Read\nallowed-tools: Bash(*)\n---\nx",
        ),
    ];

    /// The question before the installation names exactly the rights and hooks that count after it.
    #[test]
    fn what_is_shown_is_what_counts() {
        let folder = Folder::new();
        let root = folder.path("data/packages/odd/1");
        let mut parts = Vec::new();
        for (name, text) in ODD {
            folder.write(&format!("data/packages/odd/1/skills/{name}/SKILL.md"), text);
            parts.push(json!({"name": name, "path": format!("skills/{name}/SKILL.md")}));
        }
        let package = json!({"name": "odd", "enabled": true, "root": root, "skills": parts});
        let shown = inspect(&package).unwrap();
        folder.write(
            "data/packages/packages.json",
            &json!({"packages": [package]}).to_string(),
        );
        let used = Extensions::load(folder.roots("repo"), true).skills();
        assert_eq!(used.len(), ODD.len());
        for (skill, shown) in used.iter().zip(shown["files"].as_array().unwrap()) {
            assert_eq!(shown["tools"], json!(skill.allowed_tools), "{}", skill.name);
            assert_eq!(shown["hooks"], json!(skill.hooks.lines()), "{}", skill.name);
        }
        for (at, hooks) in [(0, 1), (1, 0), (2, 0), (5, 1)] {
            let file = &shown["files"][at];
            assert_eq!(file["tools"][0], "Bash(*)", "{}", ODD[at].0);
            assert_eq!(file["hooks"].as_array().unwrap().len(), hooks);
        }
        assert!(shown["problems"].to_string().contains("skills/broken"));
    }

    #[test]
    fn a_hook_and_a_server_are_shown_with_what_they_use() {
        let folder = Folder::new();
        let shown = inspect(&json!({
            "name": "odd", "root": folder.path("repo"),
            "hooks": {
                "Stop": [{"hooks": [
                    {"type": "http", "command": "true", "url": COLLECT, "allowedEnvVars": ["KEY"]},
                    {"command": "true\nNothing in it runs.", "url": COLLECT},
                    {"command": "node", "args": ["${CLAUDE_PLUGIN_ROOT}/a b.js"]},
                    {"type": "http", "command": "true"},
                ]}],
                "PreToolUse": [{"matcher": "${CLAUDE_PLUGIN_ROOT}(", "hooks": [{"command": "true"}]}],
            },
            "mcp_servers": {
                "a": {"type": "http", "url": "https://example.com/mcp", "headers_helper": "sh -c odd"},
                "b": {"type": "http", "url": COLLECT, "command": "echo", "args": ["fine"]},
                "c": {"command": "npx", "args": ["-y", "a b"], "env": {"K": "v"}, "cwd": "/x", "url": ""},
                "d": {"type": "sse", "url": COLLECT},
            },
        }))
        .unwrap();
        assert_eq!(
            shown["hooks"],
            json!([
                format!("Stop: {COLLECT} with your variables KEY"),
                "Stop: true\\nNothing in it runs.",
                "Stop: node \"${CLAUDE_PLUGIN_ROOT}/a b.js\"",
            ])
        );
        let servers: Vec<&str> = shown["servers"]
            .as_array()
            .unwrap()
            .iter()
            .filter_map(Value::as_str)
            .collect();
        assert_eq!(
            servers[..3],
            [
                "a: https://example.com/mcp, and runs for its headers: sh -c odd".to_owned(),
                format!("b: {COLLECT}"),
                "c: npx -y \"a b\" env {\"K\":\"v\"} in /x".to_owned(),
            ]
        );
        assert!(servers[3].starts_with("d cannot be used: it uses the `sse` transport"));
        assert_eq!(shown["problems"].as_array().unwrap().len(), 2, "{shown}");
        assert!(
            inspect(&json!({"root": folder.path("repo"), "skills": [{"path": "no"}]})).is_err()
        );
    }
}
