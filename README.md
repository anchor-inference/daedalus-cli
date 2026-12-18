<h1 align="center">dae</h1>

<p align="center">
  <b>A coding agent for your terminal. Any model, your own keys, nothing in between.</b><br>
  A fast Rust engine, a screen that is pleasant to look at, and a small bill.
</p>

<p align="center">
  <a href="https://github.com/anchor-inference/daedalus-cli/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/anchor-inference/daedalus-cli/actions/workflows/ci.yml/badge.svg?branch=main"></a>
  <img alt="Linux, macOS, Windows" src="https://img.shields.io/badge/Linux%20%C2%B7%20macOS%20%C2%B7%20Windows-a998ff">
  <a href="LICENSE"><img alt="MIT licence" src="https://img.shields.io/badge/licence-MIT-5fddbb"></a>
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#first-minutes">First minutes</a> ·
  <a href="#what-it-does">What it does</a> ·
  <a href="#how-it-compares">How it compares</a> ·
  <a href="#documentation">Documentation</a>
</p>

<p align="center"><img alt="dae finds two bugs in a small project, fixes them and runs the tests again" src="docs/images/session.png" width="820"></p>

`dae` works in the folder you start it in: it reads the code, changes files, runs commands and tells you
what it did. It talks straight to the provider you choose, or to a model on your own machine. There is no
account to make and no server of ours.

## Install

**Linux and macOS**

```sh
curl -fsSL https://raw.githubusercontent.com/anchor-inference/daedalus-cli/main/scripts/install.sh | sh
```

**Windows** (PowerShell)

```powershell
irm https://raw.githubusercontent.com/anchor-inference/daedalus-cli/main/scripts/install.ps1 | iex
```

That is all: in the next terminal you open, `dae` starts in any folder. The script needs nothing but what the
system has, asks for no password, puts the programs into your own folder and that folder on your PATH, and installs
a release only if it carries the project's signature. Updating is `dae update`.
[Other versions and folders, uninstalling, building from source](docs/installing.md).

## First minutes

```sh
cd ~/src/project
dae
```

The first time it asks three things, all answered with the arrow keys: whether you trust this folder, where
the models come from, and whether you want the standard settings. Where the models come from can be a subscription you already have (ChatGPT, GLM, Kimi, MiniMax, OpenCode
Go and more), an API key, or a model server of your own: [all providers](docs/providers.md). A key that is
already in your environment (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, …) or a server running on this machine is
found by itself. A key you type is checked and goes into the system's keychain.

Then say what you want done. A few things worth knowing from the start:

| | |
|---|---|
| `/` | the commands: `/model`, `/rewind`, `/diff`, `/usage`, `/compact`, … |
| `@file` | attach a file or a folder; pictures can be pasted |
| `!command` | run a command yourself, where the agent sees what came out |
| `Shift+Tab` | how much it may do without asking |
| `Esc` | stop it; press it twice to go back to an earlier prompt, files included |
| `/components` | what `dae` can do beyond the plain agent: switch it on and off, or install more |
| `?` | all the keys |

```sh
dae "why does the build fail?"         # open with a first message
dae -c                                 # go on with the latest conversation here
dae -r                                 # choose one to go on with, also one of another agent
dae agents                             # every conversation of this machine on one screen
dae -p "which tests are slow?"         # one answer on stdout, for scripts
git diff | dae -p "review this"
```

## What it does

**Any model.** Anthropic, OpenAI, Google Gemini, xAI, DeepSeek, Z.AI, Moonshot, Alibaba, Groq and
OpenRouter with your key; Ollama, LM Studio, llama.cpp and vLLM on your machine; anything else that speaks
one of their protocols. `/model` changes it in the middle of a conversation.

**A small bill.** A conversation starts at about five and a half thousand tokens, instructions, tools and all, and
grows only at its end, so that the provider's cache pays for most of it. What it cost so far stands under the prompt,
and `--max-cost-usd` puts a limit on it.

**You decide how far it goes.** Four modes, from asking about every change to working by itself inside the
folder. Outside the folder, in files with keys and in your shell's settings it asks in every one of them.

<p align="center"><img alt="In ask mode a change to a file is shown as a diff before it is made" src="docs/images/question.png" width="720"></p>

**Everything can be taken back.** Each file is kept as it was before the agent changed it. `/rewind`
returns the files, the conversation, or both, to any of your prompts.

**It works toward a goal.** `/goal all tests of the store pass`, and it goes on turn after turn until a judge,
a model of its own, has seen that it is so. [Goals](docs/goal.md)

**It asks without stopping.** What it can go on without it leaves for you as a question and works on. You
answer when you like. [Questions](docs/questions.md)

**It can prove what it says.** For a claim such as "the tests pass" it has a tool that runs the command and
judges by how it ended, not by what the agent makes of it: `✔ Verified · 12 tests` or `✘ Not verified`.
`/status` lists them.

**It remembers.** How you want the work done and what was decided in a project is there in the next
conversation, each fact in a file you can read and change. [Memory](docs/memory.md)

**It works when no terminal is open.** A development server it started stays up, "every weekday at nine, run
the tests" does that, and a loop repeats a prompt while you watch. One small process does this, and one switch
ends it. [In the background](docs/background.md)

