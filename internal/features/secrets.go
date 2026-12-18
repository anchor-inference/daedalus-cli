package features

import (
	"context"
	"fmt"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
)

// Secrets is the component of internal/secrets. It stands here because the hands use that package, and
// a component is made of hands.
type Secrets struct{ Keeper *secrets.Keeper }

var _ feature.Tooled = Secrets{}

func (Secrets) Info() feature.Info {
	return feature.Info{ID: "secrets", Title: "Secrets", Summary: "Passwords and tokens the agent can use and not see",
		Description: "You give a password or a token a name. The agent knows the name and what it is for, and writes a variable in a command; only the process of that command has the value. Where it comes back in an output, in a file or from a server, «secret:name» stands in its place.\n\n" +
			"It costs nothing while there are none, and about 170 tokens at the beginning of a conversation from the first on.\n\n" +
			"It does not protect from a command that sends the value somewhere else. The question before a command says which secret it uses."}
}

func (s Secrets) State(context.Context) feature.State {
	list, err := s.Keeper.List()
	if err != nil {
		return feature.State{Condition: feature.Broken, Text: err.Error()}
	}
	text := fmt.Sprintf("%d kept", len(list))
	if len(list) == 0 {
		text = "None kept"
	}
	return feature.State{Condition: feature.Ready, Text: text}
}

func (s Secrets) Settings(context.Context) []feature.Setting {
	return []feature.Setting{{Key: "open", Label: "Your secrets", Kind: feature.Open, Value: "/secrets"}}
}

func (Secrets) Set(_ context.Context, key string, _ any) error {
	return fmt.Errorf("secrets has no setting %q", key)
}

// Tools gives the agent no tool: a secret is used in a command, as any variable is.
func (s Secrets) Tools(session feature.Session) (feature.Toolbox, error) {
	return secretsNote{s.Keeper, session}, nil
}

type secretsNote struct {
	keeper  *secrets.Keeper
	session feature.Session
}

func (secretsNote) Specs() []engine.ToolSpec { return nil }
func (secretsNote) Close()                   {}

func (secretsNote) Prepare(_, name string, _ map[string]any) (*hands.Prepared, error) {
	return nil, fmt.Errorf("there is no tool %s", name)
}

func (n secretsNote) Brief() string {
	list, err := n.keeper.For(n.session.Cwd)
	if err != nil {
		n.session.Log.Warn("the secrets could not be listed", "err", err)
	}
	return secrets.Note(list)
}
