# daedalus-cli

An agent for the terminal. `dae` works in the folder it is started in, with the models you bring: a key
for Anthropic, OpenAI, OpenRouter or another provider, or a server of models on this machine. It needs
no account and no server of ours. Two programs do it: `dae-engine` talks to the models and keeps the
conversations, and `dae` (the same binary as `daedalus-cli`) is its screen and its hands.

```sh
cd ~/src/project && dae                    # a conversation in this folder
dae "why does the build fail?"             # the same, with its first message
dae -p "why does the build fail?"          # one turn, the answer on stdout
dae -c                                     # go on with this folder's latest conversation
dae -r                                     # choose one to go on with
dae login                                  # add a provider of models
dae sessions | dae mcp | dae config | dae status | dae doctor | dae update
```

With a [Daedalus server](#with-a-daedalus-server) the agent, its memory and its keys are there, and only
the tools run here.

## First start

The first time, `dae` asks who provides the model. Providers whose key is already in the environment
(`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, …) and model servers that answer on this machine (Ollama, LM
Studio) stand first. A key you type is not shown, is checked with one cheap request and goes into the
system's keychain, or into a file only you can read where there is none. `dae login <provider>` adds
another, `dae logout <provider>` forgets one; `/login` and `/logout` do the same in a conversation, and
`/doctor` shows there what `dae doctor` prints. Other providers are written into the configuration:

```sh
dae config set providers.work '{"label": "Work", "base_url": "https://models.example.com/v1", "api_key_env": "WORK_KEY"}'
dae login work
```

In a folder you have not used before it asks whether you trust the project. Until you do, the project's
own settings can only narrow what is allowed: its allow rules, hooks, variables and MCP servers are left
out. `-p` never asks; it goes on without them and says so.

`/skills` lists the skills and switches one off or on for the folder, as `/mcp` does with servers. After a
turn the empty prompt shows, dim, what you may want to say next, and Tab or → takes it over. The small model
is asked for it, and only when that costs at most a hundredth of the turn; `/config` turns it off.

## What it may do

Shift+Tab goes through the modes, `--permission-mode` starts in one, and `permissions.default_mode` in
the settings makes it yours. A mode changes when you say so, and never what the agent is told or able
to do, except that plan mode is announced to it. A subagent's definition may name a `permissionMode`
(`plan`, `default`, `acceptEdits`), which narrows the mode for that subagent and never widens it.

| Mode | What runs without asking |
|---|---|
| `auto` | everything inside the folder, edits and commands alike (the default) |
| `ask` | reading, and commands that only read |
| `accept-edits` | reading and changes to files; other commands are asked about |
| `plan` | reading; for a command that may change something it asks each time, changes to files are refused until you approve the plan |

In every mode it asks before it reads or changes files outside the folder (`--add-dir` and `/add-dir`
add another), changes protected files (`.git`, shell profiles, its own settings), reads files that
usually hold keys, or starts a program that acts on the whole machine. Deny rules always hold.
`--dangerously-skip-permissions` is the only way to no questions at all; deny rules hold there too.

**This is not a sandbox.** For the file tools the answer is exact. For a shell command it is a reading of
its text, best effort: a script, a variable or a program's own configuration can reach anywhere without
saying so. It keeps an honest agent inside the folder and asks at the right moments. It does not hold
back a hostile one; for that, run `dae` in a container or as another user.

Commands get your environment, keys included, since tests and tools need them. The values of variables
named like a key (`…_API_KEY`, `…_TOKEN`, `…_SECRET`, `…_PASSWORD`) are cut out of what a command printed
before the model sees it. This too stops accidents and not intent.

Rules are written as Claude Code writes them: `Bash(npm test *)`, `Read(./.env)`, `Edit(docs/**)`,
`WebFetch(domain:example.com)`, `mcp__server__tool`. Deny is stronger than ask, ask than allow. A command
line is judged part by part: `a && b` runs by itself only when both are allowed, and one denied part
refuses it. "Don't ask again" writes the rule into `.daedalus/settings.local.json`, which is kept out of
git.

```json
{"permissions": {"allow": ["Bash(npm test *)"], "ask": ["Bash(git push *)"], "deny": ["Read(./.env)"]}}
```

## Settings

JSON files, a later one laid over the one before. Single values: the later wins. Permission rules add up.

1. `~/.claude/settings.json`
2. `config.json` in the configuration folder: yours
3. `.claude/settings.json`, then `.claude/settings.local.json`, in the project
4. `.daedalus/settings.json` (shared with the project), then `.daedalus/settings.local.json` (yours)
5. `--settings` for one run

Claude Code's files are read and never written; `dae config set read_claude_settings false` leaves them
out. `dae config --help` and `dae mcp --help` change ours.

## Conversations

Each is a file on this machine. Prompts you send while the agent works reach it at its next step. `!`
runs a command of yours, `@file` attaches a file. Before a tool changes a file, the file is kept as it
was, so `/rewind` can take back the conversation, the files, or both, or put a summary in place of what
was said before a prompt, or from it on. A file somebody else has changed since is left alone and named. What a shell command changed is not covered: that is what git is for.

`dae -w [name]` works in a git worktree: the last commit once more in a folder of its own, under the
program's data, on the branch `worktree-<name>`. What is not committed here is not in it. On leaving, a
worktree without changes is removed, and one with files changed or commits of its own is kept and named;
`dae -w` with the same name goes on in it.

If the engine dies, the conversation goes on with your next message.

## Installing

On Linux and macOS, into `~/.local/bin` (`PREFIX` names another folder):

```sh
curl -fsSL https://raw.githubusercontent.com/anchor-inference/daedalus-cli/main/scripts/install.sh | sh
```

On Windows, into `%LOCALAPPDATA%\Programs\daedalus-cli`, which it adds to your PATH:

```powershell
irm https://raw.githubusercontent.com/anchor-inference/daedalus-cli/main/scripts/install.ps1 | iex
```

Both take the newest release (`--tag v0.26.0`, or `$env:DAE_TAG` on Windows, another one), for amd64
and arm64, and install two programs that belong together: `daedalus-cli` with its short name `dae`, and
`dae-engine`. On Linux they need no library of the system's and run on any distribution; macOS has to
be 12 or newer.

A release is signed with the project's key, and the scripts install nothing whose signature or checksum
does not hold. The check needs OpenSSL 3 or Perl on Linux and macOS, and on Windows the OpenSSL that Git
for Windows brings. The script prints the key's fingerprint, which must be

```
f75fa5a293fdd55b36c794f4787f7af8646e4dac95e19d74e6288e55c357c285
```

From a clone, `scripts/install.sh --from-source` or `scripts\install.ps1 -FromSource` builds both. That
needs [Go](https://go.dev/dl), [Rust](https://rustup.rs) and a C compiler, and the script says which of
them is missing.

### Updating

```sh
dae update               # the newest release, checked the same way
dae update --check       # only say whether there is one
dae update 0.26.0        # a certain one, older ones too
```

Conversations that are open go on with the version they were started with. Once a day, when you leave a
conversation, `dae` says if there is a newer release; `dae config set update_check false` turns the
question off. `-p` never asks.

### Uninstalling

```sh
rm ~/.local/bin/dae ~/.local/bin/daedalus-cli ~/.local/bin/dae-engine
```

```powershell
Remove-Item -Recurse "$env:LOCALAPPDATA\Programs\daedalus-cli"    # and take it off your PATH in the system's settings
```

`dae logout <provider>` before that takes your keys out of the system's keychain. Settings and
conversations stay in the folders named under [Files and variables](#files-and-variables); delete those
too to keep nothing.

## With a Daedalus server

```sh
dae login http://<host>:<port>             # pair: a code and a QR code to approve in the app or Telegram
dae --server http://<host>:<port>          # a conversation there, its tools in this folder
dae --profile work                         # the same, by the profile's name
dae config set start server                # make the server what a bare `dae` opens
```

The agent, its memory, skills and model keys stay on the server; the tools of a conversation started here
run on this machine, in the folder the client was started in, through one outbound connection. The
client never listens on a port. The contract with the server is [`docs/contract.md`](docs/contract.md).
`DAEDALUS_SERVER`, `DAEDALUS_PROFILE` and `--token` choose the server too.

### Guards

Shift+Tab cycles the guard the executor enforces on this machine. It is the operator's rule, applied
before the server's own policy, and the server cannot override it.

| Guard | What runs without asking |
|---|---|
| `ask` | reads and plainly read-only commands; every write and every other command is asked about here |
| `auto` | everything the server sends (the default) |
| `plan` | reads and read-only commands; writes and other commands are refused |

Start in one with `--guard ask|auto|plan` (`--permission-mode` is the same flag), or set `guard` in the
profile. A command counts as read-only when every program in it is one that cannot change a file (`ls`,
`cat`, `rg`, `grep`, `find` without `-delete` or `-exec`, `git status`, `git log`, `git diff`, …) and
nothing is redirected anywhere but `/dev/null`; anything the client cannot follow counts as a write.

Whatever the guard, a call is held to the session's folder (as written and as the filesystem resolves
it), and the deny list keeps keys and other tools' logins unreadable inside it too. The folder may not
be the home folder or the filesystem's root.

## Headless mode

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
With `--json-schema` the value itself is in `structured_output`.

### Exit codes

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

## Disconnects from a server

If the connection drops mid-turn, the turn pauses on the server and the client reconnects on its own
(1 s doubling to 30 s). A call that was running when the link dropped keeps running here and is never
run twice: the client keeps each call's result for fifteen minutes and tells the server, on
reconnecting, which calls it holds and whether they finished.

If the client itself dies — `kill -9`, the out-of-memory killer — the commands it started die with it
and nothing keeps running unseen. Each command runs in a process group of its own; on Linux the kernel
kills its leader the moment the client goes, and on Linux and macOS a small watchdog (the same program,
started once per client, in a process group of its own) sees the client's end of a pipe close and
hangs up each group still running, killing it two seconds later. On Windows each command's job object
ends its tree when the client's handle to it closes. A command may still have finished, or done part
of its work, before that, so the server reports such a call's outcome as unknown and the agent checks
before trying again.

## Files and variables

| | |
|---|---|
| configuration | `config.json` in the user configuration folder's `daedalus-cli/` (`DAEDALUS_CLI_CONFIG_DIR` moves it) |
| conversations, kept files, full outputs | `~/.local/share/daedalus-cli` on Linux, the application support folder on macOS, `%LOCALAPPDATA%\daedalus-cli` on Windows; `DAEDALUS_CLI_DATA_DIR` moves it |
| `DAE_ENGINE` | the engine to start instead of the `dae-engine` beside `dae` |
| keys, token | the OS keychain (Secret Service through `secret-tool`, the macOS keychain), else `credentials.json` beside the configuration, mode 0600; `DAEDALUS_CLI_CREDENTIAL_STORE=file|keychain|auto` |
| `DAEDALUS_SERVER`, `DAEDALUS_PROFILE` | override the profile's server, choose the profile |
| `DAEDALUS_TOKEN`, `--token` | a token for this run only (the server's API token works for scripts but cannot run tools here) |
| `DAEDALUS_CLI_LOG` | a file to write a debug log to |

## Building

The engine is Rust, in `engine/`; the client is Go and looks for it beside itself, or where `DAE_ENGINE`
says.

```sh
(cd engine && cargo build -p dae-engine)
go build -o dae ./cmd/daedalus-cli
DAE_ENGINE=engine/target/debug/dae-engine ./dae
```

A client built like this calls itself `dev` and takes any engine. The tests that run the real engine use
the one in `engine/target/debug` and are skipped without it, except where `CI` is set.

Both programs have one version, `version` in `engine/Cargo.toml`, and a released client refuses an engine
of another. To release:

1. Change the version there, run `cargo check` in `engine/` so that `Cargo.lock` follows, commit, and push
   the tag `v<version>`. The workflow [`release.yml`](.github/workflows/release.yml) runs the gates,
   builds the engine on three systems for six targets (`scripts/build-engine.sh`), packs it with the
   client and the licences (`scripts/package.sh`), installs, updates and uses each archive where it
   belongs (`scripts/test-install.sh`), and makes a draft.
2. `scripts/sign-release.sh v<version> --publish`, on the machine that has the release key. No workflow
   has it, and an unsigned release installs nowhere.

The steps run by hand as well. This builds, packs and tries out the Linux archive, with
`pip install ziglang cargo-zigbuild` for the static build:

```sh
scripts/build-engine.sh engines linux/amd64
scripts/package.sh engines dist linux/amd64
go run ./scripts/fakerelease dist scripts/test-install.sh
```

The shell and file calls are the Daedalus terminal daemon's own handlers: `internal/ptyd` is a copy of
the daemon's `ptyd/sidechan` and the packages it needs (`internal/config`, `internal/containment`,
`internal/hooks`, `internal/memcap`, `internal/procenv`, `internal/ptyproc`, `proto/events`,
`proto/procstat`), carried here with their history when the client moved out of the Daedalus
repository. Only the import paths differ. A fix to those handlers on one side is a fix to bring to the
other: the daemon serves the same `exec.run` and `fs.*` on the server's machine.
