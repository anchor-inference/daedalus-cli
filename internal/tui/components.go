package tui

import (
	"context"

	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
)

// ComponentKeeper is a backend that runs on this machine and has components: what the components
// screen shows and does. A change reaches the open conversation by itself, and an installation goes on
// when the screen, the conversation or the terminal is closed.
type ComponentKeeper interface {
	// Components are all there are, in their order, each asked how it is now.
	Components(ctx context.Context) []components.Component
	// SetComponent changes a setting; the value is of the kind's type.
	SetComponent(ctx context.Context, id, key string, value any) error
	// ComponentLoss lists what stops working with this change.
	ComponentLoss(id, key string, value any) []string
	// InstallComponent begins an installation, and comes back once it runs.
	InstallComponent(ctx context.Context, id string) error
	CancelComponent(id string) error
	RemoveComponent(ctx context.Context, id string) error
}

// InstallsChanged says how the installations are that run now, whoever started them.
type InstallsChanged struct{ Running []Installation }

// Installation is one of them.
type Installation struct {
	// Title is the component's.
	Title string
	installs.Record
}

func (InstallsChanged) isEvent() {}
