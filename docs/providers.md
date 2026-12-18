# Where the models come from

`dae login` asks in two steps: how the models are paid for, and who provides them. `/login` in a
conversation shows the same three groups in one list, and typing searches it. `dae login <id>` goes straight
to a provider, `dae logout <id>` or `/logout` forgets its key.

## Subscriptions

A plan you already pay for. No model in it is counted as a cost.

| | |
|---|---|
| **ChatGPT Plus/Pro** | You sign in in the browser; there is no key. How much of the plan this program may use, and what is left of it, stands at [chatgpt.com/settings/usage](https://chatgpt.com/settings/usage) |
| **With a key of the plan** | GLM Coding Plan, Kimi Code, MiniMax Token Plan, OpenCode Go, Alibaba Coding Plan and Token Plan, Xiaomi MiMo, Tencent, StepFun, Volcengine Ark, KUAE, SCNet, Ollama Cloud, Synthetic, Chutes, NanoGPT, ClinePass, Umans Code, Poe |

Chinese providers with two sites have a row for each: a key of one is not accepted at the other. The key of
a plan is often another one than the key of the same provider's API.

`dae` says its own name to every provider. Some plans name the programs they are meant for, and this one may
not be among them; the dialog says so where we know of it. Claude Pro and Max, Gemini, Grok and GitHub Copilot
plans are missing: they are not open to the sign-in of other programs. Their models work with an API key.

**Signing in from another machine.** The browser has to reach the machine `dae` runs on. Over SSH it ends at
a page that does not load: copy the address of that page and paste it into `dae`.

## API keys

Paid by the token: Anthropic, OpenAI, OpenRouter, Google Gemini, xAI, DeepSeek, Z.AI, Moonshot, Alibaba, Groq,
MiniMax, Mistral, OpenCode Zen, Vercel AI Gateway, Kilo Gateway, Requesty, Together AI, Fireworks AI, Cerebras,
DeepInfra, Novita AI, SiliconFlow, Nebius, NVIDIA, Baseten, SambaNova, Hugging Face, Venice, ModelScope, Xiaomi
MiMo, StepFun, Volcengine Ark, BytePlus ModelArk, Tencent TokenHub.

A key in the environment under the provider's usual name (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, …) is found
by itself.

## Local models

Ollama, LM Studio, llama.cpp and vLLM are found at their usual ports. **Another server
(OpenAI-compatible)** takes any address, with or without `/v1`, and a key if it wants one. It is written into
`providers` of your `config.json`, where more can be said about it:

```sh
dae config set providers.work '{"label": "Work", "base_url": "https://models.example.com/v1", "api_key_env": "WORK_KEY", "list_models": true}'
dae login work
```

## Models, effort and context

`/model` shows the models of every provider that is ready, with what they cost and how much they read. With
more than nine, typing searches and the arrows choose; ← and → change the effort. Models that cost nothing
stand in a group of their own.

Which efforts a model takes and how large its context is comes from the provider where it says so, and from a
list shipped with `dae` where it does not. Where neither knows, the window is assumed to be small rather than
large. A model's window is the largest it takes, which can be more than is worth filling: of a ChatGPT plan the
last models read 872k tokens, and a long conversation uses the plan up faster. `context_window` and `efforts` of a model in `providers` in `config.json` overrule both.

## When a conversation is summarised

A conversation that fills the window is summarised. `/autocompact` says when:

| | |
|---|---|
| `/autocompact 70%` | at that share of the window, in this conversation |
| `/autocompact 200k` | at that many tokens |
| `/autocompact off` | never by itself; `/compact` does it by hand |
| `/autocompact 70% always` | here and in every new conversation |

Without an argument it offers the choices. The setting for all is `compaction` in `config.json`:
`{"compaction": {"at": 0.7}}`, a share from 0.1 to 1 or a number of tokens from 20000.
