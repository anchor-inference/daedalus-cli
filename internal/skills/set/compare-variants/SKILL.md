---
name: compare-variants
description: Use before the second attempt at anything you measure - speed, size, a benchmark, a pass rate, a prompt. Keeps results comparable and builds on the winner.
---
# Variants you can compare

Work in which you change something and measure what it does goes wrong in the same three ways:

- the code that gave a number is edited afterwards, so the number means nothing any more;
- the command changes between attempts, so two results cannot be compared;
- every attempt starts from the first state, so wins never add up.

Git branches hold the variants, one fixed command measures them, and a table holds the results.

## The two rules

**1. A branch freezes once a run has answered it.** A variant tries one idea. When a run has given the
number it was after, good or bad, never edit that branch again: branch a child from it. A poor result
is a result, not a reason to go back and adjust.

A run that died (out of memory, a missing dependency, a typo, a timeout) answered nothing. Fix the
branch in place and run it again. After two such runs in a row on one variant, stop and ask the person:
if the same failure meets a second variant, it is the setup that is wrong. Where the question itself is
about memory or time, the crash is the answer.

**2. The command is fixed.** One command measures everything: the same entry point, data, seeds,
environment and machine. Variants differ only in committed code. Wanting another command means asking
another question, with a baseline of its own.

## The shape

```
FLAT FAN (wrong)      CHAIN (wrong)      ROUNDS (right)
base                  base               base
├ a ├ b ├ c … ├ n     └ a                └ round 1: the options of one decision
                        └ b                ├ lru
                          └ c              └ arena (won)
                                             └ round 2, on top of the winner
                                               ├ batch 8
                                               └ batch 32
```

Within a round stand the options of one decision. The next round starts from the winner of the last,
never from the baseline. To make X a child of Y, name what Y established that X builds on; if you
cannot, they are siblings.

## The loop

1. **Baseline.** Commit the starting state and write the command down. Run it several times: the spread
   of those runs is the noise, and a difference smaller than that is no difference.
2. **One round.** List the open options of one decision, each a concrete change.
3. **Branch** each option off the round's parent and commit only what the option is about.
   `git worktree add` keeps them side by side without touching the person's working tree.
4. **Measure** one variant at a time. Two at once on one machine measure each other.
5. **Decide.** It answered nothing: repair it. It is no better than the noise: take the next option.
   A clear win: it is the parent of the next round.
6. **Stop** when the goal is met, or after about three results in a row that gain nothing.

Keep the table in a file beside the work and fill it in as each run ends, from its output:

| variant | parent | commit | what it changes | result | verdict |
|---|---|---|---|---|---|

At the end give the person that table, the recommended branch and the command, so that they can repeat
it. Remove worktrees and branches you made only when they agree.
