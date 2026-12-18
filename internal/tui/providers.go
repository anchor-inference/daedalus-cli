package tui

import "context"

// ProviderKeeper adds and removes model providers: what /login is to an agent that runs on this
// machine and pays for its models with the person's own keys. Like the interfaces of capabilities.go
// it is found by a type assertion.
type ProviderKeeper interface {
	Providers(ctx context.Context) ([]ProviderInfo, error)
	// AddProvider checks a key with one cheap request and stores it in the credential store. An empty
	// key uses what is there: a variable of the environment, a local server that needs none.
	AddProvider(ctx context.Context, id, key string) error
	// RemoveProvider forgets a stored key.
	RemoveProvider(ctx context.Context, id string) error
}

// ProviderInfo is one provider of models.
type ProviderInfo struct {
	ID    string
	Label string
	// Ready is true when it can be used as things are.
	Ready bool
	// Variable is the environment variable its key is read from, when that is set.
	Variable string
	// Stored is true when its key is in the credential store.
	Stored bool
	// NeedsKey is false for a server on this machine.
	NeedsKey bool
	// KeyURL is the page where a person gets a key.
	KeyURL string
}

// State says where its key comes from, or that it needs none.
func (p ProviderInfo) State() string {
	switch {
	case p.Variable != "":
		return "uses " + p.Variable + " from the environment"
	case p.Stored:
		return "its key is stored"
	case p.Ready:
		return "runs on this machine"
	case !p.NeedsKey:
		return "does not answer on this machine"
	}
	return ""
}
