//! The client's hands: each call is a `tool.call` request, answered in its own time.

use std::time::Duration;

use async_trait::async_trait;
use base64::Engine as _;
use protocore::contracts::types::{ToolDefinition, ToolResultImage};
use serde_json::{Value, json};

use super::{Call, Hand, Outcome, definition};
use crate::lender::rights;
use crate::models::{self, Model};
use crate::protocol::{Problem, Reason, ToolSpec};
use crate::tuning;

pub struct ClientTool {
    spec: ToolSpec,
    definition: ToolDefinition,
}

impl ClientTool {
    pub fn new(spec: ToolSpec) -> Result<Self, Problem> {
        let definition = definition(&spec.name, &spec.description, &spec.input_schema)?;
        Ok(Self { spec, definition })
    }
}

#[async_trait]
impl Hand for ClientTool {
    fn definition(&self) -> &ToolDefinition {
        &self.definition
    }
    fn parallel(&self) -> bool {
        self.spec.parallel
    }
    fn read_only(&self) -> bool {
        self.spec.read_only
    }
    fn ceiling(&self) -> usize {
        tuning::CLIENT_RESULT_CHARS
    }
    fn fits(&self, model: &Model) -> bool {
        let family = models::family(&model.id);
        let families = self.spec.families.as_ref();
        families.is_none_or(|families| families.iter().any(|name| name == family))
    }
    fn touches_files(&self) -> bool {
        true
    }

    async fn call(&self, call: Call) -> Outcome {
        let mut params = json!({
            "session_id": call.agent.session.id,
            "call_id": call.id,
            "name": self.spec.name,
            "input": call.input,
        });
        if let Some(parent) = call.agent.stage.parent() {
            params["parent"] = json!(parent);
        }
        rights(&mut params, &call.agent, call.hook, &call.granted);
        if let Some(asked) = &call.asked {
            params["asked"] = json!(asked);
        }
        // Dropping this request, by the timeout or by an interruption, cancels it in the client.
        let asked = call.agent.session.engine.peer.request("tool.call", params);
        let answer = match self.spec.timeout_ms {
            None => asked.await,
            Some(limit) => match tokio::time::timeout(Duration::from_millis(limit), asked).await {
                Ok(answer) => answer,
                Err(_) => {
                    let text = format!(
                        "{} took longer than {limit} ms and was stopped",
                        self.spec.name
                    );
                    return Outcome::error(text);
                }
            },
        };
        match answer {
            Ok(result) => read(&result),
            Err(problem) if problem.reason == Reason::Cancelled => {
                Outcome::error(crate::transcript::INTERRUPTED)
            }
            Err(problem) => Outcome::error(problem.message),
        }
    }
}

fn read(result: &Value) -> Outcome {
    let mut texts = Vec::new();
    let mut images = Vec::new();
    for part in result["content"].as_array().into_iter().flatten() {
        if let Some(text) = part["text"].as_str() {
            texts.push(text);
        } else if let (Some(mime), Some(data)) = (part["mime"].as_str(), part["data_b64"].as_str())
        {
            images.push(image(mime, data));
        }
    }
    Outcome {
        text: texts.join("\n"),
        is_error: result["is_error"].as_bool().unwrap_or(false),
        meta: result.get("meta").filter(|meta| !meta.is_null()).cloned(),
        images: images.into_iter().flatten().collect(),
    }
}

/// An image as the messages carry it: its bytes in its address.
fn image(mime: &str, data: &str) -> Option<ToolResultImage> {
    let valid = base64::engine::general_purpose::STANDARD
        .decode(data)
        .is_ok();
    (valid && mime.starts_with("image/"))
        .then(|| ToolResultImage::stored(format!("data:{mime};base64,{data}"), mime))
}
