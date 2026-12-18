# Several agents at once

An agent in the background is a conversation without a terminal. It works on while you do something else, waits
when it needs you, and can be opened in any terminal at any time.

```bash
dae --bg "find out why the tests are slow"      # start one here; any flags of a conversation go with it
dae --bg -w "move the settings to TOML"         # in a git worktree of its own
dae agents                                      # all conversations of this machine, on one screen
```

In a conversation, `/agents` opens the same screen, and `/background` lets the conversation you are in go on
without you: the terminal is free, and the agent takes up what it was doing. A command that runs at that moment
is stopped, and the agent is told so. `/background run all the tests` gives it something to do as well.

It goes on with what the conversation has at that moment: the model, the permission mode, the folders and rules you
added or took back. The same holds whenever it is started again later. `dae -r` gives them back too, unless the
command line says what the agent may do.

## The screen

It lists what lives on this machine now: the conversations open in terminals, the agents in the background and
the runs of [schedules](background.md#schedules). Each says what it is doing, for how long, and what it has cost.
Those that wait for you are on top. In a window of 100 columns or more, the chosen conversation is beside the
list, live.

| Key | |
|---|---|
| up, down | choose one |
| enter | open it over the whole window |
| tab | go to the conversation beside the list: answer its question, write to it |
| ctrl+z, or left on an empty prompt | back to the list; the agent goes on |
| n | start a new one: the task, the folder, the model, the permission mode, a worktree if you like |
| i | interrupt its turn |
| x | stop it; once more, and again to be sure, takes it off the list |
| g | let one go on that was interrupted |
| / | search |
| f | group by folder, or by state again |
| d | the definitions of agents a task can be given to |
| esc | leave the screen |

An open agent is a conversation like any other, with the same keys and commands. Several terminals can have it
open at once, and whoever answers first answers for all. `dae -r` on a conversation that an agent in the
background has opens it there. `dae agents list` prints the list, for scripts and where there is no terminal.

## When one needs you

It waits, for as long as it takes. Every open `dae` says so in one line, and your terminal shows a notification if
you are looking at another window. The same happens when one is done or has failed. If no terminal is open then,
the next one says it.

This is the difference from a schedule: there nobody is expected, so what needs you is refused.

## After a restart

With the machine off, or after `dae service stop`, no agent works. Those that were at it are shown as
interrupted, and none goes on by itself: `g` lets one go on where it was. `dae service restart` and updates do
not disturb them.

An agent that has had nothing to do for half an hour gives its memory back. It stays in the list, and opening it
starts it again.

## Good to know

- Four work at once, and more wait for their turn. One that waits for you does not count. `/components` has the
  number, under "Agents in the background".
- Each costs what any conversation costs. `--max-cost-usd` sets a limit, and `--goal` gives it a
  [goal](goal.md) to work toward.
- In a folder you have not trusted yet, an agent in the background leaves out the project's own settings, hooks
  and MCP servers, since nobody is asked. Start `dae` there once.
- A worktree stays as long as its agent is in the list. When you delete the agent and nothing was changed, the
  worktree goes too; otherwise it is kept, and the screen says where. Files that git ignores count as changes.
- `/loop` works in the background as well, and keeps the agent's process. A loop of your terminal ends with
  `/background`, and has to be begun again there.
- Deleting an agent does not delete its conversation: `dae sessions` still has it.
- The agent asks you before it starts another one this way, in every permission mode but bypass.
- It needs the [background service](background.md). `dae service disable` stops all of them.
