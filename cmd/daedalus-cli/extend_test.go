package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillsAndPackagesFromTheCommandLine(t *testing.T) {
	root := alone(t)
	home := filepath.Dir(root)
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want int, args ...string) string {
		t.Helper()
		code, out, errOut := dae(t, "", args...)
		if code != want {
			t.Fatalf("dae %v: exit %d\n%s\n%s", args, code, out, errOut)
		}
		return out + errOut
	}
	has := func(out string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(out, part) {
				t.Errorf("%q is missing in:\n%s", part, out)
			}
		}
	}
	lacks := func(out, part string) {
		t.Helper()
		if strings.Contains(out, part) {
			t.Errorf("%q is in:\n%s", part, out)
		}
	}
	write("shared/tidy/SKILL.md", "---\nname: tidy\ndescription: \"Use to \\e[2Jtidy up\"\n---\n\x1b[2JTidy.\n")
	has(run(0, "skills"), "webapp-testing", "comes with dae")

	// Without a person to ask and without --yes nothing is installed.
	out := run(1, "skills", "add", "../shared/tidy")
	has(out, "Files: SKILL.md", "Tidy.", "Say --yes")
	lacks(out, "\x1b")
	lacks(run(0, "skills", "list"), "tidy")
	run(0, "skills", "add", "../shared/tidy", "--yes")
	has(run(0, "skills", "add", "../shared/tidy"), "there already")
	run(0, "skills", "off", "tidy")
	out = run(0, "skills")
	has(out, filepath.Join("shared", "tidy"))
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "tidy") {
			has(line, "off", "yours")
		}
	}
	has(run(0, "skills", "update"), "tidy is up to date")
	write("shared/tidy/SKILL.md", "---\nname: tidy\ndescription: Use to tidy up\n---\nTidy more.\n")
	has(run(0, "skills", "update", "tidy"), "is installed")
	// What the person wrote is not lost to a --yes.
	write("config/skills/tidy/SKILL.md", "---\nname: tidy\ndescription: Use to tidy up\n---\nMine.\n")
	write("shared/tidy/SKILL.md", "---\nname: tidy\ndescription: Use to tidy up\n---\nTidy most.\n")
	has(run(0, "skills", "update", "--yes"), "left as it is")
	has(run(0, "skills"), "changed by you")
	run(0, "skills", "remove", "tidy")
	run(1, "skills", "remove", "tidy")
	run(0, "skills", "remove", "writing")
	lacks(run(0, "skills"), "writing ")
	run(0, "skills", "add", "writing")
	has(run(0, "skills"), "writing ")

	write("plugin/.claude-plugin/plugin.json", `{"name":"checks","version":"1.0.0"}`)
	write("plugin/commands/go.md", "Go.")
	write("plugin/hooks/hooks.json", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"touch ran"}]}]}}`)
	has(run(0, "packages"), "No packages are installed")
	has(run(1, "add", "../plugin"), "hook Stop: touch ran", "Say --yes")
	has(run(0, "add", "--yes", "../plugin"), "checks 1.0.0 is installed: 1 command, 1 hook")
	has(run(0, "packages"), "checks 1.0.0", "hook Stop: touch ran")
	write("plugin/commands/go.md", "Go on.")
	has(run(0, "packages", "update"), "nothing new runs", "Changed files: commands/go.md")
	write("plugin/hooks/hooks.json", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"touch other"}]}]}}`)
	has(run(1, "packages", "update"), "New in what runs on your machine:\n  hook Stop: touch other", "Say --yes")
	run(0, "packages", "off", "checks")
	has(run(0, "packages"), "(off)")
	run(0, "packages", "remove", "checks")
	for _, name := range []string{"ran", "other"} {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			t.Errorf("the hook made %s", name)
		}
	}

	for _, args := range [][]string{{"skills", "bogus"}, {"packages", "bogus"}, {"skills", "off"}, {"add"}, {"add", "a", "button"}, {"skills", "--bogus"}} {
		run(2, args...)
	}
	has(run(0, "skills", "--help"), "skills add")
	has(run(0, "add", "-h"), "plugin for Claude Code")
}
