// Package programs keeps programs running that the agent started and that outlive its conversation:
// a development server, a watcher, a local database. They live in the background service, which
// starts one again when it fails, and finds it again after the service itself was killed or replaced.
package programs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/detached"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// State is where a program stands.
type State string

const (
	Running State = "running"
	// Stopped was ended by a person or the agent, Ended by itself and without an error.
	Stopped State = "stopped"
	Ended   State = "ended"
	// Waiting failed and is about to be started again; Failed is not started again.
	Waiting State = "starting again"
	Failed  State = "failed"
)

// Program is one of them, as it is kept and as it is shown.
type Program struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	Folder  string `json:"folder"`
	// Project is the working folder of the conversation, which says whose secrets the command may use.
	Project string `json:"project,omitempty"`
	// Port is where it listens, 0 for a program that does not. Health is a path on it, such as
	// /health, that answers while the program is well.
	Port   int    `json:"port,omitempty"`
	Health string `json:"health,omitempty"`
	// Restart starts it again when it fails.
	Restart bool `json:"restart"`
	// Env is what it gets over the environment of the service, the PATH of the terminal above all.
	Env map[string]string `json:"env,omitempty"`
	// Session is the conversation that hears of its end.
	Session string `json:"session,omitempty"`

	State State `json:"state"`
	detached.Process
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	// Exit says how it ended, Restarts how often in a row it was started again.
	Exit     string `json:"exit,omitempty"`
	Restarts int    `json:"restarts,omitempty"`
	// Well is whether its port or its health path answers, nil while that is not known.
	Well *bool `json:"well,omitempty"`
	// Log is the file its output goes to.
	Log string `json:"log,omitempty"`
}

// On is a program that is meant to run.
func (p Program) On() bool { return p.State == Running || p.State == Waiting }

const (
	// grace is how long a program without a port has to run before its start counts as done.
	grace = 1500 * time.Millisecond
	// answers is how long a start waits for the port.
	answers = 20 * time.Second
	// maxRestarts in a row are tried; a program that ran for steady has proved itself, and the count
	// begins anew.
	maxRestarts = 5
	steady      = 10 * time.Minute
	// look is how often the ports are tried, and unwell how many times in a row a health path may be
	// silent before the program counts as failed.
	look   = 10 * time.Second
	unwell = 6
	// maxLog is the size at which the older half of a program's output is dropped.
	maxLog = 8 << 20
	// farewell is what a program gets to end by itself.
	farewell = 5 * time.Second
)

// Keeper is the part of the service that has them.
type Keeper struct {
	d *service.Daemon
	// secrets are what commands may use. Their values are asked for at each start and not written down.
	secrets *secrets.Keeper
	// pause is before the first new start after a failure; it doubles with each one after that.
	pause time.Duration

	mu       sync.Mutex
	programs []*program
	stopping bool
	looking  bool
}

type program struct {
	Program
	// run counts its starts: what an earlier one still reports is not heard.
	run int
	// starting is true while whoever started it still waits to hear whether it runs.
	starting bool
	// silent counts the questions in a row that its health path left unanswered.
	silent int
}

// NewKeeper makes the part. s may be nil, for no secrets.
func NewKeeper(s *secrets.Keeper) *Keeper { return &Keeper{secrets: s, pause: time.Second} }

const file = "programs.json"

func (*Keeper) Name() string { return "programs" }

func (k *Keeper) Summary() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for _, p := range k.programs {
		if p.On() {
			n++
		}
	}
	switch n {
	case 0:
		return ""
	case 1:
		return "1 program"
	}
	return fmt.Sprintf("%d programs", n)
}

// Start finds the programs of an earlier service again, and starts those that should run and do not.
func (k *Keeper) Start(d *service.Daemon) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.d = d
	var kept []Program
	if err := d.Place().Load(file, &kept); err != nil {
		return err
	}
	for _, one := range kept {
		p := &program{Program: one}
		k.programs = append(k.programs, p)
		switch {
		case !p.On():
		case p.Alive():
			p.State = Running
			d.Log.Info("a program goes on", "program", p.Name, "pid", p.Pid)
			k.watch(p)
		case p.Restart:
			// It ended while no service was here, as at a restart of the machine: that is no failure of its own.
			if err := k.launch(p); err != nil {
				k.giveUp(p, err.Error())
			}
		default:
			p.State, p.Exit, p.Process = Ended, "ended while the background service was not running", detached.Process{}
		}
	}
	k.save()
	return nil
}

