# How the engine is put together

The protocol between the client and the engine is [`engine-protocol.md`](engine-protocol.md). This is
the inside of `engine/`, a Cargo workspace of three crates.

| Crate | Owns | Knows nothing about |
|---|---|---|
| `dae-engine` (`crates/engine`, the binary) | the protocol, sessions and their files, driving protocore's `QueryEngine`, the system prompt, compaction settings, steering and the queue, todos, questions, subagents, usage and cost | any provider's wire, how a skill or an MCP server is found |
| `dae-providers` (`crates/providers`) | the three wires (`anthropic` messages, OpenAI `responses`, `chat` completions through `protocore-openai`), the model catalogue with windows, efforts and prices, credentials, retries, cache breakpoints on the wire | sessions |
| `dae-extend` (`crates/extend`) | instruction files, skills, custom commands, agent definitions, hooks, MCP servers, web fetch and search, the layered configuration file | sessions, providers |

What the crates hand `dae-engine`:

```rust
// dae-providers
pub struct Catalogue;      // built from the configuration's `providers` and the credentials
impl Catalogue {
    pub fn new(providers: &Map<String, Value>, credentials: BTreeMap<String, String>, data_dir: &Path) -> Self;
    pub fn warnings(&self) -> &[String];               // entries of `providers` left out, and why
    pub fn providers(&self) -> Vec<ProviderInfo>;      // the rows of `providers.list`
    pub fn set_credential(&self, provider: &str, key: Option<String>);
    pub async fn refresh(&self);                       // live lists: local servers, OpenRouter; kept a day
    pub async fn check(&self, provider: &str, key: Option<&str>) -> Result<Option<usize>, ProviderProblem>;
    pub fn models(&self) -> Vec<Model>;                // of the configured providers
    pub fn model(&self, id: &str) -> Option<Model>;    // "<provider>/<model>"
    pub fn default_model(&self) -> Option<Model>;      // when the person set none
    pub fn small_model(&self, id: &str) -> Option<Model>;  // for titles and summaries beside `id`
    pub fn open(&self, id: &str, session_key: &str) -> Result<Opened, ProviderProblem>;
    pub fn open_with(&self, id: &str, session_key: &str, callbacks: Callbacks) -> Result<Opened, ProviderProblem>;
    // Opened { llm: Arc<dyn LlmProvider>, model: Model }; `session_key` keeps one
    // conversation on one cache shard where the provider has such a field
}
// Callbacks { on_retry, on_usage, on_failure, load_image }: `on_retry` is the protocol's `retry`;
// `on_usage` hears every request once with the cost the provider reported, which the loop's own
// usage drops; `ProviderProblem` is { reason, provider, message, retry_after }
pub fn cost(price: &Price, usage: &TokenUsage) -> f64;     // of one request: long prompts cost more

// dae-extend
pub struct Extensions;     // everything found for one session's folder
impl Extensions {
    pub async fn load(roots: Roots, trusted: bool) -> Extensions;
    pub fn instructions(&self) -> Vec<InstructionFile>;   // in prompt order, with their paths
    pub fn skills(&self) -> Vec<Skill>;  pub fn commands(&self) -> Vec<Command>;
    pub fn agents(&self) -> Vec<AgentDefinition>;
    pub fn tools(&self, gate: Arc<dyn Gate>) -> Vec<Arc<dyn Tool>>;  // Skill, WebFetch, WebSearch, MCP
    pub fn hooks(&self) -> Arc<Hooks>;
}
pub trait Gate;            // asks the client: permission.request
```
