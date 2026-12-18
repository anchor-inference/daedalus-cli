package detached

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

func start(argv []string, attr *os.ProcAttr) (int, error) {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return 0, err
	}
	// Without a window, and out of the job of whoever starts it: a terminal or another agent ends
	// everything in its job when it closes. Not every job lets a program go.
	const alone = windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
	attr.Sys = &syscall.SysProcAttr{HideWindow: true, CreationFlags: alone | windows.CREATE_BREAKAWAY_FROM_JOB}
	p, err := os.StartProcess(path, argv, attr)
	if err != nil {
		attr.Sys.CreationFlags = alone
		if p, err = os.StartProcess(path, argv, attr); err != nil {
			return 0, err
		}
	}
	defer p.Release()
	return p.Pid, nil
}

func exitOf(state *os.ProcessState) Exit { return Exit{Known: true, Code: state.ExitCode()} }

// mark is the time the process began. A process that has ended can still be opened while somebody
// holds a handle to it.
func mark(pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var code uint32
	const stillActive = 259
	if windows.GetExitCodeProcess(h, &code) != nil || code != stillActive {
		return ""
	}
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return ""
	}
	return strconv.FormatInt(created.Nanoseconds(), 10)
}

// hangUp does nothing: a program without a console has no polite way to be asked.
func hangUp(pid int) { kill(pid) }

func kill(pid int) {
	cmd := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Run()
}

// groupAlive is false: taskkill ends the whole tree at once.
func groupAlive(int) bool { return false }
