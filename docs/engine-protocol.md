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
compatibility rules: `initialize` refuses a peer of another version. The programs have one version
number too, the one in `engine/Cargo.toml`, and the client ends an engine whose `engine.version` is not
its own; only a client built by hand, which calls itself `dev`, takes any.

## Framing

UTF-8, one JSON-RPC 2.0 message per line, no batches. stdout carries nothing but messages; the
engine's log goes to the file named by `log_file`, and a panic to stderr. Requests run concurrently
in both directions; an answer may come in any order. A line may be up to 64 MiB (images).

Errors use JSON-RPC's `error` with a `code`, a `message` a person can read, and `data.reason`, one of
`unauthorized` (no or refused credentials; `data.provider`), `rate_limited` (`data.retry_after_ms`),
`overloaded`, `context_too_long`, `unreachable`, `unknown_model`, `unknown_session`, `busy`,
`not_running`, `cancelled`, `invalid`, `unfit_answer`, `internal`.

## Client to engine

| Method | Params → result |
|---|---|
| `initialize` | `{protocol: 1, client: {name, version, pid}, config_dir, data_dir, log_file?, credentials: {<provider id>: <key>}}` → `{protocol: 1, engine: {version, core_version}}`. `client.name` is how another process is told who holds a session: `dae`, or what a run nobody sits at is called |
| `credentials.set` | `{provider, key}` (`key: null` forgets it) → `{}`. The key of a search service is that of `search:<id>`, here and in `credentials` of `initialize` |
| `providers.list` | → `{providers: [{id, label, wire, configured, env, key_url, group, sign_in, note}]}`: every provider that could be used, and whether it has a credential. `group` is `plan`, `api` or `local`. With `sign_in` (`chatgpt`) the client signs the person in and hands over the access token as the key, again whenever it has a new one. Local servers are asked first, for at most a second and a half |
| `providers.check` | `{provider, key?}` → `{ok, models?, error?}`: one cheap authenticated request; `models` is how many the provider lists, where it says |
| `web.services` | → `{services: [{id, label, needs, key_url, variable, reads, ready, on, from, address, worked, fault}], reader}`: the search services, those that can be asked first and in their order. `needs` is `key`, `nothing`, `address` or `model`; `from` says where the key or the address is from: `stored`, `settings`, `installed` or the name of a variable; `fault` is `{why, at, until}` |
| `web.search` | `{query, time_range?, allowed_domains?, blocked_domains?, service?, key?, session_id?}` → `{id, label, ms, results: [{title, url, snippet, date}], text, remark, passed: [{id, label, why, new, rest}]}`: a search as the agent would make it. With `service` only that one is asked; `key` is tried in place of its own and not kept. `text` is the report of the model's own search, in place of `results` |
| `models.list` | `{session_id?}` → `{default, small, models: [Model]}`: the models of configured providers; with a session, of those its folder configures too. Those that list their own are asked again when their list is old, for at most a second and a half |
| `session.open` | `{cwd, trusted, resume?: <id>, continue?: bool, fork?: bool, model?, effort?, tools: [ToolSpec], append_system_prompt?, headless?, ephemeral?, max_turns?, max_cost_usd?, deadline_ms?, answer_schema?, settings?, mcp_servers?, clean?: bool}` → `{session: SessionInfo, history: [Event], queue, todos, questions, usage, context, goal: Goal \| null, goal_limits: GoalLimits}`. `goal_limits` is what a goal gets that names none, `questions` are those of `questions.changed`. A session belongs to one process at a time: one that is open elsewhere is `busy`, and the message names the holder |
| `session.close` | `{session_id}` → `{}`: what still runs is interrupted |
| `session.list` | `{cwd?, query?, limit?}` → `{sessions: [{id, title, cwd, branch, created_at, updated_at, messages, last_prompt, cost_usd, origin?, untouched?}]}`, newest first. `origin` is the conversation of another program it was made from, and `untouched` is true while nobody went on with it here |
| `session.search` | `{query, cwd?, limit?}` → `{sessions: […]}`: the same rows for the conversations in which every word of `query` was said or done, in any order and case; `"words in quotes"` stand together. `cwd` takes the folders below it too. Each row has `pieces: [{message, who: "person" \| "agent" \| "tool", words, text}]`, up to three messages cut to the place that fits, where `words` is how many of them stand there. Those with all words in one message come first, then the latest |
| `session.history` | `{session_id}` → `{history: [Event]}`: a saved conversation read from its file, for a preview. The session is not opened: no hook and no MCP server starts |
| `session.import` | `{cwd, branch?, title?, created_at?, updated_at?, model?, origin: {agent, name, id, mark}, note, messages: <path>, replace?: <id>}` → `{session_id}`: writes a session from a conversation of another program, without opening it; see [below](#conversations-of-other-programs) |
| `session.rename`, `session.delete` | `{session_id, title}` / `{session_id}` → `{}`; `busy` while another process has the session open |
| `session.messages` | `{session_id, after?: int}` → `{messages: [Message], next: int}`: the core's message records, for export and for mirroring the conversation in the app |
| `session.rewind` | `{session_id, prompt_id, summarize?: bool}` → `{session, history}`: cuts the conversation before that prompt; with `summarize` the cut part is replaced by a summary of it, shown by a `compaction` event at the end of `history` |
| `session.prompts` | `{session_id}` → `{prompts: [{id, text, at}]}`, oldest first |
| `session.clear` | `{session_id}` → `{session, history: []}`: a new session in the same folder |
| `turn.send` | `{session_id, text, images?: [{mime, data_b64, name}], client_id, mode: "auto" \| "queue", context?: [{title, text}], display?}` → `{queued: bool}`. `auto` starts a turn, or steers the running one at its next model request; `queue` waits for the turn to end. `context` is what the client attaches: files named with `@`, the output of `!` commands. `display` is what the screen shows in place of a `text` the client put together, such as the prompt of a schedule |
| `turn.interrupt` | `{session_id}` → `{}`. Running tool calls are cancelled and answered as interrupted; what was said stays |
| `queue.withdraw` | `{session_id, id}` → `{text}` |
| `session.set_model` | `{session_id, model, effort?}` → `{model, effort}`; from the next request on |
| `session.set_guard` | `{session_id, guard}` → `{}`: so the prompt can say plan mode is on |
| `session.set_tools` | `{session_id, tools: [ToolSpec]}` → `{}`: puts these in the place of the client's `deferred` tools, when a component was installed or switched off. Those that are not `deferred` are left out, because the list holds still |
| `session.set_notes` | `{session_id, text}` → `{}`: the end of the system prompt, where the client's components say what the model must know from the beginning: what is remembered, which secrets there are. It is in no transcript, so the client gives it each time a session opens or is cleared. At another time it makes the provider read the conversation anew; after a summary that happens in any case |
| `session.tell` | `{session_id, text}` → `{}`: a fact for the model that the person did not type: a wait that ended, a schedule that came due. It is read at the next request, and begins a turn of its own when nothing runs, except in a headless session |
| `session.set_compaction` | `{session_id, compaction: {auto?: bool, at?: number} \| null}` → `Context`: when this conversation is summarised by itself, kept with it; `at` is a share of the window from 0.1 to 1, or a number of tokens from 20000. `null` goes back to `compaction` of the configuration |
| `session.compact` | `{session_id, focus?, prompt_id?}` → `{}`; progress comes as events. With `prompt_id` what came before that prompt is summarised, and the prompt and everything after it stay as they are; not while a turn runs, nor when the prompt is in a summary itself |
| `session.context` | `{session_id}` → `Context`: what fills the window, by part |
| `session.usage` | `{session_id}` → `Usage` |
| `commands.list` | `{session_id}` → `{commands: [{name, description, args, source: "command" \| "skill" \| "mcp", scope: "user" \| "project"}]}` |
| `command.run` | `{session_id, name, args, client_id}` → `{}`: expands a custom command or a skill into a prompt and sends it. Commands it holds run as `Bash` calls of the client before it answers. A skill that asks for a conversation of its own runs as a subagent at the start of the turn |
| `hook.run` | `{session_id, event: "PermissionRequest" \| "Notification", tool_name?, tool_input?, message?, title?, notification_type?}` → `{decision?: "allow" \| "deny", message?, input?}`: the hooks of a moment only the client sees, a question put to the person. It asks before it draws the question |
| `agents.list`, `hooks.list`, `memory.files` | `{session_id}` → what is loaded and from which file |
| `skills.list` | `{session_id}` → `{skills: [{name, description, scope, path, package, enabled, typed}]}`: those that are switched off too. `typed` is false for one that only the model starts, `package` names the one that brought it |
| `skills.set_enabled` | `{session_id, name, enabled}` → `{}`: kept for all folders when the skill is the person's, comes with `dae` or with a package, and per folder when it is the project's. One that is off is not listed for the model, is not in `commands.list` and does not start. The list in the system prompt of a running session stays as it is |
| `extensions.inspect` | `{package}`, written as in the registry of the packages and not installed yet → `{files: [{name, description, tools, hooks}], hooks, servers, problems}`: what it would bring, read by the code that uses it later. `files` are its skills, commands and agents in that order; each hook and server is one line with all it runs or contacts. It needs no session and no folder |
| `extensions.reload` | `{session_id}` → `{}`: reads skills, commands, agents and packages again, with the hooks and MCP servers of packages. The next request tells the model what is new; the beginning of the conversation stays as it is |
| `mcp.list` | `{session_id}` → `{servers: [{name, scope, state, tools, error?, needs_auth}]}` |
| `mcp.restart`, `mcp.set_enabled`, `mcp.login` | `{session_id, name}`, with `enabled` for the second, kept per folder. `mcp.login` → `{url}`: the client opens it; the engine waits for the browser to come back on a loopback address and reports by `mcp.changed` |
| `questions.answer` | `{session_id, answers: [{id, selected?: [text], text?, decide?, dismiss?}]}` → `{questions}`: answers side questions, see `questions.changed`. The agent reads them at its next request, or a turn begins for them; not for those only dismissed. `invalid` when none of them waits any more |
| `btw.ask` | `{session_id, text}` → `{text}`: a side question answered from the conversation and not added to it |
| `prompt.suggest` | `{session_id}` → `{text}`: the prompt the person probably types next, asked of the small model after a turn with the end of it alone. Empty when none is likely, in a `headless` session, when a model's price is not known, and when the request would cost more than a fiftieth of the turn. Its cost counts in the session's usage |
| `goal.set` | `{session_id, text, images?, client_id, context?, limits?: GoalLimits}` → `{goal: Goal}`: the goal replaces the one before, and its message is sent as `turn.send` does with `mode: "auto"`, shown as `/goal <text>`. Without `text` it puts `limits` on the goal there is and sends nothing |
| `goal.pause`, `goal.resume`, `goal.clear` | `{session_id}` → `{goal: Goal \| null}`. A pause lets the running turn come to its end; `turn.interrupt` cuts it off and pauses too, between two turns as well. `goal.resume` begins a turn with the judge's last next step and counts the limits anew. `goal.clear` forgets the goal |
| `shutdown` | → `{}`, then the process exits |

The methods of skills, commands, agents, hooks and MCP servers answer without a conversation too: they then take
`{cwd, trusted}` in the place of `session_id`.

`$/cancel {id}` as a notification cancels a request in flight, in either direction; the cancelled
request is answered with the reason `cancelled` by whoever was working on it, and the canceller
ignores that answer.

`job.changed {session_id, job_id, command, state: "running" | "exited" | "failed" | "killed",
exit_code?, tail, known?}` is a notification from the client: a background job, which lives in the client,
changed. A job that ended is told to the model at its next request, with `tail` (the last lines of
its output); when no turn is running, one is started for it, with `turn.started` and no
`user.message`, but not in a `headless` session, where a turn begins with a message only. A job the model itself just read to its end, or killed, is reported with `known: true`.

A `known` one needs not be told: only the list of what runs is kept right with it, for the judge of a
goal, which waits for commands.

A `Goal` is `{text, state, phase?, started, turns, ms, cost_usd, at, cost_known, limits: GoalLimits,
reason, verdict}`. `state` is `running`, `paused`, `asking`, `reached` or `impossible`, and `reason`
what paused it, the question, the summary or why it cannot be reached. A running one has a `phase`:
`working` in a turn, `waiting` for what runs in the background, `judging`. `turns`, `ms` and `cost_usd`
are what it used so far, the judge's requests included, at the moment `at`. `GoalLimits` is `{turns,
minutes, cost_usd, quiet_turns}`, where 0 is no limit and what is left out is taken from `goal` in the
configuration; `quiet_turns` are turns in a row without a tool call.

After every turn that came to its end the judge, the small model, reads the goal beside the end of the
conversation in a request of its own, so the cached prefix of the conversation stays as it is. Before
that it waits for the subagents in the background, and for commands in the background, for those five
minutes at most. Its next step begins a turn with `turn.started` and no `user.message`, in a `headless`
session too. A verdict that cannot be read is asked for once more, then the goal pauses. It also pauses
when a limit is reached, after a turn that failed or was interrupted, when the conversation is rewound,
and when it is opened again. Money and time end a running turn as `max_cost_usd` does, and that turn is
judged still. A message of the person steers a running goal and answers an `asking` one, which goes on;
with a paused one it is a message like any other.

`answer_schema` is a JSON schema (one that stands alone: nothing it refers to is fetched). The model is
told of it in the conversation, an answer that does not fit goes back to it with what is wrong, three
times at most, and then the turn fails with the reason `unfit_answer`. `turn.ended` has the value as
`structured_output`; after a `limit` only when the last answer fits. A schema that is none is `invalid`.

`settings` is an object with the keys of the settings files, laid over all of them; `mcp_servers` has
the shape of `.mcp.json`, `{mcpServers: {<name>: {…}}}`, and its servers replace those of the same
name. Both come from the command line (`--settings`, `--mcp-config`), which is the person's own word:
they count whether or not the folder is `trusted`, for this session and the ones `session.clear`
makes of it.

Hooks of the settings files, of skills in use and of agents run in the engine, each reported by an
event `hook`. A hook that refuses a message (`UserPromptSubmit`) takes it out of the conversation: there
is no `user.message` for it, a `notice` says why, and a turn begun for it ends at once as `completed`. A
hook that ends the turn (`continue: false`) makes its outcome `interrupted`, with a `notice`. A `Stop`
hook that asks for more work is heard eight times in a row and then no longer.

`max_turns` counts the model requests of one turn, without the subagents'. `max_cost_usd` is for the
session, subagents included. `deadline_ms` is a moment, in milliseconds since the epoch. Of the two
the model is told at 50, 25 and 10 % remaining. Shortly before any of the three is reached the
engine cuts what runs, refuses further tool calls and asks once for the final answer; the turn then
ends with the outcome `limit`.

`ToolSpec` is `{name, description, input_schema, read_only, parallel, timeout_ms?, families?,
deferred?}`. The client describes its own hands, so the engine holds no list of them. `parallel`
calls of one reply run together. `families` is a list out of `openai`, `anthropic` and `other`: the
tool is offered only to models of these families, to all of them when it is absent. So a GPT model
gets `ApplyPatch` and the others `Edit`. The set a model sees changes only when the model does,
because the tools are the beginning of the cached prompt. A `deferred` tool is not in that set: it
is announced in a message with the names of its arguments and the first line of its description, and
called through `CallTool`, so it costs one line until it is used and may come or go in the middle of
a conversation. Its `tool.call` has its own name and arguments.

`Verify`, which runs a command to prove a claim, and `Service`, which keeps one running, are told to
hooks as `Bash`, and an agent without `Bash` has neither. The client calls them by their own names.

Arguments that are wrong only in form are put right by the engine before the client sees them, where
the schema leaves one reading: a number in a string, a JSON text where an object or a list belongs, a
single item where a list belongs.

`Model` is `{id, label, provider, context_window, max_output_tokens, efforts: [string],
default_effort, images, search, plan, price: {input, output, cache_read, cache_write} | null}`, prices in dollars
per million tokens. `id` is `<provider>/<model>`. `search` says that the
provider can search the web itself: `WebSearch` may ask it, and the search is a request of its own in
`usage`. `plan` says that a subscription pays for it.

`SessionInfo` is `{id, title, cwd, branch, model, effort, created_at}`.

`Usage` is `{input, output, cache_read, cache_write, requests, cost_usd, cost_known, by_model: [{model,
input, output, cache_read, cache_write, requests, cost_usd}], steps, duration_ms, api_duration_ms}`. `input`
leaves out what was read from or written to the cache. `requests` counts every model request, `steps`
only those of the main conversation: the number that says how long the agent took to get there. Neither
counts a refresh of the cache during a long wait, whose tokens and cost are in the sums.

`Context` is `{used, window, compact_at, parts: [{name, label, tokens}]}` with the parts `system`,
`tools`, `mcp`, `instructions`, `skills`, `agents`, `messages`, `reserved` and `free`. `mcp` is there when
servers are set up.

### Conversations of other programs

The client reads the files of the other program ([import.md](import.md)) and gives the engine what was
said in a neutral form, from which `session.import` writes a session. `messages` is the path of a file
the client wrote and removes again, one message a line, since a conversation may be longer than a line
of the protocol:

```json
{"role": "user", "at": 1700000000000, "text": "…", "images": [{"mime": "image/png", "data_b64": "…", "name": "a.png"}]}
{"role": "assistant", "at": 1700000001000, "text": "…", "calls": [{"name": "Bash", "input": {"command": "ls"}, "output": "…", "is_error": false, "images": []}]}
{"role": "summary", "at": 1700000002000, "text": "…"}
```

A call has its result in it, so the engine has nothing to match: it gives each call an id of its own,
and one without `output` gets the result of an interrupted call. Replies that follow each other become
one, and a conversation that would begin with a reply gets a note before it. A result longer than any
tool's may be is cut as a result is, with the whole of it beside the session. A `summary` is the other
program's own: what was said before it stays on the screen, and the model reads the summary. Nothing
else is shortened; a conversation over the window is summarised before its first turn, as any other is.

`model` is the name the other program used. The session goes on with the model of the same name, when a
provider here has it. `note` is shown after the last message, and the next prompt tells the model that
what came before took place elsewhere.

`origin.mark` is any text that changes with the original; the client compares it with the one in
`session.list`. `replace` writes the session of that id anew, with the title and the model the person
gave it. It is refused when the session came from another conversation, when somebody went on with it,
and with `busy` while it is open.

## Engine to client

Requests, which the client answers:

| Method | Params → result |
|---|---|
| `tool.call` | `{session_id, call_id, name, input, parent?, mode?, hook?, granted?, asked?}` → `{content: [{type: "text", text} \| {type: "image", mime, data_b64}], is_error, meta?}`. One of the client's tools. The client applies the guard, asks the person if it must, and answers a refusal as an error result whose text is what the model should read. `meta` is stored beside the result and given back in history, for drawing (a file's change). Two of its fields the engine reads: `changed_files: [path]`, the files this call changed, and `exit_code: int` of a command that ran to its end. `mode`, `hook` and `granted` as below. `asked` is the input the model gave, when a `PreToolUse` hook put `input` in its place: `input` is run, and the rules and the person decide about `asked`; what is forbidden is forbidden in either form |
| `permission.request` | `{session_id, call_id, name, input, read_only, title, mode?, hook?, granted?}` → `{decision: "allow" \| "deny", message?}`. A tool the engine runs itself (an MCP tool, a web request): the client's rules decide it the same way. `mode` is `"plan"`, `"ask"` or `"accept-edits"` when the definition of the subagent that calls has such a `permissionMode`: it narrows the guard for this call and never widens it. `hook` is `"allow"` or `"ask"` when a `PreToolUse` hook said so: `allow` skips the question but no deny rule, `ask` puts it even where a rule allows. `granted` is the permission rules a skill in use brings, `["Bash(git *)"]`. The `url` of a `WebFetch` is the whole address that will be asked for, whatever the model wrote |
| `question.ask` | `{session_id, call_id, questions: [{header, question, options: [{label, description, preview?}], multi}]}` → `{answers: [{selected: [label], custom}]}` or `{declined: true}` |
| `text.clean` | `{value}` → `{value}`: the same with the person's secrets taken out of every text in it. Asked only when `session.open` said `clean`, for what a tool the engine runs itself returned (an MCP server, a page, a skill, a past conversation), for what a hook said and for a prompt a server made, before any of it reaches a model, a file or an event. The engine never gets the values. Without an answer the result is withheld. What a hook puts in the place of a call's input is not sent: it is run, not read |

Notifications. Everything that happens in a session is `event` with `{session_id, seq, kind,
payload}`; `seq` grows by one within a session while the engine runs.

| Kind | Payload |
|---|---|
| `turn.started` | `{run_id, at}` |
| `user.message` | `{id, client_id, text, display?, images: [{mime, name}], at}`: the moment the agent reads it. `display` is the line the person typed when `text` was expanded from a command |
| `message.delta` | `{message_id, channel: "text" \| "thinking", text}` |
| `message.done` | `{message_id, text}` |
| `message.discarded` | `{message_id}`: a reply cut off and asked for again; the screen takes it back |
| `tool.started` | `{id, name, input, parent?, at}`: the arguments are complete |
| `tool.output` | `{id, text}`: output of a tool the engine runs, as it comes |
| `tool.finished` | `{id, name, output, is_error, meta?, input?, parent?, at, duration_ms}`. `input` is there when the call was run with other arguments than `tool.started` named: a hook changed them, or a slip in their form was corrected |
| `todos.changed` | `{items: [{text, active_text, status: "pending" \| "active" \| "done"}]}` |
| `questions.changed` | `{items: [{id, question, why, options: [text], at}]}`: the questions the agent left for the person and went on without; unlike `question.ask` nothing waits for them |
| `questions.answered` | `{answers: [{id, question, answer}]}`: what the person said to them |
| `queue.changed` | `{items: [{id, client_id, text, mode: "steer" \| "queue"}]}`: `steer` is read at the next model request, `queue` after the turn |
| `usage.changed` | `{usage: Usage, context_used, context_window, cache_miss}`: after every model request, and after a refresh of the cache while a tool runs. `cache_miss` is null when the request began with the exact bytes of the one before it, or was the first; else `{part: "system" \| "tools" \| "message" \| "model" \| "expired", index?, cause?}`: the first thing that differed (`index` of the message), `cause` being `compaction`, `eviction` or `rewind` where the engine did it on purpose. `expired` is a request that differed in nothing and still was not read from the cache |
| `subagent.changed` | `{id, name, description, state: "running" \| "done" \| "failed" \| "stopped", tool_calls, tokens, activity, background, agent_id?, again?}`; its tool calls carry the call's `id` as `parent`. `agent_id` is what the model writes to it by, and `again` is true when it worked before: a further message is a call with an `id` of its own |
| `compaction` | `{state: "started" \| "finished" \| "failed", reason: "manual" \| "auto", before?, after?, summary?, error?}` |
| `jobs.changed` | `{id, state, exit_code?}`: a background job's end was put before the model |
| `goal.changed` | `{goal: Goal \| null}` |
| `goal.note` | `{state: "continue" \| "reached" \| "impossible" \| "asking" \| "paused", text, next_step?, turns, ms, cost_usd, cost_known, at}`: what the judge said after a turn, or why the goal paused. A pause in the middle of a turn comes before its `turn.ended` |
| `retry` | `{attempt, max, in_ms, reason, message}`: a model request being tried again |
| `session.updated` | `{session: SessionInfo}` |
| `mcp.changed` | `{servers: […]}` |
| `hook` | `{event, command, outcome, message?}` |
| `notice` | `{level: "info" \| "warning" \| "error", text}` |
| `turn.ended` | `{run_id, outcome: "completed" \| "interrupted" \| "failed" \| "limit", error?: {reason, message, provider?}, at, duration_ms, usage, structured_output?}`: the usage of this turn alone |

`history` in a result is the same events, without deltas, as they would be replayed: `user.message`,
`message.done` (with `channel: "thinking"` for reasoning), `tool.started`, `tool.finished`,
`questions.answered`, `compaction`, `goal.note`. After them `session.open` adds a `notice` when the configuration names a model that does
not exist and the default one is used (a `headless` session is not opened then), and for every entry of the configuration that was
left out.

A tool that is not in the model's list (an MCP server's, which may come at any time) is announced to
it in the conversation and called through the engine's `CallTool`; its events carry its own name and
input, as if it had been called directly.

A result of any tool is cut to a ceiling before the model reads it: half from its beginning, half from
its end, the whole text in a file beside the session whose path the result names. A client cuts its
own results lower and better; this is the last resort.

## On disk

| | |
|---|---|
| `<config_dir>/config.json` | the person's settings (`model`, `small_model`, `effort`, `providers`, `finish_check`, `goal`, …); `.daedalus/settings.json` and `.daedalus/settings.local.json` in the project are laid over it, when the folder is trusted |
| `<data_dir>/sessions/<folder slug>/<id>.jsonl` | one conversation, append-only, mode 0600. The process that has it open holds a lock on it (on Windows, the only handle that may write) |
| `<data_dir>/sessions/<folder slug>/<id>.holder` | who that process is: `{name, pid, since}`. It only names the holder in the error another one gets; the lock decides |
| keychain or `<config_dir>/credentials.json` | provider keys; the client reads them and hands them over in `initialize`. The engine also reads the variables a provider names (`ANTHROPIC_API_KEY`, …) and never writes a key anywhere |

A project's hooks, MCP servers, permission rules and environment act on the person's machine, so the
engine reads them only when `trusted` is true; the client asks the person once per folder.
