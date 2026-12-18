package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Variable names another engine binary than the one beside dae: a development build.
const Variable = "DAE_ENGINE"

// Development is the version of a dae that was built by hand, which takes any engine: the two are
// built one at a time while they are worked on.
const Development = "dev"

// Holder ties a process to this one's life, as tether.Tether does.
type Holder interface {
	Hold(pid int) (release func())
}

// Options say which engine to start and how.
type Options struct {
	// Path is the program; empty finds it. Args are for tests, whose models follow a script.
	Path       string
	Args       []string
	Initialize Initialize
	Handler    Handler
	// Tether may be nil. The engine ends by itself when its stdin closes; the tether is for one that
	// hangs.
	Tether Holder
}

// Process is a running engine.
type Process struct {
	*Conn
	// Version is what the engine said it is.
	Version string
	// Path is the program that runs.
	Path string

	cmd    *exec.Cmd
	stdin  io.Closer
	stderr *tail
	exited chan struct{}
	once   sync.Once
}

// Find is the engine's path: DAE_ENGINE, or the file beside this program.
func Find() (string, error) {
	if p := os.Getenv(Variable); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("%s names %s, which is not there", Variable, p)
		}
		return p, nil
	}
	name := "dae-engine"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		// `dae` is often a link in a folder on PATH; the engine lies beside what it points to.
		self = real
	}
	p := filepath.Join(filepath.Dir(self), name)
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("the agent engine is missing: %s should lie beside %s. Install dae again, or name the engine in %s", name, filepath.Base(self), Variable)
	}
	return p, nil
}

// Start starts the engine and introduces the client to it.
func Start(ctx context.Context, opt Options) (*Process, error) {
	path := opt.Path
	if path == "" {
		var err error
		if path, err = Find(); err != nil {
			return nil, err
		}
	}
	cmd := exec.Command(path, opt.Args...)
	// Its own group: Ctrl+C in line mode reaches every process of the terminal's foreground group,
	// and the engine must live to write down that the turn was interrupted.
	ownGroup(cmd)
	environ, err := withRoots(os.Environ(), opt.Initialize.DataDir)
	if err != nil {
		return nil, err
	}
	cmd.Env = environ
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &Process{Path: path, cmd: cmd, stdin: stdin, stderr: &tail{}, exited: make(chan struct{})}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the agent engine: %w", err)
	}
	release := func() {}
	if opt.Tether != nil {
		release = opt.Tether.Hold(cmd.Process.Pid)
	}
	p.Conn = NewConn(stdout, stdin, opt.Handler)
	go func() {
		// Wait closes the pipe it reads from, so the last answers are read first.
		<-p.Conn.Done()
		_ = cmd.Wait()
		release()
		close(p.exited)
	}()
	opt.Initialize.Protocol = Protocol
	var hello Initialized
	if err := p.Call(ctx, "initialize", opt.Initialize, &hello); err != nil {
		p.Close()
		if errors.Is(err, ErrClosed) {
			return nil, p.Death()
		}
		return nil, fmt.Errorf("the agent engine refused to start: %w", err)
	}
	p.Version = hello.Engine.Version
	if client := opt.Initialize.Client.Version; client != Development && p.Version != client {
		p.Close()
		return nil, fmt.Errorf("the engine %s is version %s and this dae is %s: they work only together. If dae was updated while this one ran, start it again; otherwise `dae update` or the install script puts them right", path, p.Version, client)
	}
	if hello.Protocol != Protocol {
		p.Close()
		return nil, fmt.Errorf("%s speaks version %d of the engine protocol, this dae version %d: they must come from one release", path, hello.Protocol, Protocol)
	}
	return p, nil
}

// Exited is closed when the process has ended.
func (p *Process) Exited() <-chan struct{} { return p.exited }

// Pid is the engine's process id.
func (p *Process) Pid() int { return p.cmd.Process.Pid }

// Death says how an engine that stopped by itself ended, for a person: its exit and the last it
// printed. It waits for the process to be gone.
func (p *Process) Death() error {
	select {
	case <-p.exited:
	case <-time.After(5 * time.Second):
		// It closed its stdout and lives on: nothing can be asked of it any more.
		_ = p.cmd.Process.Kill()
		<-p.exited
	}
	how := "stopped"
	if st := p.cmd.ProcessState; st != nil {
		how = "stopped (" + st.String() + ")"
	}
	last := p.stderr.String()
	if last == "" {
		return fmt.Errorf("the agent engine %s", how)
	}
	return fmt.Errorf("the agent engine %s: %s", how, last)
}

// Close ends the engine: it is asked to shut down, then its stdin closes, and one that still runs
// after a few seconds is killed.
func (p *Process) Close() {
	p.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = p.Call(ctx, "shutdown", nil, nil)
		_ = p.stdin.Close()
		select {
		case <-p.exited:
		case <-time.After(3 * time.Second):
			_ = p.cmd.Process.Kill()
			<-p.exited
		}
	})
}

// tail keeps the end of what the engine prints on stderr: a panic's message.
type tail struct {
	mu sync.Mutex
	b  []byte
}

const tailBytes = 8 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > tailBytes {
		t.b = append([]byte(nil), t.b[len(t.b)-tailBytes:]...)
	}
	return len(p), nil
}

// String is the last lines, without the backtrace advice every Rust panic ends with.
func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var lines []string
	for _, l := range strings.Split(strings.ToValidUTF8(string(t.b), "?"), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "note: run with `RUST_BACKTRACE") {
			lines = append(lines, l)
		}
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	return strings.Join(lines, "\n")
}
