//go:build unix

package service

import (
	"os"
	"syscall"
)

// successor puts the newer program into this very process. The pid stays, so whoever started the
// service still sees it running, systemd and launchd among them, and the programs it started stay its
// children. The socket and the lock close with the old program.
func successor(_ *Daemon, exe string, _ *os.File) error {
	return syscall.Exec(exe, []string{exe, "service", "run"}, os.Environ())
}
