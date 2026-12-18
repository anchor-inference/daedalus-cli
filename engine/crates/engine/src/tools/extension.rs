//! A tool of an extension, which is a tool of the core.

use std::sync::Arc;

use async_trait::async_trait;
use base64::Engine as _;
use protocore::contracts::types::{ToolDefinition, ToolResultImage};
use protocore::ports::tools::Tool;
use protocore::ports::{CallCx, PortError};

use dae_extend::SKILL_METADATA_KEY;

use super::{Call, Hand, Outcome};
use crate::models::Model;

pub struct ExtensionTool {
    tool: Arc<dyn Tool>,
    definition: ToolDefinition,
    parallel: bool,
    read_only: bool,
    /// Offered only to a model whose provider searches the web.
    searches: bool,
}

impl ExtensionTool {
    /// `searches` says that `WebSearch` has no service of its own.
    pub fn new(tool: Arc<dyn Tool>, cx: &CallCx, searches: bool) -> Result<Self, PortError> {
        Ok(Self {
            searches: searches && tool.name(cx)? == "WebSearch",
            definition: tool.definition(cx)?,
            parallel: tool.is_concurrent_safe(cx)?,
            read_only: !tool.is_destructive(cx)? && tool.is_concurrent_safe(cx)?,
            tool,
        })
    }
}

#[async_trait]
impl Hand for ExtensionTool {
    fn definition(&self) -> &ToolDefinition {
        &self.definition
    }
    fn parallel(&self) -> bool {
        self.parallel
    }
    fn read_only(&self) -> bool {
        self.read_only
    }

    fn fits(&self, model: &Model) -> bool {
        !self.searches || model.search
    }

    async fn call(&self, call: Call) -> Outcome {
        // The tool knows its call by the id alone, and asks for permission with that.
        let session = Arc::clone(&call.agent.session);
        let _held = session.lender.hold(&call);
        let outcome = match self.tool.invoke(&call.cx, call.context, call.input).await {
            Ok(result) => {
                if let Some(skill) = result.metadata.get(SKILL_METADATA_KEY) {
                    call.agent.bring(skill);
                }
                Outcome {
                    text: result.model_content().to_owned(),
                    is_error: result.is_error,
                    meta: result.ui_payload.map(serde_json::Value::Object),
                    images: result.images.into_iter().filter_map(address).collect(),
                }
            }
            Err(error) => Outcome::error(error.raised().message()),
        };
        match session.clean((outcome.text, outcome.meta)).await {
            Ok((text, meta)) => Outcome {
                text,
                meta,
                ..outcome
            },
            Err(problem) => {
                Outcome::error(format!("The result cannot be shown: {}", problem.message))
            }
        }
    }
}

/// The image with its bytes in its address: there is no store to look one up in later.
fn address(image: ToolResultImage) -> Option<ToolResultImage> {
    let Some(data) = &image.data else {
        return image.blob_ref.is_some().then_some(image);
    };
    let data = base64::engine::general_purpose::STANDARD.encode(data);
    let address = format!("data:{};base64,{data}", image.mime_type);
    Some(ToolResultImage::stored(address, image.mime_type))
}
