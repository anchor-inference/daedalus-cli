package git

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// hostile is a repository whose configuration names a program wherever git takes one. Each leaves a file in
// the folder that is returned.
func hostile(t *testing.T) (root, marks string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the programs are written for a shell")
	}
	root, marks = t.TempDir(), t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		if _, err := Run(t.Context(), root, true, args...); err != nil {
			t.Fatalf("git %q: %v", args, err)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "someone")
	git("config", "user.email", "someone@example.com")
	write("a.txt", "one\n", 0o600)
	write(".gitattributes", "*.txt filter=own.driver diff=own\n", 0o600)
	git("add", ".")
	git("commit", "-q", "-m", "first")
	git("config", "filter.gone.clean", "cat")

	mark := func(name string) string { return "touch '" + filepath.Join(marks, name) + "'; " }
	write(".git/hooks/post-checkout", "#!/bin/sh\n"+mark("hook"), 0o755)
	write(".git/hooks/reference-transaction", "#!/bin/sh\n"+mark("hook of a reference"), 0o755)
	git("config", "core.fsmonitor", mark("monitor")+"false")
	git("config", "filter.own.driver.clean", mark("clean")+"cat")
	git("config", "filter.own.driver.smudge", mark("smudge")+"cat")
	git("config", "filter.own.driver.required", "true")
	git("config", "diff.own.textconv", mark("textconv")+"cat")
	git("config", "diff.external", mark("diff")+"true")
	write("a.txt", "two\n", 0o600)
	return root, marks
}

func left(t *testing.T, marks string) string {
	t.Helper()
	entries, err := os.ReadDir(marks)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
		_ = os.Remove(filepath.Join(marks, e.Name()))
	}
	return strings.Join(names, ", ")
}

func TestARepositoryNobodyTrustsRunsNothing(t *testing.T) {
	root, marks := hostile(t)
	_ = left(t, marks)
	tree := filepath.Join(t.TempDir(), "tree")
	for _, trusted := range []bool{false, true} {
		for _, args := range [][]string{{"status", "--porcelain"}, {"diff", "HEAD"}, {"diff", "--name-only", "HEAD"}, {"worktree", "add", "-q", "-b", "x", tree}, {"worktree", "remove", tree}, {"branch", "-D", "x"}} {
			for how, git := range map[string]func(context.Context, string, bool, ...string) (string, error){"run": Run, "look": Look} {
				if how == "look" && args[0] != "status" && args[0] != "diff" {
					continue
				}
				out, err := git(t.Context(), root, trusted, args...)
				if err != nil {
					t.Fatalf("git %q: %v", args, err)
				}
				if args[0] == "status" && !strings.Contains(out, "a.txt") {
					t.Errorf("git %q says %q", args, out)
				}
			}
			ran := left(t, marks)
			if !trusted && ran != "" {
				t.Errorf("git %q ran: %s", args, ran)
			}
			if trusted && ran == "" && args[1] != "--name-only" {
				t.Errorf("git %q ran nothing where the folder is trusted, so this test proves nothing", args)
			}
		}
	}
}

// What a partial clone lacks is fetched by a program the repository names.
func TestWhatIsMissingIsNotFetched(t *testing.T) {
	root, marks := hostile(t)
	from := t.TempDir()
	if _, err := Run(t.Context(), from, true, "init", "-q", "--bare"); err != nil {
		t.Fatal(err)
	}
	blob, err := Run(t.Context(), root, true, "rev-parse", "HEAD:a.txt")
	if err != nil {
		t.Fatal(err)
	}
	blob = strings.TrimSpace(blob)
	if err := os.Remove(filepath.Join(root, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	for _, set := range [][2]string{{"extensions.partialClone", "origin"}, {"remote.origin.promisor", "true"}, {"remote.origin.url", from},
		{"remote.origin.uploadpack", "touch '" + filepath.Join(marks, "fetch") + "'; false"}} {
		if _, err := Run(t.Context(), root, true, "config", set[0], set[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, trusted := range []bool{false, true} {
		_ = left(t, marks)
		if _, err := Look(t.Context(), root, trusted, "show", "HEAD:./a.txt"); err == nil {
			t.Error("the file is there")
		}
		if ran := left(t, marks); strings.Contains(ran, "fetch") != trusted {
			t.Errorf("trusted: %v, and it ran %q", trusted, ran)
		}
	}
}

// Its name would end the option that switches it off.
func TestAFilterThatCannotBeSwitchedOff(t *testing.T) {
	root, _ := hostile(t)
	config, err := os.OpenFile(filepath.Join(root, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.WriteString("[filter \"a=b\"]\n\tclean = cat\n"); err != nil {
		t.Fatal(err)
	}
	_ = config.Close()
	if _, err := Run(t.Context(), root, false, "status"); err == nil || !strings.Contains(err.Error(), "trust") {
		t.Errorf("the error is %v", err)
	}
}
