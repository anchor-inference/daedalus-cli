# The engine and its protocol

`dae` is a coding agent that works on its own: no server is needed. It is two programs in one
archive.

```
 ┌───────────────────────────────┐  JSON-RPC 2.0   ┌──────────────────────────────────┐
 │ dae (Go)                      │  over stdio,    │ dae-engine (Rust, protocore)     │
 │   the screen (internal/tui)   │  one message    │   the agent loop and its history │
 │   the hands: shell and files  │  per line       │   model providers, prompt caching│
 │   guard, permission rules     │ ◄─────────────► │   compaction, subagents, todos   │
 │   folder snapshots (/rewind)  │                 │   instructions, skills, commands │
 │   credentials (keychain)      │                 │   hooks, MCP, web                │
 │   remote control (the app)    │                 │   the session files on disk      │
 └───────────────────────────────┘                 └──────────────────────────────────┘
```

The split follows who can answer. Whatever asks the person, draws, or touches their files and
processes is the client's; whatever decides what to send to a model is the engine's. The engine runs
no shell command and writes no project file of its own accord: it asks the client, which holds the
guard. (Two exceptions, both configured by the person: hooks and MCP servers are started by the
engine.) The engine is a child process of the client and ends when its stdin closes.

Both sides live in this repository and ship together, so the protocol has one version and no
compatibility rules: `initialize` refuses a peer of another version.

## Framing

UTF-8, one JSON-RPC 2.0 message per line, no batches. stdout carries nothing but messages; the
engine's log goes to the file named by `log_file`, and a panic to stderr. Requests run concurrently
in both directions; an answer may come in any order. A line may be up to 64 MiB (images).

Errors use JSON-RPC's `error` with a `code`, a `message` a person can read, and `data.reason`, one of
`unauthorized` (no or refused credentials; `data.provider`), `rate_limited` (`data.retry_after_ms`),
`overloaded`, `context_too_long`, `unreachable`, `unknown_model`, `unknown_session`, `busy`,
`not_running`, `invalid`, `internal`.

## Client to engine

| Method | Params → result |
|---|---|
| `initialize` | `{protocol: 1, client: {name, version}, config_dir, data_dir, log_file?, credentials: {<provider id>: <key>}}` → `{protocol: 1, engine: {version, core_version}}` |
| `credentials.set` | `{provider, key}` (`key: null` forgets it) → `{}` |
| `providers.list` | → `{providers: [{id, label, wire, configured, env, key_url}]}`: every provider that could be used, and whether it has a credential |
| `providers.check` | `{provider, key?}` → `{ok, models?, error?}`: one cheap authenticated request |
| `models.list` | → `{default, small, models: [Model]}`: the models of configured providers |
| `session.open` | `{cwd, trusted, resume?: <id>, continue?: bool, fork?: bool, model?, effort?, tools: [ToolSpec], append_system_prompt?, headless?, ephemeral?, max_turns?, max_cost_usd?}` → `{session: SessionInfo, history: [Event], queue, todos, usage, context}` |
| `session.close` | `{session_id}` → `{}` |
| `session.list` | `{cwd?, query?, limit?}` → `{sessions: [{id, title, cwd, branch, created_at, updated_at, messages, last_prompt, cost_usd}]}`, newest first |
| `session.rename`, `session.delete` | `{session_id, title}` / `{session_id}` → `{}` |
| `session.messages` | `{session_id, after?: int}` → `{messages: [Message], next: int}`: the core's message records, for export and for mirroring the conversation in the app |
| `session.rewind` | `{session_id, prompt_id, summarize?: bool}` → `{session, history}`: cuts the conversation before that prompt; with `summarize` the cut part is replaced by a summary of it |
| `session.prompts` | `{session_id}` → `{prompts: [{id, text, at}]}`, oldest first |
| `session.clear` | `{session_id}` → `{session, history: []}`: a new session in the same folder |
| `turn.send` | `{session_id, text, images?: [{mime, data_b64, name}], client_id, mode: "auto" \| "queue", context?: [{title, text}]}` → `{queued: bool}`. `auto` starts a turn, or steers the running one at its next model request; `queue` waits for the turn to end. `context` is what the client attaches: files named with `@`, the output of `!` commands |
| `turn.interrupt` | `{session_id}` → `{}`. Running tool calls are cancelled and answered as interrupted; what was said stays |
| `queue.withdraw` | `{session_id, id}` → `{text}` |
| `session.set_model` | `{session_id, model, effort?}` → `{model, effort}`; from the next request on |
| `session.set_guard` | `{session_id, guard}` → `{}`: so the prompt can say plan mode is on |
| `session.compact` | `{session_id, focus?}` → `{}`; progress comes as events |
| `session.context` | `{session_id}` → `Context`: what fills the window, by part |
| `session.usage` | `{session_id}` → `Usage` |
| `commands.list` | `{session_id}` → `{commands: [{name, description, args, source: "command" \| "skill" \| "mcp", scope: "user" \| "project"}]}` |
| `command.run` | `{session_id, name, args, client_id}` → `{}`: expands a custom command or a skill into a prompt and sends it |
| `hook.run` | `{session_id, event: "PermissionRequest" \| "Notification", tool_name?, tool_input?, message?, title?, notification_type?}` → `{decision?: "allow" \| "deny", message?, input?}`: the hooks of a moment only the client sees, a question put to the person. It asks before it draws the question |
| `agents.list`, `hooks.list`, `memory.files` | `{session_id}` → what is loaded and from which file |
| `mcp.list` | `{session_id}` → `{servers: [{name, scope, state, tools, error?, needs_auth}]}` |
| `mcp.restart`, `mcp.set_enabled`, `mcp.login` | `{session_id, name}`, with `enabled` for the second, kept per folder. `mcp.login` → `{url}`: the client opens it; the engine waits for the browser to come back on a loopback address and reports by `mcp.changed` |
| `btw.ask` | `{session_id, text}` → `{text}`: a side question answered from the conversation and not added to it |
| `shutdown` | → `{}`, then the process exits |