**Several agents at once.** `dae --bg "find out why the tests are slow"` starts one without a terminal, if you
like in a git worktree of its own. `dae agents` shows all of them on one screen: who works, who is done and who
needs an answer, which you give right there. [Several agents](docs/agents.md)

<p align="center"><img alt="The list of agents: one waits for a permission, one is at work in a worktree, two are done; beside it the conversation of the first" src="docs/images/background-agents.png" width="820"></p>

**Subagents** work side by side, each with a context of its own, on parts of a task or in the background.

<p align="center"><img alt="Three subagents review the code, the tests and the README at the same time" src="docs/images/agents.png" width="720"></p>

**What you do not want stays out.** `/components` switches each of these parts on and off and installs more; an
installation goes on in the background while you work. [Components](docs/components.md)

<p align="center"><img alt="The components, with SearXNG being installed" src="docs/images/components.png" width="720"></p>

**A web search that works at once**, without a key. Add Brave, Tavily, Exa, Serper and others with yours, or
install a SearXNG of your own. [The web](docs/web.md)

**A browser, if you want one.** It opens the page it has just built, clicks through it and reads the console. It
uses the Chrome you have, with a profile of its own. [The browser](docs/browser.md)

**Speak instead of typing**, if you want. Hold a key, and the words appear in the prompt. They are recognised on
your machine and no sound leaves it. [Voice](docs/voice.md)

**Secrets it can use and not see.** The command gets the password; the model and the conversation do not.
[Secrets](docs/secrets.md)

**Skills and packages.** A few good skills come with it. Ask it to install another, or add a package that was
made for Claude Code: `dae add obra/superpowers`. [Skills](docs/skills.md), [packages](docs/packages.md)

**At home beside other agents.** It reads `CLAUDE.md` and `AGENTS.md`, skills, agents, hooks, MCP servers and
permission rules where you already have them, and never writes to them. It also goes on with a conversation you
began in Claude Code, Codex, Grok or pi. [How](docs/import.md)

**Made for scripts too.** `dae -p` with text, JSON or a stream of events, an answer that fits a JSON schema,
limits on time, turns and money, and [exit codes](docs/headless.md#exit-codes) that mean something.

**And** a plan mode, git worktrees (`dae -w`), commands in the background, `/btw` for a question aside,
themes, vim keys, your own status line and key bindings, and a plain mode for screen readers.

**With the Daedalus app** (optional). `/remote-control` shows a conversation in the
[Daedalus](https://github.com/anchor-inference/daedalus) app, where you can follow it, answer its questions and
go on with it from a phone. It needs a Daedalus newer than 1.0.0-rc.6.2. `dae` can also be
[the terminal of a Daedalus server](docs/server.md).

## How it compares

The same model (Claude Sonnet 5.5, medium effort) in five agents, on 28 tasks of Terminal-Bench 2, two tries each:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/cost-dark.svg">
  <img alt="Cost of a solved task: Pi $0.070, dae $0.073, OpenCode $0.073, Claude Code $0.100, Ouroboros $0.226" src="docs/images/cost-light.svg">
</picture>

`dae` solves as many as Claude Code for about a quarter less, and was the quickest on average. Pi and OpenCode cost
the same as `dae`, within chance. On 15 harder tasks `dae` and Pi were the cheapest again, and nobody solved half. [How it was measured, what it does not show, and every task](docs/benchmark.md).

## Safety

In its default mode `dae` runs commands inside your project without asking, as a colleague at your keyboard
would. It keeps an honest agent inside the folder and asks at the right moments; **it is not a sandbox** and does
not hold back a hostile one. For code you do not trust, start it in a container. What each mode allows, and
how rules are written: [permissions](docs/permissions.md).

Nothing is collected. Besides your provider, `dae` contacts GitHub once a day to see whether there is a newer
release, and `dae config set update_check false` ends that. When the agent searches the web, the query goes to
the service that answers: one you have set up, your provider, or else [Keenable](docs/web.md#who-searches).
What you install is downloaded from where it is published.

## Documentation

- [Using dae](docs/usage.md): first start, conversations, worktrees, where things are kept
- [Where the models come from](docs/providers.md): subscriptions, API keys, local models, effort and context
- [Installing](docs/installing.md): options, updating, uninstalling, how a release is checked
- [What the agent may do](docs/permissions.md): modes, rules, settings files
- [Components](docs/components.md): what can be switched off or installed
- [Goals](docs/goal.md), [questions that can wait](docs/questions.md), [memory](docs/memory.md)
- [Several agents at once](docs/agents.md), [in the background](docs/background.md): programs that stay, schedules, loops
- [The web](docs/web.md), [the browser](docs/browser.md), [voice](docs/voice.md)
- [Skills](docs/skills.md), [packages](docs/packages.md), [secrets](docs/secrets.md)
- [Going on with a conversation of another agent](docs/import.md)
- [Headless mode](docs/headless.md): scripts and CI
- [With a Daedalus server](docs/server.md)
- [The benchmark](docs/benchmark.md): method, tasks, results
- [Building and releasing](docs/building.md), and for those who change it:
  [the engine](docs/engine-design.md), [its protocol](docs/engine-protocol.md), [its tests](docs/engine-testing.md),
  [the contract with the server](docs/contract.md)

`dae --help` and `/help` say the rest.

## Licence

[MIT](LICENSE)
