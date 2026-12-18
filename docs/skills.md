# Skills

A skill is a folder with a `SKILL.md`: instructions for one kind of work, often with examples and scripts
beside them. The agent sees one line of each and reads the rest when a task needs it. You start one yourself
with `/name`.

## Those that come with dae

| Skill | For |
| --- | --- |
| `accessibility` | checking and repairing a page for WCAG 2.2 |
| `compare-variants` | the second attempt at anything you measure |
| `frontend-design` | a page that does not look generated |
| `office-documents` | Word, Excel, PowerPoint and PDF files |
| `react-best-practices` | fast React and Next.js |
| `skill-authoring` | writing a skill |
| `webapp-testing` | trying a local page in a real browser |
| `writing` | prose a person will read |
| `writing-error-messages` | messages that say what to do |

They are part of the program, so they need no network, and lie in `skills/set` of the data folder. An update
of `dae` updates them. One you changed stays as you left it, and one you removed stays away until
`dae skills add <name>` brings it back as it comes. Some need a program of their own, such as Playwright or
LibreOffice; the skill says so, and the agent asks before it installs anything.

## The screen

`/skills` lists all of them: Global, Project, From packages. Below the list stands where the chosen one came
from and at which commit.

Space switches one off or on: one of yours in every folder, one of a project in this folder. What is off
costs the model nothing and does not start. `i` installs, `u` updates, `d` removes, enter puts `/name` into
the prompt.

## Installing one

Ask the agent: "install the pdf skill from anthropics/skills", or "make a skill of what we just did". Or do it
yourself, with `i` on the screen or from a shell:

```bash
dae skills add anthropics/skills/skills/pdf     # a folder of a repository at GitHub
dae skills add someone/skill@v1.2.0             # a tag, a branch or a commit
dae skills add https://example.com/skill.zip    # or .tar.gz, or the address of any git repository
dae skills add ./my-skill
dae skills update                               # all that came from somewhere; or name one
dae skills off writing
dae skills remove pdf
```

First you see what it brings: its description, its files and which of them are programs, where it is from and
at which commit, the rights it wants, the hooks it runs, and its whole `SKILL.md`. Then you are asked. The agent cannot install
one without that question in any mode but the one that asks nothing at all. Nothing of a skill is run while it
is installed. `--yes` answers for a script.

A skill lands in `skills` of your configuration folder and can be used at once in the conversation you
installed it from; conversations open in other terminals keep what they began with. An update that brings a
new or changed program, hook or right asks again; when the skill has hooks or rights, so does any other file
that is not Markdown text. So does one that would undo what you changed, and
`--yes` leaves such a skill alone.

Links inside a skill, paths that lead out of it, and more than 1000 files or 20 MB are refused. git fetches a
repository when it is installed, so what git is signed in to works; without git, only public repositories at
GitHub can be fetched.

## Where skills are read from

Where two have the same name, the first place in this list counts:

1. yours: `skills` in the configuration folder, `~/.claude/skills` and `~/.agents/skills`
2. the project: `.daedalus/skills`, `.claude/skills` and `.agents/skills`, also in the folders above it up to
   the top of the repository
3. the set that comes with `dae`

Skills of a [package](packages.md) carry its name, as in `/checks:lint`, and clash with none.

To share a skill with those who work on a project, put it into `.agents/skills/<name>/SKILL.md` there and
commit it.

## Writing one

```markdown
---
name: release-notes
description: Use when release notes are wanted - reads the commits since the last tag and groups them.
---
1. Find the last tag with `git describe --tags --abbrev=0`.
2. …
```

The description decides whether the agent ever reads the rest: say when to use it, in the words a person would
use, in one line. Keep `SKILL.md` short, and put what is needed only sometimes into files beside it that it
names. `allowed-tools` lists what needs no permission while the skill is in use. The `skill-authoring` skill
knows the rest; ask the agent to write one with it.
