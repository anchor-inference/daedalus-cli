//go:build !windows

package voice

import "syscall"

// unseen is nothing to take care of here: what the engine writes goes to pipes.
func unseen() *syscall.SysProcAttr { return nil }
