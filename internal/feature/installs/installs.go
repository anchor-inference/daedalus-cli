// Package installs runs the installation of a component in a process of its own, which outlives the
// terminal it was started in, and lets any other process see how far it is.
//
// One installation is three files in the folder: <id>.json says how far it is and how it ended,
// <id>.log is what it printed, and <id>.lock is held by the process for as long as it lives. The lock and
// not the process id says whether one runs: the system lets go of it however the process ended, while a
// number may by then be another program's. Cancelling is a file as well, <id>.cancel, since Windows has
// no signal to send.
package installs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// State is how an installation stands.
type State string

const (
	Running   State = "running"
	Done      State = "done"
	Failed    State = "failed"
	Cancelled State = "cancelled"
)

// Record is what is known of the last installation of a component. The zero Record is none.
type Record struct {
	ID       string           `json:"id"`
	State    State            `json:"state"`
	PID      int              `json:"pid"`
	Started  time.Time        `json:"started"`
	Ended    time.Time        `json:"ended,omitzero"`
	Progress feature.Progress `json:"progress"`
	// Rate is how many bytes a second came lately, 0 when that is not known.
	Rate  int64  `json:"rate,omitempty"`
	Error string `json:"error,omitempty"`
	// Log is the file with everything it printed.
	Log string `json:"log"`
}

var (
	// ErrRunning is a component that is being installed or removed by somebody already.
	ErrRunning = errors.New("it is being installed already")
	// ErrCancelled is an installation the person ended.
	ErrCancelled = errors.New("the installation was cancelled")
)

const (
	// beat is how often a running installation writes how far it is and looks whether it is to end.
	beat = 200 * time.Millisecond
	// grace is how long one that is to end may take for it.
	grace = 5 * time.Second
	// window is what the rate is measured over.
	window = 4 * time.Second
)

// Installs are the installations kept in one folder.
type Installs struct {
	dir     string
	program []string
	env     []string
}

// New takes the folder, and the command line of a program that calls Run for the id that is put behind
// it, with variables for it beside this process's own.
func New(dir string, program, env []string) *Installs {
	return &Installs{dir: dir, program: program, env: env}
}

func (i *Installs) file(id, kind string) string { return filepath.Join(i.dir, id+"."+kind) }

// Look says how the last installation of a component stands.
func (i *Installs) Look(id string) Record {
	r := i.read(id)
	if r.State != Running || locked(i.file(id, "lock")) {
		return r
	}
	// It writes how it ended before it lets go of the lock, which may have been a moment ago.
	if r = i.read(id); r.State == Running {
		r.State, r.Error, r.Rate = Failed, "it ended before it was done: its process is gone", 0
	}
	return r
}

// All are the records there are, by the id of the component.
func (i *Installs) All() map[string]Record {
	out := map[string]Record{}
	names, _ := filepath.Glob(filepath.Join(i.dir, "*.json"))
	for _, name := range names {
		id := strings.TrimSuffix(filepath.Base(name), ".json")
		if r := i.Look(id); r.ID == id {
			out[id] = r
		}
	}
	return out
}

func (i *Installs) read(id string) Record {
	var r Record
	for range 5 {
		raw, err := os.ReadFile(i.file(id, "json"))
		if err == nil && json.Unmarshal(raw, &r) == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
		// On Windows the file cannot be read in the moment it is replaced.
		time.Sleep(5 * time.Millisecond)
	}
	return r
}

