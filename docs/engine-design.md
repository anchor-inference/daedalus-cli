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

## How a conversation runs

**One rule: a request begins with the exact bytes of the one before it.** A provider reads such a
beginning from its cache for a tenth of the price. So nothing that was sent is ever changed: the
system prompt is fixed when the session opens, the tools keep their order, and whatever happens later
(the guard, the date, a limit that comes near, a tool of an MCP server that is there now) is told in
the next message as a `<note>`. The exceptions are a summary, the removal of old tool results, a
rewind and another model; each is reported in `usage.changed` as the cause of a `cache_miss`.

**A turn is a sequence of drives of the core.** The core's `QueryEngine` runs the rounds of model
request and tool calls, with its own ceilings, reminders, recovery and compaction switched off
(`tuning.rs`). Around its model sits a gate (`leg.rs`): before every request it asks whether something
waits to be put into the conversation, whether a limit is reached, and whether there is room. If so,
the drive is stopped there, the engine changes the conversation (`agent.rs`), and a new drive goes on
from it. A steered message, a retry, a summary and a change of the model all take this one way.

**The conversation is a list of records** (`transcript.rs`). The same function applies a record when
it happens and when the session file is read, so a resumed session is the session. The file
(`journal.rs`) is appended to and never rewritten; a torn last line is dropped, and a call without a
result gets one that says it was interrupted.

**Subagents** are the same `Agent` over another `Stage`: the conversation lives in memory, the session
file keeps what the screen shows of it.

**Room** (`compact.rs`). Above half of the window old tool results are replaced by a line, at least four
at once and only when that gives back a tenth of the window. Near the end of the window the working model
writes a summary; its request is the last one with one more message. The person's own words, the files
touched, the plan and the latest messages stay beside the summary.

**Tools that are not in the list.** An extension's tool whose `always_load` is false is announced by name
in a note and reached through `CallTool`, which tells its arguments or calls it. `tools[]` does not
change when a server comes or goes.

Every text a model reads is in `src/prompt/`, every number in `src/tuning.rs`. The engine sees the
other two crates through the traits `Catalogue` (`models.rs`) and `Extensions` (`extensions.rs`), which
the scripted models of [`engine-testing.md`](engine-testing.md) implement as well.

## Providers in the configuration

`providers.<id>` describes a provider, and the built-in ones are written in the same terms
(`engine/crates/providers/src/providers.json`). What the configuration gives for a built-in id is laid
over it key by key, so a gateway in front of a known provider is one `base_url`. An entry that cannot
be read is left out with a warning, and a built-in stays as it was.

| Key | Meaning |
|---|---|
| `label`, `key_url` | the name to show, and where a person gets a key |
| `wire` | `anthropic`, `responses` or `chat` (the default) |
| `base_url` | the API root with its version: the wire adds `/messages`, `/responses` or `/chat/completions` |
| `api_key_env` | the variable the key is read from, or a list of them; without one the provider needs no key |
| `auth` | `x-api-key` (the default of the `anthropic` wire) or `bearer` |
| `headers` | sent with every request |
| `capabilities` | what the server supports beyond the core of its API: for `chat` the fields of protocore's `ProviderCapabilities`; for `anthropic` `eager_tools`, `thinking_binding`, `long_cache`, `session_field`; for `responses` `system_role`, `summary`, `forced_tool_choice` |
| `models` | names, or `{id, label, context_window, max_output_tokens, efforts, default_effort, images, price}`; `price` is dollars per million tokens: `{input, output, cache_read, cache_write, cache_write_long}` |
| `default_model`, `small_model` | the provider's own names of the two |
| `list_models` | ask `<base_url>/models`; on by default for a provider that names no model |
| `local` | `ollama`, `lm_studio`, `llama_cpp` or `plain`: a server that needs no key and is asked for its models every time |
| `cache_key_field`, `extra_body` | `chat` only: the body field for the session's cache key, and fields added to every request |
| `timeout_seconds` | the longest silence of a reply |

The model snapshot (`src/models.json`) is written by `engine/scripts/models.py` from models.dev and
OpenRouter's public list.
