# Goals

`/goal all tests of the store pass` sets a goal. The agent works toward it on its own, for as many turns
as it takes. After every turn a small judge, a model of its own, reads the goal beside the end of the
conversation and says one of four things:

- it is not reached yet, and this is the next step. The next turn begins with it;
- it is reached, and this is what shows it. The agent saying so is not enough: the tests have to have run;
- it cannot be reached, and why;
- only you can answer this. Write the answer, and the work goes on.

What it said stands in the conversation as a short note. The line above the prompt shows the state, the
turns, the time and the cost, the judge's own requests included. Before it judges, the judge waits for
subagents and commands that still work in the background. A command that still runs after five minutes is
taken for a server.

A good goal says how one can see that it is reached: "`npm test` passes and the two tests about
reconnects are among them" rather than "fix the tests". It may name files with `@`.

## While it runs

Type as usual: what you say steers the work and does not end the goal. A question for your permission
waits for you as always. The judge never sends the agent into something destructive, costly or public that
the goal does not ask for; it asks you.

| | |
|---|---|
| Esc | stops the turn and pauses the goal |
| `/goal` | shows it: pause, resume, change, clear, limits |
| `/goal pause` | pauses after the running turn |
| `/goal resume` | goes on, with the limits counted anew |
| `/goal clear` | forgets it; the conversation stays |
| `/goal limits` | changes its limits, or those of new goals when there is none |

A conversation you take up again still has its goal, paused: it never begins to spend by itself.

## Limits

A goal pauses by itself after 20 turns, 3 hours, $5 or 3 turns in a row that only talked, whichever comes
first, and says which. `/config` changes that for all new goals. In `config.json`, where 0 is no limit:

```json
{"goal": {"turns": 20, "minutes": 180, "cost_usd": 5, "quiet_turns": 3}}
```

Money counts only where a model has a price. A subscription has none, so there the turns and the time hold.

The judge is the small model (`small_model` in `config.json`, else the provider's own small one). A
conversation with a weak one gets weak verdicts.

## In scripts

`dae -p --goal "<text>"` works until the goal is reached or pauses, and its exit code says which:
[headless mode](headless.md).
