//go:build unix

package installs

import (
	"os/exec"
	"syscall"
)

// startDetached starts a program in a session of its own: the end of the terminal, and Ctrl+C in it,
// reach only the session the terminal belongs to.
func startDetached(command func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := command()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}
