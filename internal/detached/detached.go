// Package detached starts programs that outlive the one that started them, and finds them again: the
// background service itself, the programs it keeps running, and the runs of its schedules. What is
// known of one is its pid and a mark of when it began, which is enough for the next service to go on
// watching it after this one was killed or replaced.
package detached

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

// Process is a program that was started here or by an earlier service. The mark tells it from another
// program that got its pid later: that one must never be watched, let alone ended, in its place.
type Process struct {
	Pid  int    `json:"pid,omitempty"`
	Mark string `json:"mark,omitempty"`
}

// Spec says what to start. Its input and output are files, because a pipe would end with whoever holds
// its other end.
type Spec struct {
	Argv []string
	Dir  string
	// Env is the whole environment; of a variable given twice the last one counts.
	Env []string
	// In and Out are nil for nothing; errors go where the output goes.
	In, Out *os.File
}

// Start starts a program in a session of its own, without a terminal.
func Start(s Spec) (Process, error) {
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return Process{}, err
	}
	defer null.Close()
	in, out := s.In, s.Out
	if in == nil {
		in = null
	}
	if out == nil {
		out = null
	}
	pid, err := start(s.Argv, &os.ProcAttr{Dir: s.Dir, Env: last(s.Env), Files: []*os.File{in, out, out}})
	if err != nil {
		return Process{}, err
	}
	return Process{Pid: pid, Mark: mark(pid)}, nil
}

// last keeps the last value of a variable that is given twice: a program sees the first.
func last(env []string) []string {
	at := map[string]int{}
	var out []string
	for _, one := range env {
		name, _, _ := strings.Cut(one, "=")
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		if i, ok := at[name]; ok && name != "" {
			out[i] = one
			continue
		}
		at[name] = len(out)
		out = append(out, one)
	}
	return out
}

// Self is this process.
func Self() Process { return Process{Pid: os.Getpid(), Mark: mark(os.Getpid())} }

// Alive reports whether it still runs.
func (p Process) Alive() bool { return p.Pid > 0 && p.Mark != "" && mark(p.Pid) == p.Mark }

// Exit is how a program ended. Known is false for one that was not a child of this process, where only
// the fact can be seen.
type Exit struct {
	Known  bool   `json:"known"`
	Code   int    `json:"code"`
	Signal string `json:"signal,omitempty"`
}

// OK is a program that ended as it should.
func (e Exit) OK() bool { return e.Known && e.Code == 0 && e.Signal == "" }

func (e Exit) String() string {
	switch {
	case !e.Known:
		return "ended unseen"
	case e.Signal != "":
		return "ended by the signal " + e.Signal
	}
	return fmt.Sprintf("exit code %d", e.Code)
}

// every is how often a program is looked at that cannot be waited for.
const every = time.Second

// Wait waits for its end, or for that of ctx.
func (p Process) Wait(ctx context.Context) (Exit, error) {
	if p.Pid <= 0 {
		return Exit{}, nil
	}
	ended := make(chan Exit, 1)
	go func() {
		if found, err := os.FindProcess(p.Pid); err == nil {
			// Not a child on Unix: there only a parent learns how a program ended.
			if state, err := found.Wait(); err == nil {
				ended <- exitOf(state)
				return
			}
		}
		for p.Alive() && ctx.Err() == nil {
			time.Sleep(every)
		}
		ended <- Exit{}
	}()
	select {
	case e := <-ended:
		return e, ctx.Err()
	case <-ctx.Done():
		return Exit{}, ctx.Err()
	}
}

// End asks the program and everything it started to end, and after grace makes them.
func (p Process) End(grace time.Duration) {
	if !p.Alive() {
		return
	}
	p.end(grace)
}

// Clear ends what is left of a program that has just ended by itself: the server below a shell that was
// killed would keep its port, and nobody would know it any more.
func (p Process) Clear(grace time.Duration) {
	// While one of the group is there its number is not given away, so another program of this number
	// means that nothing is left.
	if p.Pid > 0 && mark(p.Pid) == "" && groupAlive(p.Pid) {
		p.end(grace)
	}
}

func (p Process) end(grace time.Duration) {
	hangUp(p.Pid)
	// What it started too: a package manager goes at once, and the server below it is still saving.
	for end := time.Now().Add(grace); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if !p.Alive() && !groupAlive(p.Pid) {
			return
		}
	}
	kill(p.Pid)
}
