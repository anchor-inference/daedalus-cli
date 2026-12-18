package local

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/engine/enginetest"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// These tests run the real engine with models that follow a script.

type m = map[string]any

func call(name string, input m) m { return m{"name": name, "input": input} }

func says(text string, tools ...m) m { return m{"text": text, "tools": append([]m{}, tools...)} }

// person drives a Backend as the screen does and keeps what it was shown.
type person struct {
	*Backend
	t      *testing.T
	events []tui.Event
	record string
	opt    Options
}

// home is a machine of its own for one test: a project, settings, data.
func home(t *testing.T) Options {
	t.Helper()
	root := permission.Real(t.TempDir())
	o := Options{Cwd: filepath.Join(root, "project"), ConfigDir: filepath.Join(root, "config"), DataDir: filepath.Join(root, "data"), Home: filepath.Join(root, "home"), Version: engine.Development, Trusted: true, EnginePath: enginetest.Path(t)}
	// Without AppData in the home folder Chromium on Windows starts and never answers.
	for _, d := range []string{o.Cwd, o.ConfigDir, o.DataDir, filepath.Join(o.Home, "AppData", "Local"), filepath.Join(o.Home, "AppData", "Roaming")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The engine finds the person's own Claude Code settings by these, and would run their hooks.
	t.Setenv("HOME", o.Home)
	t.Setenv("USERPROFILE", o.Home)
	t.Setenv(auth.EnvStore, "file")
	store, err := auth.OpenStore(o.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	o.Store, o.State = store, settings.LoadState(o.ConfigDir)
	return o
}

func start(t *testing.T, o Options, script m, r tui.StartRequest) (*person, tui.Session) {
	t.Helper()
	p := launch(t, o, script)
	s, err := p.Start(p.ctx(), r)
	if err != nil {
		t.Fatal(err)
	}
	return p, s
}

func launch(t *testing.T, o Options, script m) *person {
	t.Helper()
	dir := t.TempDir()
	p := &person{t: t, record: filepath.Join(dir, "requests.jsonl")}
	script["record"] = p.record
	raw, _ := json.Marshal(script)
	file := filepath.Join(dir, "script.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	o.EngineArgs = []string{"--script", file}
	p.opt = o
	b, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	p.Backend = b
	return p
}

func (p *person) ctx() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	p.t.Cleanup(cancel)
	return ctx
}

// until reads events up to one that fits.
func until[T tui.Event](p *person, fits func(T) bool) T {
	p.t.Helper()
	timeout := time.After(30 * time.Second)
	for {
		select {
		case e, ok := <-p.Events():
			if !ok {
				p.t.Fatalf("the events ended while waiting for %T", *new(T))
			}
			p.events = append(p.events, e)
			if v, is := e.(T); is && (fits == nil || fits(v)) {
				return v
			}
		case <-timeout:
			p.t.Fatalf("no %T came; the last events: %+v", *new(T), p.events[max(0, len(p.events)-6):])
		}
	}
}

func (p *person) send(text string) {
	p.t.Helper()
	if err := p.Send(p.ctx(), tui.Prompt{Text: text}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *person) ended() tui.TurnEnded {
	p.t.Helper()
	return until[tui.TurnEnded](p, nil)
}

func (p *person) write(name, text string) {
	p.t.Helper()
	path := filepath.Join(p.opt.Cwd, name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *person) read(name string) string {
	raw, err := os.ReadFile(filepath.Join(p.opt.Cwd, name))
	if err != nil {
		return "(" + err.Error() + ")"
	}
	return string(raw)
}

func (p *person) requests() []string {
	p.t.Helper()
	f, err := os.Open(p.record)
	if err != nil {
		p.t.Fatal(err)
	}
	defer f.Close()
	var out []string
	s := bufio.NewScanner(f)
	s.Buffer(nil, 64<<20)
	for s.Scan() {
		out = append(out, s.Text())
	}
	return out
}

func mode(v permission.Mode) *permission.Mode { return &v }

func TestTurnWithApprovalEditResumeAndRewind(t *testing.T) {
	o := home(t)
	o.Mode = mode(permission.Ask)
	script := m{"replies": m{"main": []m{
		says("Looking.", call("Read", m{"file_path": "a.txt"})),
		{"text": "Changing.", "expect": "one", "tools": []m{call("Edit", m{"file_path": "a.txt", "old_string": "one", "new_string": "two"})}},
		{"text": "Testing.", "expect": "Changed a.txt", "tools": []m{call("Bash", m{"command": "echo ran > b.txt && cat a.txt", "description": "Try it"})}},
		{"text": "All done.", "expect": "two"},
	}}}
	p, s := start(t, o, script, tui.StartRequest{})
	p.write("a.txt", "one\n")
	if s.Info.ID == "" || s.Info.Model != "script/claude-scripted" {
		t.Fatalf("%+v", s.Info)
	}
	if err := p.Send(p.ctx(), tui.Prompt{Text: "change it", ClientID: "mine"}); err != nil {
		t.Fatal(err)
	}
	if u := until[tui.UserMessage](p, nil); u.ID != "mine" || u.Text != "change it" {
		t.Fatalf("%+v", u)
	}
	r := until[tui.PermissionRequested](p, nil).Request
	if r.Tool != "Edit" || r.Change == nil || r.Change.Before == r.Change.After || r.Source != tui.SourceLocal {
		t.Fatalf("%+v", r)
	}
	if p.read("a.txt") != "one\n" {
		t.Fatal("changed before the answer")
	}
	if err := p.Decide(p.ctx(), r.ID, tui.Decision{Kind: tui.Allow}); err != nil {
		t.Fatal(err)
	}
	if c := until[tui.FileChanged](p, nil); !strings.Contains(c.Change.After, "two") {
		t.Fatalf("%+v", c)
	}
	r = until[tui.PermissionRequested](p, nil).Request
	if r.Tool != "Bash" || r.Description != "Try it" {
		t.Fatalf("%+v", r)
	}
	if err := p.Decide(p.ctx(), r.ID, tui.Decision{Kind: tui.Allow}); err != nil {
		t.Fatal(err)
	}
	if end := p.ended(); end.Outcome != tui.TurnCompleted {
		t.Fatalf("%+v", end)
	}
	if p.read("a.txt") != "two\n" || p.read("b.txt") != "ran\n" {
		t.Fatal(p.read("a.txt"), p.read("b.txt"))
	}
	var said strings.Builder
	for _, e := range p.events {
		if d, ok := e.(tui.TextDelta); ok {
			said.WriteString(d.Text)
		}
	}
	if said.String() != "Looking.Changing.Testing.All done." {
		t.Fatal(said.String())
	}
	p.Close()

	// The conversation and what is needed to take it back outlive the process.
	q, again := start(t, o, m{"replies": m{"main": []m{says("Again.")}}}, tui.StartRequest{Continue: true})
	if again.Info.ID != s.Info.ID {
		t.Fatalf("continued %s, not %s", again.Info.ID, s.Info.ID)
	}
	var kinds []string
	for _, e := range again.History {
		switch e := e.(type) {
		case tui.UserMessage:
			kinds = append(kinds, "user:"+e.Text)
		case tui.TextDelta:
			kinds = append(kinds, "text:"+e.Text)
		case tui.ToolStarted:
			kinds = append(kinds, "tool:"+e.Name)
		case tui.FileChanged:
			kinds = append(kinds, "file")
		}
	}
	if got := strings.Join(kinds, " "); got != "user:change it text:Looking. tool:Read text:Changing. tool:Edit file text:Testing. tool:Bash text:All done." {
		t.Fatal(got)
	}
	if again.Info.Transcript == "" {
		t.Fatal("no transcript file")
	}
	points, err := q.Checkpoints(q.ctx())
	if err != nil || len(points) != 1 || !points[0].Code || len(points[0].Files) != 1 || points[0].Files[0].Path != "a.txt" {
		t.Fatalf("%+v %v", points, err)
	}
	if err := q.Rewind(q.ctx(), points[0].ID, tui.RewindBoth); err != nil {
		t.Fatal(err)
	}
	if h := until[tui.HistoryReset](q, nil); len(h.History) != 0 {
		t.Fatalf("%+v", h.History)
	}
	if n := until[tui.Notice](q, nil); !strings.Contains(n.Text, "a.txt") {
		t.Fatal(n.Text)
	}
	if q.read("a.txt") != "one\n" {
		t.Fatal(q.read("a.txt"))
	}
	q.send("hello")
	if end := q.ended(); end.Outcome != tui.TurnCompleted {
		t.Fatalf("%+v", end)
	}
	if list, err := q.Sessions(q.ctx(), 10); err != nil || len(list) != 1 || list[0].LastPrompt != "hello" {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestSummariesOfAPart(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{says("One."), says("Two."), says("Three.")}, "compact": []m{{"text": "The beginning in short."}}}}, tui.StartRequest{})
	for _, text := range []string{"first", "second", "third"} {
		p.send(text)
		p.ended()
	}
	points, err := p.Checkpoints(p.ctx())
	if err != nil || len(points) != 3 || points[0].Files == nil || points[0].Code {
		t.Fatalf("%+v %v", points, err)
	}
	if err := p.Rewind(p.ctx(), points[1].ID, tui.RewindSummarizeBefore); err != nil {
		t.Fatal(err)
	}
	if c := until(p, func(c tui.CompactionChanged) bool { return !c.Running }); c.Err != "" || c.Summary != "The beginning in short." {
		t.Fatalf("%+v", c)
	}
	if err := p.Rewind(p.ctx(), points[2].ID, tui.RewindSummarize); err != nil {
		t.Fatal(err)
	}
	h := until[tui.HistoryReset](p, nil).History
	if c, ok := h[len(h)-1].(tui.CompactionChanged); !ok || c.Summary == "" {
		t.Fatalf("%+v", h)
	}
}

func TestDenyWithAWordGoesOnAndWithoutOneStops(t *testing.T) {
	o := home(t)
	o.Mode = mode(permission.Ask)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("Bash", m{"command": "make"})),
		{"text": "", "expect": "use ninja", "tools": []m{call("Bash", m{"command": "ninja"})}},
		says("never said"),
	}}}, tui.StartRequest{Prompt: "build"})
	r := until[tui.PermissionRequested](p, nil).Request
	if r.Similar != "make" && !strings.HasPrefix(r.Similar, "make") {
		t.Fatalf("%+v", r)
	}
	_ = p.Decide(p.ctx(), r.ID, tui.Decision{Kind: tui.Deny, Feedback: "use ninja"})
	r = until[tui.PermissionRequested](p, nil).Request
	if r.Text != "ninja" {
		t.Fatalf("%+v", r)
	}
	_ = p.Decide(p.ctx(), r.ID, tui.Decision{Kind: tui.Deny})
	if end := p.ended(); end.Outcome != tui.TurnInterrupted {
		t.Fatalf("%+v", end)
	}
	if len(p.Denials()) != 2 {
		t.Fatalf("%+v", p.Denials())
	}
}

