//! Model providers: the wires, the catalogue and the prices.
//!
//! [`Catalogue`] knows the providers and their models and opens one; what it opens is protocore's
//! `LlmProvider`, with the provider's own turns of its API, the cache breakpoints and the retries
//! behind it.

mod anthropic;
mod catalogue;
mod chat;
mod live;
mod price;
mod problem;
mod responses;
mod retry;
mod search;
mod wire;

pub use anthropic::{ENVIRONMENT, NO_PAUSES};
pub use catalogue::{Catalogue, Environment, Group, Model, Opened, ProviderInfo, SignIn, Wire};
pub use price::{Price, PriceTier, TokenUsage, cost};
pub use problem::{ProviderProblem, Reason};
pub use protocore_openai::wire::ImageLoader;
pub use retry::{Callbacks, PromptCache, Retries, Retry};
pub use search::{SearchReport, SearchRequest};
