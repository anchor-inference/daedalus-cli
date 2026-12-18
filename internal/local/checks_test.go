package local

import (
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

func TestACheckLeavesAReceiptInTheConversation(t *testing.T) {
	o := home(t)
	o.Mode = mode(permission.Ask)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("Checking.", aside("Verify", m{"claim": "The note is there", "command": "touch there && echo 3 passed in 0.10s"})),
		{"text": "It is.", "expect": "Verified: The note is there"},
	}}}, tui.StartRequest{})
	p.send("is it there?")
	// A check asks as a command does.
	r := until[tui.PermissionRequested](p, nil).Request
	if r.Tool != "Verify" || r.Text != "touch there && echo 3 passed in 0.10s" || r.Description != "Checks: The note is there" {
		t.Fatalf("%+v", r)
	}
	if err := p.Decide(p.ctx(), r.ID, tui.Decision{Kind: tui.Allow}); err != nil {
		t.Fatal(err)
	}
	done := until(p, func(e tui.ToolFinished) bool { return e.Receipt != nil })
	if c := done.Receipt; !c.Verified || *c.TestsRun != 3 || c.At.IsZero() {
		t.Fatalf("%+v", c)
	}
	p.ended()
	request := p.requests()[0]
	if !strings.Contains(request, "Check a claim with a command, and keep a receipt") || strings.Contains(request, "Exit code 0 is verified") {
		t.Error("the tool is not announced by its first line")
	}
	p.Close()

	// The receipt is kept with the conversation.
	_, again := start(t, o, m{"replies": m{}}, tui.StartRequest{Continue: true})
	kept := 0
	for _, e := range again.History {
		if f, ok := e.(tui.ToolFinished); ok && f.Receipt != nil && f.Receipt.Verified {
			kept++
		}
	}
	if kept != 1 {
		t.Fatalf("%d receipts in the history", kept)
	}
}

func TestARuleForCommandsIsOneForChecks(t *testing.T) {
	o := home(t)
	o.Deny = []string{"Bash(echo secret*)"}
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", aside("Verify", m{"claim": "x", "command": "echo secret words"})),
		{"text": "No.", "expect": "forbids this"},
	}}}, tui.StartRequest{})
	p.send("go")
	if e := p.ended(); e.Err != "" {
		t.Fatal(e.Err)
	}
}

func TestAWaitInTheBackgroundWakesTheAgent(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("Waiting.", aside("WaitFor", m{"path": "made.txt", "background": true})),
		{"text": "I am told when it is there.", "expect": "in the background as wait_1"},
		{"text": "There it is.", "expect": "made.txt is there."},
	}}}, tui.StartRequest{})
	p.send("wait for the file")
	p.ended()
	if jobs := p.Jobs(); len(jobs) != 1 || jobs[0].Command != "wait for made.txt" || jobs[0].State != tui.JobRunning {
		t.Fatalf("%+v", jobs)
	}
	p.write("made.txt", "")
	if e := p.ended(); e.Err != "" {
		t.Fatal(e.Err)
	}
	if n := len(p.requests()); n != 3 {
		t.Fatalf("%d requests", n)
	}
}

func TestTheToolsOutsideTheListStayWhenAComponentChanges(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("Hello."),
		says("", aside("WaitFor", m{"path": "."})),
		{"text": "Good.", "expect": "is there."},
	}}}, tui.StartRequest{})
	p.send("hello")
	p.ended()
	if err := p.FeaturesChanged(p.ctx()); err != nil {
		t.Fatal(err)
	}
	p.send("go on")
	if e := p.ended(); e.Err != "" {
		t.Fatal(e.Err)
	}
}
