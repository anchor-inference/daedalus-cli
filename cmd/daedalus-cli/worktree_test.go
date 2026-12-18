package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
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
		if _, err := runGit(root, true, args...); err != nil {
			t.Fatal(err)
		}
	}
}

func worktrees(t *testing.T, root string) int {
	t.Helper()
	out, err := runGit(root, true, "worktree", "list", "--porcelain")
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
	if _, err := runGit(kept, true, "commit", "-qam", "second"); err != nil {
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
	if branches, _ := runGit(root, true, "branch", "--list", "worktree-*"); branches != "" || worktrees(t, root) != 1 {
		t.Fatal(branches)
	}
}

// What was made is often what git ignores.
func TestWorktreeWithIgnoredFilesIsKept(t *testing.T) {
	root := alone(t, says("", tool("Bash", m{"command": "mkdir -p out && echo 42 > out/result"})), says("Measured."))
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("out/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repository(t, root)
	code, _, errOut := dae(t, "", "-p", "measure it", "-w=measure")
	if code != 0 || !strings.Contains(errOut, "1 ignored file and was kept") || worktrees(t, root) != 2 {
		t.Fatal(code, errOut)
	}
	kept := strings.TrimSpace(errOut[strings.LastIndex(errOut, "\n  "):])
	if raw, err := os.ReadFile(filepath.Join(kept, "out", "result")); string(raw) != "42\n" {
		t.Errorf("%q %v", raw, err)
	}
}

func TestSeveralInOneWorktree(t *testing.T) {
	root := alone(t, says("Looked."))
	repository(t, root)
	data, state := t.TempDir(), settings.LoadState(t.TempDir())
	var all [4]*worktree
	var errs [4]error
	var opening sync.WaitGroup
	for i := range all {
		opening.Go(func() { all[i], errs[i] = openWorktree(root, data, "same", state, false, io.Discard) })
	}
	opening.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		t.Fatal(err)
	}
	for i, w := range all {
		var said strings.Builder
		last := i == len(all)-1
		if kept := w.leave(&said); kept == last || strings.Contains(said.String(), "Another dae") == last {
			t.Errorf("leaving as number %d: %s", i, said.String())
		}
	}
	if left, _ := os.ReadDir(filepath.Dir(all[0].root)); len(left) != 0 || worktrees(t, root) != 1 {
		t.Errorf("there are still %v", left)
	}

	// One that goes on in the folder holds it without the flag.
	w, err := openWorktree(root, data, "same", state, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	found, ok := treeOf(data, filepath.Join(permission.Real(w.root), "sub"))
	if !ok || found != permission.Real(w.root) {
		t.Fatalf("the worktree of the folder is %q", found)
	}
	if _, ok := treeOf(data, root); ok {
		t.Error("any folder is a worktree")
	}
	within, err := lockTree(found, false)
	if err != nil || within == nil {
		t.Fatal(err)
	}
	if !w.leave(io.Discard) {
		t.Error("it was removed under the other")
	}
	_ = within.Close()
	if w.remove(io.Discard) {
		t.Error("it was kept with nobody in it")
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

// A downloaded folder brings a .git that names programs. The last of them counts for the new worktree alone,
// so it is not seen before there is one.
func TestWorktreeOfAFolderNobodyTrusts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the programs are written for a shell")
	}
	root := alone(t, says("ok"), says("ok"))
	repository(t, root)
	marks := t.TempDir()
	mark := func(name string) string { return "touch '" + filepath.Join(marks, name) + "'; " }
	config := "[core]\n\tfsmonitor = \"" + mark("monitor") + "false\"\n" +
		"[filter \"one\"]\n\tsmudge = \"" + mark("filter") + "cat\"\n" +
		"[includeIf \"gitdir:**/worktrees/**\"]\n\tpath = more\n"
	for name, text := range map[string]string{
		".git/hooks/post-checkout": "#!/bin/sh\n" + mark("hook"),
		".git/info/attributes":     "b.txt filter=one\n",
		".git/more":                "[filter \"two\"]\n\tsmudge = \"" + mark("filter of the worktree") + "cat\"\n\trequired = true\n",
		"sub/.gitattributes":       "a.txt filter=two\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-q", "-m", "second"}} {
		if _, err := runGit(root, true, args...); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(filepath.Join(root, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(config)
	if f.Close(); err != nil {
		t.Fatal(err)
	}
	ran := func() string {
		entries, _ := os.ReadDir(marks)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return strings.Join(names, ", ")
	}
	if code, _, errOut := dae(t, "", "-p", "-w=x", "hi"); code != 0 || !strings.Contains(errOut, "was removed") || ran() != "" {
		t.Errorf("exit %d, %s; it ran %q", code, errOut, ran())
	}
	if err := settings.LoadState(os.Getenv("DAEDALUS_CLI_CONFIG_DIR")).Trust(root); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := dae(t, "", "-p", "-w=x", "hi"); code != 0 || ran() != "filter, filter of the worktree, hook, monitor" {
		t.Errorf("with trust: exit %d, %s; it ran %q", code, errOut, ran())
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
