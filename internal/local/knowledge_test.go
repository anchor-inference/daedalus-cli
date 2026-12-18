package local

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/features"
	"github.com/anchor-inference/daedalus-cli/internal/memory"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// equipped is home with the components a person has.
func equipped(t *testing.T) Options {
	o := home(t)
	o.Secrets = secrets.New(o.ConfigDir, o.Store, nil)
	o.Features = features.All(features.Places{ConfigDir: o.ConfigDir, DataDir: o.DataDir, Store: o.Store, Secrets: o.Secrets})
	return o
}

func aside(name string, arguments m) m {
	return call("CallTool", m{"name": name, "arguments": arguments})
}

// asked are the requests of one kind as the models got them.
func (p *person) asked(kind string) []m {
	p.t.Helper()
	var out []m
	for _, line := range p.requests() {
		var r m
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			p.t.Fatal(err)
		}
		if r["purpose"] == kind {
			out = append(out, r)
		}
	}
	return out
}

// text is a request as the model reads it.
func text(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.ReplaceAll(strings.ReplaceAll(b.String(), `\n`, "\n"), `\"`, `"`)
}

func contains(t *testing.T, where, text string, want bool, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(text, part) != want {
			t.Errorf("%s: %q there: %v\n%.6000s", where, part, !want, text)
		}
	}
}

func TestWhatOneConversationLearnsTheNextKnows(t *testing.T) {
	o := equipped(t)
	fact := m{"name": "short-answers", "description": "Wants the result first", "kind": "preference", "scope": "everywhere", "text": "Wants the result first. Why: reads on the phone."}
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", aside("Remember", fact), call("Task", m{"description": "look", "prompt": "look"})),
		says("Kept."), says("And more."),
	}, "task": []m{says("", aside("Recall", m{"names": []string{"short-answers"}}), aside("Remember", m{"name": "from-below", "description": "x", "kind": "person", "text": "x"})), says("Seen.")}}}, tui.StartRequest{})
	p.send("Remember that I want the result first")
	started := until(p, func(e tui.ToolStarted) bool { return e.Name == "Remember" })
	if started.Input["description"] != "Wants the result first" {
		t.Errorf("%+v", started)
	}
	p.ended()
	for _, e := range p.events {
		if _, ok := e.(tui.PermissionRequested); ok {
			t.Errorf("the person was asked: %+v", e)
		}
	}
	main, below := p.asked("main"), p.asked("task")
	contains(t, "the first request", text(main[0]), true, "# Memory", "There are none yet", "- Remember: Keep a fact")
	contains(t, "what came back", text(main[1]), true, "Remembered everywhere: short-answers")
	last := text(below[len(below)-1])
	contains(t, "the subagent", last, true, "reads on the phone", "is for the main agent")
	contains(t, "the subagent", last, false, "# Memory\n")

	known, err := p.Memory(p.ctx())
	if err != nil || len(known.Facts) != 1 || !known.On || !known.OnHere || known.Facts[0].From == "" {
		t.Fatalf("%+v %v", known, err)
	}

	// The prompt stays as it was: a change would make the provider read all of it again.
	p.send("Go on")
	p.ended()
	main = p.asked("main")
	system := func(r m) string { return text(r["messages"].([]any)[0].(m)["content_blocks"]) }
	if system(main[0]) != system(main[len(main)-1]) {
		t.Error("the system prompt changed in the middle of a conversation")
	}

	next, _ := start(t, o, m{"replies": m{"main": []m{says("Hello."), says("Off."), says("On.")}}}, tui.StartRequest{})
	next.send("Hi")
	next.ended()
	if err := next.SwitchMemory(next.ctx(), false, false); err != nil {
		t.Fatal(err)
	}
	next.send("And now?")
	next.ended()
	if err := next.SwitchMemory(next.ctx(), true, false); err != nil {
		t.Fatal(err)
	}
	if err := next.ForgetFact(next.ctx(), known.Facts[0]); err != nil {
		t.Fatal(err)
	}
	next.send("Again")
	next.ended()
	got := next.asked("main")
	contains(t, "the next conversation", system(got[0]), true, "- short-answers: Wants the result first")
	contains(t, "switched off", system(got[1]), false, "short-answers", "# Memory")
	contains(t, "on again, without the fact", text(got[2]), true, "# Memory", "The fact short-answers was deleted")
	if name, err := next.RestoreFact(next.ctx()); name != "short-answers" || err != nil {
		t.Errorf("%q %v", name, err)
	}
}

