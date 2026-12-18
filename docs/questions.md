# Questions that can wait

The agent asks in two ways. What it cannot go on without stops the work and takes the place of the prompt:
you answer, and it goes on. What it can go on without (which of two names reads better, whether an old
script may go) it leaves for you and works on, on an assumption it names.

Such a question is drawn where it was asked, and from then on a count stands in the line under the prompt:

```
⏵⏵ auto mode on · 2 questions in /questions · shift+tab to cycle
```

It does not ring, does not take the prompt and does not hold a turn. The line at the end of a turn says the
same once more.

## Answering

`/questions` shows those that wait, also while the agent works:

```
  Questions

  ✔ Which name reads better for the new flag?                          --cwd

  ☐ May scripts/old-release.sh go?
    Nothing calls it since 0.2, but it is the only place that names the old bucket.
    ❯ 1. Type something else
      2. You decide
      3. Put it aside

    Send 1 answer
```

Under a question stand what hangs on it, the answers the agent offers, a row for your own words, *You decide*,
which leaves it to the agent, and *Put it aside*, which says that you do not want to deal with it. ↑ and ↓ go
through all of it, a number chooses, Tab goes to the next question. One question alone is sent with its
answer; of several, all you have answered are sent together with the last row, and the others go on waiting.
Esc closes the list and keeps what you have chosen so far.

The answers reach the agent as one message, each beside its question: at its next step while it works, and
with a turn of their own when it has finished. Questions you only put aside begin no turn; it reads that
with your next message.

## How long they wait

- At most six at once. The agent is told which wait when it wants to ask a seventh.
- It takes a question back when it has found the answer itself, and the count goes down.
- When you stop a turn, the questions of that turn go with it.
- They are kept with the conversation: after `dae -c` or `/resume` they are there again, and `/rewind` to before
  a question takes it away.
- `dae -p` has nobody to ask, so the agent has no such questions there. Subagents do not ask either; they
  put what is open into their report.
- They are answered in the terminal. The app, when it follows a conversation of this machine, does not show
  them yet.

On the side of the agent these are the tools `SideQuestion` and `DropSideQuestion`, which cost one line each at
the beginning of a conversation until one is used. [How the engine keeps them](engine-design.md).
