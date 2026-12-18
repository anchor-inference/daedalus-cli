// models writes engine/crates/providers/src/more-models.json: what is known of the models of the
// providers that models.json, which is kept by hand, says nothing of. The facts are those of
// https://models.dev (MIT licence). Run it at the repository's root before a release:
//
//	go run ./scripts/models [a saved api.json]
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
)

const (
	source = "https://models.dev/api.json"
	target = "engine/crates/providers/src/more-models.json"
	// newest is how many models of one provider are kept. Routers have hundreds and list them
	// themselves.
	newest = 30
	// longest is the longest reply asked for. Some servers take a reply's whole limit out of the
	// window before the first word.
	longest = 131_072
)

// providers are the ids here and those of models.dev, with whether tokens there cost money: those of
// a plan are paid already.
var providers = []struct {
	id, theirs string
	priced     bool
}{
	{"zai-plan", "zai-coding-plan", false},
	{"kimi-plan", "kimi-code-plan-global", false},
	{"minimax-plan", "minimax-coding-plan", false},
	{"opencode-go", "opencode-go", false},
	{"alibaba-coding-plan", "alibaba-coding-plan", false},
	{"alibaba-token-plan", "alibaba-token-plan", false},
	{"xiaomi-plan", "xiaomi-token-plan-sgp", false},
	{"tencent-token-plan", "tencent-token-plan-intl", false},
	{"tencent-coding-plan", "tencent-coding-plan", false},
	{"stepfun-plan", "stepfun-ai-step-plan", false},
	{"volcengine-plan", "volcengine-coding-plan", false},
	{"kuae-plan", "kuae-cloud-coding-plan", false},
	{"scnet-plan", "scnet-token-plan", false},
	{"ollama-cloud", "ollama-cloud", false},
	{"synthetic", "synthetic", false},
	{"chutes", "chutes", false},
	{"nano-gpt", "nano-gpt", false},
	{"cline-pass", "cline-pass", false},
	{"umans", "umans-ai-coding-plan", false},
	{"minimax", "minimax", true},
	{"mistral", "mistral", true},
	{"opencode", "opencode", true},
	{"vercel", "vercel", true},
	{"kilo", "kilo", true},
	{"together", "togetherai", true},
	{"fireworks", "fireworks-ai", true},
	{"cerebras", "cerebras", true},
	{"deepinfra", "deepinfra", true},
	{"novita", "novita-ai", true},
	{"siliconflow", "siliconflow", true},
	{"nebius", "nebius", true},
	{"nvidia", "nvidia", true},
	{"baseten", "baseten", true},
	{"sambanova", "sambanova", true},
	{"huggingface", "huggingface", true},
	{"venice", "venice", true},
	{"modelscope", "modelscope", true},
	{"xiaomi", "xiaomi", true},
	{"stepfun", "stepfun-ai", true},
	{"volcengine", "volcengine", true},
	{"byteplus", "byteplus", true},
	{"tencent", "tencent-tokenhub", true},
}

// wires are the APIs of a server that has several, by the package models.dev names for a model. Only
// OpenCode's addresses are known here for more than one.
var wires = map[string]string{"@ai-sdk/anthropic": "anthropic", "@ai-sdk/openai": "responses"}

// passed over are the same models again on other terms, and models that are no use to an agent.
var passedOver = regexp.MustCompile(`(?i)[-:](spot|flex|thinking|batch|legal)\b|-us$|-us-|@|uncensored|abliterat|audio|translat|safeguard`)

type model struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	ReleaseDate string `json:"release_date"`
	ToolCall    bool   `json:"tool_call"`
	Modalities  struct {
		Input, Output []string
	} `json:"modalities"`
	Limit struct {
		Context, Output int64
	} `json:"limit"`
	Reasoning []struct {
		Type   string `json:"type"`
		Values []any  `json:"values"`
	} `json:"reasoning_options"`
	Cost     *cost `json:"cost"`
	Provider struct {
		NPM string `json:"npm"`
	} `json:"provider"`
}

