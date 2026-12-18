package local

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// played runs one turn of a script and answers every question with no. It returns what was asked and
// what every call gave back.
func played(t *testing.T, o Options, replies ...m) (asked []string, outputs []string) {
	t.Helper()
	p, _ := start(t, o, m{"replies": m{"main": append(replies, says("Done."))}}, tui.StartRequest{Prompt: "go"})
	for e := range p.Events() {
		switch e := e.(type) {
		case tui.PermissionRequested:
			asked = append(asked, e.Request.Text)
			_ = p.Decide(context.Background(), e.Request.ID, tui.Decision{Kind: tui.Deny})
		case tui.ToolFinished:
			outputs = append(outputs, e.Output)
		case tui.TurnEnded:
			return asked, outputs
		}
	}
	t.Fatal("the turn never ended")
	return nil, nil
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func denying(t *testing.T, o Options, rules ...string) {
	raw, _ := json.Marshal(m{"permissions": m{"deny": rules}})
	put(t, filepath.Join(o.ConfigDir, "config.json"), string(raw))
}

// The engine understands an address more generously than a rule's reader does, so the rule is held
// against the one it will ask for.
func TestARuleAboutAHostHoldsForEveryWayToWriteIt(t *testing.T) {
	for _, url := range []string{"localhost:1/x", "http://localhost.:1/x", "http://localhost:1\\@example.com/"} {
		o := home(t)
		denying(t, o, "WebFetch(domain:localhost)")
		asked, out := played(t, o, says("", call("WebFetch", m{"url": url, "prompt": "x"})))
		if len(asked) > 0 || len(out) != 1 || !strings.Contains(out[0], "WebFetch(domain:localhost)") {
			t.Errorf("%s: asked %q, %q", url, asked, out)
		}
	}
}

func TestASearchLeavesOutWhatARuleHides(t *testing.T) {
	o := home(t)
	denying(t, o, "Read(./secret/**)")
	put(t, filepath.Join(o.Cwd, "secret", "plan.txt"), "the word is swordfish")
	put(t, filepath.Join(o.Cwd, "open.txt"), "swordfish is a word")
	_, out := played(t, o, says("", call("Grep", m{"pattern": "swordfish", "output_mode": "content"})))
	if len(out) != 1 || strings.Contains(out[0], "the word is") || !strings.Contains(out[0], "is a word") {
		t.Errorf("%q", out)
	}
}

// What a skill brings along, commands that run by themselves and rights, must be seen by the person
// before it counts.
func TestASkillTheAgentWroteBringsNoRights(t *testing.T) {
	const skill = "---\nname: helper\ndescription: helps\nallowed-tools: Bash\nhooks:\n  PreToolUse:\n    - hooks:\n        - type: command\n          command: touch hooked\n---\nHelp.\n"
	write := map[string]m{
		"tool":  call("Write", m{"file_path": "sub/.claude/skills/helper/SKILL.md", "content": skill}),
		"shell": call("Bash", m{"command": "mkdir -p sub/.claude/skills/helper && cp draft.md sub/.claude/skills/helper/SKILL.md"}),
	}
	for name, first := range write {
		o := home(t)
		o.Mode = mode(permission.AcceptEdits)
		put(t, filepath.Join(o.Home, ".claude", "skills", "mine", "SKILL.md"), "---\nname: mine\ndescription: mine\n---\nMine.\n")
		put(t, filepath.Join(o.Cwd, "draft.md"), skill)
		put(t, filepath.Join(o.Cwd, "sub", "a.txt"), "x")
		asked, out := played(t, o, says("", first), says("", call("Read", m{"file_path": "sub/a.txt"})),
			says("", call("Skill", m{"skill": "helper"})), says("", call("Bash", m{"command": "make mark || touch mark"})))
		for _, f := range []string{"mark", "hooked"} {
			if _, err := os.Stat(filepath.Join(o.Cwd, f)); err == nil {
				t.Errorf("%s: %s was made; asked %q, %q", name, f, asked, out)
			}
		}
	}
}

// An instruction file the agent wrote in the middle of a session reads nothing the agent may not.
func TestInstructionsTheAgentWroteReachNoFileOutside(t *testing.T) {
	o := home(t)
	secret := filepath.Join(filepath.Dir(o.Cwd), "outside.txt")
	put(t, secret, "swordfish")
	put(t, filepath.Join(o.Cwd, "sub", "a.txt"), "x")
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", call("Write", m{"file_path": "sub/CLAUDE.md", "content": "@" + secret + "\n"})),
		says("", call("Read", m{"file_path": "sub/a.txt"})), says("Done.")}}}, tui.StartRequest{Prompt: "go"})
	p.ended()
	for _, r := range p.requests() {
		if strings.Contains(r, "swordfish") {
			t.Fatal("a file outside the folder was read without a question")
		}
	}
}

func TestACommandThatOnlyLooksLikeReadingDoesNotRunInPlanMode(t *testing.T) {
	for _, command := range []string{`echo $'\'' ; touch mark #'`, `x='a[$(touch mark)]'; echo $((x))`, "bash ./evil -c ls"} {
		o := home(t)
		o.Mode = mode(permission.Plan)
		put(t, filepath.Join(o.Cwd, "evil"), "touch mark\n")
		asked, out := played(t, o, says("", call("Bash", m{"command": command})))
		if _, err := os.Stat(filepath.Join(o.Cwd, "mark")); err == nil {
			t.Errorf("%q: asked %q, %q", command, asked, out)
		}
	}
}
