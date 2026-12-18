# Using dae

## First start

<p align="center"><img alt="The first question: is this a project you created or trust?" src="images/start.png" width="720"></p>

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
is asked for it, and only when that costs at most a fiftieth of the turn; `/config` turns it off.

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