// Stop ends all of them; those that ran are started again by the next service.
func (k *Keeper) Stop() {
	k.mu.Lock()
	k.stopping = true
	var running []detached.Process
	for _, p := range k.programs {
		if p.State == Running {
			running = append(running, p.Process)
		}
	}
	k.mu.Unlock()
	var ending sync.WaitGroup
	for _, p := range running {
		ending.Go(func() { p.End(farewell) })
	}
	ending.Wait()
}

// save is called with the lock held.
func (k *Keeper) save() {
	out := make([]Program, 0, len(k.programs))
	for _, p := range k.programs {
		one := p.Program
		one.Well, one.Log = nil, ""
		out = append(out, one)
	}
	if err := k.d.Place().Save(file, out); err != nil {
		k.d.Log.Error("the list of programs cannot be kept", "err", err)
	}
}

func (k *Keeper) find(name string) *program {
	for _, p := range k.programs {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func (k *Keeper) log(name string) string {
	return k.d.Place().File(filepath.Join("programs", name+".log"))
}

// launch starts the process. It is called with the lock held.
func (k *Keeper) launch(p *program) error {
	if st, err := os.Stat(p.Folder); err != nil || !st.IsDir() {
		return fmt.Errorf("there is no folder %s", p.Folder)
	}
	secret, err := k.secrets.Environment(p.Project, p.Command)
	if err != nil {
		return err
	}
	path := k.log(p.Name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// It writes there itself, so nothing is lost and nothing breaks when the service is killed. Every
	// write goes to the end, also after the file was cut.
	out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	fmt.Fprintf(out, "=== %s start: %s\n", time.Now().Format(time.DateTime), p.Command)
	env := os.Environ()
	for name, value := range p.Env {
		env = append(env, name+"="+value)
	}
	for name, value := range secret {
		env = append(env, name+"="+value)
	}
	if p.Port > 0 {
		env = append(env, "PORT="+strconv.Itoa(p.Port))
	}
	started, err := detached.Start(detached.Spec{Argv: hands.ShellArgs(p.Command), Dir: p.Folder, Env: env, Out: out})
	if err != nil {
		return err
	}
	p.Process, p.State, p.Started, p.Ended, p.Exit, p.Well, p.silent = started, Running, time.Now(), time.Time{}, "", nil, 0
	k.d.Log.Info("a program was started", "program", p.Name, "pid", p.Pid, "restarts", p.Restarts)
	k.watch(p)
	return nil
}

// watch waits for the end of a program that runs. It is called with the lock held.
func (k *Keeper) watch(p *program) {
	p.run++
	run, process := p.run, p.Process
	go func() {
		exit, _ := process.Wait(context.Background())
		process.Clear(farewell)
		k.ended(p, run, exit)
	}()
	if !k.looking {
		k.looking = true
		go k.look()
	}
}

// ended decides what follows the end of a program nobody stopped.
func (k *Keeper) ended(p *program, run int, exit detached.Exit) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if p.run != run || k.stopping || p.State != Running {
		return
	}
	defer k.save()
	ran := time.Since(p.Started)
	p.Ended, p.Process, p.Well, p.Exit = time.Now(), detached.Process{}, nil, exit.String()
	if p.silent >= unwell {
		p.Exit = fmt.Sprintf("did not answer %s for %s", p.Health, unwell*look)
	}
	k.d.Log.Info("a program ended", "program", p.Name, "how", p.Exit, "after", ran.Round(time.Second))
	switch {
	case p.starting:
		// A command that is wrong from the start is the answer to whoever started it.
		p.State = Failed
		return
	case exit.OK() && p.silent < unwell:
		p.State = Ended
		k.tell(p, fmt.Sprintf("The program %q has ended by itself, without an error.", p.Name), false)
		return
	case !p.Restart:
		k.giveUp(p, p.Exit)
		return
	case ran >= steady:
		p.Restarts = 0
	}
	if p.Restarts >= maxRestarts {
		k.giveUp(p, fmt.Sprintf("%s; it was started again %d times in a row", p.Exit, maxRestarts))
		return
	}
	p.State = Waiting
	p.Restarts++
	wait := k.pause << (p.Restarts - 1)
	time.AfterFunc(wait, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if p.run != run || k.stopping || p.State != Waiting {
			return
		}
		if err := k.launch(p); err != nil {
			k.giveUp(p, err.Error())
		}
		k.save()
	})
}

// giveUp leaves a failed program alone and says so. It is called with the lock held.
func (k *Keeper) giveUp(p *program, why string) {
	p.State, p.Exit, p.Process = Failed, why, detached.Process{}
	if p.Ended.IsZero() {
		p.Ended = time.Now()
	}
	k.tell(p, fmt.Sprintf("The program %q has failed and is not started again: %s.", p.Name, why), true)
}

// tell reports an end to the conversation the program was started in, or else to the person.
func (k *Keeper) tell(p *program, text string, bad bool) {
	told := Told{Session: p.Session, Program: p.Name, Text: text}
	if last := strings.TrimSpace(hands.Plain(tail(k.log(p.Name), 1500), p.Env)); bad && last != "" {
		told.Last = last
	}
	short := p.Exit
	if !bad {
		short = "ended by itself"
	}
	go func() {
		if p.Session == "" || !k.d.Offer("program.ended", told) {
			k.d.Tell(service.News{Title: p.Name, Text: short, Bad: bad})
		}
	}()
}

// Told is the end of a program, for the conversation it was started in.
type Told struct {
	Session string `json:"session"`
	Program string `json:"program"`
	Text    string `json:"text"`
	// Last is the end of its output.
	Last string `json:"last,omitempty"`
}

// look tries the ports and keeps the logs small, for as long as something runs.
func (k *Keeper) look() {
	for ; ; time.Sleep(look) {
		k.mu.Lock()
		var running []*program
		for _, p := range k.programs {
			if p.On() {
				running = append(running, p)
			}
		}
		if len(running) == 0 || k.stopping {
			k.looking = false
			k.mu.Unlock()
			return
		}
		seen := make([]Program, len(running))
		for i, p := range running {
			seen[i] = p.Program
		}
		k.mu.Unlock()
		for i, one := range seen {
			cut(k.log(one.Name))
			if one.State != Running || one.Port == 0 {
				continue
			}
			well := one.answers(3 * time.Second)
			k.mu.Lock()
			p := running[i]
			if p.State != Running || p.Process != one.Process {
				k.mu.Unlock()
				continue
			}
			// Only one that has answered before can fall silent: until then it is still starting.
			switch {
			case well:
				p.silent = 0
			case one.Health != "" && (p.Well != nil || p.silent > 0):
				p.silent++
			}
			if well || p.Well != nil {
				p.Well = &well
			}
			hung := p.silent >= unwell
			k.mu.Unlock()
			if hung {
				k.d.Log.Warn("a program does not answer and is ended", "program", one.Name)
				one.End(farewell)
			}
		}
	}
}

// answers asks the health path, or only whether something listens on the port.
func (p Program) answers(patience time.Duration) bool {
	// By its name, since a server may listen on either of the two addresses.
	address := net.JoinHostPort("localhost", strconv.Itoa(p.Port))
	if p.Health == "" {
		c, err := net.DialTimeout("tcp", address, patience)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	}
	client := http.Client{Timeout: patience, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := client.Get("http://" + address + p.Health)
	if err != nil {
		return false
	}
	_ = r.Body.Close()
	return r.StatusCode < 500
}

// taken reports whether something listens on the port already.
func taken(port int) bool { return Program{Port: port}.answers(time.Second) }

// cut drops the older half of a log that has grown too large. What is written in that moment may be
// lost, which a log can bear.
func cut(path string) {
	st, err := os.Stat(path)
	if err != nil || st.Size() <= maxLog {
		return
	}
	keep := tail(path, maxLog/2)
	if i := bytes.IndexByte(keep, '\n'); i >= 0 {
		keep = keep[i+1:]
	}
	if err := os.Truncate(path, 0); err != nil {
		return
	}
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		_, _ = f.Write(keep)
		_ = f.Close()
	}
}

// tail is the end of a file.
func tail(path string, size int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	b, _ := io.ReadAll(io.NewSectionReader(f, max(st.Size()-size, 0), size))
	return b
}

// check says what is wrong with a program somebody wants to start.
func (p Program) check() error {
	switch {
	case !service.IsName(p.Name):
		return errors.New("the name is 1 to 40 letters, digits, - and _, such as dev-server")
	case strings.TrimSpace(p.Command) == "":
		return errors.New("the command is missing")
	case !filepath.IsAbs(p.Folder):
		return errors.New("the folder is missing")
	case p.Port < 0 || p.Port > 65535:
		return fmt.Errorf("%d is not a port", p.Port)
	case p.Health != "" && (p.Port == 0 || !strings.HasPrefix(p.Health, "/")):
		return errors.New("health is a path on the port, such as /health, and needs the port")
	}
	return nil
}

// Named is the question about one program.
type Named struct {
	Name string `json:"name"`
	// Lines is how many of the last lines of the log are wanted.
	Lines int `json:"lines,omitempty"`
}

func (k *Keeper) Call(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "start" {
		var p Program
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return k.begin(ctx, p)
	}
	var asked Named
	if err := json.Unmarshal(params, &asked); err != nil {
		return nil, err
	}
	if method == "list" {
		k.mu.Lock()
		defer k.mu.Unlock()
		out := []Program{}
		for _, p := range k.programs {
			out = append(out, k.shown(p))
		}
		slices.SortFunc(out, func(a, b Program) int { return cmp.Compare(a.Name, b.Name) })
		return out, nil
	}
	k.mu.Lock()
	p := k.find(asked.Name)
	if p == nil {
		defer k.mu.Unlock()
		return nil, k.unknown(asked.Name)
	}
	one := k.shown(p)
	k.mu.Unlock()
	switch method {
	case "get":
		return one, nil
	case "log":
		return map[string]string{"text": lastLines(string(tail(one.Log, 200<<10)), cmp.Or(asked.Lines, 100))}, nil
	case "stop":
		k.end(p)
		return k.one(p), nil
	case "restart":
		k.end(p)
		return k.begin(ctx, one)
	case "remove":
		k.end(p)
		k.mu.Lock()
		k.programs = slices.DeleteFunc(k.programs, func(q *program) bool { return q == p })
		k.save()
		k.mu.Unlock()
		_ = os.Remove(one.Log)
		return one, nil
	}
	return nil, fmt.Errorf("programs have no method %s", method)
}

func (k *Keeper) unknown(name string) error {
	var all []string
	for _, p := range k.programs {
		all = append(all, p.Name)
	}
	if len(all) == 0 {
		return fmt.Errorf("there is no program %q, and none at all", name)
	}
	slices.Sort(all)
	return fmt.Errorf("there is no program %q; there are %s", name, strings.Join(all, ", "))
}

// shown is a program as others see it. It is called with the lock held.
func (k *Keeper) shown(p *program) Program {
	one := p.Program
	one.Log = k.log(p.Name)
	return one
}

func (k *Keeper) one(p *program) Program {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.shown(p)
}

// end stops a program for good.
func (k *Keeper) end(p *program) {
	k.mu.Lock()
	process, on := p.Process, p.On()
	if on {
		p.State, p.Ended, p.Exit, p.Process, p.Well = Stopped, time.Now(), "", detached.Process{}, nil
		k.save()
	}
	k.mu.Unlock()
	if on {
		process.End(farewell)
	}
}

// begin starts a program and gives it back once it is seen to run: the port answers, or a moment has
// passed without its end.
func (k *Keeper) begin(ctx context.Context, want Program) (any, error) {
	if err := want.check(); err != nil {
		return nil, err
	}
	want = Program{Name: want.Name, Command: want.Command, Folder: want.Folder, Project: want.Project, Port: want.Port, Health: want.Health, Restart: want.Restart, Env: want.Env, Session: want.Session}
	if want.Port > 0 && taken(want.Port) {
		return nil, fmt.Errorf("something listens on port %d already: choose another one, or end what is there", want.Port)
	}
	k.mu.Lock()
	p := k.find(want.Name)
	if p != nil && p.On() {
		defer k.mu.Unlock()
		return nil, fmt.Errorf("%q runs already (process %d, `%s` in %s): stop or restart it, or take another name", p.Name, p.Pid, p.Command, p.Folder)
	}
	if p == nil {
		p = &program{}
		k.programs = append(k.programs, p)
	}
	p.Program, p.starting = want, true
	defer func() { k.mu.Lock(); p.starting = false; k.mu.Unlock() }()
	err := k.launch(p)
	if err != nil {
		p.State, p.Exit = Failed, err.Error()
	}
	k.save()
	k.mu.Unlock()
	if err != nil {
		return nil, err
	}
	began := time.Now()
	for time.Since(began) < answers && ctx.Err() == nil {
		time.Sleep(100 * time.Millisecond)
		one := k.one(p)
		if one.State != Running {
			// What it printed is the whole reason.
			return nil, fmt.Errorf("%q ended at once (%s). Its output:\n%s", one.Name, cmp.Or(one.Exit, string(one.State)), lastLines(string(tail(one.Log, 4<<10)), 20))
		}
		if one.Port > 0 && one.answers(time.Second) {
			k.mu.Lock()
			well := true
			p.Well = &well
			k.mu.Unlock()
			break
		}
		if one.Port == 0 && time.Since(began) >= grace {
			break
		}
	}
	return k.one(p), nil
}

// lastLines is the end of a text.
func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(len(lines)-n, 0):], "\n")
}