func TestDontAskAgainIsKept(t *testing.T) {
	o := home(t)
	o.Mode = mode(permission.Ask)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("Bash", m{"command": "touch one.txt"})),
		says("", call("Bash", m{"command": "touch two.txt"})),
		says("Done."),
	}}}, tui.StartRequest{Prompt: "go"})
	r := until[tui.PermissionRequested](p, nil).Request
	if r.Similar == "" {
		t.Fatalf("%+v", r)
	}
	_ = p.Decide(p.ctx(), r.ID, tui.Decision{Kind: tui.AllowSimilar})
	p.ended()
	for _, e := range p.events[len(p.events)-1:] {
		if _, again := e.(tui.PermissionRequested); again {
			t.Fatal("asked again")
		}
	}
	raw, err := os.ReadFile(filepath.Join(o.Cwd, ".daedalus", "settings.local.json"))
	if err != nil || !strings.Contains(string(raw), "Bash(touch") {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestInterruptWhileACommandRuns(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("Bash", m{"command": "echo begun; sleep 30"})),
		says("And on."),
	}}}, tui.StartRequest{Prompt: "wait"})
	until(p, func(e tui.ToolProgress) bool { return strings.Contains(e.Text, "begun") })
	if err := p.Interrupt(p.ctx()); err != nil {
		t.Fatal(err)
	}
	if end := p.ended(); end.Outcome != tui.TurnInterrupted {
		t.Fatalf("%+v", end)
	}
	if err := p.Interrupt(p.ctx()); err != nil {
		t.Fatal("stopping what does not run is no error:", err)
	}
	p.send("go on")
	if end := p.ended(); end.Outcome != tui.TurnCompleted {
		t.Fatalf("%+v", end)
	}
}

