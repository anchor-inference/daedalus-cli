package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// served lets a test have the background service, and ends it with the test.
func served(t *testing.T) *service.Client {
	t.Helper()
	t.Setenv("CI", "")
	c, err := backgroundClient()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Stop(ctx); err != nil && !errors.Is(err, service.ErrNotRunning) {
			t.Error(err)
		}
	})
	return c
}

// prints waits until a command says something.
func prints(t *testing.T, want string, args ...string) string {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		_, out, errOut := dae(t, "", args...)
		if strings.Contains(out, want) {
			return out
		}
		if time.Now().After(end) {
			t.Fatalf("dae %v does not come to say %q:\n%s%s", args, want, out, errOut)
		}
	}
}

// A schedule with nobody at a terminal: the same headless run as `dae -p`, with the tools its mode
// allows, what needed the person refused and named, and the outcome kept.
func TestAScheduleWithNobodyThere(t *testing.T) {
	root := alone(t, says("", tool("Bash", m{"command": "echo made > made.txt"}), tool("Bash", m{"command": "touch /outside-the-folder"})), says("Half of it is done."))
	served(t)
	code, out, errOut := dae(t, "", "schedule", "add", "--name", "half", "in", "1s", "do", "it")
	if code != 0 || !strings.HasPrefix(out, "half: once, next ") {
		t.Fatal(code, out, errOut)
	}
	out = prints(t, "Half of it is done.", "schedule", "show", "half")
	if !strings.Contains(out, "needed you for Bash: touch /outside-the-folder") || strings.Contains(out, "echo made") {
		t.Error(out)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "made.txt")); string(raw) != "made\n" {
		t.Errorf("%q", raw)
	}
	if _, out, _ := dae(t, "", "sessions"); !strings.Contains(out, "half") || strings.Contains(out, "[The schedule") {
		t.Error(out)
	}
	if code, out, _ := dae(t, "", "service"); code != 0 || !strings.Contains(out, "running since") {
		t.Error(code, out)
	}
	if code, out, _ := dae(t, "", "service", "stop"); code != 0 || !strings.Contains(out, "has ended") {
		t.Error(code, out)
	}
	// What there was is shown without a service, and none is started for that.
	if _, out, _ := dae(t, "", "schedule"); !strings.Contains(out, "half") {
		t.Error(out)
	}
	if _, out, _ := dae(t, "", "service"); !strings.Contains(out, "not running") {
		t.Error(out)
	}
}

func TestTheServiceSwitchedOff(t *testing.T) {
	alone(t)
	served(t)
	if code, out, errOut := dae(t, "", "service", "disable"); code != 0 || !strings.Contains(out, "switched off") {
		t.Fatal(code, out, errOut)
	}
	code, _, errOut := dae(t, "", "schedule", "add", "in 5m", "look")
	if code == 0 || !strings.Contains(errOut, "needs the background service") || !strings.Contains(errOut, "service enable") {
		t.Error(code, errOut)
	}
	if code, out, errOut := dae(t, "", "service", "enable"); code != 0 || !strings.Contains(out, "running since") {
		t.Error(code, out, errOut)
	}
}

func TestWrongServiceCommands(t *testing.T) {
	alone(t)
	for _, args := range [][]string{{"service", "dance"}, {"service", "stop", "it"}, {"services", "start", "x"}, {"services", "stop"}, {"schedule", "add", "look"}, {"schedule", "add", "in 5m"}, {"schedule", "change", "x"}, {"schedule", "show"},
		{"schedule", "add", "--permission-mode", "bypass", "in 5m", "look"}} {
		if code, _, errOut := dae(t, "", args...); code != 2 || errOut == "" {
			t.Errorf("%v: exit %d, %s", args, code, errOut)
		}
	}
}

// The whole of it on a terminal: the agent starts a program and makes a schedule, the prompt comes into
// the open conversation, and a service that is killed comes back and finds the program as it was.
func TestTheServiceAndTheTerminal(t *testing.T) {
	through := func(name string, arguments m) m { return tool("CallTool", m{"name": name, "arguments": arguments}) }
	root := alone(t,
		says("", through("Service", m{"action": "start", "name": "watcher", "command": "echo watching; sleep 300"}), through("Schedule", m{"action": "create", "name": "check", "prompt": "look at the build", "when": "in 3s"})),
		says("Both stand."),
		m{"text": "The build is green.", "expect": "is due: once"},
		says("The loop saw nothing."))
	c := served(t)
	s, _ := shown(t, root)
	s.send("set it up")
	s.wait("set it up")
	s.send("\r")
	s.wait("stand.")
	s.wait("is due.")
	s.wait("green.")
	prints(t, "watcher  running", "services")
	if _, out, _ := dae(t, "", "services", "logs", "watcher"); !strings.Contains(out, "watching") {
		t.Error(out)
	}

	var before, after service.Status
	if err := c.Ask(t.Context(), "status", nil, &before); err != nil {
		t.Fatal(err)
	}
	programs, err := os.ReadFile(c.Place.File("programs.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := os.FindProcess(before.Pid)
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); c.Ask(t.Context(), "status", nil, &after) != nil || after.Terminals == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the service did not come back")
		}
	}
	if after.Pid == before.Pid {
		t.Error("it was not killed")
	}
	if now, _ := os.ReadFile(c.Place.File("programs.json")); string(now) != string(programs) {
		t.Errorf("the program did not go on: %s\n%s", programs, now)
	}
	s.send("/loop --max 1 anything new?\r")
	s.wait("allowed")
	if code, out, errOut := dae(t, "", "services", "remove", "watcher"); code != 0 {
		t.Error(out, errOut)
	}
}