func (i *Installs) write(r Record) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	for try := 0; ; try++ {
		// Nor can it be replaced on Windows while somebody reads it.
		if err = config.WriteFile(i.file(r.ID, "json"), raw, 0o600); err == nil || try == 20 {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Start begins an installation in a process of its own and comes back when that has taken it up.
func (i *Installs) Start(ctx context.Context, id string) error {
	if i.Look(id).State == Running {
		return ErrRunning
	}
	if err := os.MkdirAll(i.dir, 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(i.file(id, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	begun := time.Now().Add(-time.Second)
	cmd, err := startDetached(func() *exec.Cmd {
		c := exec.Command(i.program[0], append(i.program[1:len(i.program):len(i.program)], id)...)
		c.Env = append(os.Environ(), i.env...)
		// Not the folder of the person, which could then not be removed on Windows.
		c.Dir = i.dir
		c.Stdout, c.Stderr = log, log
		return c
	})
	if err != nil {
		return fmt.Errorf("start the installation: %w", err)
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	ours := func() bool {
		r := i.read(id)
		return r.PID == cmd.Process.Pid && r.Started.After(begun)
	}
	late := time.After(20 * time.Second)
	for {
		select {
		case <-ended:
			switch {
			case ours():
				return nil
			case locked(i.file(id, "lock")):
				return ErrRunning // somebody else was a moment earlier
			}
			return fmt.Errorf("the installation did not start: %s", lastLine(i.file(id, "log")))
		case <-time.After(20 * time.Millisecond):
			if ours() {
				return nil
			}
		case <-late:
			return errors.New("the installation did not start in time; " + i.file(id, "log") + " may say why")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func lastLine(path string) string {
	raw, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if last := lines[len(lines)-1]; last != "" {
		return last
	}
	return "it said nothing"
}

// Cancel asks the process that installs a component to stop. What it has downloaded is kept for the
// next time, if the component keeps it.
func (i *Installs) Cancel(id string) error {
	if i.Look(id).State != Running {
		return errors.New("nothing is being installed")
	}
	return os.WriteFile(i.file(id, "cancel"), nil, 0o600)
}

// hold takes the lock of a component. Who only looks whether it is held has it for an instant, so a
// refusal counts after a moment of trying.
func (i *Installs) hold(id string) (release func(), err error) {
	if err := os.MkdirAll(i.dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(i.file(id, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for range 25 {
		var got bool
		if got, err = config.TryLock(f, true); got || err != nil {
			break
		}
		err = ErrRunning
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	// The file stays: another process may have opened it already, and would lock a file nobody finds.
	return func() { _ = f.Close() }, nil
}

func locked(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	got, err := config.TryLock(f, false)
	return err == nil && !got
}

// Remove takes a component away again, unless it is being installed.
func (i *Installs) Remove(ctx context.Context, f feature.Feature) error {
	installer, ok := f.(feature.Installer)
	if !ok {
		return errors.New("it is a part of dae and cannot be removed")
	}
	id := f.Info().ID
	release, err := i.hold(id)
	if err != nil {
		return err
	}
	defer release()
	if err := installer.Remove(ctx); err != nil {
		return err
	}
	for _, kind := range []string{"json", "log", "cancel"} {
		_ = os.Remove(i.file(id, kind))
	}
	return nil
}

// Run installs a component in this process, and keeps the record of it. When it is cancelled and does
// not end in time it is left running: the caller is about to end the process.
func (i *Installs) Run(ctx context.Context, f feature.Feature) error {
	installer, ok := f.(feature.Installer)
	if !ok {
		return errors.New("it is a part of dae and needs no installation")
	}
	id := f.Info().ID
	release, err := i.hold(id)
	if err != nil {
		return err
	}
	defer release()
	_ = os.Remove(i.file(id, "cancel"))
	// Of this installation alone. Who started it has the file open already, to append to.
	log, err := os.OpenFile(i.file(id, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	_ = os.Truncate(log.Name(), 0)
	say := func(format string, args ...any) {
		fmt.Fprintf(log, time.Now().Format(time.DateTime)+" "+format+"\n", args...)
	}

	r := Record{ID: id, State: Running, PID: os.Getpid(), Started: time.Now(), Log: i.file(id, "log")}
	if err := i.write(r); err != nil {
		return err
	}
	var mu sync.Mutex
	var now feature.Progress
	report := func(p feature.Progress) {
		mu.Lock()
		defer mu.Unlock()
		if p.Step != now.Step {
			say("%s", p.Step)
		}
		now = p
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				say("%v\n%s", p, debug.Stack())
				done <- fmt.Errorf("it broke down: %v", p)
			}
		}()
		done <- installer.Install(ctx, report)
	}()

	end := func(err error) error {
		mu.Lock()
		r.Progress = now
		mu.Unlock()
		r.Ended, r.Rate, r.State = time.Now(), 0, Done
		switch {
		case errors.Is(context.Cause(ctx), ErrCancelled) && err != nil:
			err, r.State = ErrCancelled, Cancelled
		case ctx.Err() != nil && err != nil:
			err, r.State, r.Error = ctx.Err(), Failed, "it was interrupted"
		case err != nil:
			r.State, r.Error = Failed, err.Error()
		}
		if err != nil {
			say("%v", err)
		}
		if kept := i.write(r); err == nil {
			err = kept
		}
		_ = os.Remove(i.file(id, "cancel"))
		return err
	}
	var speed speed
	var late <-chan time.Time
	tick := time.NewTicker(beat)
	defer tick.Stop()
	stopping := ctx.Done()
	for {
		select {
		case err := <-done:
			if err == nil {
				// Nothing may be called installed on the word of the installer alone.
				if s := f.State(context.WithoutCancel(ctx)); s.Condition != feature.Ready && s.Condition != feature.Off {
					err = fmt.Errorf("it was installed and does not work: %s", s.Text)
				}
			}
			return end(err)
		case <-stopping:
			stopping, late = nil, time.After(grace)
		case <-late:
			return end(ctx.Err())
		case <-tick.C:
			if _, err := os.Stat(i.file(id, "cancel")); err == nil {
				cancel(ErrCancelled)
			}
			mu.Lock()
			p := now
			mu.Unlock()
			rate := speed.add(time.Now(), p)
			if p != r.Progress || rate != r.Rate {
				r.Progress, r.Rate = p, rate
				_ = i.write(r) // the next one will do
			}
		}
	}
}

// speed measures how fast the bytes of one step come.
type speed struct {
	step  string
	seen  []time.Time
	bytes []int64
}

func (s *speed) add(at time.Time, p feature.Progress) int64 {
	if p.Unit != "" || p.Total <= 0 && p.Done <= 0 {
		return 0
	}
	if p.Step != s.step || len(s.bytes) > 0 && p.Done < s.bytes[len(s.bytes)-1] {
		*s = speed{step: p.Step}
	}
	s.seen, s.bytes = append(s.seen, at), append(s.bytes, p.Done)
	for len(s.seen) > 2 && at.Sub(s.seen[0]) > window {
		s.seen, s.bytes = s.seen[1:], s.bytes[1:]
	}
	// In the first moment a full buffer looks like a fast line.
	if over := at.Sub(s.seen[0]); over >= time.Second {
		return int64(float64(p.Done-s.bytes[0]) / over.Seconds())
	}
	return 0
}
