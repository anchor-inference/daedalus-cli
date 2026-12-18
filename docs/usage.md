# Using dae

## First start

<p align="center"><img alt="The first question: is this a project you created or trust?" src="images/start.png" width="720"></p>

The first time, `dae` asks where the models come from: a subscription (ChatGPT, GLM, Kimi, MiniMax, OpenCode
Go and others), an API key, or a model server of your own. Providers whose key is already in the environment
(`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, …) and servers that answer on this machine (Ollama, LM Studio) stand
first. A key you type is not shown, is checked with one cheap request and goes into the system's keychain, or
into a file only you can read where there is none. `dae login` adds another, `dae logout <provider>` forgets
one; `/login` and `/logout` do the same in a conversation, and `/doctor` shows there what `dae doctor` prints.
[All providers, models, effort, and when a conversation is summarised](providers.md).

Then it asks whether the standard settings will do, or you choose what is on and what is installed. `dae setup`
asks both again, and [`/components`](components.md) changes the second at any time.

The agent searches the web without a key. `/websearch` adds services, puts them in order and tries them:
[the web](web.md).

In a folder you have not used before it asks whether you trust the project. Until you do, the project's
own settings can only narrow what is allowed: its allow rules, hooks, variables and MCP servers are left
out. `-p` never asks; it goes on without them and says so. The git commands `dae` runs by itself, such as
those for `-w`, start nothing the repository names either: no hooks, no file monitor, no filters, so files kept
by Git LFS stay pointers. What the agent runs with git is git as you know it.

`/skills` lists the [skills](skills.md), switches one off or on, and installs others. `/packages` does so for
[packages](packages.md), which bring skills, commands, agents, hooks and MCP servers, such as the plugins
for Claude Code. `/mcp` switches servers for the folder. After a
turn the empty prompt shows, dim, what you may want to say next, and Tab or → takes it over. The small model
is asked for it, and only when that costs at most a fiftieth of the turn; `/config` turns it off.

The agent [remembers](memory.md) what it learnt in earlier conversations; `/memory` shows it. Passwords and
tokens it may use and not see are in [`/secrets`](secrets.md).

You can [speak](voice.md) your prompts once `dae components install voice` has brought what it takes.

## Conversations

Each is a file on this machine. Prompts you send while the agent works reach it at its next step. `!`
runs a command of yours, `@file` attaches a file. Before a tool changes a file, the file is kept as it
was, so `/rewind` can take back the conversation, the files, or both, or put a summary in place of what
was said before a prompt, or from it on. Text under the mouse that unfolds is underlined: a click shows the
rest. A file somebody else has changed since is left alone and named. What a shell command changed is not covered: that is what git is for.

The agent leaves small questions that can wait and works on; `/questions` answers them. [More](questions.md).

`/resume` lists the conversations of this folder, and with ctrl+a those of every folder. What you type is
looked for in the titles and in all that was said and done: every word must occur, in any order, and
`"words in quotes"` stand together. `dae sessions --search "retry header" --all` does the same in a shell. The
agent can do it too, when you speak of earlier work: it searches all conversations, with the folder and the
days as limits, and reads around what it found. It can also read the part of the present conversation that a
summary has replaced. What looks like a key is cut out of what it gets to see there.

A piece of work can go to a subagent, which starts with an empty memory and ends with a report. The agent can
write to it again: it goes on with all it has read, and one that still works in the background reads the
message at its next step. On the screen that is a call of its own, marked *continued*. The last twenty can
be written to, until `dae` ends. `quick` is a subagent for one question on the small model: to sum up or check
a text or a file. `d` in `/agents` lists them all.

Several conversations can work at once, also without a terminal: [agents in the background](agents.md), which
`/agents` shows on one screen.

`/goal <text>` lets the agent work turn after turn until something is reached: [goals](goal.md).

`dae -w [name]` works in a git worktree: the last commit once more in a folder of its own, under the
program's data, on the branch `worktree-<name>`. What is not committed here is not in it. On leaving, a
worktree without changes is removed, and one with files changed or commits of its own is kept and named. Files
that git ignores count too, such as a build or results. Another `dae` in the same worktree keeps it as well;
`dae -w` with the same name goes on in it.

A conversation you began with Claude Code, Codex, Grok or pi can be gone on with here: `dae import`, or the
second page of `/resume`. [What comes along](import.md).

If the engine dies, the conversation goes on with your next message.

Programs that stay after the conversation, prompts at a set time (`/schedule`) and prompts that repeat (`/loop`)
are described in [In the background](background.md).

## Checks and waits

When the agent says that something is so, it can prove it with `Verify`: a claim in one sentence, and a
command that succeeds only when it is true. What came of it stays in the conversation as a receipt:

```text
● Check(The tests of the store pass)
  ⎿  ✔ Verified · 12 tests · 1 skipped · 3s
     $ go test ./internal/store/... -count=1 -v
```

Only exit code 0 counts, and not when a test runner ran no test. A failure anywhere in a pipe is a failure,
and a command that does not end in time (ten minutes, or up to an hour if the agent says so) is stopped and
has proved nothing. The tests are counted from the summaries of pytest, unittest, Cargo, Jest, Vitest, Node
and `go test -v`; from another runner the exit code counts alone. `ctrl+o` shows the output and its SHA-256,
`/status` lists the checks of the conversation, and [`dae -p`](headless.md) has them in its result.

`WaitFor` waits for one thing instead of asking again and again: the end of a background command or a line it
prints, a line in a log file, the end of a process, a file, or a TCP port that accepts connections, here or on
another machine. The agent waits up to ten minutes where it is, and `ctrl+b` sends the wait to the background.
A longer one, up to a day, starts there. It stands among the background commands, and its end wakes the agent.

Permissions, hooks and the tool lists of agents take `Verify` for what it is, a `Bash` command. Waiting for a
file or a log asks as reading it does, and a port of another machine is asked about unless the mode allows it.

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
