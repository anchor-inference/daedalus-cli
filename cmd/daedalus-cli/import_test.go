package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/foreign/foreigntest"
)

func TestImport(t *testing.T) {
	root := alone(t, says("Going on."))
	foreigntest.Fill(t, filepath.Dir(root), root)

	code, out, errOut := dae(t, "", "import")
	if code != 0 || strings.Count(out, "\n") != 6 || !strings.Contains(out, "Wrong totals on the invoice page") || !strings.Contains(errOut, "import <id>") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, errOut = dae(t, "", "import", "invoice", "totals")
	if code != 0 || !strings.HasPrefix(out, "Wrong totals on the invoice page\n  Brought over from Claude Code") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	lines := strings.Fields(out)
	id := lines[len(lines)-1]
	if code, out, errOut = dae(t, "", "--resume", id, "-p", "Go on"); code != 0 || out != "Going on.\n" {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}

	code, out, _ = dae(t, "", "import", "--all", "--json")
	var made []importResult
	if err := json.Unmarshal([]byte(out), &made); err != nil || code != 0 || len(made) != 5 {
		t.Fatalf("exit %d %v\n%s", code, err, out)
	}
	states := map[string]int{}
	for _, r := range made {
		states[r.State]++
		if r.SessionID == "" || r.Cwd != root || r.Command == "" || r.Error != "" {
			t.Errorf("%+v", r)
		}
	}
	if states["imported"] != 4 || states["existing"] != 1 {
		t.Errorf("%v", states)
	}
	if code, out, _ = dae(t, "", "import", "--last", "--agent", "claude", "--again", "--json"); code != 0 || !strings.Contains(out, `"state": "imported"`) || !strings.Contains(out, "claude-1") {
		t.Fatal(code, out)
	}
	code, out, _ = dae(t, "", "import", "--agent", "codex", "--json")
	var listed []foreignRow
	if err := json.Unmarshal([]byte(out), &listed); err != nil || code != 0 || len(listed) != 1 || listed[0].Session == "" {
		t.Fatalf("exit %d %v\n%s", code, err, out)
	}
}

func TestImportSaysWhatItDidNotFind(t *testing.T) {
	root := alone(t)
	if code, _, errOut := dae(t, "", "import"); code != 1 || !strings.Contains(errOut, "no conversations of Claude Code") {
		t.Fatal(code, errOut)
	}
	foreigntest.Fill(t, filepath.Dir(root), root)
	empty := filepath.Join(filepath.Dir(root), "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"nothing like it"}, 1, "has the id or the title"},
		{[]string{"the"}, 2, "conversations have"},
		{[]string{empty}, 1, "took place in"},
		{[]string{"--agent", "nobody"}, 1, "the agents are claude, codex, grok and pi"},
		{[]string{"--last", "--all"}, 2, "--all is every one"},
		{[]string{"--wrong"}, 2, "wrong"},
	} {
		if code, _, errOut := dae(t, "", append([]string{"import"}, c.args...)...); code != c.code || !strings.Contains(errOut, c.says) {
			t.Errorf("%v: exit %d, %s", c.args, code, errOut)
		}
	}
}
