#!/usr/bin/env python3
"""Write the model snapshot the providers crate embeds (crates/providers/src/models.json).

Windows, prices and effort levels come from models.dev, which tracks the providers' own pages; the
effort a model uses when none is asked for comes from OpenRouter's public listing, which models.dev
does not have. Both can be read from files, so that a change of this script is compared on the same
data. What the two get wrong is put right in OVERRIDES, each entry with the page that says so.
"""

import argparse
import json
import re
import urllib.request
from pathlib import Path

MODELS_DEV = "https://models.dev/api.json"
OPENROUTER = "https://openrouter.ai/api/v1/models"
TARGET = Path(__file__).parent.parent / "crates/providers/src/models.json"

LEVELS = ["none", "minimal", "low", "medium", "high", "xhigh", "max"]
# A reply longer than this is no reply. Some providers state the whole window as the limit, and an
# engine that sets aside that much for the answer has no room left for the question.
LONGEST_REPLY = 131_072

# Variants of a model for one trade, media models, and names that move to another model by
# themselves: a session must not change its model without anybody choosing to.
NEVER = re.compile(
    r"healthcare|legal|cyber|safeguard|gpt-.*-pro$|image|banana|argon|audio|live|omni|deep-research|latest"
    r"|customtools|highspeed|-prime|:|-exp$|preview$|-\d{4}$|-reasoning$"
)

# Our id of a provider: its id at models.dev, the first release date taken, which ids are taken,
# and the prefix of its models at OpenRouter.
PROVIDERS = {
    "anthropic": ("anthropic", "2026-02-01", r"claude-", "anthropic/"),
    "openai": ("openai", "2026-04-01", r"gpt-", "openai/"),
    "xai": ("xai", "2026-04-01", r"grok-", "x-ai/"),
    "google": ("google", "2026-07-01", r"gemini-", "google/"),
    "deepseek": ("deepseek", "2026-01-01", r"deepseek-", "deepseek/"),
    "zai": ("zai", "2026-04-01", r"glm-", "z-ai/"),
    "moonshot": ("moonshotai", "2026-06-01", r"kimi-", "moonshotai/"),
    "alibaba": ("alibaba", "2026-06-01", r"qwen[\d.]+-", "qwen/"),
    "groq": ("groq", "2025-08-01", r".", ""),
    "openrouter": (
        "openrouter",
        "2026-06-01",
        r"(anthropic|openai|google|x-ai|deepseek|moonshotai|z-ai|qwen)/",
        "",
    ),
}

OVERRIDES = {
    # https://platform.claude.com/docs/en/build-with-claude/effort
    "anthropic/claude-opus-5-5": {"default_effort": "medium"},
    "openrouter/anthropic/claude-opus-5.5": {"default_effort": "medium"},
    # https://docs.grok.com/developers/model-capabilities/text/reasoning
    "xai/grok-4.5": {"efforts": ["low", "medium", "high"]},
    "xai/grok-4.3": {"efforts": ["none", "low", "medium"]},
}


def read(source: str) -> dict:
    if source.startswith("https://"):
        request = urllib.request.Request(source, headers={"User-Agent": "dae-models"})
        with urllib.request.urlopen(request, timeout=60) as response:
            return json.load(response)
    return json.loads(Path(source).read_text())


def prices(cost: dict, long_writes: bool) -> dict:
    """A price of nothing for cache writes means that they are counted as plain input."""
    out = {"input": cost["input"], "output": cost["output"]}
    if cost.get("cache_read") is not None:
        out["cache_read"] = cost["cache_read"]
    if cost.get("cache_write"):
        out["cache_write"] = cost["cache_write"]
    if long_writes:
        # https://platform.claude.com/docs/en/build-with-claude/prompt-caching: twice the input.
        out["cache_write_long"] = round(cost["input"] * 2, 6)
    return out


def efforts(entry: dict) -> list[str]:
    """`none` is there when thinking can be turned off, but only beside levels to turn it to."""
    levels, toggle = set(), False
    for option in entry.get("reasoning_options") or []:
        toggle |= option["type"] == "toggle"
        if option["type"] == "effort":
            levels |= set(option["values"]) & set(LEVELS)
    if toggle and levels:
        levels.add("none")
    return sorted(levels, key=LEVELS.index)


def model(provider: str, identifier: str, entry: dict, default: str | None) -> dict:
    out = {
        "id": identifier,
        "label": re.sub(r"^[\w.]+: ", "", entry["name"]),
        "context_window": entry["limit"]["context"],
        "max_output_tokens": min(entry["limit"]["output"], LONGEST_REPLY),
        "efforts": efforts(entry),
        "default_effort": default,
        "images": "image" in entry["modalities"]["input"],
    }
    out.update(OVERRIDES.get(f"{provider}/{identifier}", {}))
    if out["default_effort"] not in out["efforts"]:
        del out["default_effort"]
    cost = entry.get("cost")
    if cost:
        claude = "claude-" in identifier
        out["price"] = prices(cost, claude)
        tiers = [
            {"over": tier["tier"]["size"], **prices(tier, claude)}
            for tier in cost.get("tiers", [])
            if tier["tier"]["type"] == "context"
        ]
        if tiers:
            out["price"]["tiers"] = sorted(tiers, key=lambda tier: tier["over"])
    return out


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--models-dev", default=MODELS_DEV, help="a file or a URL")
    parser.add_argument("--openrouter", default=OPENROUTER, help="a file or a URL")
    arguments = parser.parse_args()
    catalogue = read(arguments.models_dev)
    defaults = {
        row["id"].replace(".", "-"): (row.get("reasoning") or {}).get("default_effort")
        for row in read(arguments.openrouter)["data"]
    }
    lines = []
    for provider, (source, since, taken, prefix) in PROVIDERS.items():
        rows = [
            (entry["release_date"], identifier, entry)
            for identifier, entry in catalogue[source]["models"].items()
            if entry.get("tool_call")
            and entry.get("status") != "deprecated"
            and "text" in entry["modalities"]["output"]
            and entry["release_date"] >= since
            and re.match(taken, identifier)
            and not NEVER.search(identifier)
        ]
        if not rows:
            raise SystemExit(f"{provider}: models.dev has no model that fits")
        rows.sort(key=lambda row: row[1])
        rows.sort(key=lambda row: row[0], reverse=True)
        models = ",\n".join(
            "    " + json.dumps(model(provider, identifier, entry, defaults.get((prefix + identifier).replace(".", "-"))))
            for _, identifier, entry in rows
        )
        lines.append(f'  "{provider}": [\n{models}\n  ]')
        print(f"{provider}: {', '.join(identifier for _, identifier, _ in rows)}")
    TARGET.write_text("{\n" + ",\n".join(lines) + "\n}\n")


if __name__ == "__main__":
    main()