func TestInterruptWhileAQuestionWaits(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("AskUser", m{"questions": []m{{"question": "Which?", "options": []m{{"label": "A"}, {"label": "B"}}}}})),
		{"text": "", "expect": "B", "tools": []m{call("Write", m{"file_path": filepath.Join(filepath.Dir(o.Cwd), "out.txt"), "content": "x"})}},
	}}}, tui.StartRequest{Prompt: "ask me"})
	q := until[tui.QuestionAsked](p, nil).Question
	if q.Items[0].Text != "Which?" || len(q.Items[0].Options) != 2 {
		t.Fatalf("%+v", q)
	}
	_ = p.Answer(p.ctx(), q.ID, []tui.Answer{{Selected: []string{"B"}}})
	r := until[tui.PermissionRequested](p, nil).Request
	if !r.Elevated || !strings.Contains(r.Reason, "outside the working folder") {
		t.Fatalf("%+v", r)
	}
	_ = p.Interrupt(p.ctx())
	if res := until[tui.PermissionResolved](p, nil); res.ID != r.ID {
		t.Fatalf("%+v", res)
	}
	if end := p.ended(); end.Outcome != tui.TurnInterrupted {
		t.Fatalf("%+v", end)
	}
	if err := p.Decide(p.ctx(), r.ID, tui.Decision{}); err == nil {
		t.Fatal("answered a question that is gone")
	}
}

