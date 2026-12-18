package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
)

// TestMain lets this program be the service that a client under test starts. Its one part only answers,
// and its version is in its name.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "service" && os.Args[2] == "run" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		exe, _ := os.Executable()
		version := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(exe), "dae-"), ".exe")
		err := Run(ctx, Options{Place: At(os.Getenv("TEST_DATA")), Version: version, Exe: exe, Parts: []Part{&echo{}}})
		if err != nil && !errors.Is(err, ErrRunning) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// echo is a part that tells and offers what it is asked to.
type echo struct{ d *Daemon }

func (*echo) Name() string            { return "echo" }
func (e *echo) Start(d *Daemon) error { e.d = d; return nil }
func (*echo) Summary() string         { return "an echo" }
func (*echo) Stop()                   {}
func (e *echo) Call(_ context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "say":
		return params, nil
	case "tell":
		var n News
		_ = json.Unmarshal(params, &n)
		e.d.Tell(n)
		return nil, nil
	case "offer":
		return e.d.Offer("echo.offer", params), nil
	}
	return nil, errors.New("no such method")
}

// installed is a client of a service of its own, whose program is a copy that can be replaced.
func installed(t *testing.T, version string) *Client {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "dae-"+version+".exe")
	copyProgram(t, exe)
	t.Setenv("TEST_DATA", dir)
	t.Setenv(config.EnvDataDir, dir)
	c := NewClient(dir, dir, version)
	c.Exe = exe
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.Stop(ctx); err != nil && !errors.Is(err, ErrNotRunning) {
			t.Error(err)
		}
	})
	return c
}

func copyProgram(t *testing.T, to string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	from, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	// As an update does it: beside the old one, then in its place.
	f, err := os.OpenFile(to+".new", os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(f, from); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(to+".new", to); err != nil {
		t.Skip("a running program is not replaced this way here: ", err)
	}
}

func say(t *testing.T, c *Client, text string) {
	t.Helper()
	var got string
	if err := c.Call(t.Context(), "echo.say", text, &got); err != nil || got != text {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestTheServiceIsStartedOnDemandAndStopped(t *testing.T) {
	c := installed(t, "1.0.0")
	if err := c.Ask(t.Context(), "status", nil, nil); !errors.Is(err, ErrNotRunning) {
		t.Fatal("asking alone started it:", err)
	}
	say(t, c, "hello")
	var s Status
	if err := c.Ask(t.Context(), "status", nil, &s); err != nil || s.Pid == 0 || s.Pid == os.Getpid() || !strings.Contains(s.String(), "an echo") {
		t.Fatalf("%+v, %v", s, err)
	}
	st, err := os.Stat(c.Place.Dir)
	if err != nil || st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("others may enter the folder of the socket: %v, %v", st.Mode(), err)
	}
	if err := c.Ask(t.Context(), "nothing.there", nil, nil); err == nil || !strings.Contains(err.Error(), "no method") {
		t.Error(err)
	}
	if err := c.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Ask(t.Context(), "status", nil, nil); !errors.Is(err, ErrNotRunning) {
		t.Error("it is there after its end:", err)
	}
}

func TestASwitchedOffServiceIsNotStarted(t *testing.T) {
	c := installed(t, "1.0.0")
	if err := c.config.Set(ID, "enabled", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), "echo.say", "x", nil); !errors.Is(err, ErrOff) {
		t.Error(err)
	}
}

// Many clients at once get one service, and a second service leaves at once.
func TestOneServiceWhoeverIsFirst(t *testing.T) {
	c := installed(t, "1.0.0")
	pids := make([]int, 12)
	var all sync.WaitGroup
	for i := range pids {
		all.Go(func() {
			r, err := c.Start(t.Context())
			if err != nil {
				t.Error(err)
			}
			pids[i] = r.Pid
		})
	}
	all.Wait()
	for _, pid := range pids {
		if pid != pids[0] || pid == 0 {
			t.Fatalf("several services: %v", pids)
		}
	}
	if err := Run(t.Context(), Options{Place: c.Place, Version: "1.0.0", Exe: c.Exe}); !errors.Is(err, ErrRunning) {
		t.Errorf("a second service: %v", err)
	}
}

func TestAKilledServiceIsReplaced(t *testing.T) {
	c := installed(t, "1.0.0")
	first, err := c.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	news := make(chan []News, 10)
	c.Attach(t.Context(), Terminal{News: func(n []News) { news <- n }, Take: func(string, json.RawMessage) bool { return false }}, func(err error) { t.Error(err) })
	waitFor(t, func() bool { return terminals(c) == 1 })
	p, err := os.FindProcess(first.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	// The open terminal brings it back, without anybody asking.
	waitFor(t, func() bool { return terminals(c) == 1 })
	second, err := c.Place.running()
	if err != nil || second.Pid == first.Pid {
		t.Errorf("%+v, %v", second, err)
	}
	if err := c.Call(t.Context(), "echo.tell", News{Title: "x", Text: "y"}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-news:
		if len(n) != 1 || n[0].Title != "x" {
			t.Error(n)
		}
	case <-time.After(5 * time.Second):
		t.Error("the terminal hears nothing")
	}
}

func terminals(c *Client) int {
	var s Status
	if c.Ask(context.Background(), "status", nil, &s) != nil {
		return 0
	}
	return s.Terminals
}

func waitFor(t *testing.T, so func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); !so(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it never came to that")
		}
	}
}

