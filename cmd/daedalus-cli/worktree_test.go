package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/app"
)

// repository makes the folder a repository with one commit and a folder below.
func repository(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "a.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for key, value := range map[string]string{"NAME": "you", "EMAIL": "you@example.com"} {
		t.Setenv("GIT_AUTHOR_"+key, value)
		t.Setenv("GIT_COMMITTER_"+key, value)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"commit", "-q", "-m", "first"}} {
		if _, err := git(root, args...); err != nil {
			t.Fatal(err)
		}
	}
}

func worktrees(t *testing.T, root string) int {
	t.Helper()
	out, err := git(root, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(out, "worktree ")
}

func TestWorktreeWithChangesIsKept(t *testing.T) {
	root := alone(t, says("", tool("Bash", m{"command": "pwd; echo two > a.txt"})), says("Changed."))
	repository(t, root)
	t.Chdir(filepath.Join(root, "sub"))
	code, out, errOut := dae(t, "", "-p", "change it", "--worktree", "fix")
	if code != 0 || out != "Changed.\n" || !strings.Contains(errOut, "1 changed file and was kept, on the branch worktree-fix") {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "sub", "a.txt")); string(raw) != "one\n" {
		t.Fatalf("the folder it was started in has %q", raw)
	}
	kept := strings.TrimSpace(errOut[strings.LastIndex(errOut, "\n  "):])
	if raw, err := os.ReadFile(filepath.Join(kept, "sub", "a.txt")); string(raw) != "two\n" {
		t.Fatalf("%q %v", raw, err)
	}
	if here, _ := os.Getwd(); filepath.Base(here) != "sub" || strings.HasPrefix(here, kept) {
		t.Fatal("left in " + here)
	}
	// The same name goes on there, and what is committed by now counts as a change too.
	if _, err := git(kept, "commit", "-qam", "second"); err != nil {
		t.Fatal(err)
	}
	if _, _, errOut = dae(t, "", "-p", "again", "-w=fix", "--disallowedTools", "Bash"); !strings.Contains(errOut, "1 new commit and was kept") || worktrees(t, root) != 2 {
		t.Fatal(errOut)
	}
}

func TestWorktreeWithoutChangesIsRemoved(t *testing.T) {
	root := alone(t, says("", tool("Bash", m{"command": "pwd"})), says("Looked."))
	repository(t, root)
	if err := os.WriteFile(filepath.Join(root, "new.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := dae(t, "", "-p", "look", "--output-format", "stream-json", "-w")
	var begin app.Record
	if err := json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &begin); err != nil || code != 0 {
		t.Fatal(code, err, out, errOut)
	}
	if begin.Cwd == root || !strings.Contains(begin.Cwd, "worktrees") {
		t.Fatal(begin.Cwd)
	}
	if _, err := os.Stat(begin.Cwd); err == nil {
		t.Fatal(begin.Cwd + " is still there")
	}
	if !strings.Contains(errOut, "not committed are not in it") || !strings.Contains(errOut, "was removed") {
		t.Fatal(errOut)
	}
	if branches, _ := git(root, "branch", "--list", "worktree-*"); branches != "" || worktrees(t, root) != 1 {
		t.Fatal(branches)
	}
}

// The conversation belongs to the folder, which the same name makes again.
func TestAConversationOfARemovedWorktreeGoesOn(t *testing.T) {
	root := alone(t, says("Looked."))
	repository(t, root)
	for range 2 {
		if code, _, errOut := dae(t, "", "-p", "look", "-w=here", "-c"); code != 0 || !strings.Contains(errOut, "was removed") {
			t.Fatal(code, errOut)
		}
	}
	if code, out, _ := dae(t, "", "sessions", "--all"); code != 0 || strings.Count(out, "look") != 1 {
		t.Fatal(code, out)
	}
}

func TestWorktreeWantsARepositoryAndAName(t *testing.T) {
	root := alone(t, says("x"))
	if code, _, errOut := dae(t, "", "-p", "x", "-w"); code != app.ExitUsage || !strings.Contains(errOut, "git repository") {
		t.Fatal(code, errOut)
	}
	repository(t, root)
	if code, out, errOut := dae(t, "", "-p", "-w", "fix it"); code != 0 || !strings.Contains(out, "x") {
		t.Fatal("a text with a space is the prompt and not the name: ", code, out, errOut)
	}
	if code, _, errOut := dae(t, "", "-p", "x", "-w", "../out"); code != app.ExitUsage || !strings.Contains(errOut, "cannot name") {
		t.Fatal(code, errOut)
	}
}
