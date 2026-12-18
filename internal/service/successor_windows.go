package service

import (
	"os"

	"github.com/anchor-inference/daedalus-cli/internal/detached"
)

// successor starts the newer program beside this one, which then ends. The other waits for the lock
// while it sees that this one is leaving.
func successor(d *Daemon, exe string, _ *os.File) error {
	if err := os.WriteFile(d.opt.Place.File("leaving"), nil, 0o600); err != nil {
		return err
	}
	_, err := detached.Start(detached.Spec{Argv: []string{exe, "service", "run"}, Dir: d.opt.Place.Dir, Env: os.Environ()})
	if err != nil {
		_ = os.Remove(d.opt.Place.File("leaving"))
	}
	return err
}
