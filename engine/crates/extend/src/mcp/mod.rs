//! The client of the Model Context Protocol: servers, their sign-in and their tools.

mod config;
mod hub;
mod oauth;
mod schema;
mod search;
#[cfg(test)]
mod tests;
mod toolbox;
mod tools;

pub(crate) use config::expand;
pub use config::{ServerConfig, Transport};
pub use hub::{McpHub, ServerInfo, ServerState};
pub use toolbox::Toolbox;