// A terminal does not bring back what the person stopped, and finds what they start again.
func TestAStoppedServiceStaysStopped(t *testing.T) {
	c := installed(t, "1.0.0")
	c.Attach(t.Context(), Terminal{News: func([]News) {}, Take: func(string, json.RawMessage) bool { return false }}, func(err error) { t.Error(err) })
	waitFor(t, func() bool { return terminals(c) == 1 })
	if err := c.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(watching + time.Second)
	if err := c.Ask(t.Context(), "status", nil, nil); !errors.Is(err, ErrNotRunning) {
		t.Fatal("the terminal has started it:", err)
	}
	say(t, c, "hello")
	waitFor(t, func() bool { return terminals(c) == 1 })
}

// What is told while no terminal is open waits for the next one, once, and survives the service.
func TestNewsWait(t *testing.T) {
	c := installed(t, "1.0.0")
	if err := c.Call(t.Context(), "echo.tell", News{Title: "tests", Text: "went well"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{1, 0} {
		ctx, leave := context.WithCancel(t.Context())
		news := make(chan []News, 1)
		c.Attach(ctx, Terminal{News: func(n []News) { news <- n }, Take: func(string, json.RawMessage) bool { return false }}, func(err error) { t.Error(err) })
		waitFor(t, func() bool { return terminals(c) == 1 })
		got := 0
		select {
		case n := <-news:
			got = len(n)
		case <-time.After(300 * time.Millisecond):
		}
		if got != want {
			t.Errorf("terminal %d got %d pieces of news, want %d", i+1, got, want)
		}
		leave()
		waitFor(t, func() bool { return terminals(c) == 0 })
	}
}

func TestAnOfferGoesToWhoTakesIt(t *testing.T) {
	c := installed(t, "1.0.0")
	var offered sync.Map
	for i, takes := range []bool{false, true} {
		c.Attach(t.Context(), Terminal{News: func([]News) {}, Take: func(method string, params json.RawMessage) bool {
			offered.Store(i, method+string(params))
			return takes
		}}, func(err error) { t.Error(err) })
		waitFor(t, func() bool { return terminals(c) == i+1 })
	}
	var taken bool
	if err := c.Call(t.Context(), "echo.offer", 7, &taken); err != nil || !taken {
		t.Errorf("%v, %v", taken, err)
	}
	if got, _ := offered.Load(1); got != "echo.offer7" {
		t.Error(got)
	}
}

// A client of a newer version makes the service take its program; the terminals come back to it.
func TestANewerProgramTakesOver(t *testing.T) {
	c := installed(t, "1.0.0")
	old, err := c.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	newer := NewClient(filepath.Dir(c.Place.Dir), filepath.Dir(c.Place.Dir), "1.1.0")
	newer.Exe = filepath.Join(filepath.Dir(c.Place.Dir), "dae-1.1.0.exe")
	copyProgram(t, newer.Exe)
	now, err := newer.Start(t.Context())
	if err != nil || now.Version != "1.1.0" || now.Exe != newer.Exe || !now.Started.After(old.Started) {
		t.Errorf("%+v, %v", now, err)
	}
	// An older client is content with it.
	say(t, c, "hello")
}

// After the update replaced the file, restart puts it in place, and what was asked is answered.
func TestRestartTakesTheInstalledProgram(t *testing.T) {
	c := installed(t, "1.0.0")
	before, err := c.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	copyProgram(t, c.Exe)
	if err := c.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := c.Place.running()
	if err != nil || !after.Started.After(before.Started) {
		t.Errorf("%+v, %v", after, err)
	}
	say(t, c, "still here")
}

func TestAPathTooLongForASocket(t *testing.T) {
	c := installed(t, "1.0.0")
	deep := filepath.Join(filepath.Dir(c.Place.Dir), strings.Repeat("long-name-", 12))
	t.Setenv("TEST_DATA", deep)
	long := NewClient(filepath.Dir(c.Place.Dir), deep, "1.0.0")
	long.Exe = c.Exe
	say(t, long, "hello")
	r, err := long.Place.running()
	if err != nil || len(r.Socket) > shortest {
		t.Fatalf("%+v, %v", r, err)
	}
	if err := long.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := os.Stat(filepath.Dir(r.Socket)); return errors.Is(err, os.ErrNotExist) })
}

