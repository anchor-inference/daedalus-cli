package tui

import (
	"context"
	"slices"
)

// ProviderKeeper is a backend that runs on this machine and pays for the models with the person's own
// plans and keys.
type ProviderKeeper interface {
	Providers(ctx context.Context) ([]ProviderInfo, error)
	// AddProvider checks a key with one cheap request and stores it in the credential store. An empty
	// key uses what is there: a variable of the environment, a local server that needs none.
	AddProvider(ctx context.Context, id, key string) error
	// SignIn begins a sign-in in the browser, for a provider that SignsIn.
	SignIn(ctx context.Context, id string) (SignInAttempt, error)
	// AddServer looks for models at an address and keeps it. It gives the id it is known by.
	AddServer(ctx context.Context, address, key string) (string, error)
	// RemoveProvider forgets a stored key, a sign-in, or a server the person added.
	RemoveProvider(ctx context.Context, id string) error
}

// OwnAgent is all that only an agent on this machine can do.
type OwnAgent interface {
	ProviderKeeper
	Compactor
	Importer
	ComponentKeeper
	WebSearcher
}

// SignInAttempt is one sign-in under way.
type SignInAttempt interface {
	// URL is the page to open.
	URL() string
	// Paste takes the address the browser ended at, when that ran on another machine.
	Paste(address string) error
	// Wait ends when the browser has answered, and the provider is ready or an error says why not.
	Wait(ctx context.Context) error
	Close()
}

// OwnServer is the id of the row that asks for such a server's address.
const OwnServer = "+server"

// ProviderInfo is one provider of models.
type ProviderInfo struct {
	ID    string
	Label string
	// Group is how it is paid: GroupPlan, GroupAPI or GroupLocal.
	Group string
	// Ready is true when it can be used as things are.
	Ready bool
	// Variable is the environment variable its key is read from, when that is set.
	Variable string
	// Stored is true when its key or its sign-in is in the credential store.
	Stored bool
	// Own is a server the person added.
	Own bool
	// NeedsKey is false for a server on this machine, and where one signs in instead.
	NeedsKey bool
	// SignsIn is true where one signs in in the browser.
	SignsIn bool
	// KeyURL is the page where a person gets a key.
	KeyURL string
	// Note is what a person should know before they choose it.
	Note string
}

// State says where its key comes from, or that it needs none.
func (p ProviderInfo) State() string {
	switch {
	case p.SignsIn && p.Stored:
		return "you are signed in"
	case p.SignsIn:
		return "sign in in the browser"
	case p.Own && p.Ready:
		return "answers"
	case p.Own:
		return "does not answer"
	case p.Variable != "":
		return "uses " + p.Variable + " from the environment"
	case p.Stored:
		return "its key is stored"
	case p.ID == OwnServer:
		return "by its address"
	case p.Ready:
		return "runs on this machine"
	case !p.NeedsKey:
		return "does not answer on this machine"
	}
	return ""
}

const (
	GroupPlan  = "plan"
	GroupAPI   = "api"
	GroupLocal = "local"
)

// ProviderGroup is the providers that are paid in one way.
type ProviderGroup struct {
	Title string
	// Note says in a few words what is in it.
	Note      string
	Providers []ProviderInfo
}

// GroupProviders sorts them by how they are paid, the ready ones first in each. There are always three.
func GroupProviders(providers []ProviderInfo) []ProviderGroup {
	groups := []ProviderGroup{
		{Title: "Subscriptions", Note: "ChatGPT, GLM, Kimi, MiniMax, OpenCode Go, …"},
		{Title: "API keys", Note: "Anthropic, OpenAI, OpenRouter, … by the token"},
		{Title: "Local models", Note: "Ollama, LM Studio, vLLM, any OpenAI-compatible"},
	}
	for _, p := range providers {
		at := max(slices.Index([]string{GroupPlan, GroupAPI, GroupLocal}, p.Group), 0)
		groups[at].Providers = append(groups[at].Providers, p)
	}
	groups[2].Providers = append(groups[2].Providers, ProviderInfo{ID: OwnServer, Label: "Another server (OpenAI-compatible)", Group: GroupLocal})
	for _, g := range groups {
		slices.SortStableFunc(g.Providers, func(a, b ProviderInfo) int {
			switch {
			case a.Ready == b.Ready:
				return 0
			case a.Ready:
				return -1
			}
			return 1
		})
	}
	return groups
}
