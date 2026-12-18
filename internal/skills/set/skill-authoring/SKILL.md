---
name: skill-authoring
description: Use when a skill for the agent has to be written, improved, or looked into because it does not start - SKILL.md, its front matter and description, installing it.
---
# Writing a skill

A skill is a folder with a `SKILL.md`. Of every skill only the name and the description stand in the
conversation; the text is read when a task fits the description, and the other files only when the text
sends the reader to them. Write for that order.

## Before you write

- What will the person say when they need it? Collect five to ten real phrases.
- What does the agent get wrong without it? Try the task once without the skill. Write down only what
  would have prevented the mistakes you saw; what any good agent knows already is ballast.
- Is it a skill at all? A rule for all work in one project belongs in its `AGENTS.md`. A step that must
  happen every time belongs in a hook.

## The file

```markdown
---
name: release-notes
description: Use when release notes or a changelog entry are wanted - reads the commits since the last tag and sorts them for users.
---
# Release notes

1. `git describe --tags --abbrev=0` gives the last tag; read the commits since.
2. ...
```

| Field | Meaning |
|---|---|
| `name` | lower case letters, digits and hyphens, at most 64; the same as the folder |
| `description` | at most 1024 characters, better under 160 |
| `disable-model-invocation: true` | only the person starts it, with `/name` |
| `user-invocable: false` | only the agent starts it |
| `allowed-tools` | tools used without a question while it works, such as `Bash(git log *)` |
| `argument-hint` | shown after `/name`; the text takes `$ARGUMENTS`, `$1`, `$2` |
| `paths` | files that make the agent look at it, such as `**/*.sql` |

`${CLAUDE_SKILL_DIR}` in the text stands for the skill's own folder: use it to name a script.

## The description decides

It is all that is seen before the skill starts. Begin with when to use it, in the words people use, with
file endings and messages where they matter. Do not describe the steps: an agent that has read them there
may never open the text. Every conversation pays for it, so leave out everything that does not help the
choice.

- Good: `Use when a PDF has to be read, filled in or merged - text, tables, forms, scans.`
- Bad: `Helps with documents.`
- Bad: `Opens the PDF, then extracts the text, then formats the result.`

## The text

- Put what matters most first. Keep it under 500 lines; most skills need fewer than 100.
- Give orders, facts, one good example and a check that shows the work is done. No introductions.
- Say why where a rule looks odd: a reason is followed more surely than capital letters.
- Move what only some tasks need to `references/<topic>.md` and say in the text when to open it. Do not
  chain references to each other.
- Put a fragile, repeated operation into `scripts/` and name the command that runs it. Nothing is run
  when a skill is installed, so the text has to say what must be there.
- Paths with forward slashes; nothing that is out of date next month.

## Putting it in place

- For every project of the person: the tool `InstallSkill`. Give it `content` with the whole `SKILL.md`,
  or `source` with the folder in which you wrote several files. It can be used at once.
- For one project, with everybody who works on it: write it to `.agents/skills/<name>/SKILL.md` there.

## Trying it

1. Ask for the task in the words of the person, without the name of the skill. Does it start?
   `/skills` shows whether it is there and switched on.
2. Ask for something near it that it is not for. Does it stay away?
3. Read what the agent did with it. A step it left out is unclear or comes too late in the text.

When it does not start, the description lacks the words that were said, or another skill claims the same
work. When it starts and is not followed, shorten it before you add to it.
