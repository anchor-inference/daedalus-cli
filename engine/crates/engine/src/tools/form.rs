//! Arguments that are wrong in form only.
//!
//! A refusal would cost a whole request to have the same thing said again, so what can be read in one
//! way is read that way. What the schema does not decide stays as it was sent.

use serde_json::{Map, Value};

/// Put `arguments` right by the schema's `properties`; true when something was changed.
pub fn correct(properties: &Map<String, Value>, arguments: &mut Map<String, Value>) -> bool {
    let mut changed = false;
    for (name, schema) in properties {
        if let Some(value) = arguments.get_mut(name) {
            changed |= fit(schema, value);
        }
    }
    changed
}

fn fit(schema: &Value, value: &mut Value) -> bool {
    let Some(wanted) = schema.get("type").and_then(Value::as_str) else {
        return false;
    };
    let mut changed = match read_as(wanted, value) {
        Some(read) => {
            *value = read;
            true
        }
        None => false,
    };
    match value {
        Value::Object(fields) => {
            if let Some(Value::Object(properties)) = schema.get("properties") {
                changed |= correct(properties, fields);
            }
        }
        Value::Array(items) => {
            if let Some(schema) = schema.get("items") {
                for item in items {
                    changed |= fit(schema, item);
                }
            }
        }
        _ => {}
    }
    changed
}

/// The reading of `value` as `wanted`, when it is not one already and there is one.
fn read_as(wanted: &str, value: &Value) -> Option<Value> {
    match (wanted, value) {
        ("integer", Value::String(text)) => text.trim().parse::<i64>().ok().map(Value::from),
        ("integer", Value::Number(number)) if !number.is_i64() && !number.is_u64() => {
            let number = number
                .as_f64()
                .filter(|n| n.fract() == 0.0 && n.abs() < 9e15)?;
            Some(Value::from(number as i64))
        }
        ("number", Value::String(text)) => {
            let number: f64 = text.trim().parse().ok()?;
            serde_json::Number::from_f64(number).map(Value::Number)
        }
        ("boolean", Value::String(text)) => match text.trim().to_lowercase().as_str() {
            "true" => Some(Value::Bool(true)),
            "false" => Some(Value::Bool(false)),
            _ => None,
        },
        ("string", Value::Number(_) | Value::Bool(_)) => Some(Value::String(value.to_string())),
        ("object", Value::String(text)) => serde_json::from_str(text).ok().filter(Value::is_object),
        ("array", Value::String(text)) => {
            let list = serde_json::from_str(text).ok().filter(Value::is_array);
            list.or_else(|| Some(Value::Array(vec![value.clone()])))
        }
        ("array", Value::Object(_) | Value::Number(_) | Value::Bool(_)) => {
            Some(Value::Array(vec![value.clone()]))
        }
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn corrected(schema: Value, arguments: Value) -> (Value, bool) {
        let (Value::Object(schema), Value::Object(mut arguments)) = (schema, arguments) else {
            unreachable!()
        };
        let changed = correct(&schema, &mut arguments);
        (Value::Object(arguments), changed)
    }

    #[test]
    fn what_can_be_read_in_one_way_is_read_that_way() {
        let schema = json!({
            "limit": {"type": "integer"},
            "all": {"type": "boolean"},
            "edits": {"type": "array", "items": {
                "type": "object", "properties": {"line": {"type": "integer"}}}},
            "paths": {"type": "array", "items": {"type": "string"}},
            "command": {"type": "string"},
        });
        let sent = json!({
            "limit": "20", "all": "True", "edits": "[{\"line\": \"3\"}]", "paths": "a.rs",
            "command": 5,
        });
        let meant = json!({
            "limit": 20, "all": true, "edits": [{"line": 3}], "paths": ["a.rs"], "command": "5",
        });
        assert_eq!(corrected(schema, sent), (meant, true));
    }

    #[test]
    fn what_is_right_or_unclear_stays() {
        let schema = json!({
            "command": {"type": "string"}, "limit": {"type": "integer"},
            "either": {"type": ["string", "integer"]},
        });
        // A string that holds JSON is still the string that was asked for.
        let sent = json!({"command": "{\"a\": 1}", "limit": "many", "either": "3", "more": "x"});
        assert_eq!(corrected(schema, sent.clone()), (sent, false));
    }
}