func TestPlanIsApproved(t *testing.T) {
	o := home(t)
	o.Mode = mode(permission.Plan)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("Write", m{"file_path": "a.txt", "content": "x"})),
		{"text": "", "expect": "Plan mode is on", "tools": []m{call("ExitPlanMode", m{"plan": "Write a."})}},
		{"text": "", "expect": "Plan mode is off", "tools": []m{call("Write", m{"file_path": "a.txt", "content": "x"})}},
		says("Done."),
	}}}, tui.StartRequest{Prompt: "plan it"})
	plan := until[tui.PlanProposed](p, nil).Plan
	if plan.Text != "Write a." || plan.Path == "" {
		t.Fatalf("%+v", plan)
	}
	_ = p.DecidePlan(p.ctx(), plan.ID, tui.PlanDecision{Approved: true, Guard: tui.GuardAuto})
	if end := p.ended(); end.Outcome != tui.TurnCompleted || p.read("a.txt") != "x" {
		t.Fatalf("%+v %s", end, p.read("a.txt"))
	}
	if p.Guard() != tui.GuardAuto {
		t.Fatal(p.Guard())
	}
	if first := p.requests()[0]; !strings.Contains(first, "Plan mode is on") {
		t.Fatal("the model was not told of plan mode")
	}
}

func TestBackgroundJobIsTold(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("Bash", m{"command": "read line; sleep 0.5; echo end $line", "run_in_background": true})),
		says("Started."),
		{"text": "It ended.", "expect": "echo end"},
	}}}, tui.StartRequest{Prompt: "go"})
	p.ended()
	if end := p.ended(); end.Outcome != tui.TurnCompleted {
		t.Fatalf("%+v", end)
	}
	var text string
	for _, e := range p.events {
		if d, ok := e.(tui.TextDelta); ok {
			text += d.Text
		}
	}
	if !strings.Contains(text, "It ended.") {
		t.Fatal(text)
	}
}

