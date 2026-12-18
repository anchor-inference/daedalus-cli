//! The tools of the servers, as the core calls them, and the two that reach their resources.

use std::sync::Arc;

use base64::Engine as _;
use protocore::contracts::tools::ToolContext;
use protocore::contracts::types::{ToolResultImage, records};
use protocore::ports::tools::Tool;
use protocore::ports::{CallCx, PortError, PortFuture};
use records::{ToolDefinition, ToolParameterSchema, ToolResult};
use rmcp::model::{
    CallToolRequestParams, CallToolResult, ContentBlock, ReadResourceRequestParams,
    ResourceContents,
};
use serde::Deserialize;
use serde_json::{Map, Value, json};

use super::hub::{McpHub, Server, clipped};
use crate::host::{Call, Host, arguments, definition, set_aside};

/// What of a result goes into the conversation; the rest waits in a file.
const MOST_CHARACTERS: usize = 50_000;
/// As far as a server can raise that for a tool of its own.
const CEILING: usize = 500_000;
const PREVIEW: usize = 4_000;

/// A tool a server offers.
pub(super) struct Offered {
    pub own_name: String,
    pub definition: ToolDefinition,
    pub title: String,
    /// The server says it changes nothing. A hint: the client's rules decide.
    pub read_only: bool,
    pub destructive: bool,
    pub always_load: bool,
    pub most: usize,
}

impl Offered {
    pub(super) fn new(
        name: String,
        tool: rmcp::model::Tool,
        parameters: ToolParameterSchema,
    ) -> Self {
        let hints = tool.annotations.as_ref();
        let extra = |key: &str| tool.meta.as_ref().and_then(|meta| meta.get(key));
        let most = extra("anthropic/maxResultSizeChars").and_then(Value::as_u64);
        let description = clipped(tool.description.as_deref().unwrap_or_default());
        let title = tool
            .title
            .clone()
            .or(hints.and_then(|hints| hints.title.clone()));
        Self {
            title: title.unwrap_or_else(|| tool.name.to_string()),
            read_only: hints
                .and_then(|hints| hints.read_only_hint)
                .unwrap_or(false),
            destructive: hints
                .and_then(|hints| hints.destructive_hint)
                .unwrap_or(false),
            always_load: extra("anthropic/alwaysLoad")
                .and_then(Value::as_bool)
                .unwrap_or(false),
            most: most.map_or(MOST_CHARACTERS, |most| (most as usize).min(CEILING)),
            own_name: tool.name.into_owned(),
            definition: ToolDefinition::new(name, description, parameters),
        }
    }
}

/// One of them, with the way to its server. It keeps its definition for good: the one the model
/// was given at the start of the conversation is the one it goes on seeing.
pub(super) struct McpTool {
    pub hub: Arc<McpHub>,
    pub server: Arc<Server>,
    pub offered: Arc<Offered>,
    pub host: Arc<dyn Host>,
    /// It is in the model's list from the first request.
    pub listed: bool,
}

impl McpTool {
    pub(super) async fn run(&self, call: Call, input: Map<String, Value>) -> ToolResult {
        let name = &self.offered.definition.name;
        let server = &self.server.config.name;
        let title = format!("{} ({server})", self.offered.title);
        let read_only = self.offered.read_only;
        if let Err(refused) = call
            .permit(&*self.host, name, &input, read_only, title)
            .await
        {
            return *refused;
        }
        let (peer, connection) = match self.server.peer().await {
            Ok(found) => found,
            Err(why) => return call.fail(why),
        };
        let mut request = CallToolRequestParams::new(self.offered.own_name.clone());
        request.arguments = Some(input);
        let most = self.server.patience;
        // Dropping the call, here or when the turn is interrupted, tells the server to stop.
        match tokio::time::timeout(most, peer.call_tool(request)).await {
            Ok(Ok(result)) => self.result(&call, result),
            Ok(Err(error)) => {
                self.server.judge(&error, connection);
                if error.is_authorization_required() {
                    return call.fail(format!(
                        "{server} needs the person to sign in again, with /mcp."
                    ));
                }
                match error {
                    rmcp::ServiceError::McpError(error) => {
                        call.fail(format!("{server} refused the call: {}", error.message))
                    }
                    error => call.fail(format!(
                        "The connection to {server} broke during the call ({error}). It is being \
                         made again. Check whether the call took effect before you repeat it."
                    )),
                }
            }
            Err(_) => call.fail(format!(
                "{server} did not finish within {} s and was told to stop.",
                most.as_secs()
            )),
        }
    }

