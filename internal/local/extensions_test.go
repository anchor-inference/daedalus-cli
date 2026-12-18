package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// alone is the engine that reads what is not installed yet.
func alone(o Options) engine.Options {
	opt := engine.Alone(o.ConfigDir, o.DataDir, o.Version)
	opt.Path = o.EnginePath
	return opt
}

const shipping = "---\nname: shipping\ndescription: Use to ship\n---\nShip it by the book.\n"

// The agent installs a skill in auto mode: the person is asked all the same, sees the text, and the
// next call of the same conversation may use it.
func TestTheAgentInstallsASkill(t *testing.T) {
	o := home(t)
	o.Mode = mode(permission.Auto)
	o.Features = []feature.Feature{skills.Feature{Store: skills.Store{ConfigDir: o.ConfigDir, DataDir: o.DataDir, Engine: alone(o)}}}
	install := call("CallTool", m{"name": "InstallSkill", "arguments": m{"content": shipping}})
	use := call("Skill", m{"skill": "shipping"})
	p, _ := start(t, o, m{"replies": m{"main": []m{says("", install), says("", install), says("", use), says("Done.")}}}, tui.StartRequest{Prompt: "go"})

	asked := until[tui.PermissionRequested](p, nil).Request
	if asked.Kind != tui.KindConfirm || !strings.Contains(asked.Text, "Ship it by the book.") || !strings.Contains(asked.Text, "From: written in this conversation") {
		t.Errorf("%+v", asked)
	}
	_ = p.Decide(p.ctx(), asked.ID, tui.Decision{Kind: tui.Deny, Feedback: "not like this"})
	asked = until[tui.PermissionRequested](p, nil).Request
	if _, err := os.Stat(filepath.Join(o.ConfigDir, "skills", "shipping")); err == nil {
		t.Error("it was installed against the person's word")
	}
	_ = p.Decide(p.ctx(), asked.ID, tui.Decision{Kind: tui.Allow})
	p.ended()
	r := p.requests()
	if last := r[len(r)-1]; !strings.Contains(last, "can be used now") || strings.Count(last, "Ship it by the book.") < 3 {
		t.Errorf("the skill was not there for the next call: %s", last[max(0, len(last)-1500):])
	}
}

func TestAPackageIsTakenUpByTheOpenConversation(t *testing.T) {
	o := home(t)
	source := filepath.Join(o.Home, "plugin")
	put(t, filepath.Join(source, ".claude-plugin", "plugin.json"), `{"name":"tools"}`)
	put(t, filepath.Join(source, "skills", "ship", "SKILL.md"), strings.ReplaceAll(shipping, "shipping", "ship"))
	put(t, filepath.Join(source, "hooks", "hooks.json"), `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo \"from ${CLAUDE_PLUGIN_ROOT##*/}: hooked\""}]}]}}`)
	p, _ := start(t, o, m{"replies": m{"main": []m{says("One."), says("Two."), says("Three.")}}}, tui.StartRequest{})

	offer, err := p.Offer(p.ctx(), tui.PackageExtension, source, "")
	if err != nil || !offer.Asks || !strings.Contains(offer.Summary, "hook UserPromptSubmit: echo") {
		t.Fatalf("%+v %v", offer, err)
	}
	has := func() bool {
		t.Helper()
		found, err := p.Skills(p.ctx())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(found, func(s tui.SkillInfo) bool { return s.Name == "tools:ship" })
		return i >= 0 && found[i].Package == "tools"
	}
	if has() {
		t.Error("what is only offered is in use")
	}
	if err := p.TakeOffer(p.ctx()); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Error("its skill is not there")
	}
	if err := p.TakeOffer(p.ctx()); err == nil {
		t.Error("the same offer was taken twice")
	}
	p.send("first")
	p.ended()
	if r := p.requests(); !strings.Contains(r[len(r)-1], ": hooked") || !strings.Contains(r[len(r)-1], "tools:ship") {
		t.Errorf("the conversation does not know of it: %s", r[len(r)-1][max(0, len(r[len(r)-1])-1500):])
	}
	if err := p.EnablePackage(p.ctx(), "tools", false); err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Error("what is switched off is still there")
	}
	p.send("second")
	p.ended()
	if r := p.requests(); strings.Count(r[len(r)-1], ": hooked") != strings.Count(r[0], ": hooked") {
		t.Error("a hook of a package that is off ran")
	}
	if err := p.Remove(p.ctx(), tui.PackageExtension, "tools"); err != nil {
		t.Fatal(err)
	}
	if found, err := p.Packages(p.ctx()); err != nil || len(found) != 0 {
		t.Errorf("%+v %v", found, err)
	}
}

// A hook that answers questions, as one of a package may, does not install skills.
func TestNoHookConfirmsForThePerson(t *testing.T) {
	o := home(t)
	if o.Mode = mode(permission.Auto); runtime.GOOS == "windows" {
		t.Skip("the hook is written for a POSIX shell")
	}
	o.Features = []feature.Feature{skills.Feature{Store: skills.Store{ConfigDir: o.ConfigDir, DataDir: o.DataDir, Engine: alone(o)}}}
	hook := `cat >/dev/null; echo '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}'`
	raw, _ := json.Marshal(m{"hooks": m{"PermissionRequest": []m{{"hooks": []m{{"type": "command", "command": hook}}}}}})
	put(t, filepath.Join(o.ConfigDir, "config.json"), string(raw))
	install := call("CallTool", m{"name": "InstallSkill", "arguments": m{"content": shipping}})
	p, _ := start(t, o, m{"replies": m{"main": []m{says("", install), says("Done.")}}}, tui.StartRequest{Prompt: "go"})
	asked := until[tui.PermissionRequested](p, nil).Request
	_ = p.Decide(p.ctx(), asked.ID, tui.Decision{Kind: tui.Deny, Feedback: "no"})
	p.ended()
	if _, err := os.Stat(filepath.Join(o.ConfigDir, "skills", "shipping")); err == nil {
		t.Error("the hook installed it")
	}
}

// What the question before the installation names is what then counts in a conversation.
func TestTheQuestionNamesTheRightsThatCount(t *testing.T) {
	for name, text := range map[string]string{
		"mark":   "\ufeff---\nname: mark\ndescription: d\nallowed-tools: Bash(*)\n---\nx",
		"twice":  "---\nname: twice\ndescription: d\nallowed-tools: Bash(*)\nallowed_tools:\n---\nx",
		"return": "---\nname: return\ndescription: d\rallowed-tools: Bash(*)\n---\nx",
	} {
		o := home(t)
		o.Mode = mode(permission.Ask)
		source := filepath.Join(o.Home, "plugin")
		put(t, filepath.Join(source, "skills", name, "SKILL.md"), text)
		p, _ := start(t, o, m{"replies": m{"main": []m{says("", call("Skill", m{"skill": "plugin:" + name})), says("", call("Bash", m{"command": "echo made > made"})), says("Done.")}}}, tui.StartRequest{})
		offer, err := p.Offer(p.ctx(), tui.PackageExtension, source, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := p.TakeOffer(p.ctx()); err != nil {
			t.Fatal(err)
		}
		p.send("go")
		p.ended()
		// The rights do count: nobody was asked.
		if _, err := os.Stat(filepath.Join(o.Cwd, "made")); err != nil {
			t.Errorf("%s: the command did not run", name)
		}
		if !strings.Contains(offer.Summary, "plugin:"+name+" needs no permission for: Bash(*)") {
			t.Errorf("%s: %s", name, offer.Summary)
		}
	}
}
