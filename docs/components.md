# Components

Some of what `dae` can do beyond the plain agent is a component: it can be switched off, has settings of its
own, and a few have to be downloaded first. The agent gets the tools of a component while it is on, and does
not see those of one that is off or not installed.

## The screen

`/components` in a conversation shows all of them on the left and the chosen one on the right;
`/components browser` opens one. The arrows move, enter goes to the right side and changes what is chosen
there, space switches a component on and off from the list, esc goes back. The mouse does the same. In a
narrow window the two sides come one after the other.

A key or a password is never shown: the row says whether one is stored, enter replaces it, ctrl+d forgets it.

## Installing

An installation is a process of its own. It goes on when you close the screen, the conversation or the
terminal, and a line above the prompt says how far it is, also in another `dae` you open meanwhile. When it
is done, the open conversation says so and the agent has the tools at once. A conversation that began with no
component on and no MCP server has no way to new tools; there the notice says that the next one has them.

Cancel stops it. What was downloaded stays, and the next try goes on from there. Every download is checked
against a digest that came with `dae`, or a signature. When it fails, the screen says why and where the log is.
Remove deletes the component from this machine and keeps its settings.

## Setting up

The first start asks for a provider of models, and then whether the standard settings will do. They switch on
what needs nothing from you, and leave out what has to be downloaded. "Choose yourself" goes through the
components: what is on, and what to install while you begin. `dae setup` asks all of it again at any time;
the standard settings there put every switch back and change nothing else.

The background service is on unless you switch it off. Other components need it, so the setup and the screen
list what you lose without it before they do.

`dae -p`, a start without a terminal and one with `CI` set are never asked anything. They use the standard
settings, or yours.

## From a shell

```bash
dae components                                # what there is and how it stands
dae components status browser                 # one of them with its settings
dae components install browser                # with its progress; Ctrl+C stops it
dae components install --background browser   # comes back at once
dae components cancel browser
dae components set browser enabled off
dae components remove --yes browser
```

`list` and `status` take `--json`. `status` ends with 0 when the component is ready and with 1 when it is not,
so `dae components status browser || dae components install browser` does what it says. Otherwise 0 is done, 1
failed, 2 a wrong command, 130 interrupted. Where nobody can be asked, what loses something needs `--yes`.

A secret is never an argument, since other programs of the machine can read those:
`dae components set speech key` asks for it, or reads it from the standard input.

The switches and settings are under `components` in your `config.json`, the secrets with the other keys, and
the progress and log of each installation in `installs` in the data folder.