func TestMemorySwitchedOffIsNotThere(t *testing.T) {
	o := equipped(t)
	// A conversation that begins without any tool outside its list cannot get one later.
	o.Features = []feature.Feature{memory.Feature{Config: feature.Config{Dir: o.ConfigDir}}}
	if err := (feature.Config{Dir: o.ConfigDir}).Set("memory", "enabled", false); err != nil {
		t.Fatal(err)
	}
	p, _ := start(t, o, m{"replies": m{"main": []m{says("Hello."), says("Yes.")}}}, tui.StartRequest{})
	p.send("Hi")
	p.ended()
	contains(t, "the request", text(p.asked("main")[0]), false, "# Memory", "Remember", "# Secrets")
	if err := p.SwitchMemory(p.ctx(), true, true); err != nil {
		t.Fatal(err)
	}
	p.send("And now?")
	p.ended()
	contains(t, "the next request", text(p.asked("main")[1]), true, "Remember")
}

func TestNoModelAndNoFileGetsASecret(t *testing.T) {
	const value = "tok/0123 456+789"
	o := equipped(t)
	o.Mode = mode(permission.Ask)
	if _, err := o.Secrets.Set(secrets.Secret{Name: "router", Description: "the router's password"}, value); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(o.Cwd, "notes.txt"), []byte("the password is "+value+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(o.Cwd, "said"), []byte(value), 0o600)
	hook := []m{{"hooks": []m{{"type": "command", "command": "cat said"}}}}
	raw, _ := json.Marshal(m{"hooks": m{"UserPromptSubmit": hook}})
	_ = os.WriteFile(filepath.Join(o.ConfigDir, "config.json"), raw, 0o600)

	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("Bash", m{"command": `test -n "$DAE_SECRET_ROUTER" && echo "got $DAE_SECRET_ROUTER" | tee kept.txt; printf %s "you:$DAE_SECRET_ROUTER" | base64`})),
		says("", call("Read", m{"file_path": "notes.txt"}), call("Bash", m{"command": "echo «secret:router»"})),
		says("", call("Bash", m{"command": `sleep 0.3; echo "$DAE_SECRET_ROUTER"`, "run_in_background": true})),
		says("Done."), says("It ended."), says("Fine."),
	}}}, tui.StartRequest{})
	p.send("The password is " + value + ", look at @notes.txt")
	asked := until[tui.PermissionRequested](p, nil)
	if len(asked.Request.Secrets) != 1 || asked.Request.Secrets[0] != "router" || asked.Request.Uses() == "" {
		t.Errorf("%+v", asked.Request)
	}
	if err := p.Decide(p.ctx(), asked.Request.ID, tui.Decision{Kind: tui.Allow}); err != nil {
		t.Fatal(err)
	}
	p.ended()
	p.ended()
	out, err := p.Shell(p.ctx(), `printf '%s' "$DAE_SECRET_ROUTER"`)
	if err != nil || out.Output != "«secret:router»" {
		t.Errorf("%+v %v", out, err)
	}
	p.send("Title " + value)
	p.ended()

	requests := text(p.asked("main"))
	contains(t, "the requests", requests, true, "$DAE_SECRET_ROUTER: the router's password", "got «secret:router»", "the password is «secret:router»", "stands for a value you do not see", "The password is «secret:router»")
	shown, _ := json.Marshal(p.events)
	session, _ := p.Start(p.ctx(), tui.StartRequest{Resume: p.SessionID()})
	again, _ := json.Marshal(session)
	coded := base64.StdEncoding.EncodeToString([]byte("you:" + value))[8:20]
	contains(t, "the requests", requests, false, value, "tok/0123", coded)
	contains(t, "the screen", string(shown), false, value, "tok/0123", coded)
	contains(t, "the history", string(again), false, value, "tok/0123", coded)
	_ = filepath.WalkDir(o.DataDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.Contains(path, "snapshots") {
			raw, _ := os.ReadFile(path)
			contains(t, path, string(raw), false, value, "tok/0123", coded)
		}
		return nil
	})
}

func TestASecretAddedLaterIsToldWithTheNextPrompt(t *testing.T) {
	o := equipped(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{says("Hello."), says("Good.")}}}, tui.StartRequest{})
	p.send("Hi")
	p.ended()
	if err := p.SetSecret(p.ctx(), tui.SecretInfo{Name: "Staging DB", Here: true}, "a-long-password"); err != nil {
		t.Fatal(err)
	}
	p.send("Use it")
	p.ended()
	got := p.asked("main")
	contains(t, "before", text(got[0]), false, "# Secrets")
	contains(t, "after", text(got[1]), true, "The person changed the secrets", "$DAE_SECRET_STAGING_DB")
	list, err := p.Secrets(p.ctx())
	if err != nil || len(list) != 1 || !list[0].Here || list[0].Name != "staging_db" {
		t.Fatalf("%+v %v", list, err)
	}
	if err := p.RemoveSecret(p.ctx(), list[0]); err != nil {
		t.Fatal(err)
	}
	if list, _ = p.Secrets(p.ctx()); len(list) != 0 {
		t.Errorf("%+v", list)
	}
}
