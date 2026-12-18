package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary started with this set is an engine of a few lines.
const pretend = "DAE_TEST_ENGINE"

func TestMain(m *testing.M) {
	if how := os.Getenv(pretend); how != "" {
		pretendEngine(how)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func pretendEngine(how string) {
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		var m message
		_ = json.Unmarshal([]byte(line), &m)
		switch m.Method {
		case "initialize":
			version := Protocol
			if how == "old" {
				version = 0
			}
			fmt.Println("a stray print")
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"protocol":%d,"engine":{"version":"9.9","core_version":"1"}}}`+"\n", m.ID, version)
		case "die":
			fmt.Fprintln(os.Stderr, "thread 'main' panicked at src/x.rs:1:\nthe reason\nnote: run with `RUST_BACKTRACE=1`")
			os.Exit(101)
		case "shutdown":
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{}}`+"\n", m.ID)
			return
		}
	}
}

// anyone is a client that takes any engine.
var anyone = Initialize{Client: ClientInfo{Version: Development}}

type nobody struct{}

func (nobody) Notify(string, json.RawMessage) {}
func (nobody) Request(context.Context, string, json.RawMessage) (any, error) {
	return nil, &Error{Code: -32601, Message: "no such method"}
}

func TestAnEngineThatDiesSaysWhy(t *testing.T) {
	self, _ := os.Executable()
	t.Setenv(pretend, "new")
	p, err := Start(context.Background(), Options{Path: self, Handler: nobody{}, Initialize: anyone})
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != "9.9" {
		t.Errorf("version %q", p.Version)
	}
	if err := p.Call(context.Background(), "die", nil, nil); !errors.Is(err, ErrClosed) {
		t.Errorf("a call to a dead engine: %v", err)
	}
	death := p.Death().Error()
	if !strings.Contains(death, "the reason") || strings.Contains(death, "BACKTRACE") || !strings.Contains(death, "101") {
		t.Errorf("death: %s", death)
	}
	if err := p.Call(context.Background(), "x", nil, nil); !errors.Is(err, ErrClosed) {
		t.Errorf("after it: %v", err)
	}
}

func TestAnEngineOfAnotherReleaseIsRefused(t *testing.T) {
	self, _ := os.Executable()
	t.Setenv(pretend, "old")
	if _, err := Start(context.Background(), Options{Path: self, Handler: nobody{}, Initialize: anyone}); err == nil || !strings.Contains(err.Error(), "one release") {
		t.Errorf("started: %v", err)
	}
}

func TestTheEngineMustBeTheClientsVersion(t *testing.T) {
	self, _ := os.Executable()
	t.Setenv(pretend, "new")
	client := func(version string) error {
		p, err := Start(context.Background(), Options{Path: self, Handler: nobody{}, Initialize: Initialize{Client: ClientInfo{Version: version}}})
		if err == nil {
			p.Close()
		}
		return err
	}
	for _, version := range []string{"9.9", Development} {
		if err := client(version); err != nil {
			t.Errorf("client %s: %v", version, err)
		}
	}
	if err := client("9.8"); err == nil || !strings.Contains(err.Error(), "9.8") || !strings.Contains(err.Error(), "9.9") || !strings.Contains(err.Error(), "dae update") {
		t.Errorf("client 9.8: %v", err)
	}
}

func TestCloseEndsTheEngine(t *testing.T) {
	self, _ := os.Executable()
	t.Setenv(pretend, "new")
	p, err := Start(context.Background(), Options{Path: self, Handler: nobody{}, Initialize: anyone})
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	select {
	case <-p.Exited():
	default:
		t.Error("still running")
	}
}

type recorder struct {
	mu      sync.Mutex
	notes   []string
	request func(ctx context.Context, method string, params json.RawMessage) (any, error)
}

func (r *recorder) Notify(method string, params json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notes = append(r.notes, method+string(params))
}
func (r *recorder) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	return r.request(ctx, method, params)
}

// pair is two ends of one connection.
func pair(t *testing.T, a, b Handler) (*Conn, *Conn) {
	t.Helper()
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() { aw.Close(); bw.Close() })
	return NewConn(ar, aw, a), NewConn(br, bw, b)
}

func TestRequestsRunBothWaysAtOnceAndNotesKeepTheirOrder(t *testing.T) {
	var client, server *Conn
	left := &recorder{request: func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return map[string]string{"echo": method + string(params)}, nil
	}}
	right := &recorder{}
	ready := make(chan struct{})
	right.request = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		<-ready
		if method == "fail" {
			return nil, &Error{Code: -32000, Message: "no key", Data: ErrorData{Reason: ReasonUnauthorized, Provider: "x"}}
		}
		// While the client waits for this answer, it is asked something itself.
		var got map[string]string
		if err := server.Call(ctx, "tool", map[string]string{"a": "<b>"}, &got); err != nil {
			return nil, err
		}
		for i := range 50 {
			_ = server.Notify("n", i)
		}
		return got, nil
	}
	client, server = pair(t, left, right)
	close(ready)
	var got map[string]string
	if err := client.Call(context.Background(), "turn", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got["echo"] != `tool{"a":"<b>"}` {
		t.Errorf("echo %q", got["echo"])
	}
	// The notes were sent before the answer, so they have been seen when the answer is.
	if len(left.notes) != 50 || left.notes[0] != "n0" || left.notes[49] != "n49" {
		t.Errorf("notes %v", left.notes)
	}
	err := client.Call(context.Background(), "fail", nil, nil)
	if Reason(err) != ReasonUnauthorized || err.Error() != "no key" {
		t.Errorf("error %v", err)
	}
}

func TestCancellingReachesTheOtherSide(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	right := &recorder{request: func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	}}
	client, _ := pair(t, nobody{}, right)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	if err := client.Call(ctx, "slow", nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled call: %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the other side was not told")
	}
}

func TestALongLine(t *testing.T) {
	right := &recorder{request: func(_ context.Context, _ string, params json.RawMessage) (any, error) { return len(params), nil }}
	client, _ := pair(t, nobody{}, right)
	var n int
	if err := client.Call(context.Background(), "x", strings.Repeat("a", 3<<20), &n); err != nil || n != 3<<20+2 {
		t.Errorf("%d %v", n, err)
	}
}
