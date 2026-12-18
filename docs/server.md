# With a Daedalus server

```sh
dae login http://<host>:<port>             # pair: a code and a QR code to approve in the app or Telegram
dae --server http://<host>:<port>          # a conversation there, its tools in this folder
dae --profile work                         # the same, by the profile's name
dae config set start server                # make the server what a bare `dae` opens
```

The agent, its memory, skills and model keys stay on the server; the tools of a conversation started here
run on this machine, in the folder the client was started in, through one outbound connection. The
client never listens on a port. The contract with the server is [`docs/contract.md`](contract.md).
`DAEDALUS_SERVER`, `DAEDALUS_PROFILE` and `--token` choose the server too.

## Guards

Shift+Tab cycles the guard the executor enforces on this machine. It is the operator's rule, applied
before the server's own policy, and the server cannot override it.

| Guard | What runs without asking |
|---|---|
| `ask` | reads and plainly read-only commands; every write and every other command is asked about here |
| `auto` | everything the server sends (the default) |
| `plan` | reads and read-only commands; writes and other commands are refused |

Start in one with `--guard ask|auto|plan` (`--permission-mode` is the same flag), or set `guard` in the
profile. A command counts as read-only when every program in it is one that cannot change a file (`ls`,
`cat`, `rg`, `grep`, `find` without `-delete` or `-exec`, `git status`, `git log`, `git diff`, …) and
nothing is redirected anywhere but `/dev/null`; anything the client cannot follow counts as a write.

Whatever the guard, a call is held to the session's folder (as written and as the filesystem resolves
it), and the deny list keeps keys and other tools' logins unreadable inside it too. The folder may not
be the home folder or the filesystem's root.

## Disconnects

If the connection drops mid-turn, the turn pauses on the server and the client reconnects on its own
(1 s doubling to 30 s). A call that was running when the link dropped keeps running here and is never
run twice: the client keeps each call's result for fifteen minutes and tells the server, on
reconnecting, which calls it holds and whether they finished.

If the client itself dies — `kill -9`, the out-of-memory killer — the commands it started die with it
and nothing keeps running unseen. Each command runs in a process group of its own; on Linux the kernel
kills its leader the moment the client goes, and on Linux and macOS a small watchdog (the same program,
started once per client, in a process group of its own) sees the client's end of a pipe close and
hangs up each group still running, killing it two seconds later. On Windows each command's job object
ends its tree when the client's handle to it closes. A command may still have finished, or done part
of its work, before that, so the server reports such a call's outcome as unknown and the agent checks
before trying again.
