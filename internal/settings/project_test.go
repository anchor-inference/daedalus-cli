package settings

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

func TestOneRepositoryFromEveryWorktree(t *testing.T) {
	root := permission.Real(t.TempDir())
	repo, tree := filepath.Join(root, "repo"), filepath.Join(root, "elsewhere", "tree")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=you", "-c", "user.email=you@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	if err := os.MkdirAll(filepath.Join(repo, "deep", "down"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("there is no git")
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "first")
	git("worktree", "add", "-q", tree)
	_ = os.MkdirAll(filepath.Join(tree, "deep"), 0o755)
	for _, dir := range []string{repo, filepath.Join(repo, "deep", "down"), tree, filepath.Join(tree, "deep")} {
		if got := Repository(dir); got != repo {
			t.Errorf("%s belongs to %s", dir, got)
		}
	}
	if got := Repository(root); got != root {
		t.Errorf("outside of a repository: %s", got)
	}
}
