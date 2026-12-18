# In the background

When the last terminal is closed, one small process of `dae` stays: the background service. It keeps programs
running that the agent started, runs what you have scheduled, and has your
[agents in the background](agents.md). Nobody has to start it. The first `dae` that
opens does, without waiting for it, and it starts again when you log in.

```bash
dae service            # whether it runs, what it has, how it starts at login
dae service logs       # what it did
dae service restart    # put the installed program in its place; what runs in it goes on
dae service stop       # end it and what runs in it; the next dae starts it again
dae service disable    # end it, and start it no more; enable takes that back
```

In a conversation, `/services` shows the programs, the schedules and the log, and `/components` has the
service's switches.

## Programs that stay

A development server, a local database, a watcher: ask for it, as in "start the development server and keep it
running". The agent starts it with its `Service` tool, which asks for the same permission as the command would
in the shell. The agent waits until the port answers, so it knows whether the start worked.

A program that fails is started again, up to five times in a row with longer and longer pauses. After that it is
left alone, and the conversation it was started in is told, with the end of its output; if that is not open, the
next terminal says so. A program with a health path counts as failed when it is silent there for a minute. After
a restart of the machine, programs come back with the service.

```bash
dae services                      # what runs, where, for how long
dae services logs dev-server
dae services stop dev-server      # or restart, or remove
```

Of each program's output the last 8 MB are kept.

## Schedules

```
/schedule weekdays 09:00 run the tests and say what fails
/schedule in 2h look whether the deployment is through
/schedule
```

`/schedule` alone lists them: enter shows the runs, `r` runs one now, space switches it off and on, `x` cancels
it. If you write the time in other words, the agent makes the schedule from them. It can also do so by itself, and
asks first wherever your permission mode asks.

Ways to write the time: `every 30m`, `daily 09:00`, `weekdays at 9`, `mon,thu 14:30`, `18:00`, `tomorrow 9am`,
`in 20m`, `2026-12-24 18:00`, or a cron expression such as `0 9 * * 1-5`. It is the clock of the time zone you
were in when you made the schedule.

When a schedule is due and its conversation is open in a terminal, the prompt goes there, behind whatever runs.
Otherwise the service goes on with the conversation by itself, with the folder, the model and the permission mode
it had when you made the schedule. The next `dae` you open says in one line how it went.

Nobody is there to approve anything in such a run. What your mode does not allow by itself is refused, and the
report names it. Each run costs what a message of yours costs.

- A moment that was missed, with the machine off or asleep, is made up for once, however many there were.
  `--late=false` leaves it out instead.
- A schedule never runs twice at once. If the last run still goes on, the next one is left out.
- After five failures in a row it switches itself off and says so. Having no connection does not count.
- A run may take four hours, and two go on at the same time; more wait.

```bash
dae schedule add "weekdays 09:00" "run the tests"    # in this folder, each run a conversation of its own
dae schedule show run-the-tests                      # its latest runs and what they said
dae schedule change --when "daily 08:00" run-the-tests
dae schedule run run-the-tests                       # now; also on, off, cancel
```

`dae schedule --help` has the flags for the name, the model, the permission mode and the time zone.

## Loops

```
/loop 5m look whether the build is through
/loop --until "the tests pass" --max 20 fix the next failing test
/loop stop
```

A loop repeats a prompt in the open conversation, every few minutes or, without a time, when the agent thinks it
is worth another look. It ends when the agent finds the condition met, after `--max` passes (100 if you name
none), after three failures in a row, when you interrupt a pass, or with the terminal. `/loop` alone says how it
stands. Loops do not need the service.

## One conversation, one process

A conversation can be open in one `dae` at a time. A second one is told who has it:

```
dae: this session is open in another dae (process 4711, since 09:12)
```

A schedule whose conversation is busy this way tries again every minute for an hour.

## How it starts at login

`dae` writes an entry of your own account, without administrator rights: a systemd user unit on Linux, a launch
agent on macOS, a value under `Run` in your part of the registry on Windows, where a window may flash up for a
moment. `dae service` names the place. Switching off "Start when you log in" in `/components`, or
`dae service disable`, removes it.

- On a server, a systemd user unit starts with your first login. `loginctl enable-linger` starts it with the
  machine.
- Where there is no systemd, as in most containers, the service starts with the first `dae`.
- `dae -p` never starts the service by itself, and with `CI` set no `dae` does, unless you use a command that
  needs it.
- A service started at login does not know the variables of your shell. If your key is in one, store it with
  `dae login`, or schedules cannot reach the provider.

After `dae update` the service takes the new program within a minute, and what runs in it goes on. If the service
is killed, programs and runs go on too, and the next service finds them.

Its files are in `service` in the data folder, readable only by you: the socket it listens on, its log (two files
of at most 1 MB), and the programs and schedules. It opens no port.
