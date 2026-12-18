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
    pub fn models(&self) -> Vec<Model>;                // of the configured providers
    pub fn model(&self, id: &str) -> Option<Model>;    // "<provider>/<model>"
    pub fn open(&self, id: &str, session_key: &str) -> Result<Opened, ProviderProblem>;
    // Opened { llm: Arc<dyn LlmProvider>, model: Model }; `session_key` keeps one
    // conversation on one cache shard where the provider has such a field
}
pub fn cost(price: &Price, usage: &TokenUsage) -> f64;
```

## What `dae-extend` gives the engine

`Extensions` is everything the person and the project add for one session's folder. Loading reads
files and starts nothing, so it is quick; the MCP servers start in the background when the engine
calls `mcp().start()`, and the first prompt never waits for them.

```rust
pub struct Roots { pub cwd: PathBuf, pub config_dir: PathBuf, pub data_dir: PathBuf,
                   pub home: Option<PathBuf>, pub env: Env, pub credentials: BTreeMap<String, String> }

impl Extensions {
    pub fn load(roots: Roots, trusted: bool) -> Extensions;
    pub fn project_dir(&self) -> &Path;                    // what hooks know as CLAUDE_PROJECT_DIR
    pub fn config(&self) -> &Config;                       // providers, model, effort, env, permissions, …
    pub fn notices(&self) -> Vec<Notice>;                  // what was wrong and in which file and line

    // the system prompt, fixed for the life of the session
    pub fn instructions(&self) -> Vec<InstructionFile>;    // in prompt order
    pub fn skill_index(&self, max_chars: usize) -> Option<String>;
    // after a tool touched a file: what applies from now on, sent as a message
    pub fn touched(&self, path: &Path) -> Option<String>;
    pub fn forget_touched(&self);                          // after compaction

    pub fn skills(&self) -> Vec<Skill>;                    // commands are skills of kind Command
    pub async fn commands(&self) -> Vec<CommandInfo>;      // what a person can type, MCP prompts too
    pub async fn expand(&self, request: Expand<'_>) -> Result<Expanded, String>;   // command.run
    pub fn agents(&self) -> Vec<AgentDefinition>;          // built-ins `general-purpose`, `explore` too
    pub fn agent(&self, name: &str) -> Option<AgentDefinition>;

    pub fn hooks(&self) -> Arc<Hooks>;
    pub fn mcp(&self) -> Arc<McpHub>;                      // start, list, login, restart, set_enabled
    pub fn tools(&self, host: Arc<dyn Host>) -> Vec<Arc<dyn Tool>>;   // Skill, WebFetch, WebSearch
    pub fn toolbox(&self, host: Arc<dyn Host>) -> Arc<Toolbox>;       // a ToolRegistry: those + MCP
}

// what the engine implements for it
pub trait Gate { async fn permit(&self, ask: Ask) -> Verdict; }       // permission.request
pub trait Host: Gate {
    async fn ask_small(&self, session_id: &str, prompt: String) -> Result<String, String>;
    async fn shell(&self, session_id: &str, command: &str, allowed_tools: &[String])
        -> Result<String, String>;                         // the client's Bash, for !`command`
    async fn read(&self, session_id: &str, path: &Path) -> Result<String, String>;  // for @file
    async fn fork(&self, fork: Fork) -> Result<String, String>;       // a skill with `context: fork`
}
```

**The settings files**, lowest to highest. The client reads the same files in the same order for its
permission rules and the environment of the commands it runs.

| | File | When |
|---|---|---|
| 1 | `~/.claude/settings.json` | unless `read_claude_settings` is false |
| 2 | `<config_dir>/config.json` | always |
| 3 | `.claude/settings.json` | trusted folder, unless `read_claude_settings` is false |
| 4 | `.claude/settings.local.json` | as 3 |
| 5 | `.daedalus/settings.json` | trusted folder |
| 6 | `.daedalus/settings.local.json` | trusted folder |

Each of 3 to 6 is the nearest one from the working folder up to the repository's root. All that exist
are read: one of ours never hides one of Claude Code's. Scalars and single variables of `env`: the
later wins, `null` forgets. The lists of `permissions` and `hooks` add up, and an entry that is there
twice counts once. Of 1, 3 and 4 only `hooks`, `env`, `permissions`, `disableAllHooks`,
`claudeMdExcludes` and `disabledMcpjsonServers` are taken. `read_claude_settings` is read from
`config.json` alone, default true. MCP servers: `mcp_servers` of 2, then `.mcp.json` from the root
down, then the folder's own entries in `~/.claude.json` (unless `read_claude_settings` is false), then
`mcp_servers` of 5 and 6; a later entry replaces one of the same name whole.

**Hooks.** `hooks().run(&Moment, HookEvent) -> Outcome`. The outcome says what the hooks decided
together: `blocked` (a reason), `permission` (allow, ask or deny), `updated_input`, `updated_output`,
`context` for the model, `halt`, and one `Report` per hook for the `hook` event. `Hooks::with(table)`
is the same hooks plus those an agent definition brings.

**The toolbox and the prompt cache.** A provider caches a request by its prefix: tools, then the
system prompt, then the messages. A server that answers late, or changes its list, must not move the
first two, or the whole conversation is paid for again. `Toolbox` is the `ToolRegistry` the core
asks, and it holds still between two calls of `begin`:

- `begin(context_window)` at the start of a session and after each compaction, when the prefix is new
  anyway, takes in what the servers offer now. If their schemas take more than a tenth of the window,
  or there are more than 40 tools, all of them are deferred: the core's catalogue names them and
  `ToolSearch` loads the ones asked for. A server marked `always_load` is exempt.
- A tool that appears between two `begin`s is found by `get` and by `ToolSearch`, but not by
  `list_all` or `tool_groups`, so the tools and the catalogue already sent stay byte for byte.
  `take_news()` says what came and went, in words, for the engine to put into the next message.
- `ToolSearch` is registered when a server is configured, and never otherwise. The engine must pin
  `Toolbox::pinned()` in `tool_visibility_policy.pinned`: the core drops the discovery tool from a
  request that defers nothing, and a tool dropped and put back moves the prefix.
- The description of a group already names its tools with a line on each, so the engine sets
  `tool_catalogue_max_listed_names` to 1.

**Skills the core does not list.** The core's `SkillStore` stays empty: `skill_index` degrades by
shortening descriptions before it drops them, and knows which skills only a person may start.
A `Skill` result carries `metadata["dae.skill"] = {allowed_tools, disallowed_tools, model, effort}`.
