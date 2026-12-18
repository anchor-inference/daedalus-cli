package local

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sync"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// Checkup looks at everything a conversation on this machine needs, in the order it is needed. It asks
// each provider that is set up one cheap thing, all of them at once.
func (b *Backend) Checkup(ctx context.Context) ([]tui.Check, error) {
	good := func(label, text string) tui.Check { return tui.Check{Label: label, OK: true, Text: text} }
	sealed := b.opt.Store.Backend()
	if !b.opt.Store.Sealed() {
		sealed += " (a file only you can read, not sealed by the system)"
	}
	trust := "trusted"
	if !b.opt.Trusted {
		trust = "not trusted yet: its own settings are left out until you say so at the start"
	}
	out := []tui.Check{
		good("version", fmt.Sprintf("dae %s (%s/%s)", b.opt.Version, runtime.GOOS, runtime.GOARCH)),
		good("configuration", b.opt.ConfigDir),
		good("keys", sealed),
	}
	if err := writable(b.opt.DataDir); err != nil {
		out = append(out, tui.Check{Label: "data", Text: err.Error()})
	} else {
		out = append(out, good("data", b.opt.DataDir))
	}
	for _, n := range b.settings.Notices {
		out = append(out, tui.Check{Label: "settings", Text: n})
	}
	if len(b.settings.Notices) == 0 {
		out = append(out, good("settings", fmt.Sprintf("%d permission rules", len(b.settings.Rules))))
	}
	out = append(out, good("folder", b.opt.Cwd+", "+trust), good("shell", b.hands.ShellPath()))

	p, err := b.engine(ctx)
	if err != nil {
		return out, err
	}
	out = append(out, good("engine", fmt.Sprintf("%s (process %d)", p.Version, p.Pid())))
	providers, err := b.Providers(ctx)
	if err != nil {
		return out, err
	}
	var asked sync.WaitGroup
	from := len(out)
	for _, p := range providers {
		if p.Ready {
			out = append(out, good(p.ID, "answers; "+p.State()))
		}
	}
	for i := from; i < len(out); i++ {
		asked.Go(func() {
			if err := b.CheckProvider(ctx, out[i].Label); err != nil {
				out[i].OK, out[i].Text = false, err.Error()
			}
		})
	}
	asked.Wait()
	if from == len(out) {
		out = append(out, tui.Check{Label: "provider", Text: "no provider of models is set up: add one with /login, or with `dae login`"})
	}
	return out, nil
}

func writable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".check-")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}
