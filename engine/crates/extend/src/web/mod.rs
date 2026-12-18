//! The web tools: one page read, one search.

use std::error::Error;

use serde::Deserialize;

mod fetch;
mod search;

pub(crate) use fetch::WebFetch;
pub(crate) use search::{Engine, WebSearch};

/// `web` in the configuration.
#[derive(Clone, Default, Deserialize)]
#[serde(default)]
pub struct WebConfig {
    pub search: Option<SearchConfig>,
    /// Hosts inside the person's own network that may be read: `["wiki.internal"]`.
    #[serde(alias = "allowHosts")]
    pub allow_hosts: Vec<String>,
}

#[derive(Clone, Default, Deserialize)]
#[serde(default)]
pub struct SearchConfig {
    /// `brave`, `tavily`, `exa`, `serper` or `searxng`; the first with a key when left out.
    pub engine: Option<String>,
    /// The key itself, or `${NAME}` of a variable that holds it.
    pub key: Option<String>,
    /// Where SearXNG answers, or another address for one of the others.
    pub url: Option<String>,
}

impl WebConfig {
    pub(crate) fn apply(&mut self, over: Self) {
        self.search = over.search.or(self.search.take());
        for host in over.allow_hosts {
            if !self.allow_hosts.contains(&host) {
                self.allow_hosts.push(host);
            }
        }
    }
}

/// The innermost cause of a failed request. The outer layers only say that a request failed.
pub(crate) fn reason(error: &reqwest::Error) -> String {
    if error.is_timeout() {
        return "no answer in time".to_owned();
    }
    let mut cause: &dyn Error = error;
    while let Some(next) = cause.source() {
        cause = next;
    }
    cause.to_string()
}

/// What the tools call themselves to the sites they read.
pub(crate) const USER_AGENT: &str = concat!("dae/", env!("CARGO_PKG_VERSION"));
