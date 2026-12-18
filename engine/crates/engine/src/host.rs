//! The core's ports that this engine has no use for, answered with nothing.
//!
//! The session file is written by the engine itself (`journal.rs`), hooks and skills are
//! `dae-extend`'s, and images travel inside messages as `data:` addresses, so no blob is ever stored.

use std::sync::Arc;

use protocore::contracts::hooks::{HookResult, HookSpec};
use protocore::contracts::llm::{LLMRequest, LLMResponse};
use protocore::contracts::skills::{SkillBundle, SkillFileRef, SkillIndexEntry, SkillUpsertInput};
use protocore::contracts::types::{BlobMetadata, SkillManifest};
use protocore::ports::contract::{Event, HookEvent};
use protocore::ports::drive::{DriveId, EventStream, NativeDrive, PortStream};
use protocore::ports::hooks::HookManager;
use protocore::ports::llm::{LlmProvider, ProviderStream};
use protocore::ports::stores::{BlobStore, SkillStore};
use protocore::ports::tools::ToolRegistry as Registry;
use protocore::ports::{CallCx, PortError, PortFuture, Ports, ready};
use protocore::runtime::query_engine::{QueryEngine, QueryEngineConfig};
use protocore::runtime::tool_registry::{LexiconChoice, ToolRegistry};
use serde_json::{Map, Value};

pub fn error(message: impl Into<Arc<str>>) -> PortError {
    PortError::exception(["builtins.RuntimeError", "builtins.Exception"], message)
}

fn absent<'a, T: Send + 'a>() -> PortFuture<'a, T> {
    ready(Err(error("this engine keeps none")))
}

/// The ports of one engine of the core: the given model and tools, and nothing else.
pub fn ports(llm: Arc<dyn LlmProvider>, tools: Arc<dyn Registry>) -> Ports {
    let mut ports = Ports::new(
        llm,
        tools,
        Arc::new(NoEvents),
        Arc::new(NoHooks),
        Arc::new(NoSkills),
        Arc::new(NoBlobs),
    );
    // The core's own shell policies would refuse behind the client's guard, which is the one the
    // person sees and configures.
    ports.tool_safety_policies_default = false;
    ports
}

/// A call context outside any turn.
pub fn outside() -> CallCx {
    let tools = Arc::new(ToolRegistry::new(LexiconChoice::Off, None));
    let ports = ports(Arc::new(Nobody), tools);
    let config = QueryEngineConfig::new("outside", "local", "outside", "outside");
    let engine = QueryEngine::new(config, ports).expect("a valid configuration");
    let (scope, _events) = NativeDrive::open();
    engine.call_cx(scope, DriveId::next())
}

/// No model at all, where the core wants one and none is asked.
struct Nobody;

impl LlmProvider for Nobody {
    fn stream_with_tools<'a>(
        &'a self,
        _: &CallCx,
        _: LLMRequest,
    ) -> PortFuture<'a, ProviderStream> {
        absent()
    }
    fn complete_structured<'a>(
        &'a self,
        _: &CallCx,
        _: LLMRequest,
        _: Map<String, Value>,
    ) -> PortFuture<'a, LLMResponse> {
        absent()
    }
    fn complete_text<'a>(&'a self, _: &CallCx, _: LLMRequest) -> PortFuture<'a, LLMResponse> {
        absent()
    }
    fn count_tokens(&self, _: &CallCx, _: &str, _: Option<&str>) -> Result<i64, PortError> {
        Err(error("there is no model here"))
    }
}

/// The core's event log. The engine reads the drive's own events and keeps its own file.
struct NoEvents;

impl EventStream for NoEvents {
    fn emit<'a>(&'a self, _: &CallCx, _: Event) -> PortFuture<'a, ()> {
        ready(Ok(()))
    }
    fn subscribe(
        &self,
        _: &CallCx,
        _: &str,
        _: &str,
        _: Option<&str>,
    ) -> Result<Box<dyn PortStream<Event>>, PortError> {
        Err(error("this engine keeps no event log"))
    }
    fn trim<'a>(&'a self, _: &CallCx, _: &str, _: &str, _: i64) -> PortFuture<'a, ()> {
        ready(Ok(()))
    }
}

/// The hooks of the person run where a tool is dispatched (`tools/dispatch.rs`), under the tool's own
/// name and with the answer of the client's guard.
struct NoHooks;

impl HookManager for NoHooks {
    fn invoke<'a>(
        &'a self,
        _: &CallCx,
        _: HookEvent,
        _: Map<String, Value>,
        _: &str,
    ) -> PortFuture<'a, HookResult> {
        ready(Ok(HookResult::default()))
    }
    fn register<'a>(&'a self, _: &CallCx, _: HookSpec) -> PortFuture<'a, ()> {
        ready(Ok(()))
    }
    fn unregister<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, ()> {
        ready(Ok(()))
    }
    fn list<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: Option<HookEvent>,
    ) -> PortFuture<'a, Vec<HookSpec>> {
        ready(Ok(Vec::new()))
    }
}

struct NoBlobs;

impl BlobStore for NoBlobs {
    fn put<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: Vec<u8>,
        _: &str,
        _: Option<Map<String, Value>>,
    ) -> PortFuture<'a, BlobMetadata> {
        absent()
    }
    fn get<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, Vec<u8>> {
        absent()
    }
    fn get_stream(
        &self,
        _: &CallCx,
        _: &str,
        _: &str,
    ) -> Result<Box<dyn PortStream<Vec<u8>>>, PortError> {
        Err(error("this engine keeps no blobs"))
    }
    fn head<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, BlobMetadata> {
        absent()
    }
    fn exists<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, bool> {
        ready(Ok(false))
    }
    fn delete<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, bool> {
        ready(Ok(false))
    }
    fn list_prefix<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: &str,
        _: i64,
    ) -> PortFuture<'a, Vec<BlobMetadata>> {
        ready(Ok(Vec::new()))
    }
}

struct NoSkills;

impl SkillStore for NoSkills {
    fn list<'a>(&'a self, _: &CallCx, _: &str) -> PortFuture<'a, Vec<SkillIndexEntry>> {
        ready(Ok(Vec::new()))
    }
    fn load<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, SkillBundle> {
        absent()
    }
    fn upsert<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: SkillManifest,
        _: String,
    ) -> PortFuture<'a, ()> {
        absent()
    }
    fn create<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: SkillUpsertInput,
    ) -> PortFuture<'a, SkillIndexEntry> {
        absent()
    }
    fn update<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: &str,
        _: SkillUpsertInput,
    ) -> PortFuture<'a, SkillIndexEntry> {
        absent()
    }
    fn delete<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, ()> {
        absent()
    }
    fn set_enabled<'a>(&'a self, _: &CallCx, _: &str, _: &str, _: bool) -> PortFuture<'a, ()> {
        absent()
    }
    fn list_subset<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: Vec<String>,
    ) -> PortFuture<'a, Vec<SkillIndexEntry>> {
        ready(Ok(Vec::new()))
    }
    fn list_enabled_subset<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: Vec<String>,
    ) -> PortFuture<'a, Vec<SkillIndexEntry>> {
        ready(Ok(Vec::new()))
    }
    fn list_files<'a>(&'a self, _: &CallCx, _: &str, _: &str) -> PortFuture<'a, Vec<SkillFileRef>> {
        ready(Ok(Vec::new()))
    }
    fn load_file<'a>(
        &'a self,
        _: &CallCx,
        _: &str,
        _: &str,
        _: &str,
    ) -> PortFuture<'a, Option<Vec<u8>>> {
        ready(Ok(None))
    }
}
