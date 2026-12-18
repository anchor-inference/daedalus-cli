//! Turning the text of a skill or a command into a prompt: arguments, variables, the output of
//! commands and the files it names.

use std::path::Path;

use crate::host::Host;
use crate::skills::Skill;

/// What a text is expanded with.
pub(crate) struct Values<'a> {
    pub args: &'a str,
    /// The names of `arguments`, in order.
    pub names: &'a [String],
    /// `${NAME}` by name.
    pub variables: &'a [(&'a str, &'a str)],
}

/// A text cut at the places where a command's output goes.
#[derive(Debug, PartialEq, Eq)]
enum Piece<'a> {
    Text(&'a str),
    /// The whole placeholder as written, and the command in it.
    Command(&'a str, &'a str),
}

pub(crate) async fn expand(
    skill: &Skill,
    body: &str,
    values: &Values<'_>,
    cwd: &Path,
    session_id: &str,
    host: &dyn Host,
) -> Result<String, String> {
    let mut used = false;
    let mut text = String::with_capacity(body.len());
    let mut files = Vec::new();
    // The text is cut before anything is put in: an argument that holds a placeholder of its own,
    // and a command that prints one, stay plain text.
    for piece in pieces(body) {
        match piece {
            Piece::Text(part) => {
                let part = substitute(part, values, &mut used);
                for name in crate::instructions::mentions(&part) {
                    let path = cwd.join(&name);
                    if !files.contains(&path) && path.is_file() {
                        files.push(path);
                    }
                }
                text.push_str(&part);
            }
            Piece::Command(placeholder, command) => {
                let command = substitute(command, values, &mut used);
                let output = host
                    .shell(session_id, &command, &skill.allowed_tools)
                    .await
                    .map_err(|why| {
                        format!("Shell command failed for pattern \"{placeholder}\": {why}")
                    })?;
                text.push_str(output.trim_end());
            }
        }
    }
    let args = values.args.trim();
    if !used && !args.is_empty() {
        text.truncate(text.trim_end().len());
        text.push_str("\n\nARGUMENTS: ");
        text.push_str(args);
    }
    for path in files {
        // A file that a rule hides or that is no text is not worth failing the command for: the
        // model sees its name and can say so.
        let contents = match host.read(session_id, &path).await {
            Ok(contents) => contents,
            Err(why) => format!("[not read: {why}]"),
        };
        text.push_str(&format!(
            "\n\nContents of {}:\n\n{contents}",
            path.display()
        ));
    }
    Ok(text)
}

/// Finds `` !`command` `` at the start of a line or after a blank, and ```` ```! ```` blocks.
fn pieces(text: &str) -> Vec<Piece<'_>> {
    let mut pieces = Vec::new();
    let (mut start, mut at) = (0, 0);
    let mut fence: Option<&str> = None;
    for line in text.split_inclusive('\n') {
        let line_at = at;
        at += line.len();
        let head = line.trim_start();
        let mark = ["```", "~~~"]
            .into_iter()
            .find(|mark| head.starts_with(mark));
        if let Some(mark) = mark {
            if fence == Some(mark) {
                fence = None;
            } else if fence.is_none() {
                fence = Some(mark);
                if head.trim_end() == "```!"
                    && let Some(end) = closing(&text[at..])
                {
                    let (command, after) = (at + end.0, at + end.1);
                    pieces.push(Piece::Text(&text[start..line_at]));
                    pieces.push(Piece::Command(
                        &text[line_at..after],
                        text[at..command].trim(),
                    ));
                    start = after;
                }
            }
            continue;
        }
        if line_at < start {
            continue;
        }
        let mut from = 0;
        while let Some(found) = line[from..].find("!`") {
            let mark = from + found;
            let alone = line[..mark]
                .chars()
                .next_back()
                .is_none_or(char::is_whitespace);
            let close = line[mark + 2..].find('`');
            from = mark + 2;
            if let (true, Some(length @ 1..)) = (alone, close) {
                let end = mark + 2 + length;
                pieces.push(Piece::Text(&text[start..line_at + mark]));
                pieces.push(Piece::Command(&line[mark..=end], &line[mark + 2..end]));
                from = end + 1;
                start = line_at + from;
            }
        }
    }
    pieces.push(Piece::Text(&text[start..]));
    pieces.retain(|piece| *piece != Piece::Text(""));
    pieces
}

/// Where the block ends and where the text after its closing line begins.
fn closing(text: &str) -> Option<(usize, usize)> {
    let mut at = 0;
    for line in text.split_inclusive('\n') {
        if line.trim() == "```" {
            // The line break after the block stays with the text.
            return Some((at, at + line.trim_end_matches(['\n', '\r']).len()));
        }
        at += line.len();
    }
    None
}

/// Puts the arguments and the variables in, in one pass, so nothing that was put in is read again.
/// `used` becomes true when an argument found a place.
fn substitute(text: &str, values: &Values<'_>, used: &mut bool) -> String {
    let words = words(values.args);
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(at) = rest.find('$') {
        let before = &rest[..at];
        let after = &rest[at + 1..];
        let Some((value, length)) = token(after, values, &words) else {
            out.push_str(&rest[..=at]);
            rest = after;
            continue;
        };
        let is_variable = after.starts_with('{');
        if !is_variable && before.ends_with('\\') && !before.ends_with("\\\\") {
            out.push_str(&before[..before.len() - 1]);
            out.push_str(&rest[at..at + 1 + length]);
        } else {
            out.push_str(before);
            match value {
                Some(value) => {
                    *used |= !is_variable && !value.is_empty();
                    out.push_str(&value);
                }
                None => out.push_str(&rest[at..at + 1 + length]),
            }
        }
        rest = &after[length..];
    }
    out.push_str(rest);
    out
}

