package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/service"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// becomes waits until the only agent in the background stands so.
func becomes(t *testing.T, c *service.Client, want tui.AgentState) tui.AgentRow {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		rows, err := agents.List(t.Context(), c)
		if err == nil && len(rows) == 1 && rows[0].State == want {
			return rows[0]
		}
		if time.Now().After(end) {
			t.Fatalf("it does not come to be %s: %+v, %v", want, rows, err)
		}
	}
}

// An agent in a worktree of its own asks, is answered from elsewhere, and is done; the end of the service
// closes it, and it goes on where it was. Deleted, it leaves behind only what is nowhere else.
func TestAnAgentInTheBackground(t *testing.T) {
	root := alone(t, says("", tool("Bash", m{"command": "touch made.txt"})), says("It is `made`."))
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "someone"}, {"config", "user.email", "someone@example.com"}, {"commit", "-q", "--allow-empty", "-m", "begin"}} {
		if _, err := git(root, args...); err != nil {
			t.Fatal(err)
		}
	}
	c := served(t)
	code, out, errOut := dae(t, "", "--bg", "--permission-mode", "ask", "-w", "page", "make the page")
	if code != 0 || !strings.Contains(out, "make the page works in the background") {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	r := becomes(t, c, agents.Permission)
	if !strings.Contains(r.Doing, "touch made.txt") || r.Branch != "worktree-page" || r.Origin != root || r.Mode != "ask" || r.Session == "" {
		t.Errorf("the row is %+v", r)
	}
	if code, _, errOut := dae(t, "", "--resume", r.Session); code == 0 || !strings.Contains(errOut, "agents") {
		t.Errorf("a second one has the conversation: exit %d, %s", code, errOut)
	}
	all := &allAgents{client: c}
	if err := with(t.Context(), r, func(f *agents.Far, s tui.Session) error {
		return f.Decide(t.Context(), s.Pending[0].(tui.PermissionRequested).Request.ID, tui.Decision{Kind: tui.Allow})
	}); err != nil {
		t.Fatal(err)
	}
	if r = becomes(t, c, agents.Done); r.Said != "It is made." {
		t.Errorf("it said %q", r.Said)
	}

	if code, _, errOut := dae(t, "", "service", "stop"); code != 0 {
		t.Fatal(errOut)
	}
	if code, out, _ := dae(t, "", "agents"); code != 0 || !strings.Contains(out, "done") || !strings.Contains(out, "make the page") {
		t.Errorf("without the service there are\n%s", out)
	}
	if _, err := c.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r = becomes(t, c, agents.Done); r.Address != "" {
		t.Errorf("without its process it is %+v", r)
	}
	view, err := all.Open(t.Context(), r, true)
	if err != nil {
		t.Fatal(err)
	}
	s, err := view.Start(t.Context(), tui.StartRequest{})
	if err != nil || s.Info.ID != r.Session || !slices.ContainsFunc(s.History, func(e tui.Event) bool { f, ok := e.(tui.ToolFinished); return ok && !f.IsError }) {
		t.Errorf("opened again it is %+v with %d events, %v", s.Info, len(s.History), err)
	}
	view.Close()

	note, err := all.Remove(t.Context(), r)
	if err != nil || !strings.Contains(note, "1 changed file") {
		t.Errorf("it left %q, %v", note, err)
	}
	if _, err := os.Stat(filepath.Join(r.Folder, "made.txt")); err != nil {
		t.Error("what it made is gone")
	}
}

// What goes to the background from a terminal is told that it was cut off, and is the same conversation.
func TestAConversationGoesToTheBackground(t *testing.T) {
	root := alone(t, says("I begin."), says("It went on."))
	c := served(t)
	if code, _, errOut := dae(t, "", "-p", "begin the work"); code != 0 {
		t.Fatal(errOut)
	}
	b, err := openBackend()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := b.Sessions(t.Context(), 1)
	b.Close()
	if err != nil || len(rows) != 1 {
		t.Fatalf("there are %v, %v", rows, err)
	}
	s := &session{cwd: root, behind: &behind{prompt: "and the docs", cut: true, row: tui.AgentRow{Session: rows[0].ID, Title: "begin the work", Mode: "plan", State: agents.Works}}}
	var out strings.Builder
	if err := s.handOver(nil, &out); err != nil {
		t.Fatal(err)
	}
	r := becomes(t, c, agents.Done)
	if r.Session != rows[0].ID || r.Title != "begin the work" || r.Mode != "plan" || r.Prompt != "and the docs" {
		t.Errorf("in the background it is %+v", r)
	}
	requests, _ := os.ReadFile(filepath.Join(filepath.Dir(root), "requests.jsonl"))
	if !strings.Contains(string(requests), "Your last turn was cut off") {
		t.Error("the agent is not told that it was cut off")
	}
}

func TestFlagsThatDoNotGoToTheBackground(t *testing.T) {
	alone(t)
	for _, args := range [][]string{{"--bg"}, {"--bg", "-p", "x"}, {"--bg", "--json-schema", "{}", "x"}, {"--bg", "-r", "--", "x"}, {"--bg", "--timeout", "5s", "x"}} {
		if code, out, errOut := dae(t, "", args...); code != 2 || errOut == "" {
			t.Errorf("dae %q: exit %d, %s%s", args, code, out, errOut)
		}
	}
	if code, out, _ := dae(t, "", "agents", "list"); code != 0 || !strings.Contains(out, "No conversation is open") {
		t.Errorf("exit %d: %s", code, out)
	}
}
