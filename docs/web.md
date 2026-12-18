# The web

The agent has two tools for the web. `WebSearch` finds pages and `WebFetch` reads one. Both work as they are,
without a key. What is below makes the search better, or reads pages that `WebFetch` cannot.

## Who searches

`dae` asks one service after another until one answers:

1. the services you have set up, in your order;
2. the search that the model's own provider has, where it has one;
3. Keenable, which answers without a key.

A service that refuses its key, has no credit left, has reached its limit or does not answer is left for the
next one. A line in the conversation says so once, and the service is asked last for a while: two minutes after
a fault, an hour after a refused key or an empty account, and after a limit as long as the service says, at
least a minute and at most an hour. An answer without results is an answer. The model is told which service the
results are from.

`/websearch` shows the services and how they stand. There you set a key or an address, change the order, switch
one off, and check one with a single search. "Try a search" asks them as the agent would and says who answered
and how long it took; `/websearch <query>` goes straight there. `/components` has the same keys under
"Web search". From a shell:

```bash
dae websearch                                    # the services and how they stand
dae websearch --time week "postgres release"     # ask them as the agent would
dae websearch --service exa "postgres release"   # only this one
dae components set websearch key-exa             # asks for the key, or reads it from the standard input
```

A key is tried with one search before it is stored, with your other keys and never in `config.json`. The order
and the rest are under `components.websearch` in your own `config.json`. A project cannot change them: it could
send your questions to a server of its own.

## The services

| Service | What it needs | Where to get it | Variable | Searches | Reads pages | By time |
|---|---|---|---|---|---|---|
| Brave Search | a key | [dashboard](https://api-dashboard.search.brave.com/app/keys) | `BRAVE_API_KEY` | yes | no | yes |
| Tavily | a key | [app.tavily.com](https://app.tavily.com) | `TAVILY_API_KEY` | yes | yes | yes |
| Exa | a key | [dashboard](https://dashboard.exa.ai/api-keys) | `EXA_API_KEY` | yes | yes | yes |
| Serper | a key | [serper.dev](https://serper.dev/api-key) | `SERPER_API_KEY` | yes | no | yes |
| Perplexity | a key | [console](https://console.perplexity.ai/project/keys) | `PERPLEXITY_API_KEY` | yes | no | yes |
| Firecrawl | a key | [firecrawl.dev](https://www.firecrawl.dev/app/api-keys) | `FIRECRAWL_API_KEY` | yes | yes | yes |
| Jina | a key to search, none to read | [jina.ai](https://jina.ai/?sui=apikey) | `JINA_API_KEY` | yes | yes | no |
| Linkup | a key | [app.linkup.so](https://app.linkup.so) | `LINKUP_API_KEY` | yes | no | yes |
| You.com | a key | [you.com/platform](https://you.com/platform) | `YDC_API_KEY` | yes | no | yes |
| Parallel | a key | [platform](https://platform.parallel.ai) | `PARALLEL_API_KEY` | yes | no | yes |
| Keenable | nothing; a key raises its limit | [console](https://app.keenable.ai/console/api-keys) | `KEENABLE_API_KEY` | yes | yes | yes |
| SearXNG | its component, or the address of one | [below](#searxng) | `SEARXNG_URL` | yes | no | yes |
| The model's own | a model whose provider searches | | | yes | no | asked for in words |

A key in its variable is used as well; a stored one goes before it. All of them can be limited to some sites or
kept from some, and `dae` takes out what does not fit in case a service takes that for a wish.

DuckDuckGo is not among them. It has no public interface for this, and its page answers a program once and then
asks it to prove that it is a person. SearXNG and Keenable are the ways to search without a key.

A service gets the query, and the sites and the time when the agent limits them. Nothing else of yours goes
there. Requests say that they come from `dae/<version>`.

Firecrawl can be run by oneself. Its address goes into `config.json`:
`{"components": {"websearch": {"addresses": {"firecrawl": "http://127.0.0.1:3002"}}}}`.

## Pages that WebFetch cannot read

`WebFetch` reads a page by itself. It runs no scripts and is nobody's browser, so some pages are empty to it and
some refuse it. For those you can choose a reader in `/websearch`: Firecrawl, Jina, Tavily, Exa or Keenable.
Without one, nothing is sent anywhere and the agent is told why the page could not be read.

The reader is asked only after `WebFetch` has failed: the page refused it, was empty, was a PDF or did not
answer. It is not asked about a page that does not exist. Addresses in your own network are never sent to it,
nor are the hosts in `web.allow_hosts`. The agent sees who read the page and why.

## SearXNG

[SearXNG](https://docs.searxng.org) is a search engine you run yourself. It asks Google, Bing, Brave,
DuckDuckGo, Yahoo and Wikipedia and puts their answers together, without an account and without a bill.
`/components` installs it, or `dae components install searxng`.

It needs Python 3.10 to 3.14 with `venv`, or [uv](https://docs.astral.sh/uv), which brings a Python of its own.
On Debian and Ubuntu, `sudo apt install python3-venv` is enough. About 40 MB are downloaded and 130 MB used.
The program is one fixed version, and it and every package are checked against digests that came with `dae`.

It starts with the first search that needs it, which then takes a few seconds, listens on this machine alone,
and serves every `dae` that runs. A minute after the last has closed it ends. It asks the engines from your own
address and the way a browser does. After many searches they may refuse it for some minutes, and then the next
service answers.

SearXNG is free software under the AGPL. `dae` downloads it and does not change or contain it.

An instance you run already works too: give its address in `/websearch` or in `SEARXNG_URL`. Its
`settings.yml` must list `json` under `search.formats`.
