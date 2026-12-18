# What the agent may do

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
usually hold keys, or starts a program that acts on the whole machine, among them `dae` itself when it
installs a skill, a package or an MCP server. Deny rules always hold.
`--dangerously-skip-permissions` is the only way to no questions at all; deny rules hold there too. With
`--permission-mode` beside it the conversation begins in that mode, and shift+tab reaches the other.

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
refuses it. Rules for `WebFetch` hold for the pages of [the browser](browser.md) as well. "Don't ask again"
writes the rule into `.daedalus/settings.local.json`, which is kept out of git.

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
