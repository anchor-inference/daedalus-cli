package voice

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const silenceHelp = "Allow your terminal in System Settings, Privacy & Security, Microphone, and open the terminal again. See also which input is chosen under Sound."

// record.js runs in osascript, which every Mac has: the system's own recorder needs no cgo that way.
// The system asks the person whether the terminal may use the microphone, because the terminal is the
// program it holds responsible for what runs in it.
//
//go:embed record.js
var recordScript string

func hindered() error { return nil }

// microphones are not offered: that recorder takes the input chosen in the system.
func microphones(context.Context) []microphone { return nil }

func record(context.Context, string) (source, error) {
	dir, err := os.MkdirTemp("", leftover)
	if err != nil {
		return nil, err
	}
	r := &recording{dir: dir, ended: make(chan struct{})}
	r.cmd = exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e", recordScript, r.sound(), r.stop())
	r.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	r.cmd.Stdout, r.cmd.Stderr = &r.said, &r.said
	if err := r.cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	go func() {
		r.failed = r.cmd.Wait()
		close(r.ended)
	}()
	return r, nil
}

// recording is a file that grows, read behind the recorder that writes it, in a folder only the person
// can look into. The recorder looks for the file that stops it, since a signal would cost the last
// moments, and for its parent, so that it does not listen on when dae was killed.
type recording struct {
	dir     string
	cmd     *exec.Cmd
	said    bytes.Buffer
	ended   chan struct{}
	failed  error
	stopped atomic.Bool
	file    *os.File
	// at is where the next samples are, 0 as long as the header is not there.
	at int64
}

func (r *recording) sound() string { return filepath.Join(r.dir, "sound.wav") }
func (r *recording) stop() string  { return filepath.Join(r.dir, "stop") }

func (r *recording) Samples() ([]int16, error) {
	for {
		over := false
		select {
		case <-r.ended:
			over = true
		case <-time.After(50 * time.Millisecond):
		}
		if samples, err := r.read(); err != nil || len(samples) > 0 {
			return samples, err
		}
		if !over {
			continue
		}
		said := strings.TrimSpace(r.said.String())
		switch {
		case said == "denied":
			return nil, errors.New("this terminal may not use the microphone. " + silenceHelp)
		case said == "" && r.stopped.Load():
			return nil, io.EOF
		case r.failed != nil:
			return nil, fmt.Errorf("the recorder of the system failed: %w%s", r.failed, lastLine(said))
		default:
			return nil, fmt.Errorf("the recorder of the system failed%s", lastLine(said))
		}
	}
}

func (r *recording) read() ([]int16, error) {
	if r.file == nil {
		file, err := os.Open(r.sound())
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		r.file = file
	}
	if r.at == 0 {
		// The system pads the header, to a length that is not promised.
		head := make([]byte, 64<<10)
		n, _ := r.file.ReadAt(head, 0)
		if r.at = soundAt(head[:n]); r.at == 0 {
			return nil, nil
		}
	}
	buffer := make([]byte, 2*rate)
	n, err := r.file.ReadAt(buffer, r.at)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	n &^= 1
	r.at += int64(n)
	samples := make([]int16, n/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(buffer[2*i:]))
	}
	return samples, nil
}

func (r *recording) Stop() {
	r.stopped.Store(true)
	_ = os.WriteFile(r.stop(), nil, 0o600)
	// dae waits for its end, also before it ends itself.
	time.AfterFunc(2*time.Second, func() { _ = r.cmd.Process.Kill() })
}

func (r *recording) Close() {
	<-r.ended // Stop was before it
	if r.file != nil {
		_ = r.file.Close()
	}
	_ = os.RemoveAll(r.dir)
}
