package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/local"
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
		if _, err := runGit(root, true, args...); err != nil {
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
	s := &session{cwd: root, behind: &behind{prompt: "and the docs", cut: true, row: tui.AgentRow{Session: rows[0].ID, Title: "begin the work", AgentGrants: tui.AgentGrants{Mode: "plan"}, State: agents.Works}}}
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

// What the conversation may do when it leaves the terminal is what it may do from then on, whatever flags it
// was started with: also after its process has ended, and in a terminal that takes it back.
func TestTheModeGoesWithTheConversation(t *testing.T) {
	for _, c := range []struct {
		name   string
		flags  []string
		grants tui.AgentGrants
		runs   bool
	}{
		{"lowered from bypass", []string{"--dangerously-skip-permissions=true"}, tui.AgentGrants{Mode: "ask", Bypass: true}, false},
		{"still in bypass", []string{"--dangerously-skip-permissions=true"}, tui.AgentGrants{Mode: "bypass", Bypass: true}, true},
		{"forbidden by now", []string{"--allowedTools=Bash(touch *)"}, tui.AgentGrants{Mode: "ask"}, false},
		{"allowed by now", []string{"--name=before it was renamed"}, tui.AgentGrants{Mode: "ask", Rules: []tui.PermissionRule{{Kind: "allow", Rule: "Bash(touch *)", Scope: "session"}}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Every process begins the script anew.
			root := alone(t, says("", tool("Bash", m{"command": "touch made.txt"})), says("Done."))
			client := served(t)
			if code, _, errOut := dae(t, "", "-p", "begin"); code != 0 {
				t.Fatal(errOut)
			}
			made := filepath.Join(root, "made.txt")
			if err := os.Remove(made); err != nil {
				t.Fatal(err)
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
			s := &session{cwd: root, behind: &behind{prompt: "go on", row: tui.AgentRow{Session: rows[0].ID, Title: "x", AgentGrants: c.grants, State: agents.Idle}}}
			if err := s.handOver(c.flags, &strings.Builder{}); err != nil {
				t.Fatal(err)
			}
			want := agents.Permission
			if c.runs {
				want = agents.Done
			}
			look := func(when string) tui.AgentRow {
				t.Helper()
				r := becomes(t, client, want)
				if !reflect.DeepEqual(r.AgentGrants, c.grants) {
					t.Errorf("%s it may do %+v", when, r.AgentGrants)
				}
				if r.Title == "before it was renamed" {
					t.Errorf("%s it has its first name again", when)
				}
				if _, err := os.Stat(made); (err == nil) != c.runs {
					t.Errorf("%s the command ran: %v", when, err == nil)
				}
				_ = os.Remove(made)
				return r
			}
			look("in the background")

			if code, _, errOut := dae(t, "", "service", "stop"); code != 0 {
				t.Fatal(errOut)
			}
			if _, err := client.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			r := becomes(t, client, map[bool]tui.AgentState{true: agents.Done, false: agents.Interrupted}[c.runs])
			if _, err := agents.Wake(t.Context(), client, agents.Which{ID: r.ID, Task: agents.Task{Prompt: "once more"}, Env: os.Environ()}); err != nil {
				t.Fatal(err)
			}
			look("started again")

			if err := agents.Stop(t.Context(), client, r.ID); err != nil {
				t.Fatal(err)
			}
			for r.Address = "there"; r.Address != ""; time.Sleep(20 * time.Millisecond) {
				r, _ = agents.Holder(t.Context(), client, r.Session)
			}
			if code, _, errOut := dae(t, "and again\n", "--resume", r.Session); code != 0 {
				t.Fatal(errOut)
			}
			if _, err := os.Stat(made); (err == nil) != c.runs {
				t.Errorf("in a terminal the command ran: %v", err == nil)
			}
		})
	}
}

// An agent in a worktree that a terminal takes, by opening the conversation in its folder, and gives back
// still has the worktree to itself: deleted, it takes that along.
func TestAWorktreeComesBackFromATerminal(t *testing.T) {
	root := alone(t, says("Looked."))
	repository(t, root)
	c := served(t)
	if code, _, errOut := dae(t, "", "--bg", "-w=look", "look"); code != 0 {
		t.Fatal(errOut)
	}
	was := becomes(t, c, agents.Done)
	if err := agents.Stop(t.Context(), c, was.ID); err != nil {
		t.Fatal(err)
	}
	for r := was; r.Address != ""; time.Sleep(20 * time.Millisecond) {
		r, _ = agents.Holder(t.Context(), c, was.Session)
	}
	s := &session{cwd: was.Folder, behind: &behind{prompt: "once more", row: tui.AgentRow{Session: was.Session, Folder: was.Folder, State: agents.Idle}}}
	if err := s.handOver(nil, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	r := becomes(t, c, agents.Done)
	if r.ID == was.ID || r.Origin != root || r.Branch != "worktree-look" || r.Folder != was.Folder {
		t.Errorf("it came back as %+v", r)
	}
	if note, err := (&allAgents{client: c}).Remove(t.Context(), r); err != nil || !strings.Contains(note, "was removed") || worktrees(t, root) != 1 {
		t.Errorf("deleted, it says %q, %v", note, err)
	}
}

// Between two passes of a loop nothing happens, for up to a day, and the process has to be there for the
// next one.
func TestALoopIsNotQuiet(t *testing.T) {
	alone(t, says("Nothing new."))
	o, err := localOptions()
	if err != nil {
		t.Fatal(err)
	}
	b, err := local.New(o)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	s := &session{local: b, background: newBackground(service.NewClient(o.ConfigDir, o.DataDir, version), o.Features, b), hub: agents.NewHub(b, b.Grants, false)}
	if _, err := s.hub.Start(t.Context(), tui.StartRequest{}); err != nil {
		t.Fatal(err)
	}
	if !s.quiet() {
		t.Error("a conversation that was just opened is not quiet")
	}
	if _, err := s.background.Loop("1h anything new?"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); s.hub.Row().State != agents.Done || !s.hub.Quiet(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the first pass is not over: %+v", s.hub.Row())
		}
	}
	if s.quiet() {
		t.Error("a loop that waits for its next pass is quiet")
	}
	if _, err := s.background.Loop("stop"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); !s.quiet(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("without the loop it is not quiet")
		}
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