type cost struct {
	rates
	Tiers []struct {
		rates
		Tier struct {
			Type string `json:"type"`
			Size int64  `json:"size"`
		} `json:"tier"`
	} `json:"tiers"`
}

type rates struct {
	Input      float64  `json:"input"`
	Output     float64  `json:"output"`
	CacheRead  *float64 `json:"cache_read,omitempty"`
	CacheWrite *float64 `json:"cache_write,omitempty"`
}

type tier struct {
	Over int64 `json:"over"`
	rates
}

type price struct {
	rates
	Tiers []tier `json:"tiers,omitempty"`
}

type entry struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	ContextWindow   int64    `json:"context_window"`
	MaxOutputTokens int64    `json:"max_output_tokens"`
	Efforts         []string `json:"efforts,omitempty"`
	Images          bool     `json:"images,omitempty"`
	Price           *price   `json:"price,omitempty"`
	Wire            string   `json:"wire,omitempty"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "models:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	raw, err := read(args)
	if err != nil {
		return err
	}
	var known map[string]struct {
		Models map[string]model `json:"models"`
	}
	if err := json.Unmarshal(raw, &known); err != nil {
		return err
	}
	var out bytes.Buffer
	out.WriteString("{\n")
	for i, p := range providers {
		entries := entries(known[p.theirs].Models, p.priced, strings.HasPrefix(p.id, "opencode"))
		if len(entries) == 0 {
			return fmt.Errorf("models.dev names no model of %s", p.theirs)
		}
		fmt.Fprintf(&out, "  %q: [\n", p.id)
		for j, e := range entries {
			line, err := json.Marshal(e)
			if err != nil {
				return err
			}
			fmt.Fprintf(&out, "    %s%s\n", line, comma(j, len(entries)))
		}
		fmt.Fprintf(&out, "  ]%s\n", comma(i, len(providers)))
	}
	out.WriteString("}\n")
	return os.WriteFile(target, out.Bytes(), 0o644)
}

func comma(i, n int) string {
	if i < n-1 {
		return ","
	}
	return ""
}

func read(args []string) ([]byte, error) {
	if len(args) > 0 {
		return os.ReadFile(args[0])
	}
	resp, err := http.Get(source)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", source, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func entries(models map[string]model, priced, wired bool) []entry {
	var fit []model
	for _, m := range models {
		// Gemini's own API is not spoken here, and a router passes its models on in no other.
		if m.ToolCall && m.Status != "deprecated" && slices.Contains(m.Modalities.Output, "text") &&
			m.Limit.Context >= 32_768 && m.Provider.NPM != "@ai-sdk/google" && !passedOver.MatchString(m.ID) {
			fit = append(fit, m)
		}
	}
	slices.SortFunc(fit, func(a, b model) int {
		return cmp.Or(strings.Compare(b.ReleaseDate, a.ReleaseDate), strings.Compare(a.ID, b.ID))
	})
	var out []entry
	for _, m := range fit[:min(len(fit), newest)] {
		e := entry{ID: m.ID, Label: m.Name, ContextWindow: m.Limit.Context, Images: slices.Contains(m.Modalities.Input, "image")}
		e.MaxOutputTokens = min(m.Limit.Output, longest, m.Limit.Context/2)
		if m.Limit.Output == 0 {
			e.MaxOutputTokens = min(32_768, m.Limit.Context/2)
		}
		e.Efforts = efforts(m)
		if wired {
			e.Wire = wires[m.Provider.NPM]
		}
		if priced && m.Cost != nil {
			e.Price = &price{rates: m.Cost.rates}
			for _, t := range m.Cost.Tiers {
				if t.Tier.Type == "context" {
					e.Price.Tiers = append(e.Price.Tiers, tier{Over: t.Tier.Size, rates: t.rates})
				}
			}
		}
		out = append(out, e)
	}
	return out
}

// efforts are the levels a model takes, from the least. A model whose thinking is only switched on and
// off has none: everybody has another switch.
func efforts(m model) []string {
	var out []string
	for _, level := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"} {
		for _, option := range m.Reasoning {
			if option.Type == "effort" && slices.Contains(option.Values, any(level)) {
				out = append(out, level)
			}
		}
	}
	return out
}
