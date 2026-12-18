//! Making a server's tool one that every provider accepts: its name and its schema.

use protocore::contracts::types::records::ToolParameterSchema;
use serde_json::{Map, Value, json};
use sha2::{Digest, Sha256};

/// The longest name all providers take.
const LONGEST_NAME: usize = 64;

/// `mcp__<server>__<tool>` in the letters a provider allows. A name that is too long keeps its
/// beginning and gets a mark of the whole, so that two long ones stay two.
pub(super) fn tool_name(server: &str, tool: &str) -> String {
    let name = format!("mcp__{server}__{}", plain(tool));
    if name.len() <= LONGEST_NAME {
        return name;
    }
    // Not the standard library's hash, which may change: the same tool has the same name in the
    // next session, whose prompt may still be in a cache.
    let digest = Sha256::digest(tool);
    let mark = format!("_{:02x}{:02x}{:02x}", digest[0], digest[1], digest[2]);
    format!("{}{mark}", &name[..LONGEST_NAME - mark.len()])
}

/// `[A-Za-z0-9_-]`, everything else an underscore: a server's name as part of a tool's.
pub(super) fn plain(name: &str) -> String {
    let allowed = |it: char| it.is_ascii_alphanumeric() || it == '_' || it == '-';
    name.chars()
        .map(|it| if allowed(it) { it } else { '_' })
        .collect()
}

/// The parameters of a server's tool, or why they cannot be used.
///
/// The core's schema has properties and no definitions beside them, so a reference is replaced by
/// what it refers to, and alternatives at the top become one object whose fields are all optional
/// unless every alternative requires them.
pub(super) fn parameters(schema: &Map<String, Value>) -> Result<ToolParameterSchema, String> {
    let root = Value::Object(schema.clone());
    let mut top = match resolved(&root, &root, 0) {
        Value::Object(top) => top,
        _ => Map::new(),
    };
    top.shift_remove("$defs");
    top.shift_remove("definitions");
    for key in ["allOf", "anyOf", "oneOf"] {
        if let Some(Value::Array(parts)) = top.shift_remove(key) {
            join(&mut top, &parts, key == "allOf");
        }
    }
    let properties = top
        .get("properties")
        .and_then(Value::as_object)
        .cloned()
        .unwrap_or_default();
    let usable = |name: &&String| {
        (1..=LONGEST_NAME).contains(&name.len())
            && name
                .chars()
                .all(|it| it.is_ascii_alphanumeric() || "_.-".contains(it))
    };
    if let Some(name) = properties.keys().find(|name| !usable(name)) {
        return Err(format!(
            "has a parameter `{name}`, which providers do not accept"
        ));
    }
    let required: Vec<&str> = top
        .get("required")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .filter(|name| properties.contains_key(*name))
        .collect();
    let mut plain = json!({"type": "object", "properties": properties, "required": required});
    if let Some(Value::Bool(other)) = top.get("additionalProperties") {
        plain["additional_properties"] = json!(other);
    }
    serde_json::from_value(plain)
        .map_err(|error| format!("has a schema that cannot be read: {error}"))
}

fn join(top: &mut Map<String, Value>, parts: &[Value], all: bool) {
    let mut required: Option<Vec<Value>> = None;
    for part in parts {
        let properties = part.get("properties").and_then(Value::as_object);
        let Some(Value::Object(into)) = top
            .entry("properties")
            .or_insert_with(|| json!({}))
            .as_object_mut()
            .map(|into| Value::Object(std::mem::take(into)))
        else {
            continue;
        };
        let mut into = into;
        for (name, value) in properties.into_iter().flatten() {
            into.entry(name.clone()).or_insert_with(|| value.clone());
        }
        top.insert("properties".to_owned(), Value::Object(into));
        let own = part
            .get("required")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        required = Some(match required {
            None => own,
            Some(mut so_far) if all => {
                so_far.extend(own);
                so_far
            }
            Some(so_far) => so_far
                .into_iter()
                .filter(|name| own.contains(name))
                .collect(),
        });
    }
    let list = top.entry("required").or_insert_with(|| json!([]));
    if let Value::Array(list) = list {
        list.extend(required.unwrap_or_default());
        let mut seen = Vec::new();
        list.retain(|name| {
            !seen.contains(name) && {
                seen.push(name.clone());
                true
            }
        });
    }
}