    fn result(&self, call: &Call, result: CallToolResult) -> ToolResult {
        let mut texts = Vec::new();
        let mut images = Vec::new();
        for block in &result.content {
            if let ContentBlock::Image(image) = block
                && let Ok(data) = base64::prelude::BASE64_STANDARD.decode(&image.data)
            {
                images.push(ToolResultImage::inline(data, &image.mime_type));
                continue;
            }
            texts.push(text_of(block));
        }
        let mut text = texts.join("\n\n");
        // Servers repeat a structured answer as text; only one that does not is worth the tokens.
        if text.trim().is_empty()
            && let Some(structured) = &result.structured_content
        {
            text = structured.to_string();
        }
        if text.is_empty() && images.is_empty() {
            text = "(no output)".to_owned();
        }
        let mut answer = call.answer(within(&self.hub, call, text, self.offered.most));
        answer.is_error = result.is_error.unwrap_or(false);
        answer.images = images;
        answer
    }
}

/// A text that is too long goes to a file, and its beginning with the file's name to the model.
fn within(hub: &McpHub, call: &Call, text: String, most: usize) -> String {
    let length = text.chars().count();
    if length <= most {
        return text;
    }
    let start = |count: usize| text.chars().take(count).collect::<String>();
    match set_aside(hub.data_dir(), call, &text) {
        Ok(path) => format!(
            "{}\n\n[Cut: {length} characters are too many for the conversation. All of it is in \
             {}: search it with Grep or read parts with Read.]",
            start(PREVIEW),
            path.display()
        ),
        Err(error) => format!(
            "{}\n\n[Cut: the first {most} of {length} characters; the rest could not be kept: \
             {error}]",
            start(most)
        ),
    }
}

/// A block as text.
pub(super) fn text_of(block: &ContentBlock) -> String {
    match block {
        ContentBlock::Text(text) => text.text.clone(),
        ContentBlock::Image(image) => format!("[image: {}]", image.mime_type),
        ContentBlock::Audio(audio) => format!("[audio: {}, not played]", audio.mime_type),
        ContentBlock::Resource(resource) => contents(&resource.resource),
        ContentBlock::ResourceLink(link) => match &link.description {
            Some(about) => format!("[resource {} ({}): {about}]", link.uri, link.name),
            None => format!("[resource {} ({})]", link.uri, link.name),
        },
        _ => "[content of an unknown kind]".to_owned(),
    }
}

fn contents(resource: &ResourceContents) -> String {
    match resource {
        ResourceContents::TextResourceContents { text, .. } => text.clone(),
        ResourceContents::BlobResourceContents {
            uri,
            mime_type,
            blob,
            ..
        } => format!(
            "[{uri}: {}, about {} bytes, not text]",
            mime_type.as_deref().unwrap_or("binary data"),
            blob.len() / 4 * 3
        ),
        _ => "[a resource of an unknown kind]".to_owned(),
    }
}

impl Tool for McpTool {
    fn name(&self, _: &CallCx) -> Result<String, PortError> {
        Ok(self.offered.definition.name.clone())
    }

    fn definition(&self, _: &CallCx) -> Result<ToolDefinition, PortError> {
        Ok(self.offered.definition.clone())
    }

    fn untrusted(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn search_hint(&self) -> &str {
        &self.server.config.name
    }

    fn always_load(&self) -> bool {
        self.listed
    }

    fn tool_group(&self, _: &CallCx) -> Result<Option<String>, PortError> {
        Ok(Some(self.server.key.clone()))
    }

    fn is_concurrent_safe(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(self.offered.read_only)
    }

    fn is_destructive(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(self.offered.destructive)
    }

    fn should_defer(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn invoke<'a>(
        &'a self,
        _: &CallCx,
        context: ToolContext,
        arguments: Map<String, Value>,
    ) -> PortFuture<'a, ToolResult> {
        protocore::ports::native(async move { Ok(self.run(Call::of(&context), arguments).await) })
    }
}

pub(super) const LIST_RESOURCES: &str = "ListMcpResourcesTool";
pub(super) const READ_RESOURCE: &str = "ReadMcpResourceTool";

/// The two that reach resources, named as in Claude Code.
pub(super) struct ResourceTool {
    pub hub: Arc<McpHub>,
    pub host: Arc<dyn Host>,
    pub reads: bool,
}

