//! An answer a program reads: JSON that fits a schema the caller gave.

use jsonschema::Validator;
use serde_json::Value;

use crate::protocol::Problem;

pub struct Shape {
    validator: Validator,
    schema: Value,
}

impl Shape {
    /// A schema that refers to another one by its address is refused: nothing is fetched for it.
    pub fn new(schema: &Value) -> Result<Self, Problem> {
        let validator = jsonschema::validator_for(schema).map_err(|error| {
            Problem::invalid(format!(
                "the schema of the answer is not a JSON schema: {error}"
            ))
        })?;
        Ok(Self {
            validator,
            schema: schema.clone(),
        })
    }

    /// What the model is told of it, once.
    pub fn told(&self) -> String {
        format!(
            "A program reads your final answer. When the work is done, that answer must be one JSON value that fits this JSON schema, with no word before or after it:\n{}",
            self.schema
        )
    }

    /// The value in `answer`, or what is wrong with it in words the model can act on.
    pub fn read(&self, answer: &str) -> Result<Value, String> {
        let value: Value = serde_json::from_str(bare(answer))
            .map_err(|error| format!("it is not one JSON value ({error})"))?;
        let wrong: Vec<String> = self
            .validator
            .iter_errors(&value)
            .take(10)
            .map(|error| match error.instance_path().to_string() {
                path if path.is_empty() => error.to_string(),
                path => format!("at {path}: {error}"),
            })
            .collect();
        if wrong.is_empty() {
            Ok(value)
        } else {
            Err(wrong.join("\n"))
        }
    }
}

/// The answer without the code fence that many models put around JSON whatever they are told.
fn bare(answer: &str) -> &str {
    let answer = answer.trim();
    let inside = answer
        .strip_prefix("```")
        .and_then(|rest| rest.strip_suffix("```"))
        .and_then(|rest| rest.split_once('\n'));
    inside.map_or(answer, |(_, body)| body.trim())
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn an_answer_is_read_with_or_without_its_fence() {
        let shape = Shape::new(&json!({"type": "object", "required": ["n"],
            "properties": {"n": {"type": "integer"}}}))
        .unwrap();
        for answer in [
            "{\"n\": 1}",
            "```json\n{\"n\": 1}\n```",
            "\n```\n{\"n\": 1}```\n",
        ] {
            assert_eq!(shape.read(answer), Ok(json!({"n": 1})), "{answer}");
        }
        assert!(shape.read("Here it is: {\"n\": 1}").is_err());
        assert!(
            shape
                .read("{\"n\": \"one\"}")
                .unwrap_err()
                .contains("at /n")
        );
        assert!(Shape::new(&json!({"type": "nothing"})).is_err());
        assert!(Shape::new(&json!({"$ref": "https://example.com/schema.json"})).is_err());
    }
}