`$/cancel {id}` as a notification cancels a request in flight, in either direction.

`ToolSpec` is `{name, description, input_schema, read_only, parallel, timeout_ms?}`. The client
describes its own hands, so the engine holds no list of them. `parallel` calls of one reply run
together.

`Model` is `{id, label, provider, context_window, max_output_tokens, efforts: [string],
default_effort, images, price: {input, output, cache_read, cache_write} | null}`, prices in dollars
per million tokens. `id` is `<provider>/<model>`.

`SessionInfo` is `{id, title, cwd, branch, model, effort, created_at}`.

`Usage` is `{input, output, cache_read, cache_write, requests, cost_usd, cost_known, by_model: [{model,
input, output, cache_read, cache_write, requests, cost_usd}], duration_ms, api_duration_ms}`. `input`
leaves out what was read from or written to the cache.

`Context` is `{used, window, compact_at, parts: [{name, label, tokens}]}` with the parts `system`,
`tools`, `mcp`, `instructions`, `skills`, `agents`, `messages`, `reserved` and `free`.

## Engine to client

Requests, which the client answers:

| Method | Params → result |
|---|---|
| `tool.call` | `{session_id, call_id, name, input, parent?, hook?, granted?}` → `{content: [{type: "text", text} \| {type: "image", mime, data_b64}], is_error, meta?}`. One of the client's tools. The client applies the guard, asks the person if it must, and answers a refusal as an error result whose text is what the model should read. `meta` is stored beside the result and given back in history, for drawing (a file's change). `granted` as below |
| `permission.request` | `{session_id, call_id, name, input, read_only, title, hook?, granted?}` → `{decision: "allow" \| "deny", message?}`. A tool the engine runs itself (an MCP tool, a web request): the client's rules decide it the same way. `hook` is `"allow"` or `"ask"` when a `PreToolUse` hook said so: `allow` skips the question but no deny rule, `ask` puts it even where a rule allows. `granted` is the permission rules a skill in use brings, `["Bash(git *)"]` |
| `question.ask` | `{session_id, call_id, questions: [{header, question, options: [{label, description, preview?}], multi}]}` → `{answers: [{selected: [label], custom}]}` or `{declined: true}` |

Notifications. Everything that happens in a session is `event` with `{session_id, seq, kind,
payload}`; `seq` grows by one within a session while the engine runs.

| Kind | Payload |
|---|---|
| `turn.started` | `{run_id, at}` |
| `user.message` | `{id, client_id, text, display?, images, at}`: the moment the agent reads it. `display` is the line the person typed when `text` was expanded from a command |
| `message.delta` | `{message_id, channel: "text" \| "thinking", text}` |
| `message.done` | `{message_id, text}` |
| `message.discarded` | `{message_id}`: a reply cut off and asked for again; the screen takes it back |
| `tool.started` | `{id, name, input, parent?, at}`: the arguments are complete |
| `tool.output` | `{id, text}`: output of a tool the engine runs, as it comes |
| `tool.finished` | `{id, name, output, is_error, meta?, parent?, at, duration_ms}` |
| `todos.changed` | `{items: [{text, active_text, status: "pending" \| "active" \| "done"}]}` |
| `queue.changed` | `{items: [{id, client_id, text}]}` |
| `usage.changed` | `{usage: Usage, context_used, context_window}`: after every model request |
| `subagent.changed` | `{id, name, description, state: "running" \| "done" \| "failed" \| "stopped", tool_calls, tokens, activity, background}`; its tool calls carry the call's `id` as `parent` |
| `compaction` | `{state: "started" \| "finished" \| "failed", reason: "manual" \| "auto", before?, after?, summary?, error?}` |
| `retry` | `{attempt, max, in_ms, reason, message}`: a model request being tried again |
| `session.updated` | `{session: SessionInfo}` |
| `mcp.changed` | `{servers: […]}` |
| `hook` | `{event, command, outcome, message?}` |
| `notice` | `{level: "info" \| "warning" \| "error", text}` |
| `turn.ended` | `{run_id, outcome: "completed" \| "interrupted" \| "failed" \| "limit", error?: {reason, message, provider?}, at, duration_ms, usage}`: the usage of this turn alone |

`history` in a result is the same events, without deltas, as they would be replayed: `user.message`,
`message.done` (with `channel: "thinking"` for reasoning), `tool.started`, `tool.finished`,
`compaction`.

## On disk

| | |
|---|---|
| `<config_dir>/config.json` | the person's settings; `.daedalus/settings.json` and `.daedalus/settings.local.json` in the project are laid over it, when the folder is trusted |
| `<data_dir>/sessions/<folder slug>/<id>.jsonl` | one conversation, append-only, mode 0600 |
| keychain or `<config_dir>/credentials.json` | provider keys; the client reads them and hands them over in `initialize`. The engine also reads the variables a provider names (`ANTHROPIC_API_KEY`, …) and never writes a key anywhere |

A project's hooks, MCP servers, permission rules and environment act on the person's machine, so the
engine reads them only when `trusted` is true; the client asks the person once per folder.
