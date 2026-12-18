//! Which tools the model has, and which of them are in its list from the first request.

use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use protocore::ports::tools::Tool;

use super::hub::{McpHub, Server};
use super::search::ToolSearch;
use super::tools::{LIST_RESOURCES, McpTool, Offered, READ_RESOURCE, ResourceTool};
use crate::held;
use crate::host::Host;

/// More than this many tools in the list, and a model begins to choose badly among them.
const MOST_LISTED: usize = 40;

/// The tools of the extensions at any moment of a session.
///
/// A provider keeps the beginning of a request, and the tools are the very beginning: one that is
/// added to the list later has the whole conversation paid for again. So the list is settled once,
/// by [`Toolbox::begin`], and holds still. A tool in it answers `always_load` with true and stays
/// even if its server goes. Every other is found with `ToolSearch` and called by its name through
/// the engine's `CallTool`.
pub struct Toolbox {
    hub: Arc<McpHub>,
    host: Arc<dyn Host>,
    own: Vec<Arc<dyn Tool>>,
    resources: [Arc<dyn Tool>; 2],
    settled: Arc<Mutex<Settled>>,
}

#[derive(Default)]
pub(super) struct Settled {
    listed: Vec<Arc<McpTool>>,
    /// Kept, so that the same tool is the same object for as long as it is offered.
    others: HashMap<String, Arc<McpTool>>,
    /// Servers whose instructions were handed out, with the text.
    told: HashMap<String, String>,
}

impl Settled {
    /// Whether the tool is in the model's list.
    pub(super) fn lists(&self, name: &str) -> bool {
        self.listed
            .iter()
            .any(|it| it.offered.definition.name == name)
    }
}

impl Toolbox {
    pub(crate) fn new(
        hub: Arc<McpHub>,
        host: Arc<dyn Host>,
        mut own: Vec<Arc<dyn Tool>>,
    ) -> Arc<Self> {
        let settled = Arc::<Mutex<Settled>>::default();
        if !hub.servers().is_empty() {
            own.push(Arc::new(ToolSearch {
                hub: hub.clone(),
                settled: settled.clone(),
            }));
        }
        let resource = |reads: bool| -> Arc<dyn Tool> {
            Arc::new(ResourceTool {
                hub: hub.clone(),
                host: host.clone(),
                reads,
            })
        };
        let resources = [resource(false), resource(true)];
        Arc::new(Self {
            hub,
            host,
            own,
            resources,
            settled,
        })
    }

    /// Settles the list from the servers that are connected now. Called when a conversation begins
    /// and never again in it, except where its beginning is new anyway. Returns at once: a server
    /// that is still starting is not waited for.
    ///
    /// When the schemas would take more than a tenth of `context_window`, or there are more than
    /// 40 tools, none is listed but those marked `always_load`.
    pub fn begin(&self, context_window: u64) {
        let now = self.offered();
        let tokens: u64 = now.iter().map(|(_, tool)| weight(tool)).sum();
        let all = tokens <= context_window / 10 && now.len() <= MOST_LISTED;
        let listed = now
            .into_iter()
            .filter(|(server, tool)| all || server.config.always_load || tool.always_load)
            .map(|(server, offered)| Arc::new(self.tool(server, offered, true)));
        let listed = listed.collect();
        *held(&self.settled) = Settled {
            listed,
            ..Settled::default()
        };
    }

    /// Every tool there is now. Those with `always_load` are the settled list, in an order that
    /// does not change; the others come and go.
    pub fn tools(&self) -> Vec<Arc<dyn Tool>> {
        let mut tools = self.own.clone();
        tools.extend(
            self.of_servers()
                .into_iter()
                .map(|tool| tool as Arc<dyn Tool>),
        );
        if self
            .hub
            .servers()
            .iter()
            .any(|server| server.offer().resources)
        {
            tools.extend(self.resources.iter().cloned());
        }
        tools
    }

    /// The tool of this name, in the list or not: what `CallTool` is to call.
    pub fn find(&self, name: &str) -> Option<Arc<dyn Tool>> {
        let mut tools = self.of_servers().into_iter();
        let found = tools.find(|tool| tool.offered.definition.name == name);
        found.map(|tool| tool as Arc<dyn Tool>).or_else(|| {
            let at = [LIST_RESOURCES, READ_RESOURCE]
                .iter()
                .position(|it| *it == name)?;
            Some(self.resources[at].clone())
        })
    }

    /// The settled list and then the others.
    pub(super) fn of_servers(&self) -> Vec<Arc<McpTool>> {
        let offered = self.offered();
        let mut settled = held(&self.settled);
        let mut tools = settled.listed.clone();
        let mut others = HashMap::new();
        for (server, offered) in offered {
            let name = offered.definition.name.clone();
            if settled.lists(&name) {
                continue;
            }
            let kept = settled.others.remove(&name);
            let tool = match kept.filter(|kept| Arc::ptr_eq(&kept.offered, &offered)) {
                Some(kept) => kept,
                None => Arc::new(self.tool(server, offered, false)),
            };
            tools.push(tool.clone());
            others.insert(name, tool);
        }
        settled.others = others;
        tools
    }

    /// What servers say about how to use them, each once, for the next message. Never for the
    /// system prompt, because a server may connect at any time.
    pub fn take_instructions(&self) -> Option<String> {
        let mut settled = held(&self.settled);
        let mut parts = Vec::new();
        for server in self.hub.servers() {
            let Some(text) = server.offer().instructions else {
                continue;
            };
            if settled.told.get(&server.key) != Some(&text) {
                parts.push(format!(
                    "How to use the tools of {} (mcp__{}__*), in the words of that server:\n{text}",
                    server.config.name, server.key
                ));
                settled.told.insert(server.key.clone(), text);
            }
        }
        (!parts.is_empty()).then(|| parts.join("\n\n"))
    }

    /// The tools and what was said are gone from the conversation: after a compaction the
    /// instructions are handed out again.
    pub fn forget_instructions(&self) {
        held(&self.settled).told.clear();
    }

    #[cfg(test)]
    pub(super) fn search(&self) -> ToolSearch {
        ToolSearch {
            hub: self.hub.clone(),
            settled: self.settled.clone(),
        }
    }

    fn offered(&self) -> Vec<(Arc<Server>, Arc<Offered>)> {
        let of = |server: &Arc<Server>| {
            let tools = server.offer().tools;
            tools
                .into_iter()
                .map(|tool| (server.clone(), tool))
                .collect::<Vec<_>>()
        };
        self.hub.servers().iter().flat_map(of).collect()
    }

    fn tool(&self, server: Arc<Server>, offered: Arc<Offered>, listed: bool) -> McpTool {
        McpTool {
            hub: self.hub.clone(),
            server,
            offered,
            host: self.host.clone(),
            listed,
        }
    }
}

/// Roughly how many tokens a definition takes: four characters of JSON to one.
fn weight(tool: &Offered) -> u64 {
    serde_json::to_string(&tool.definition).map_or(0, |text| text.len() as u64 / 4)
}
