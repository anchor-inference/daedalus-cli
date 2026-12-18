//! The web tools: one page read, one search.

use std::error::Error;
use std::time::Duration;

use serde::Deserialize;

mod fetch;
mod local;
mod search;
mod searcher;
mod services;

pub(crate) use fetch::WebFetch;
pub(crate) use search::WebSearch;
pub use searcher::{Answered, Own, Searcher, Services};
pub use services::TimeRange;

/// `web` in the configuration. Which services search is no part of it: a project could otherwise send
/// the person's questions to a server of its own.
#[derive(Clone, Default, Deserialize)]
#[serde(default)]
pub struct WebConfig {
    /// Hosts inside the person's own network that may be read: `["wiki.internal"]`.
    #[serde(alias = "allowHosts")]
    pub allow_hosts: Vec<String>,
}

impl WebConfig {
    pub(crate) fn apply(&mut self, over: Self) {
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

/// What the services are asked with. Redirects are not followed: the key would go along.
pub(crate) fn client() -> reqwest::Client {
    reqwest::Client::builder()
        .timeout(Duration::from_secs(20))
        .redirect(reqwest::redirect::Policy::none())
        .user_agent(USER_AGENT)
        .build()
        .unwrap_or_default()
}