func TestEngineDiesAndTheConversationGoesOn(t *testing.T) {
	o := home(t)
	p, s := start(t, o, m{"replies": m{"main": []m{says("", call("Bash", m{"command": "echo begun; sleep 30"}))}}}, tui.StartRequest{Prompt: "remember the word heron"})
	until(p, func(e tui.ToolProgress) bool { return strings.Contains(e.Text, "begun") })
	p.Backend.mu.Lock()
	pid := p.Backend.proc.Pid()
	// The next one begins its script anew, and this one has nothing in it but plain answers.
	plain := filepath.Join(t.TempDir(), "script.json")
	raw, _ := json.Marshal(m{"replies": m{"main": []m{says("Back.")}}, "record": p.record})
	_ = os.WriteFile(plain, raw, 0o600)
	p.Backend.opt.EngineArgs = []string{"--script", plain}
	p.Backend.mu.Unlock()
	proc, _ := os.FindProcess(pid)
	_ = proc.Kill()
	if end := p.ended(); end.Outcome != tui.TurnFailed || !strings.Contains(end.Err, "goes on") {
		t.Fatalf("%+v", end)
	}
	p.send("and now?")
	if end := p.ended(); end.Outcome != tui.TurnCompleted {
		t.Fatalf("%+v", end)
	}
	all := p.requests()
	if p.SessionID() != s.Info.ID || !strings.Contains(all[len(all)-1], "heron") {
		t.Fatal("the conversation was lost")
	}
}

func TestMentionedFilesAndClear(t *testing.T) {
	o := home(t)
	p, s := start(t, o, m{"replies": m{"main": []m{says("Read."), says("Fresh.")}}}, tui.StartRequest{})
	p.write("notes.txt", "the cargo is copper\nsecond\n")
	p.send("what is in @notes.txt, someone@example.com?")
	p.ended()
	if r := p.requests()[0]; !strings.Contains(r, "the cargo is copper") {
		t.Fatal(r)
	}
	fresh, err := p.Clear(p.ctx())
	if err != nil || fresh.Info.ID == s.Info.ID || len(fresh.History) != 0 {
		t.Fatalf("%+v %v", fresh, err)
	}
	preview, err := p.PreviewSession(p.ctx(), s.Info.ID)
	if err != nil || len(preview) == 0 {
		t.Fatalf("%+v %v", preview, err)
	}
	p.send("hi")
	p.ended()
	if r := p.requests(); strings.Contains(r[len(r)-1], "copper") {
		t.Fatal("the old conversation is still there")
	}
	old, err := p.Start(p.ctx(), tui.StartRequest{Resume: s.Info.ID})
	if err != nil || old.Info.ID != s.Info.ID || len(old.History) == 0 {
		t.Fatalf("%+v %v", old, err)
	}
}

func TestHeadlessRefusesWhatNeedsAPerson(t *testing.T) {
	o := home(t)
	o.Headless = true
	o.Mode = mode(permission.Ask)
	o.Allow = []string{"Bash(touch *)"}
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("Bash", m{"command": "touch yes"}), call("Bash", m{"command": "mkfifo no"})),
		{"text": "Partly.", "expect": "nobody is here"},
	}}}, tui.StartRequest{Prompt: "go"})
	if end := p.ended(); end.Outcome != tui.TurnCompleted {
		t.Fatalf("%+v", end)
	}
	if d := p.Denials(); len(d) != 1 || d[0].Input["command"] != "mkfifo no" {
		t.Fatalf("%+v", d)
	}
	if p.read("yes") != "" || !strings.HasPrefix(p.read("no"), "(") {
		t.Fatal("the rule did not decide")
	}
}

func TestToolsOfAGPTModel(t *testing.T) {
	o := home(t)
	o.Model = "script/gpt-scripted"
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("ApplyPatch", m{"input": "*** Begin Patch\n*** Add File: new.txt\n+hello\n*** End Patch"})),
		says("Done."),
	}}}, tui.StartRequest{Prompt: "go"})
	if end := p.ended(); end.Outcome != tui.TurnCompleted || p.read("new.txt") != "hello\n" {
		t.Fatalf("%+v %q", end, p.read("new.txt"))
	}
	var first struct {
		Messages json.RawMessage `json:"messages"`
		Tools    []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	raw := p.requests()[0]
	if err := json.Unmarshal([]byte(raw), &first); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range first.Tools {
		names = append(names, tool.Name)
	}
	if all := strings.Join(names, " "); !strings.Contains(all, "ApplyPatch") || strings.Contains(all, "Edit") {
		t.Fatal(all)
	}
	c, err := p.Context(p.ctx())
	if err != nil || c.Window != 100_000 {
		t.Fatalf("%+v %v", c, err)
	}
	// The tools are paid for with every request.
	for _, part := range c.Parts {
		t.Logf("%s: %d", part.Name, part.Tokens)
		if part.Name == "tools" && part.Tokens > 5000 {
			t.Errorf("the tools take %d tokens", part.Tokens)
		}
	}
}