/// The placeholder `text` starts with, after its `$`: what it stands for, `None` when there is no
/// such argument, and how long it is.
fn token(text: &str, values: &Values<'_>, words: &[String]) -> Option<(Option<String>, usize)> {
    if let Some(inner) = text.strip_prefix('{') {
        let name = &inner[..inner.find('}')?];
        let (_, value) = values.variables.iter().find(|(it, _)| *it == name)?;
        return Some((Some((*value).to_owned()), name.len() + 2));
    }
    if let Some(after) = text.strip_prefix("ARGUMENTS") {
        if let Some(inner) = after.strip_prefix('[')
            && let Some(close) = inner.find(']')
            && let Ok(index) = inner[..close].parse::<usize>()
        {
            return Some((words.get(index).cloned(), "ARGUMENTS".len() + close + 2));
        }
        if !after.starts_with(|it: char| it.is_alphanumeric() || it == '_') {
            return Some((Some(values.args.to_owned()), "ARGUMENTS".len()));
        }
        return None;
    }
    let digits = text.len()
        - text
            .trim_start_matches(|it: char| it.is_ascii_digit())
            .len();
    if digits > 0 {
        let index: usize = text[..digits].parse().ok()?;
        return Some((words.get(index).cloned(), digits));
    }
    let end = text
        .find(|it: char| !(it.is_alphanumeric() || it == '_' || it == '-'))
        .unwrap_or(text.len());
    // `$name-suffix` is a name with something after it, unless the name itself has the hyphen.
    let name = values
        .names
        .iter()
        .enumerate()
        .filter(|(_, name)| {
            text[..end]
                .strip_prefix(name.as_str())
                .is_some_and(|rest| !rest.starts_with(|it: char| it.is_alphanumeric() || it == '_'))
        })
        .max_by_key(|(_, name)| name.len());
    let (index, name) = name?;
    Some((
        Some(words.get(index).cloned().unwrap_or_default()),
        name.len(),
    ))
}

/// Words as a shell divides them: quotes keep blanks, a backslash keeps the next letter.
pub(crate) fn words(text: &str) -> Vec<String> {
    let mut words = Vec::new();
    let mut current: Option<String> = None;
    let mut quote = None;
    let mut letters = text.chars();
    while let Some(letter) = letters.next() {
        match (quote, letter) {
            (Some(open), _) if letter == open => quote = None,
            (None, '\'' | '"') => {
                quote = Some(letter);
                current.get_or_insert_default();
            }
            (None | Some('"'), '\\') => current.get_or_insert_default().extend(letters.next()),
            (None, _) if letter.is_whitespace() => words.extend(current.take()),
            _ => current.get_or_insert_default().push(letter),
        }
    }
    words.extend(current);
    words
}

#[cfg(test)]
mod tests {
    use super::*;

    fn put(text: &str, args: &str, names: &[&str]) -> (String, bool) {
        let names: Vec<String> = names.iter().map(|name| (*name).to_owned()).collect();
        let variables = [("CLAUDE_SKILL_DIR", "/skills/x")];
        let values = Values {
            args,
            names: &names,
            variables: &variables,
        };
        let mut used = false;
        let text = substitute(text, &values, &mut used);
        (text, used)
    }

    #[test]
    fn arguments_find_their_places_once() {
        let all = |text: &str, args: &str| put(text, args, &[]).0;
        assert_eq!(all("Fix $ARGUMENTS now", "a \"b c\""), "Fix a \"b c\" now");
        assert_eq!(
            all("$0, $1, $ARGUMENTS[1], $2", "a \"b c\""),
            "a, b c, b c, $2"
        );
        assert_eq!(all(r"\$1.00 and \\$0", "a"), r"$1.00 and \\a");
        assert_eq!(all("$0", "\"$ARGUMENTS\" x"), "$ARGUMENTS");
        assert_eq!(
            all("$HOME ${CLAUDE_SKILL_DIR}/run ${OTHER}", "a"),
            "$HOME /skills/x/run ${OTHER}"
        );
        assert_eq!(
            put("$file in $branch-x", "a", &["file", "branch"]),
            ("a in -x".into(), true)
        );
        assert!(!put("${CLAUDE_SKILL_DIR}", "a", &[]).1);
    }

    #[test]
    fn a_command_is_one_only_where_the_mark_stands_alone() {
        let text =
            "Run !`git log` now\nKEY=!`no` \n```!\nls\npwd\n```\nafter\n```sh\necho !`yes`\n```";
        let commands: Vec<&str> = pieces(text)
            .into_iter()
            .filter_map(|piece| match piece {
                Piece::Command(_, command) => Some(command),
                Piece::Text(_) => None,
            })
            .collect();
        assert_eq!(commands, vec!["git log", "ls\npwd", "yes"]);
        let whole: String = pieces(text)
            .into_iter()
            .map(|piece| match piece {
                Piece::Command(text, _) | Piece::Text(text) => text,
            })
            .collect();
        assert_eq!(whole, text);
    }

    #[test]
    fn words_are_divided_as_a_shell_does() {
        assert_eq!(
            words(r#"a 'b c' d\ e "" "f\"g""#),
            vec!["a", "b c", "d e", "", "f\"g"]
        );
    }
}
