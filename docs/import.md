# Going on with a conversation of another agent

`dae` finds the conversations that Claude Code, Codex, Grok and pi keep on this machine, and goes on with a
copy of one. The original is only read: it stays where it is, and the other program can go on with it too.

In a conversation, `/resume` has them on its second page, "From other agents", which Tab opens. Typing
searches, Ctrl+A shows those of every folder, and Enter brings the conversation over and opens it. One of
another folder is brought over as well, and `dae` says how to open it there.

| | |
|---|---|
| `dae import` | choose the agent, the folder and the conversation; in a script, list what there is |
| `dae import <folder>` | choose among those of a folder |
| `dae import <id or words>` | the one with this id, or with these words in its title |
| `dae import --last` | the latest of this folder |
| `dae import --all [folder]` | every one of a folder |
| `--agent claude\|codex\|grok\|pi` | only those of one agent |
| `--again` | copy anew what was brought over before |
| `--json` | the answer as JSON |

Every conversation that was brought over is named with the line that opens it, `dae --resume <id>`. `--json`
gives a list with `agent`, `source_id`, `state` (`imported`, `updated`, `existing` or `went_on`),
`session_id`, `title`, `cwd`, `note`, `command` and, for one that could not be read, `error`. The exit code
is 1 when none could be brought over.

## What comes along

The messages, the title, the folder, the branch and the dates; the model, when a provider set up here
offers the one the conversation was held with; and the tool calls with their results. A command, and
reading, writing, editing and searching files, are the same here and there, so those calls become calls of
the tools of `dae`. The rest, such as the tools of an MCP server, is told in the text: what was called, with
what, and what came of it. A sub-agent is told as its task and its answer, and of the plans the last one.

A summary the other program made stands where it stood: the model reads the summary, and you still see
what was said before it. A conversation that is too long for the model is not cut. It is summarised before
its first turn, as a long one of your own is.

Left out, and named in a note at the end of the conversation:

- the model's thinking, which no provider accepts from another model;
- pictures whose file is gone or broken, and all but the latest 20;
- texts that look like keys or passwords, which are masked.

A call that was interrupted says so to the model, and a torn line in the file is passed over.

## The second time

A conversation that was brought over before is not copied twice. If the original has gone on since, and you
have not gone on with the copy, the new messages are added to it. If both have gone on, `/resume` asks which
you mean, `dae import` names the copy, and `--again` makes another.

## Where they are looked for

`~/.claude/projects`, `~/.codex/sessions`, `~/.grok/sessions` and `~/.pi/agent/sessions`, or where
`CLAUDE_CONFIG_DIR`, `CODEX_HOME`, `GROK_HOME`, `PI_CODING_AGENT_DIR` and `PI_CODING_AGENT_SESSION_DIR` say.
OpenCode and Gemini CLI are not read.