/// How deep references are followed. A type that contains itself ends there as "anything".
const DEPTH: usize = 12;

fn resolved(value: &Value, root: &Value, depth: usize) -> Value {
    match value {
        Value::Object(fields) => {
            if let Some(Value::String(to)) = fields.get("$ref") {
                let target = to.strip_prefix('#').and_then(|path| root.pointer(path));
                let Some(target) = target.filter(|_| depth < DEPTH) else {
                    let mut rest = fields.clone();
                    rest.shift_remove("$ref");
                    return Value::Object(rest);
                };
                let mut whole = resolved(target, root, depth + 1);
                // What stands beside a reference, a description mostly, is about this use of it.
                if let Value::Object(whole) = &mut whole {
                    for (key, value) in fields.iter().filter(|(key, _)| *key != "$ref") {
                        whole.insert(key.clone(), resolved(value, root, depth + 1));
                    }
                }
                return whole;
            }
            let each = fields.iter().map(|(key, value)| match key.as_str() {
                // Read through the references to them, and large enough to matter twice.
                "$defs" | "definitions" if depth == 0 => (key.clone(), Value::Null),
                _ => (
                    key.clone(),
                    resolved(value, root, depth + usize::from(depth > 0)),
                ),
            });
            Value::Object(each.collect())
        }
        Value::Array(items) => Value::Array(
            items
                .iter()
                .map(|item| resolved(item, root, depth))
                .collect(),
        ),
        other => other.clone(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn read(schema: Value) -> Result<Value, String> {
        parameters(schema.as_object().unwrap()).map(|it| serde_json::to_value(it).unwrap())
    }

    #[test]
    fn a_long_name_is_cut_and_stays_its_own() {
        assert_eq!(tool_name("my_server", "get.it"), "mcp__my_server__get_it");
        let long = |end: &str| tool_name("server", &format!("{}{end}", "x".repeat(80)));
        assert_eq!(long("a").len(), 64);
        assert_ne!(long("a"), long("b"));
        assert_eq!(long("a"), long("a"));
    }

    #[test]
    fn references_are_put_in_their_places() {
        let schema = read(json!({
            "type": "object",
            "$defs": {"Place": {"type": "object", "properties": {"city": {"type": "string"},
                                                                  "next": {"$ref": "#/$defs/Place"}}}},
            "properties": {"from": {"$ref": "#/$defs/Place", "description": "Start"}},
            "required": ["from", "gone"],
            "additionalProperties": false,
        }))
        .unwrap();
        let from = &schema["properties"]["from"];
        assert_eq!(from["description"], "Start");
        assert_eq!(from["properties"]["city"]["type"], "string");
        assert!(!schema.to_string().contains("$ref"));
        assert_eq!(schema["required"], json!(["from"]));
        assert_eq!(schema["additional_properties"], json!(false));
    }

    #[test]
    fn alternatives_at_the_top_become_one_object() {
        let schema = read(json!({"anyOf": [
            {"properties": {"id": {"type": "string"}, "all": {"type": "string"}}, "required": ["id", "all"]},
            {"properties": {"name": {"type": "string"}, "all": {"type": "string"}}, "required": ["name", "all"]},
        ]}))
        .unwrap();
        assert_eq!(schema["properties"].as_object().unwrap().len(), 3);
        assert_eq!(schema["required"], json!(["all"]));
    }

    #[test]
    fn a_parameter_no_provider_takes_is_named() {
        let error = read(json!({"properties": {"a b": {"type": "string"}}})).unwrap_err();
        assert!(error.contains("`a b`"));
    }
}
