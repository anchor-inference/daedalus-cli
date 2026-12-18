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
    pub async fn search(&self, id: &str, request: &SearchRequest) -> Result<SearchReport, ProviderProblem>;
                                                       // the provider's own web search, when `Model::search`
    // Opened { llm: Arc<dyn LlmProvider>, model: Model, cache: Option<Arc<dyn PromptCache>> };
    // `session_key` keeps one conversation on one cache shard where the provider has such a field.
    // PromptCache { lifetime(), refresh(request) }: has a request read again and not answered
}
// Callbacks { on_retry, on_usage, on_failure, load_image }: `on_retry` is the protocol's `retry`;
// `on_usage` hears every request once with the cost the provider reported, which the loop's own
// usage drops; `ProviderProblem` is { reason, provider, message, retry_after }
pub fn cost(price: &Price, usage: &TokenUsage) -> f64;     // of one request: long prompts cost more
```

## How a conversation runs

**One rule: a request begins with the exact bytes of the one before it.** A provider reads such a
beginning from its cache for a tenth of the price. So nothing that was sent is ever changed: the
system prompt is fixed when the session opens, the tools keep their order, and whatever happens later
(the guard, the date, a limit that comes near, a tool of an MCP server that is there now) is told in
the next message as a `<note>`. The exceptions are a summary, the removal of old tool results, a
rewind and another model; each is reported in `usage.changed` as the cause of a `cache_miss`.

On the `anthropic` wire the system prompt goes out in two blocks, each with a cache entry of its own:
what every conversation shares, and what begins with `# Environment`. A new conversation anywhere on the
machine then reads the tools and the rules that the last one wrote. Both are kept for an hour where
somebody may pause, and for five minutes, at less of a price, in a headless run and for subagents.

**An agent that has answered can go on** (`tools/task.rs`). What its requests begin with is fixed when it is
made: the system prompt, the tools, the model, the key of its cache. `Task` with its `agent_id` adds one
message to its conversation, so the next request begins with the bytes of its last. One that works is given
the message at its next request; a lock holds both together, so that none is lost between its last word and
its report. The last twenty are kept in memory. The session file has what the screen shows of them and not
what they read, so a conversation that is taken up again has to start new ones.

**Side questions are a record of the session file** (`questions.rs`), like the plan. That is why they are the
engine's and not a component of the client: a conversation that is taken up, copied, rewound or deleted takes
them along without a second file to keep in step, and an answer is written down and handed to the agent in
one step. An answer stays in the list until a request has carried it, so it outlives a program that ends in
between.

**Past conversations are searched without an index** (`history.rs`). The files are read whole by up to eight
threads, newest first, and only one in whose bytes every word occurs is read as a conversation; that also
leaves out what the person went back on. Of 2,000 generated conversations, 800 MB together, a release build on
16 cores finds a rare word in 0.05 seconds with the files in memory and in half a second to one second from
the disk. A word that stands in many of them takes 0.05 seconds either way, since the search ends with enough
hits. The worst is a word of the file format itself, which makes it read all of them as conversations: one
second. An index would have to be built, kept true and repaired for that.

**A long wait does not lose the cache** (`warm.rs`). The conversation itself is cached for five minutes
from the start of the last request that read it, and a build or a subagent may take longer. While a turn
waits between a reply and the next request, the last request is sent again after four minutes and every
four minutes from then on, with `max_tokens: 0`: the provider reads it from the cache, answers nothing,
and keeps it for five minutes more.

- The refreshes of one wait together cost no more than the lost cache would, at the model's own prices.
  That is at most 24 of them (an hour and a half) for Claude Sonnet 5.5 and Opus 5.5, and 11 for a model
  whose cache reads cost a tenth of the input. A command that hangs is not paid for after that.
- A question to the person is a wait too: the turn goes on with the answer, and the engine cannot tell a
  client that asks for permission from one that works. Between two turns nothing is sent.
- A refresh that fails ends them for this wait, and only the debug log says so.
- Its tokens and cost are counted, and it is not sent when the cost limit would then leave too little for
  the last answer. It is no step and no request of the conversation. One given up on its way is counted as
  if it had been answered.

Caching the conversation for an hour instead would cost 2 times the input price for every new token, where
five minutes cost 1.25 times, in every conversation and not only in those that wait. Only a provider whose
`capabilities` have `cache_refresh` is asked: of others nobody here knows how long they keep an entry, or
whether they take a request for no answer.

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

Every text a model reads is in `src/prompt/`, every number in `src/tuning.rs`. The engine sees
`dae-providers` through the trait `Catalogue` (`models.rs`), which the scripted models of
[`engine-testing.md`](engine-testing.md) implement as well.

## What `dae-extend` gives the engine

`Extensions` is everything the person and the project add for one session's folder. Loading reads
files and starts nothing, so it is quick; the MCP servers start in the background when the engine
calls `mcp().start()`, and the first prompt never waits for them.

