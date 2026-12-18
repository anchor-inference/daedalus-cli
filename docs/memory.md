# Memory

The agent knows in later conversations what it learnt in earlier ones: who you are and how you want the
work done, and what was decided in a project. It is on by default.

Say "remember that I want short answers" or "forget that the freeze ends in March". The agent also keeps
a fact by itself when you correct how it works, when something is decided that no file says, or when it
learns where something lies outside the project. Each time a quiet line in the conversation says so:

```
▪ Remembered: Wants the result first, in a few plain sentences
```

## Where it is

Each fact is a Markdown file of its own.

| Facts | Folder |
|---|---|
| about you, the same everywhere | `memory` in the configuration folder (`~/.config/daedalus-cli` on Linux) |
| of one project | `memory/<project>-<number>` in the data folder (`~/.local/share/daedalus-cli` on Linux) |

`/memory`, under Switches, names both. The facts of a project are found again from every worktree of its
repository. They do not lie in the repository: what you tell your agent is not for everyone who clones it.

```markdown
---
name: short-answers
description: Wants the result first, in a few plain sentences
kind: preference
created: 2026-03-02
updated: 2026-03-02
conversation: 01a28ac9-c86c-726b-bc3f-49291ae4ad87
---

Wants the result first, in a few plain sentences.

Why: reads on the phone between meetings.
```

`kind` is `person`, `preference`, `project` or `reference` (where something is). You can write such a file
yourself; a plain text without the head does as well, and its first line is then its description.

## `/memory`

Four pages: the facts about you, those of this project, the files of instructions (`AGENTS.md`,
`CLAUDE.md` and the like, which you write and which are read whole in every conversation), and the
switches. Typed letters search names, descriptions and texts. Enter opens a fact in your editor, Ctrl+D
forgets it and Ctrl+Z brings it back. What was forgotten stays in a folder `deleted` beside the others
for 30 days, also when the agent was the one to forget it.

The switches turn memory off for good (`dae config set components.memory.enabled false` does the same) or
for the open conversation, which then stays without it when you take it up again. No fact is deleted by
either.

## What the model gets

The names and descriptions stand at the beginning of a conversation, one line each, at most 6,000
characters of them; what does not fit is counted, and found by a search. The agent reads the whole of a
fact when it needs it. Without any fact memory costs about 300 tokens, and 200 more when no other
component has tools outside the model's list. Each fact adds about 20.

The beginning stays as it is while a conversation goes on, because a change would make the provider read
all of it anew. What you change in `/memory` the agent is told with your next message. A conversation that
is opened again, cleared or summarised begins with the facts as they are then.

Several conversations may write at once. A fact that another one, or you, changed in the meantime is not
written over: the agent is shown what it says now and puts the two together. Subagents can look facts up
and cannot write any, since they see only a part of the conversation. A run with `--no-session-persistence` reads
memory and keeps nothing.

The agent is told to keep nothing secret, and a text with something in it that looks like a key is
refused. Passwords it should use belong in [secrets](secrets.md).
