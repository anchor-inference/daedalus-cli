package voice

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// unseen keeps a program from sharing the console dae draws on.
func unseen() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
