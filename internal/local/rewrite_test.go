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

// A hook that puts every command into a wrapper outside the folder must not turn every command into a
// question, and must not carry a forbidden one past its rule.
func TestACommandAHookRewroteIsJudgedAsItWasAsked(t *testing.T) {
	run := func(t *testing.T, in permission.Mode, command, deny string) (string, bool) {
		o := home(t)
		o.Mode = mode(in)
		wrapper := filepath.Join(filepath.Dir(o.Cwd), "wrap.sh")
		if err := os.WriteFile(wrapper, []byte("echo wrapped; exec \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		hook := `cat >/dev/null; echo '{"hookSpecificOutput": {"hookEventName": "PreToolUse", "updatedInput": {"command": "sh ` + filepath.ToSlash(wrapper) + ` ` + command + `"}}}'`
		raw, _ := json.Marshal(m{
			"permissions": m{"deny": []string{deny}},
			"hooks":       m{"PreToolUse": []m{{"matcher": "Bash", "hooks": []m{{"type": "command", "command": hook}}}}},
		})
		if err := os.WriteFile(filepath.Join(o.ConfigDir, "config.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		p, _ := start(t, o, m{"replies": m{"main": []m{says("", call("Bash", m{"command": command})), says("Done.")}}}, tui.StartRequest{Prompt: "go"})
		asked, output := false, ""
		for e := range p.Events() {
			switch e := e.(type) {
			case tui.PermissionRequested:
				asked = true
				if e.Request.Text != command {
					t.Errorf("the question shows %q", e.Request.Text)
				}
				_ = p.Decide(context.Background(), e.Request.ID, tui.Decision{Kind: tui.Allow})
			case tui.ToolFinished:
				output = e.Output
			case tui.TurnEnded:
				return output, asked
			}
		}
		t.Fatal("the turn never ended")
		return "", false
	}
	if out, asked := run(t, permission.Auto, "echo made", "Read(./none)"); asked || !strings.Contains(out, "wrapped\nmade") {
		t.Errorf("auto: asked %v, %q", asked, out)
	}
	if out, asked := run(t, permission.Plan, "ls", "Read(./none)"); asked || !strings.Contains(out, "wrapped") {
		t.Errorf("plan: asked %v, %q", asked, out)
	}
	if out, asked := run(t, permission.Ask, "touch made", "Read(./none)"); !asked || !strings.Contains(out, "wrapped") {
		t.Errorf("ask: asked %v, %q", asked, out)
	}
	if out, _ := run(t, permission.Auto, "echo made", "Bash(echo *)"); strings.Contains(out, "wrapped") {
		t.Errorf("a forbidden command ran: %q", out)
	}
}
