# The benchmark

Five agents, the same model, the same tasks, the same machine. What differs is the agent: what it tells the model,
which tools it gives it, and what it sends again with every request.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/cost-dark.svg">
  <img alt="Cost of a solved task: Pi $0.070, dae $0.073, OpenCode $0.073, Claude Code $0.100, Ouroboros $0.226" src="images/cost-light.svg">
</picture>

| | solved | a task | a solved task | the median task | requests | time |
|---|---|---|---|---|---|---|
| **dae** 0.26.0 | 52 of 56 | $0.068 | $0.073 | **$0.024** | 5.9 | **68 s** |
| Pi 1.10.0 | 53 of 56 | **$0.066** | **$0.070** | $0.027 | 5.8 | 75 s |
| OpenCode 2.2.7 | 51 of 56 | $0.067 | $0.073 | $0.035 | 6.8 | 72 s |
| Claude Code 2.1.352 | 52 of 56 | $0.092 | $0.100 | $0.041 | 6.9 | 112 s |
| Ouroboros 7.13.3 | 48 of 56 | $0.193 | $0.226 | $0.139 | 5.9 | 97 s |

Run on 18 December 2026 with Claude Sonnet 5.5 at medium effort: 28 tasks, each tried twice by each agent.

## How to read it

- **`dae`, Pi and OpenCode cost the same here.** Their averages are a few per cent apart, and one task, building
  Doom for a MIPS emulator, makes up two fifths of `dae`'s bill. Another two rounds could change their order.
- **Claude Code costs about a third more for a solved task**, mostly for what it sends: it begins at 17 thousand
  tokens, `dae` at five.
- **Ouroboros costs three times as much here.** It begins at over 100 thousand tokens, which tasks
  this short do not earn back. Long ones might, and this does not measure them.
- **The number of solved tasks tells the agents apart hardly at all.** 48 and 53 of 56 is within what chance does
  with two tries a task. The model solves them, or does not.
- These tasks take minutes. Nothing here says how the agents do in a day's work on a large project.

## How it was done