```rust
pub struct Roots { pub cwd: PathBuf, pub config_dir: PathBuf, pub data_dir: PathBuf,
                   pub home: Option<PathBuf>, pub env: Env, pub credentials: BTreeMap<String, String>,
                   pub command_line: CommandLine }         // { settings, mcp_servers } of session.open

impl Extensions {
    pub fn load(roots: Roots, trusted: bool) -> Arc<Extensions>;
    pub fn project_dir(&self) -> &Path;                    // what hooks know as CLAUDE_PROJECT_DIR
    pub fn config(&self) -> &Config;                       // providers, model, effort, env, permissions, …
    pub fn notices(&self) -> Vec<Notice>;                  // what was wrong and in which file and line

    // the system prompt, fixed for the life of the session
    pub fn instructions(&self) -> Vec<InstructionFile>;    // in prompt order
    pub fn instructions_text(&self) -> String;             // the same as one text
    pub fn skill_index(&self, max_chars: usize) -> Option<String>;
    // after a tool touched a file: what applies from now on, sent as a message
    pub fn touched(&self, path: &Path) -> Option<String>;
    pub fn forget_touched(&self);                          // after compaction
    pub fn beside(&self) -> Beside;                        // the same for a subagent, which forgets nothing

    pub fn skills(&self) -> Vec<Skill>;                    // commands are skills of kind Command
    pub fn set_skill(&self, name: &str, on: bool) -> Result<(), String>;           // for this folder
    pub fn commands(&self) -> Vec<CommandInfo>;            // what a person can type, MCP prompts too
    pub async fn expand(&self, request: Expand<'_>) -> Result<Expanded, String>;   // command.run
    pub fn agents(&self) -> Vec<AgentDefinition>;          // built-ins `general-purpose`, `explore` too
    pub fn agent(&self, name: &str) -> Option<AgentDefinition>;

    pub fn hooks(&self) -> Arc<Hooks>;
    pub fn mcp(&self) -> Arc<McpHub>;                      // start, stop, list, changes, login, …
    pub fn toolbox(self: &Arc<Self>, host: Arc<dyn Host>) -> Arc<Toolbox>;   // once for a session
    // commands.list, agents.list, hooks.list, memory.files, mcp.*; None: the method is another's
    pub async fn call(&self, method: &str, params: &Value) -> Option<Result<Value, String>>;
}

impl Toolbox {                                             // Skill, WebFetch, WebSearch, ToolSearch, MCP
    pub fn begin(&self, context_window: u64);              // settles what is in the model's list
    pub fn tools(&self) -> Vec<Arc<dyn Tool>>;             // `always_load`: in the list; the rest: CallTool
    pub fn find(&self, name: &str) -> Option<Arc<dyn Tool>>;
    pub fn take_instructions(&self) -> Option<String>;     // what servers say about their tools, once
    pub fn forget_instructions(&self);                     // after compaction
}

// what the engine implements for it
pub trait Gate { async fn permit(&self, ask: Ask) -> Verdict; }       // permission.request
pub trait Host: Gate {
    async fn ask_small(&self, session_id: &str, prompt: String) -> Result<String, String>;
    async fn shell(&self, session_id: &str, command: &str, allowed: &[String])
        -> Result<String, String>;                         // the client's Bash, for !`command`
    async fn read(&self, session_id: &str, path: &Path) -> Result<String, String>;  // for @file
    async fn search(&self, session_id: &str, search: Search)
        -> Result<Option<String>, String>;                 // the provider's own, where it has one
    fn notice(&self, text: &str);                          // a line for the person
    async fn fork(&self, fork: Fork) -> Result<String, String>;       // a skill with `context: fork`
}
```

**How the engine uses it.** The commands, agents, hooks, memory and `mcp.*` methods are `call`; an error
is a sentence that goes out as `invalid`. The rest has its moments:

| | When |
|---|---|
| `load`, `mcp().start` | the session opens. The hooks of `SessionStart` run then too; the first prompt waits for them and not for the servers |
| `notices` | after opening and after `touched`: one `notice` each |
| `toolbox.begin` | before the first request, once: `tools[]` is settled there |
| `mcp().changes` | each change is an `mcp.changed` event with `mcp().list()` |
| `tools` | those outside the list that were not announced yet go into the next message as a note |
| `touched` | with each file a tool worked on; the text goes in as a note. A subagent has a memory of its own for that, `beside()` |
| `take_instructions` | before each request; the text goes in as a note |
| `forget_touched`, `forget_instructions` | after a summary and a rewind |
| `mcp().stop` | the session closes, after the hooks of `SessionEnd` |

