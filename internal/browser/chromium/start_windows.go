package chromium

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/anchor-inference/daedalus-cli/internal/browser/cdp"
)

// startPiped starts the browser with its debugging pipe on two inherited handles: a Windows program
// has no file descriptors 3 and 4 to find them on.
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
	in, out := syscall.Handle(toR.Fd()), syscall.Handle(fromW.Fd())
	for _, h := range []syscall.Handle{in, out} {
		if err == nil {
			err = syscall.SetHandleInformation(h, syscall.HANDLE_FLAG_INHERIT, syscall.HANDLE_FLAG_INHERIT)
		}
	}
	if err == nil {
		cmd.Args = append([]string{cmd.Args[0], fmt.Sprintf("--remote-debugging-io-pipes=%d,%d", in, out)}, cmd.Args[1:]...)
		cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: []syscall.Handle{in, out}, CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
		err = cmd.Start()
	}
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

// killTree ends the browser's main process; its helpers watch it and end with it.
func killTree(cmd *exec.Cmd) { _ = cmd.Process.Kill() }
