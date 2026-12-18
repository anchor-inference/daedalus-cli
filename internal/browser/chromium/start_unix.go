//go:build unix

package chromium

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/cdp"
)

// startPiped starts the browser with its debugging pipe on file descriptors 3 (the browser reads) and
// 4 (the browser writes), in a session of its own so that the whole tree can be ended at once.
func startPiped(cmd *exec.Cmd, handler func(cdp.Event)) (*cdp.Conn, error) {
	toR, toW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	fromR, fromW, err := os.Pipe()
	if err != nil {
		toR.Close()
		toW.Close()
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{toR, fromW}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	// The browser holds its ends now; only ours are kept, so the pipe ends when the browser does.
	toR.Close()
	fromW.Close()
	if err != nil {
		fromR.Close()
		toW.Close()
		return nil, err
	}
	conn := cdp.New(fromR, toW, handler)
	go func() {
		<-conn.Done()
		fromR.Close()
		toW.Close()
	}()
	return conn, nil
}

// killTree ends the browser and every helper it started, and returns once they have died. SIGKILL to
// the group returns before its members are gone, and the sandboxed ones take some tens of
// milliseconds more, in which the profile could not be removed. In a container without a program that
// takes in orphans they stay in the list of processes for ever, so the wait has an end.
func killTree(cmd *exec.Cmd) {
	pid := cmd.Process.Pid
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		if errors.Is(syscall.Kill(-pid, syscall.SIGKILL), syscall.ESRCH) {
			return
		}
	}
}
