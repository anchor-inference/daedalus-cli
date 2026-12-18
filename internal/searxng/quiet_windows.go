package searxng

import (
	"os/exec"
	"syscall"
)

// quiet keeps a console window from flashing up: the installation has no console of its own.
func quiet(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
