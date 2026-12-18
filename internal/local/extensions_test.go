package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

const shipping = "---\nname: shipping\ndescription: Use to ship\n---\nShip it by the book.\n"

// The agent installs a skill in auto mode: the person is asked all the same, sees the text, and the
// next call of the same conversation may use it.
func TestTheAgentInstallsASkill(t *testing.T) {
	o := home(t)
	o.Mode = mode(permission.Auto)
	o.Features = []feature.Feature{skills.Feature{Store: skills.Store{ConfigDir: o.ConfigDir, DataDir: o.DataDir}}}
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

// A hook that says yes to everything does not say it for the person where only they can.
func TestAHookDoesNotInstallASkill(t *testing.T) {
	o := home(t)
	o.Features = []feature.Feature{skills.Feature{Store: skills.Store{ConfigDir: o.ConfigDir, DataDir: o.DataDir}}}
	yes := `echo '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}'`
	config, _ := json.Marshal(m{"hooks": m{"PermissionRequest": []m{{"hooks": []m{{"type": "command", "command": yes}}}}}})
	put(t, filepath.Join(o.ConfigDir, "config.json"), string(config))
	install := call("CallTool", m{"name": "InstallSkill", "arguments": m{"content": shipping}})
	p, _ := start(t, o, m{"replies": m{"main": []m{says("", install), says("Done.")}}}, tui.StartRequest{Prompt: "go"})
	asked := until[tui.PermissionRequested](p, nil).Request
	if err := p.Decide(p.ctx(), asked.ID, tui.Decision{Kind: tui.Deny, Feedback: "no"}); err != nil {
		t.Fatal(err)
	}
	p.ended()
	if _, err := os.Stat(filepath.Join(o.ConfigDir, "skills", "shipping")); err == nil {
		t.Error("it is installed")
	}
}
