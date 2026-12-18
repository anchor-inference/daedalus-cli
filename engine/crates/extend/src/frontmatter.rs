//! The YAML block at the head of a Markdown file: a rule's, a skill's, a command's, an agent's.

use serde_json::{Map, Value};

/// A Markdown file taken apart.
#[derive(Clone, Debug, Default, PartialEq)]
pub(crate) struct Document {
    pub fields: Map<String, Value>,
    pub body: String,
    /// Why the block could not be read. The file still counts, as one without a block: a typo in a
    /// field must not make the instructions below it disappear.
    pub problem: Option<String>,
}

/// Takes a file apart. A block only counts when `---` is the very first line.
pub(crate) fn parse(text: &str) -> Document {
    let Some((block, body)) = split(text) else {
        return Document {
            body: text.to_owned(),
            ..Document::default()
        };
    };
    let (fields, problem) = match read(block) {
        Ok(fields) => (fields, None),
        // `description: Use when: something breaks` is not YAML, and it is how people write it.
        Err(error) => match read(&quoted(block)) {
            Ok(fields) => (fields, None),
            Err(_) => (Map::new(), Some(error)),
        },
    };
    Document {
        fields,
        body: body.to_owned(),
        problem,
    }
}

fn split(text: &str) -> Option<(&str, &str)> {
    let (first, rest) = text.split_once('\n')?;
    if first.trim_end() != "---" {
        return None;
    }
    let mut at = 0;
    for line in rest.split_inclusive('\n') {
        if line.trim_end() == "---" {
            return Some((&rest[..at], &rest[at + line.len()..]));
        }
        at += line.len();
    }
    None
}

fn read(block: &str) -> Result<Map<String, Value>, String> {
    if block
        .lines()
        .all(|line| line.trim().is_empty() || line.trim_start().starts_with('#'))
    {
        return Ok(Map::new());
    }
    match serde_saphyr::from_str::<Value>(block) {
        Ok(Value::Object(fields)) => Ok(fields),
        Ok(_) => Err("the block is not a list of fields".to_owned()),
        Err(error) => {
            let text = error.to_string();
            Err(text.lines().next().unwrap_or("not YAML").to_owned())
        }
    }
}

/// The block with every plain one-line value put in quotes.
fn quoted(block: &str) -> String {
    let mut out = String::with_capacity(block.len() + 16);
    for line in block.lines() {
        let plain = line.split_once(": ").filter(|(name, value)| {
            let value = value.trim();
            !name.is_empty()
                && name
                    .chars()
                    .all(|it| it.is_alphanumeric() || it == '-' || it == '_')
                && !value.is_empty()
                && !value.starts_with(['"', '\'', '[', '{', '|', '>', '&', '*', '!'])
        });
        match plain {
            Some((name, value)) => {
                out.push_str(name);
                out.push_str(": '");
                out.push_str(&value.trim().replace('\'', "''"));
                out.push('\'');
            }
            None => out.push_str(line),
        }
        out.push('\n');
    }
    out
}

/// What the fields are read with. Every reader is forgiving in the ways people write them, and a
/// value of the wrong kind is the same as none.
impl Document {
    pub(crate) fn field(&self, name: &str) -> Option<&Value> {
        self.fields.get(name).filter(|value| !value.is_null())
    }

    pub(crate) fn text(&self, name: &str) -> Option<String> {
        let text = match self.field(name)? {
            Value::String(text) => text.trim().to_owned(),
            Value::Number(number) => number.to_string(),
            Value::Bool(value) => value.to_string(),
            _ => return None,
        };
        (!text.is_empty()).then_some(text)
    }

    pub(crate) fn flag(&self, name: &str) -> Option<bool> {
        match self.field(name)? {
            Value::Bool(value) => Some(*value),
            Value::Number(number) => Some(number.as_i64() != Some(0)),
            Value::String(text) => match text.trim().to_ascii_lowercase().as_str() {
                "true" | "yes" | "on" | "1" => Some(true),
                "false" | "no" | "off" | "0" => Some(false),
                _ => None,
            },
            _ => None,
        }
    }

    pub(crate) fn number(&self, name: &str) -> Option<u64> {
        match self.field(name)? {
            Value::Number(number) => number.as_u64(),
            Value::String(text) => text.trim().parse().ok(),
            _ => None,
        }
    }

    /// A list, or one string that `cut` divides.
    pub(crate) fn list(&self, name: &str, cut: fn(&str) -> Vec<String>) -> Option<Vec<String>> {
        match self.field(name)? {
            Value::Array(items) => Some(
                items
                    .iter()
                    .filter_map(Value::as_str)
                    .map(|item| item.trim().to_owned())
                    .filter(|item| !item.is_empty())
                    .collect(),
            ),
            Value::String(text) => Some(cut(text)),
            _ => None,
        }
    }
}

/// Divides at commas, and at spaces, that are not inside brackets or braces:
/// `Read, Bash(git add *), Bash(git commit *)` is three tools, `src/*.{ts,tsx}` one pattern.
pub(crate) fn tools(text: &str) -> Vec<String> {
    divide(text, |it| it == ',' || it.is_whitespace())
}

/// Divides at commas alone.
pub(crate) fn commas(text: &str) -> Vec<String> {
    divide(text, |it| it == ',')
}

fn divide(text: &str, at: fn(char) -> bool) -> Vec<String> {
    let mut depth = 0usize;
    let mut items = vec![String::new()];
    for letter in text.chars() {
        match letter {
            '(' | '{' => depth += 1,
            ')' | '}' => depth = depth.saturating_sub(1),
            _ => {}
        }
        if depth == 0 && at(letter) {
            items.push(String::new());
        } else if let Some(item) = items.last_mut() {
            item.push(letter);
        }
    }
    items
        .into_iter()
        .map(|item| item.trim().to_owned())
        .filter(|item| !item.is_empty())
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_block_is_read_and_the_rest_is_the_body() {
        let document = parse(
            "---\nname: deploy\nallowed-tools: Read, Bash(git add *)\nuser-invocable: no\n---\nBody\n",
        );
        assert_eq!(document.text("name").as_deref(), Some("deploy"));
        assert_eq!(
            document.list("allowed-tools", tools).unwrap(),
            vec!["Read".to_owned(), "Bash(git add *)".to_owned()]
        );
        assert_eq!(document.flag("user-invocable"), Some(false));
        assert_eq!(document.body, "Body\n");
    }

    #[test]
    fn a_colon_in_a_plain_value_is_what_people_write() {
        let document = parse("---\ndescription: Use when: it's broken\nlist: [a, b]\n---\nBody");
        assert_eq!(
            document.text("description").as_deref(),
            Some("Use when: it's broken")
        );
        assert_eq!(document.list("list", commas).unwrap(), vec!["a", "b"]);
        assert_eq!(document.problem, None);
    }

    #[test]
    fn a_block_that_is_not_yaml_costs_the_fields_and_not_the_body() {
        let document = parse("---\nname: [unclosed\n---\nBody");
        assert!(document.fields.is_empty());
        assert!(document.problem.is_some());
        assert_eq!(document.body, "Body");
    }

    #[test]
    fn a_rule_is_not_a_block() {
        assert_eq!(parse("Text\n---\nmore").body, "Text\n---\nmore");
        assert_eq!(parse("---\nnever closed").body, "---\nnever closed");
    }

    #[test]
    fn braces_keep_a_pattern_whole() {
        assert_eq!(
            commas("src/*.{ts,tsx}, *.md"),
            vec!["src/*.{ts,tsx}", "*.md"]
        );
    }
}
