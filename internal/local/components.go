package local

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// How often the installations are looked at while one runs, and while none does.
const (
	installBeat = 300 * time.Millisecond
	installRest = 2 * time.Second
)

var _ tui.ComponentKeeper = (*Backend)(nil)

// Components are all there are.
func (b *Backend) Components(ctx context.Context) []components.Component { return b.keeper.All(ctx) }

// SetComponent changes a setting and gives the agent the tools there are then.
func (b *Backend) SetComponent(ctx context.Context, id, key string, value any) error {
	if err := b.keeper.Set(ctx, id, key, value); err != nil {
		return err
	}
	if on, _ := value.(bool); !b.refreshTools(ctx) && key == feature.Enabled && on && b.tooled(id) {
		b.emit(tui.Notice{Level: tui.NoticeInfo, Text: b.title(id) + " is on. The agent can use it " + nextTime})
	}
	return nil
}

// ComponentLoss lists what stops working with this change.
func (b *Backend) ComponentLoss(id, key string, value any) []string {
	return b.keeper.Loss(id, key, value)
}

// InstallComponent begins an installation.
func (b *Backend) InstallComponent(ctx context.Context, id string) error {
	err := b.keeper.Install(ctx, id)
	b.lookAtInstalls()
	if errors.Is(err, installs.ErrRunning) {
		return nil // somebody else was faster, and it is what was wanted
	}
	return err
}

// CancelComponent ends an installation.
func (b *Backend) CancelComponent(id string) error {
	err := b.keeper.Cancel(id)
	b.lookAtInstalls()
	return err
}

// RemoveComponent takes a component away. What the conversation has running of it ends first: on Windows
// a program that runs cannot be removed.
func (b *Backend) RemoveComponent(ctx context.Context, id string) error {
	b.tools.drop(id)
	err := b.keeper.Remove(ctx, id)
	b.refreshTools(ctx)
	return err
}

const nextTime = "from the next conversation on (/clear begins one)."

// refreshTools gives the open conversation the tools there are now, and reports whether it has them. One
// that began without any tool outside its list has no way to new ones.
func (b *Backend) refreshTools(ctx context.Context) bool {
	err := b.FeaturesChanged(ctx)
	if err != nil {
		b.opt.Log.Info("the conversation keeps its tools", "err", err)
	}
	return err == nil
}

func (b *Backend) title(id string) string {
	if f, err := b.keeper.Feature(id); err == nil {
		return f.Info().Title
	}
	return id
}

func (b *Backend) tooled(id string) bool {
	f, _ := b.keeper.Feature(id)
	_, is := f.(feature.Tooled)
	return is
}

func (b *Backend) lookAtInstalls() {
	select {
	case b.installing <- struct{}{}:
	default:
	}
}

// watchInstalls tells the screen how the installations are, and the agent when one is done. It looks at
// the folder, so that one that was started in another terminal, or before this one, counts as well.
func (b *Backend) watchInstalls(before map[string]installs.Record) {
	var shown []tui.Installation
	for {
		now := b.opt.Installs.All()
		var running []tui.Installation
		for _, f := range b.opt.Features {
			if r := now[f.Info().ID]; r.State == installs.Running {
				running = append(running, tui.Installation{Title: f.Info().Title, Record: r})
			}
		}
		// The end of one is told after the tools are there, and before its line goes away.
		for _, id := range slices.Sorted(maps.Keys(now)) {
			was, is := before[id], now[id]
			if is.State != installs.Running && (was.State == installs.Running || !was.Started.Equal(is.Started)) {
				b.installed(is)
			}
		}
		for id := range before {
			if _, is := now[id]; !is {
				b.refreshTools(context.Background()) // removed in another terminal
			}
		}
		if !slices.Equal(shown, running) {
			b.emit(tui.InstallsChanged{Running: running})
			shown = running
		}
		before = now
		rest := installRest
		if len(running) > 0 {
			rest = installBeat
		}
		select {
		case <-b.done:
			return
		case <-b.installing:
		case <-time.After(rest):
		}
	}
}

func (b *Backend) installed(r installs.Record) {
	if _, err := b.keeper.Feature(r.ID); err != nil {
		return
	}
	title := b.title(r.ID)
	switch r.State {
	case installs.Done:
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		has := b.refreshTools(ctx)
		text := title + " is installed."
		switch {
		case !b.tooled(r.ID):
		case has:
			text += " The agent can use it now."
		default:
			text += " The agent can use it " + nextTime
		}
		b.emit(tui.Notice{Level: tui.NoticeInfo, Text: text})
	case installs.Failed:
		b.emit(tui.Notice{Level: tui.NoticeWarning, Text: title + " was not installed: " + r.Error + ". /components tries again."})
	}
}
