# Headless mode

`dae -p "prompt"` opens a conversation in the current folder, runs one turn and exits. A prompt on stdin
is read too (`git diff | dae -p "review this"`). `-c` and `-r <session>` continue one instead, in a copy
with `--fork-session`; `--no-session-persistence` keeps nothing. Nobody can be asked, so what would ask is
refused and the agent is told why: allow what the task needs with `--allowedTools "Bash(npm test *)"`.

`--max-turns`, `--max-cost-usd` and `--timeout 10m` bound the run. The agent knows of the last two, and is
asked for its answer shortly before one is reached.

The answer waits for the subagents the agent left working in the background, and has their reports.
Commands it left running in the background are stopped with the run and named in the result.

`--json-schema '{"type": "object", …}'`, or a file with one, makes the answer JSON that fits the schema:
`dae -p "which tests fail?" --json-schema tests.json | jq .failed`. An answer that does not fit goes back
to the agent with what is wrong, three times at most; then the run fails.

`--input-format stream-json` takes one message a line on stdin,
`{"type":"user","message":{"role":"user","content":"…"}}`, and runs a turn for each. Commands in the
background go on from one to the next there.

`--output-format`:

- `text` (default): the final answer on stdout. With `--verbose`, the tool calls on stderr.
- `json`: one object when the turn ends, of type `result`.
- `stream-json`: one object per line as things happen: `init`, `text` (a piece of the answer),
  `tool_use`, `tool_result`, `subagent`, `compaction`, `retry`, `discarded` (a reply, by its `id`, that
  was cut off and is asked for again), `permission`, `question`, `notice`, `connection`, `device` (the
  turn waiting for a device to reconnect, and resuming), with `--verbose` also `thinking` and
  `tool_output` (a running command's output), and last a `result`.

A `result` carries `subtype` (`success`, `error`, `unauthorized`, `unreachable`, `waiting_for_operator`,
`timeout`, `limit`, `interrupted`, `usage`), `is_error`, `result` (the answer), `session_id`, `run_id`,
`exit_code`, `duration_ms`, `tool_calls` and, on failure, `error`. On this machine also `num_turns` (model
requests), `total_cost_usd` (left out when a price is not known), `usage`, `permission_denials` and
`background_commands`: what still ran, each with its `id`, `command` and `state`, `stopped` or `running`.
`receipts` are the [checks](usage.md#checks-and-waits) of the turn: `claim`, `command`, `verified`, `exit_code`
(`null` when it was stopped), `tests_run` and `tests_skipped` when the output tells, `duration_ms`, `digest`
(the SHA-256 of the output), `at`, and `why` when something else than the exit code speaks against the claim.
With `--json-schema` the value itself is in `structured_output`.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | the turn completed |
| 1 | the turn failed or reached a limit, or another error |
| 2 | the command line does not parse, or names what is not there |
| 3 | no key or a refused one, or a server that does not know this device: run `dae login` |
| 4 | the provider or the server could not be reached |
| 5 | on a server, the turn waits for the operator (an approval or a question); the session stays open in the app |
| 124 | `--timeout` ran out; the turn was stopped |
| 130 | interrupted (Ctrl+C, or a stop from elsewhere) |