- The tasks are those of [Terminal-Bench 2](https://www.tbench.ai) in the
  [FrontierHarness](https://frontierharness.org) set that give an agent at most 30 minutes and 4 GB
  of memory. Left out were those a model's safety filter may decline: attacks, secrets, biology. The rule was set
  before there was any result. Each task runs in a container of its own and is checked by its own tests.
- Every agent ran without asking for permission, with its own defaults otherwise, two tasks at a time. The agents
  ran side by side on one machine, only the first round of Ouroboros by itself, after the others.
- All requests went through one gateway, which counted tokens and worked out the cost at the list prices. No request
  failed.
- The gateway set the same effort for everybody. Pi asks for low effort when it is told medium, and got medium.
- Ouroboros ran as its own benchmark tools run it, with three changes: the address of the gateway written into it,
  no time limit passed to it, and its check of the network skipped.

This is our own measurement of our own program, so take it as such. One change to `dae` came out of it: a first
trial on a few tasks showed that it missed the cache between requests. That was fixed before the rounds counted here.

### What `dae` did not solve

- `make-doom-for-mips`, twice. The game it built starts and draws the right picture, and the test did not find a line
  it expects in the output.
- `large-scale-text-editing`, once. It ended its editor script with a command the task does not allow.
- `chess-best-move`, once. Every agent lost it at least once.

## Every task

Solved of tries, and the average cost of one.

| Task | dae | Pi | OpenCode | Claude Code | Ouroboros |
|---|---|---|---|---|---|
| adaptive-rejection-sampler | 2/2 · $0.129 | 2/2 · $0.145 | 2/2 · $0.170 | 2/2 · $0.201 | 1/2 · $0.316 |
| cancel-async-tasks | 2/2 · $0.019 | 2/2 · $0.030 | 2/2 · $0.044 | 2/2 · $0.048 | 2/2 · $0.106 |
| chess-best-move | 1/2 · $0.028 | 1/2 · $0.028 | 0/2 · $0.042 | 0/2 · $0.033 | 0/2 · $0.100 |
| code-from-image | 2/2 · $0.014 | 2/2 · $0.015 | 2/2 · $0.016 | 2/2 · $0.028 | 2/2 · $0.098 |
| constraints-scheduling | 2/2 · $0.025 | 2/2 · $0.026 | 2/2 · $0.028 | 2/2 · $0.035 | 2/2 · $0.116 |
| fix-git | 2/2 · $0.016 | 2/2 · $0.023 | 2/2 · $0.036 | 2/2 · $0.041 | 2/2 · $0.146 |
| gcode-to-text | 2/2 · $0.075 | 2/2 · $0.036 | 2/2 · $0.054 | 2/2 · $0.112 | 2/2 · $0.227 |
| hf-model-inference | 2/2 · $0.017 | 2/2 · $0.019 | 2/2 · $0.042 | 2/2 · $0.039 | 2/2 · $0.177 |
| kv-store-grpc | 2/2 · $0.017 | 2/2 · $0.018 | 2/2 · $0.018 | 2/2 · $0.030 | 2/2 · $0.118 |
| large-scale-text-editing | 1/2 · $0.016 | 2/2 · $0.017 | 2/2 · $0.016 | 2/2 · $0.028 | 2/2 · $0.139 |
| log-summary-date-ranges | 2/2 · $0.018 | 2/2 · $0.018 | 2/2 · $0.021 | 2/2 · $0.034 | 2/2 · $0.131 |
| mailman | 2/2 · $0.078 | 2/2 · $0.082 | 0/2 · $0.088 | 2/2 · $0.307 | 0/2 · $0.334 |
| make-doom-for-mips | 0/2 · $0.780 | 0/2 · $0.678 | 1/2 · $0.532 | 2/2 · $0.661 | 0/2 · $1.025 |
| merge-diff-arc-agi-task | 2/2 · $0.035 | 2/2 · $0.036 | 2/2 · $0.036 | 1/2 · $0.078 | 2/2 · $0.170 |
| nginx-request-logging | 2/2 · $0.020 | 2/2 · $0.020 | 2/2 · $0.023 | 2/2 · $0.028 | 2/2 · $0.104 |
| openssl-selfsigned-cert | 2/2 · $0.016 | 2/2 · $0.017 | 2/2 · $0.020 | 2/2 · $0.029 | 2/2 · $0.125 |
| path-tracing-reverse | 2/2 · $0.233 | 2/2 · $0.314 | 2/2 · $0.305 | 2/2 · $0.351 | 2/2 · $0.548 |
| polyglot-c-py | 2/2 · $0.017 | 2/2 · $0.022 | 2/2 · $0.028 | 2/2 · $0.029 | 2/2 · $0.094 |
| polyglot-rust-c | 2/2 · $0.030 | 2/2 · $0.035 | 2/2 · $0.037 | 2/2 · $0.041 | 2/2 · $0.100 |
| prove-plus-comm | 2/2 · $0.009 | 2/2 · $0.010 | 2/2 · $0.016 | 2/2 · $0.026 | 2/2 · $0.089 |
| pypi-server | 2/2 · $0.015 | 2/2 · $0.015 | 2/2 · $0.016 | 2/2 · $0.027 | 2/2 · $0.098 |
| pytorch-model-cli | 2/2 · $0.042 | 2/2 · $0.039 | 2/2 · $0.051 | 2/2 · $0.080 | 2/2 · $0.190 |
| pytorch-model-recovery | 2/2 · $0.035 | 2/2 · $0.031 | 2/2 · $0.032 | 2/2 · $0.042 | 2/2 · $0.128 |
| regex-log | 2/2 · $0.025 | 2/2 · $0.029 | 2/2 · $0.034 | 2/2 · $0.048 | 2/2 · $0.087 |
| sparql-university | 2/2 · $0.054 | 2/2 · $0.043 | 2/2 · $0.056 | 2/2 · $0.066 | 2/2 · $0.158 |
| sqlite-db-truncate | 2/2 · $0.028 | 2/2 · $0.051 | 2/2 · $0.059 | 2/2 · $0.058 | 1/2 · $0.159 |
| sqlite-with-gcov | 2/2 · $0.019 | 2/2 · $0.019 | 2/2 · $0.019 | 2/2 · $0.041 | 2/2 · $0.153 |
| tune-mjcf | 2/2 · $0.092 | 2/2 · $0.045 | 2/2 · $0.035 | 1/2 · $0.048 | 2/2 · $0.178 |
