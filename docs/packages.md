# Packages

A package brings several things at once: skills, slash commands, agents, hooks and MCP servers. It is a git
repository or a folder in the format of Claude Code's plugins, so what is published for Claude Code works
here.

## Installing

```bash
dae add obra/superpowers                           # a repository at GitHub
dae add someone/tools@v1.2.0                       # a tag, a branch or a commit
dae add anthropics/claude-plugins-official hookify # one of many that a repository lists
dae add ./my-package                               # a folder, or the address of a git repository or an archive
dae packages                                       # what is installed, from where, and what of it runs
dae packages update                                # all, or name one
dae packages off hookify
dae packages remove hookify
```

`/packages` in a conversation does the same: `i` installs, `u` updates, `d` removes, space switches.

Before anything is installed you see what the package brings, and first of all what will run on your machine
with your account: every hook with its command or address, also those of a single skill, every MCP server with
its command or address, the defaults of the settings these are given, the tools a skill or command may use
without asking, and the programs among its files. The part of `dae` that will use the files reads them for
this, so nothing can be in use that was not shown. What it cannot read is named and not used. Then you are
asked. `--yes` answers for a script. Nothing of a package runs while it is installed, and no dependencies are
installed for it.

**A package can do what you can do.** A hook runs by itself, at the moment it names, without a question.
Look at the commands, and at the page of whoever publishes it.

The commit is written down, and only `update` fetches another one. When an update brings a new or changed
hook, server, right, default or program, it shows them and asks again. In a package with hooks, servers or
rights any other file may be what they lead to, so there every new or changed file asks, except Markdown text
that none of them names. Other changes are taken over. What turns up in the folder of a package after the
installation is not used: the engine reads the list you agreed to.

A package that is off brings nothing and runs nothing. Removing one deletes its files and whatever it kept.

## Using one

What a package brings carries its name, so nothing clashes: the skill or command `lint` of `checks` is
`/checks:lint`, its agent `critic` is `checks:critic`, its server `db` gives tools named
`mcp__plugin_checks_db__…`. Single skills are switched on `/skills`. The conversation you installed it from has all
of it at once; those open in other terminals keep what they began with.

Some packages read settings. `dae packages` names the variables; give them in `env` of your `config.json`:

```json
{"env": {"CLAUDE_PLUGIN_OPTION_LEVEL": "3"}}
```

A key does not belong in that file. Set such a variable in your environment before you start `dae`.

## What is not used

`dae` says so when a package has any of it: language servers, output styles, themes, monitors, workflows,
channels, settings, programs in `bin/`, hooks of the kinds `prompt` and `agent` and for events `dae` does
not have, and packed MCP servers (`.mcpb`). Entries of a marketplace that come from npm or are made by a
command are refused, since to fetch them would run a program. Other packages a package asks for are named
and not installed.

## Publishing one

Any of these folders makes a package, and none is needed:

```text
my-package/
  .claude-plugin/plugin.json      its name, version and description
  skills/<name>/SKILL.md          skills
  commands/<name>.md              slash commands
  agents/<name>.md                agents
  hooks/hooks.json                hooks
  .mcp.json                       MCP servers
```

```json
{"name": "checks", "version": "1.0.0", "description": "Runs the linters after every edit"}
```

Without that file the name is that of the folder or the repository. A name has letters, digits, dots,
hyphens and underscores. The manifest may name other paths for each part, all within the package.

A hook looks like this:

```json
{"hooks": {"PostToolUse": [{"matcher": "Edit|Write", "hooks": [
  {"type": "command", "command": "\"${CLAUDE_PLUGIN_ROOT}\"/lint.sh"}]}]}}
```

`${CLAUDE_PLUGIN_ROOT}` is the folder of the package and changes with every version; keep what should last
in `${CLAUDE_PLUGIN_DATA}`. Both also stand in the environment of hooks and servers, and may be used in the
text of skills, commands and agents. `userConfig` in the manifest declares settings; their values come as
`${user_config.<key>}` and as `CLAUDE_PLUGIN_OPTION_<KEY>`.

To publish several from one repository, list them in `.claude-plugin/marketplace.json`:

```json
{"name": "my-packages", "plugins": [
  {"name": "checks", "source": "./plugins/checks", "description": "Runs the linters after every edit"},
  {"name": "diagrams", "source": {"source": "github", "repo": "someone/diagrams", "ref": "v2.1.0"}}]}
```

Try it from the folder before you publish it: `dae add ./my-package`, change a file, `dae packages update`.
Tag your releases, so that `@v1.0.0` can be asked for. Keep programs few and readable: people see a list of
them and are asked again whenever one changes; with hooks or servers, at every new version.

The whole format is described in
[Claude Code's plugin reference](https://code.claude.com/docs/en/plugins-reference).