func TestTheLogIsCut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	l, err := openLog(path)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 1023) + "\n")
	for range 3 * 1024 {
		if _, err := l.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	_ = l.f.Close()
	for _, p := range []string{path, path + ".old"} {
		if st, err := os.Stat(p); err != nil || st.Size() > maxLog {
			t.Errorf("%s: %v, %v", p, st, err)
		}
	}
}

// A terminal under Ctrl+Z reads nothing. The service goes on without it.
func TestASuspendedTerminalHoldsNobodyUp(t *testing.T) {
	c := installed(t, "1.0.0")
	say(t, c, "hello")
	r, err := c.Place.running()
	if err != nil {
		t.Fatal(err)
	}
	asleep, err := net.Dial("unix", r.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer asleep.Close()
	fmt.Fprintf(asleep, `{"jsonrpc":"2.0","id":1,"method":"hello","params":{"protocol":%d,"version":"1.0.0","terminal":true}}`+"\n", Protocol)
	waitFor(t, func() bool { return terminals(c) == 1 })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	long := strings.Repeat("x", 100<<10)
	for range 30 {
		if err := c.Call(ctx, "echo.tell", News{Title: "t", Text: long}, nil); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return terminals(c) == 0 })
}

// broken is a part whose list cannot be read.
type broken struct{ echo }

func (*broken) Name() string          { return "broken" }
func (*broken) Start(d *Daemon) error { var v []int; return d.Place().Load("broken.json", &v) }
func (b *broken) Stop()               { panic("it would write its file") }
func (b *broken) Summary() string     { panic("it knows nothing") }

func TestAPartThatCannotReadItsListLeavesItAlone(t *testing.T) {
	dir := t.TempDir()
	c := NewClient(dir, dir, "1.0.0")
	if err := os.MkdirAll(c.Place.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Place.File("broken.json"), []byte(`[1, 2,]`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		ended <- Run(ctx, Options{Place: c.Place, Version: "1.0.0", Exe: c.Exe, Parts: []Part{&broken{}, &echo{}}})
	}()
	waitFor(t, func() bool { return c.Ask(t.Context(), "status", nil, nil) == nil })
	if err := c.Call(t.Context(), "broken.say", "x", nil); err == nil || !strings.Contains(err.Error(), "broken.json") {
		t.Errorf("it answers: %v", err)
	}
	say(t, c, "the other part works")
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}