func TestCloseLeavesNothingBehind(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{says("", call("Bash", m{"command": "sleep 300", "run_in_background": true})), says("Ok.")}}}, tui.StartRequest{Prompt: "go"})
	p.ended()
	temp := p.temp
	p.Close()
	if _, err := os.Stat(temp); err == nil {
		t.Fatal("the temporary folder is left")
	}
	if runtime.GOOS == "linux" {
		if out, _ := exec.Command("pgrep", "-f", "^sleep 300$").Output(); len(out) > 0 {
			// Somebody else's may run; ours would have this process's folder as its own.
			for _, pid := range strings.Fields(string(out)) {
				if dir, _ := os.Readlink("/proc/" + pid + "/cwd"); dir == o.Cwd {
					t.Fatal("the job is still running")
				}
			}
		}
	}
}

// What the engine runs itself is asked about by the same rules.
func TestToolsOfTheEngineAreJudgedHere(t *testing.T) {
	o := home(t)
	o.Headless, o.Mode, o.Allow, o.Deny = true, mode(permission.Ask), []string{"mcp__docs__*"}, []string{"WebFetch(domain:example.com)"}
	p, _ := start(t, o, m{"replies": m{"main": []m{}}}, tui.StartRequest{})
	ask := func(tool string, input m, readOnly bool) string {
		var r engine.PermissionRequest
		r.Name, r.Input, r.ReadOnly = tool, input, readOnly
		return p.permissionRequest(p.ctx(), r).Decision
	}
	for _, c := range []struct {
		tool     string
		input    m
		readOnly bool
		want     string
	}{
		{"mcp__docs__search", m{"q": "x"}, false, "allow"},
		{"mcp__mail__send", m{}, false, "deny"},
		{"WebFetch", m{"url": "https://example.com/a"}, true, "deny"},
		{"WebFetch", m{"url": "https://example.org/a"}, true, "allow"},
	} {
		if got := ask(c.tool, c.input, c.readOnly); got != c.want {
			t.Errorf("%s %v: %s", c.tool, c.input, got)
		}
	}
}

