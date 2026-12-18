//go:build unix

package detached

import (
	"os"
	"syscall"
)

func start(argv []string, attr *os.ProcAttr) (int, error) {
	attr.Sys = &syscall.SysProcAttr{Setsid: true}
	p, err := os.StartProcess(argv[0], argv, attr)
	if err != nil {
		return 0, err
	}
	defer p.Release()
	return p.Pid, nil
}

func exitOf(state *os.ProcessState) Exit {
	e := Exit{Known: true, Code: state.ExitCode()}
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		e.Signal = status.Signal().String()
	}
	return e
}

func hangUp(pid int) { _ = syscall.Kill(-pid, syscall.SIGTERM) }
func kill(pid int)   { _ = syscall.Kill(-pid, syscall.SIGKILL) }

// groupAlive looks for what is left of the program's group, whose number is not given away again while
// one of it is there.
func groupAlive(pid int) bool { return syscall.Kill(-pid, 0) == nil }