`Lender` (`lender.rs`) is the `Host`. A command and a file that a skill asks for go to the client as
calls of its own `Bash` and `Read`, with the hooks and the guard of any other call. What a skill brings
(`allowed_tools` as `granted`, `disallowed_tools`, `model`, `effort`) counts until the turn ends.

**Where hooks run.** Around every tool call, whoever does the work (`tools/dispatch.rs`), under the
tool's own name; at the other moments from `moments.rs`. The core's `HookManager` stays the empty one.
What a hook adds for the model is a note behind the result or in the next message, never part of the
system prompt.

**Web search.** `Searcher` (`extend/src/web/searcher.rs`) asks the services of `components.websearch` in
their order, then the model's own provider in a request of its own (`Catalogue::search`, with the small
model where that one can), then the service that wants no key; [web.md](web.md) has the rules. The
settings are read at each search and only from the person's own `config.json`. What went wrong with a
service is kept in `<data_dir>/websearch.json` for every conversation.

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
| 7 | `settings` of `session.open` | always: the person gave them for this run |

Each of 3 to 6 is the nearest one from the working folder up to the repository's root. All that exist
are read: one of ours never hides one of Claude Code's. Scalars and single variables of `env`: the
later wins, `null` forgets. The lists of `permissions` and `hooks` add up, and an entry that is there
twice counts once. Of 1, 3 and 4 only `hooks`, `env`, `permissions`, `disableAllHooks`,
`claudeMdExcludes` and `disabledMcpjsonServers` are taken. `read_claude_settings` is read from
`config.json` and from 7 alone, default true. MCP servers: the person's own in `~/.claude.json`
(unless `read_claude_settings` is false), then `mcp_servers` of 2, then `.mcp.json` from the root
down, then the folder's own entries in `~/.claude.json` (unless `read_claude_settings` is false), then
`mcp_servers` of 5 to 7, then those of `session.open`; a later entry replaces one of the same name
whole.

**Hooks.** `hooks().run(&Moment, &HookEvent) -> Outcome`. The outcome says what the hooks decided
together: `blocked` (a reason), `permission` (allow or ask, for `hook` of `tool.call` and
`permission.request`), `updated_input`, `updated_output`, `context` for the model, `halt`, and one
`Report` per hook for the `hook` event. For a tool reached through `CallTool` the event carries the
tool's own name and arguments. `Hooks::with(table)` is the same hooks plus those an agent definition
brings. `HookEvent::of_client` reads the request `hook.run`, and `Outcome::for_client` is its answer.

**MCP tools and the prompt cache.** `tools[]` never changes after the first request. `begin` puts the
tools of the servers that are connected by then into it, unless their schemas take more than a tenth
of the window or there are more than 40: then only those marked `alwaysLoad` (a server's entry) or
`anthropic/alwaysLoad` (a tool's `_meta`). Every other tool, and every one that comes later, is
announced and called through `CallTool`. `ToolSearch` is in the list when a server is configured; it
waits up to ten seconds for servers that are still starting, gives the schemas it finds as text, and
names the servers it could not look into and why. A listed tool whose server is gone stays and
answers with what is wrong.

A server is kept connected by a task of its own. A remote one that is lost is called again after 1, 2,
4, 8 and 16 seconds; a local one that ended is started by the next call to it. Tokens of a sign-in
are in `<data_dir>/mcp/tokens`, one file for each address, mode 0600; what the person turned off is in
`<data_dir>/mcp/enabled.json`, by folder. The engine cuts a long result like that of any tool.

**`Skill`** results carry `metadata["dae.skill"] = {name, path, allowed_tools, disallowed_tools,
model, effort}`: what counts from then on in the turn.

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
| `capabilities` | what the server supports beyond the core of its API: for `chat` the fields of protocore's `ProviderCapabilities`; for `anthropic` `eager_tools`, `thinking_binding`, `long_cache`, `cache_refresh` (a request with `max_tokens: 0` renews the cache), `session_field`; for `responses` `system_role`, `summary`, `forced_tool_choice` |
| `models` | names, or `{id, label, context_window, max_output_tokens, efforts, default_effort, images, price}`; `price` is dollars per million tokens: `{input, output, cache_read, cache_write, cache_write_long}` |
| `default_model`, `small_model` | the provider's own names of the two |
| `list_models` | ask `<base_url>/models`; on by default for a provider that names no model |
| `local` | `ollama`, `lm_studio`, `llama_cpp` or `plain`: a server that needs no key and is asked for its models every time |
| `cache_key_field`, `extra_body` | `chat` only: the body field for the session's cache key, and fields added to every request |
| `web_search` | `{by, price}`: the provider's own search tool, `anthropic`, `openai` or `openrouter`, and the dollars one search costs where the answer does not say. `null` for a gateway that has none |
| `timeout_seconds` | the longest silence of a reply |

The model snapshot (`src/models.json`) is written by `engine/scripts/models.py` from models.dev and
OpenRouter's public list.