func TestAModelThatDoesNotExistCanBePutRightFromHere(t *testing.T) {
	o := home(t)
	o.Model = "no/such"
	p := launch(t, o, m{"replies": m{"main": []m{says("Hello.")}}})
	if _, err := p.Start(p.ctx(), tui.StartRequest{}); err == nil || !strings.Contains(err.Error(), "there is no model no/such") {
		t.Fatalf("opened: %v", err)
	}
	if err := p.Send(p.ctx(), tui.Prompt{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "no conversation is open") {
		t.Fatalf("sent to nothing: %v", err)
	}
	models, err := p.Models(p.ctx())
	if err != nil || len(models) == 0 {
		t.Fatal(models, err)
	}
	if err := p.SetModel(p.ctx(), models[0].ID, ""); err != nil {
		t.Fatal(err)
	}
	if s, err := p.Start(p.ctx(), tui.StartRequest{}); err != nil || s.Info.Model != models[0].ID {
		t.Fatalf("%+v, %v", s.Info, err)
	}
	p.send("hi")
	if e := p.ended(); e.Outcome != tui.TurnCompleted {
		t.Fatalf("%+v", e)
	}
}

func TestASkillThatIsOffIsNotTold(t *testing.T) {
	o := home(t)
	skill := filepath.Join(o.Cwd, ".claude", "skills", "ship", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("---\ndescription: Ships it\n---\nShip."), 0o600); err != nil {
		t.Fatal(err)
	}
	script := func() m {
		return m{"replies": m{"main": []m{says("", call("Skill", m{"skill": "ship"})), says("Without it, then.")}}}
	}
	p, _ := start(t, o, script(), tui.StartRequest{})
	if err := p.EnableSkill(p.ctx(), "ship", false); err != nil {
		t.Fatal(err)
	}
	p.send("ship it")
	p.ended()
	r := p.requests()
	if !strings.Contains(r[1], "switched the skill") {
		t.Fatalf("the skill ran: %s", r[1])
	}
	// The running conversation keeps its beginning, and with it its cache; the next one has another.
	if !strings.Contains(r[1], "Ships it") {
		t.Fatal("the system prompt changed in the middle of a session")
	}
	next, _ := start(t, o, script(), tui.StartRequest{})
	skills, err := next.Skills(next.ctx())
	if i := slices.IndexFunc(skills, func(s tui.SkillInfo) bool { return s.Name == "ship" }); err != nil || i < 0 || skills[i].Enabled {
		t.Fatalf("%+v %v", skills, err)
	}
	next.send("ship it")
	next.ended()
	if strings.Contains(next.requests()[0], "Ships it") {
		t.Fatal("the next conversation is told of it")
	}
}

func TestAnAgentThatPlansChangesNothing(t *testing.T) {
	o := home(t)
	dir := filepath.Join(o.Cwd, ".claude", "agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]string{"planner": "plan", "careful": "default", "bold": "bypassPermissions"} {
		text := "---\nname: " + name + "\ndescription: It\npermissionMode: " + mode + "\n---\nWork."
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o.Mode = mode(permission.Auto)
	task := func(agent string) m {
		return call("Task", m{"description": "it", "prompt": "do it", "subagent_type": agent})
	}
	write := func(file string) m { return says("", call("Write", m{"path": file, "content": "x\n"})) }
	p, _ := start(t, o, m{"replies": m{
		"main": []m{says("", task("planner")), says("", task("careful")), says("", task("bold")), says("Done.")},
		"task": []m{write("planned.txt"), says("A plan."), write("asked.txt"), says("Written."), write("bold.txt"), says("Written.")},
	}}, tui.StartRequest{})
	p.send("go")
	asked := until[tui.PermissionRequested](p, nil).Request
	if !strings.Contains(asked.Reason, "subagent") {
		t.Fatalf("the question does not say why it is put: %+v", asked)
	}
	if err := p.Decide(p.ctx(), asked.ID, tui.Decision{Kind: tui.Allow}); err != nil {
		t.Fatal(err)
	}
	p.ended()
	if got := []string{p.read("planned.txt"), p.read("asked.txt"), p.read("bold.txt")}; !strings.HasPrefix(got[0], "(open ") || got[1] != "x\n" || got[2] != "x\n" {
		t.Fatalf("%q", got)
	}
	all := strings.Join(p.requests(), "\n")
	if !strings.Contains(all, "You work in plan mode") || !strings.Contains(all, "Your definition has the mode plan") {
		t.Fatal("the planner is not told what it may do")
	}
	// In a session that plans nothing widens it.
	o.Mode = mode(permission.Plan)
	p, _ = start(t, o, m{"replies": m{"main": []m{says("", task("careful")), says("Done.")}, "task": []m{write("never.txt"), says("No.")}}}, tui.StartRequest{})
	p.send("go")
	p.ended()
	if got := p.read("never.txt"); !strings.HasPrefix(got, "(open ") {
		t.Fatalf("an agent in default mode wrote in a session that plans: %q", got)
	}
}

func TestTheNextPromptIsPredicted(t *testing.T) {
	o := home(t)
	model := func(id string, input float64) m {
		return m{"id": id, "label": id, "context_window": 200_000, "max_output_tokens": 8_000, "price": m{"input": input, "output": 5 * input}}
	}
	script := func() m {
		return m{
			"models":  []m{model("script/claude-big", 5), model("script/claude-small", 0.01)},
			"replies": m{"main": []m{says("Fixed. Shall I run the tests?")}, "suggest": []m{says("yes, run the tests")}},
		}
	}
	p, _ := start(t, o, script(), tui.StartRequest{})
	p.send("fix it")
	p.ended()
	// Without a smaller model the big one would cost more than its hundredth: nothing is asked.
	if text, err := p.Suggest(p.ctx()); text != "" || err != nil {
		t.Fatalf("%q %v", text, err)
	}
	if n := len(p.requests()); n != 1 {
		t.Fatalf("%d requests for one turn", n)
	}
	if err := os.WriteFile(filepath.Join(o.ConfigDir, "config.json"), []byte(`{"small_model": "script/claude-small"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ = start(t, o, script(), tui.StartRequest{})
	p.send("fix it")
	p.ended()
	if text, err := p.Suggest(p.ctx()); text != "yes, run the tests" || err != nil {
		t.Fatalf("%q %v", text, err)
	}
}

func TestTheThresholdOfASessionAndOfAllNewOnes(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{says("Hello.")}}}, tui.StartRequest{})
	at := func(chosen *tui.Compaction, always bool) int {
		t.Helper()
		u, err := p.SetCompaction(p.ctx(), chosen, always)
		if err != nil {
			t.Fatal(err)
		}
		return u.CompactAt
	}
	usual := at(nil, false)
	if got := at(&tui.Compaction{At: 50_000}, false); got != 50_000 {
		t.Fatal(got)
	}
	fresh := func() int {
		t.Helper()
		if _, err := p.Clear(p.ctx()); err != nil {
			t.Fatal(err)
		}
		u, err := p.Context(p.ctx())
		if err != nil {
			t.Fatal(err)
		}
		return u.CompactAt
	}
	if got := fresh(); got != usual {
		t.Fatalf("a choice for one session reached the next: %d", got)
	}
	at(&tui.Compaction{At: 60_000}, true)
	if got := fresh(); got != 60_000 {
		t.Fatalf("the choice for every session did not reach the next: %d", got)
	}
	if got := at(nil, true); got != usual {
		t.Fatalf("the choice was not taken back here: %d", got)
	}
	if got := fresh(); got != usual {
		t.Fatalf("nor for the next: %d", got)
	}
}

// What a conversation may do is handed to the process that goes on with it, in the place of what that was
// started with.
func TestGrantsGoToAnotherProcess(t *testing.T) {
	o := home(t)
	o.Mode, o.Bypass = mode(permission.Ask), true
	p := launch(t, o, m{})
	if got := p.GuardName(); got != "ask" {
		t.Errorf("the mode that is named and the flag that allows bypass make %s", got)
	}
	added := permission.Real(t.TempDir())
	if err := p.AddFolder(p.ctx(), added); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []tui.RuleKind{"deny", "ask", "allow"} {
		if err := p.AddRule(p.ctx(), tui.PermissionRule{Kind: kind, Rule: "Bash(git push *)"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.SetGuard(p.ctx(), tui.GuardPlan); err != nil {
		t.Fatal(err)
	}
	g := p.Grants()
	if g.Mode != "plan" || !g.Bypass || !slices.Equal(g.Folders, []string{added}) || len(g.Rules) != 3 {
		t.Errorf("it may do %+v", g)
	}

	o = home(t)
	o.Bypass, o.Folders, o.Allow = true, []string{t.TempDir()}, []string{"Bash(rm *)"}
	p = launch(t, o, m{})
	if got := p.GuardName(); got != "bypass" {
		t.Errorf("the flag alone makes %s", got)
	}
	if err := p.Regrant(g); err != nil {
		t.Fatal(err)
	}
	if got := p.Grants(); !reflect.DeepEqual(got, g) {
		t.Errorf("handed over it is %+v, and was %+v", got, g)
	}
	if err := p.Regrant(tui.AgentGrants{Mode: "bypass"}); err == nil {
		t.Error("bypass came without its flag")
	}
	if err := p.Regrant(tui.AgentGrants{Mode: "auto"}); err != nil || slices.Contains(p.Guards(), tui.GuardBypass) {
		t.Errorf("without the flag there are %v, %v", p.Guards(), err)
	}
}
