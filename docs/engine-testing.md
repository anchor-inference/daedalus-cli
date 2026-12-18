# Trying the engine without a model

`dae-engine --script <file>` is the whole engine with one thing replaced: its models say what a JSON
file tells them to. Sessions, tools, the queue, compaction, usage and the session files are the real
ones, so a client can be tested from end to end without a network or a key.

```json
{
  "replies": {
    "main": [
      {"thinking": "look first", "text": "Let me look.",
       "tools": [{"name": "Read", "input": {"path": "a.go"}}]},
      {"text": "It is fine.", "expect": "package main"}
    ],
    "title": [{"text": "Checking a file"}]
  },
  "record": "/tmp/requests.jsonl"
}
```

`replies` holds a queue for each purpose a model is asked for. Every request takes the next one of its
queue; an empty queue answers `(the script has no more replies)`.

| Purpose | Who asks |
|---|---|
| `main` | the conversation, of any session |
| `task` | a subagent. Several at once share the queue, in the order their requests come |
| `compact` | the summary that replaces a long conversation |
| `side` | `btw.ask` |
| `title` | the name of a new session, when `small_model` is set in `config.json` |
| `suggest` | `prompt.suggest`, when the models have a `price` |
| `goal` | the judge of a goal. Its `text` is a verdict, such as `{"verdict": "done", "summary": "It builds."}` |
| `ask` | a tool's question to the small model, such as `WebFetch` puts |
| `refresh` | the engine itself, to keep the cache during a long wait; see `cache_lifetime_ms`. Of its reply only `usage`, `delay_ms` and `error` are used |
| `search` | `WebSearch`, for a model with `"search": true`. Not a request: only `text` is used |

A reply:

| Field | Meaning |
|---|---|
| `thinking`, `text` | streamed word by word, the thinking first |
| `tools` | `[{name, input, id?}]`, the calls the reply ends with. An `agent_id` of `"$agent"` in the input of `Task` is the agent the conversation spoke of last |
| `delay_ms`, `pause_ms` | a wait before the first word, and one before every word |
| `error` | `{reason, message, retry_after_seconds?, after_text?}`: the request fails, before anything is said or, with `after_text`, after the text. `rate_limit`, `timeout`, `overloaded`, `server_error` and `connection` are tried again; `auth`, `billing`, `model_not_found`, `format_error` are not; `context_overflow` makes the engine summarise |
| `usage` | `{input_tokens, output_tokens, cache_read_input_tokens, cache_creation_input_tokens}`, where `input_tokens` is the whole prompt. Without it the tokens are counted, four characters each, and what repeats the beginning of the request before is counted as read from the cache |
| `expect` | a text the last message of the request must contain. If it does not, the turn fails and says so: a tool's result did not arrive as it should have |

`record` is a file every request is added to, one JSON object a line, with its `purpose` and
`session_key`: what the model would have read, in the core's form (`messages`, `tools`, …).

`cache_lifetime_ms` gives the models a prompt cache that forgets what was not read for that long, as
Anthropic's does after five minutes. A short one makes the engine refresh it soon: after four fifths of
that time, while a tool runs. Without it there is no cache to keep.

`tools` are tools of an extension, as an MCP server would bring them: `[{name, description,
input_schema, output, after?}]`. `output` is what every call returns, and `after` the number of model
requests that pass before the tool is there. They are announced to the model and called through
`CallTool`.

`models` replaces the two models there are otherwise, `script/claude-scripted` (a window of 200,000
tokens) and `script/gpt-scripted` (100,000), whose names put them in the families `anthropic` and
`openai`. Its items are the protocol's `Model` without `provider`. A small `context_window` is the way to see a
compaction.

`config.json` in the `config_dir` given to `initialize` is read as always; of a script's engine it
uses everything but `providers`. The engine also reads the `~/.claude` of whoever runs it, with its
hooks, skills and servers: a test sets `HOME` to a folder of its own.

By hand:

```sh
printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol":1,"client":{"name":"sh","version":"0"},"config_dir":"/tmp/dae","data_dir":"/tmp/dae","credentials":{}}}' \
  '{"jsonrpc":"2.0","id":2,"method":"session.open","params":{"cwd":"/tmp","trusted":true,"tools":[],"headless":true}}' \
  '{"jsonrpc":"2.0","id":3,"method":"session.list","params":{}}' \
  | dae-engine --script script.json
```

The engine's own tests (`engine/crates/engine/tests`) hold a small client that does the same.