#[derive(Deserialize)]
struct Where {
    #[serde(default)]
    server: Option<String>,
    #[serde(default)]
    uri: Option<String>,
}

impl ResourceTool {
    fn own_name(&self) -> &'static str {
        if self.reads {
            READ_RESOURCE
        } else {
            LIST_RESOURCES
        }
    }

    pub(super) async fn run(&self, call: Call, input: Map<String, Value>) -> ToolResult {
        let asked: Where = match arguments(&input) {
            Ok(asked) => asked,
            Err(why) => return call.fail(why),
        };
        let title = match (&asked.uri, &asked.server) {
            (Some(uri), Some(server)) => format!("Read {uri} from {server}"),
            _ => "List the resources of the MCP servers".to_owned(),
        };
        if let Err(refused) = call
            .permit(&*self.host, self.own_name(), &input, true, title)
            .await
        {
            return *refused;
        }
        let chosen: Vec<&Arc<Server>> = self
            .hub
            .servers()
            .iter()
            .filter(|it| {
                asked
                    .server
                    .as_ref()
                    .is_none_or(|name| *name == it.config.name)
            })
            .filter(|it| asked.server.is_some() || it.offer().resources)
            .collect();
        if chosen.is_empty() {
            return call.fail("There is no such MCP server.");
        }
        match (self.reads, asked.uri) {
            (true, Some(uri)) => self.read(&call, chosen[0], uri).await,
            (true, None) => call.fail("Give the `uri` of the resource."),
            (false, _) => {
                let mut lines = Vec::new();
                for server in chosen {
                    let name = &server.config.name;
                    let listed = async {
                        let (peer, _) = server.peer().await?;
                        peer.list_all_resources()
                            .await
                            .map_err(|error| error.to_string())
                    };
                    match listed.await {
                        Ok(found) => lines.extend(found.iter().map(|it| {
                            let about = it.description.as_deref().unwrap_or(&it.name);
                            format!("- {name}: {} — {}", it.uri, clipped(about))
                        })),
                        Err(why) => lines.push(format!("- {name}: not listed: {why}")),
                    }
                }
                if lines.is_empty() {
                    lines.push("There are no resources.".to_owned());
                }
                call.answer(within(&self.hub, &call, lines.join("\n"), MOST_CHARACTERS))
            }
        }
    }

    async fn read(&self, call: &Call, server: &Arc<Server>, uri: String) -> ToolResult {
        let (peer, connection) = match server.peer().await {
            Ok(found) => found,
            Err(why) => return call.fail(why),
        };
        match peer
            .read_resource(ReadResourceRequestParams::new(uri))
            .await
        {
            Ok(read) => {
                let text = read
                    .contents
                    .iter()
                    .map(contents)
                    .collect::<Vec<_>>()
                    .join("\n\n");
                call.answer(within(&self.hub, call, text, MOST_CHARACTERS))
            }
            Err(error) => {
                server.judge(&error, connection);
                call.fail(format!("{} refused: {error}", server.config.name))
            }
        }
    }
}

impl Tool for ResourceTool {
    fn name(&self, _: &CallCx) -> Result<String, PortError> {
        Ok(self.own_name().to_owned())
    }

    fn definition(&self, _: &CallCx) -> Result<ToolDefinition, PortError> {
        let server = json!({"type": "string", "description": "The name of the MCP server"});
        Ok(match self.reads {
            true => definition(
                self.own_name(),
                "Reads a resource of an MCP server: a document or a record it keeps.",
                json!({"type": "object", "required": ["server", "uri"], "properties": {
                    "server": server,
                    "uri": {"type": "string", "description": "The address from the list"},
                }}),
            ),
            false => definition(
                self.own_name(),
                "Lists the resources the MCP servers offer, of one server or of all.",
                json!({"type": "object", "properties": {"server": server}}),
            ),
        })
    }

    fn untrusted(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn tool_group(&self, _: &CallCx) -> Result<Option<String>, PortError> {
        Ok(Some("mcp_resources".to_owned()))
    }

    fn is_concurrent_safe(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn should_defer(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(true)
    }

    fn invoke<'a>(
        &'a self,
        _: &CallCx,
        context: ToolContext,
        arguments: Map<String, Value>,
    ) -> PortFuture<'a, ToolResult> {
        protocore::ports::native(async move { Ok(self.run(Call::of(&context), arguments).await) })
    }
}
