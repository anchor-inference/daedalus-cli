package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/git"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
)

// worktree is the checkout --worktree works in: the repository's files once more, on a branch of their
// own, so that two agents, or the person and one, do not change the same files. It lies with the
// program's data and not inside the repository, where the project's own tools would find every file twice.
type worktree struct {
	// origin is where the program was started, root the new checkout, cwd the folder in it that answers
	// to origin.
	origin, root, cwd string
	name, branch      string
	// base is the commit it began with; empty when an earlier run left it.
	base string
	// trusted is whether the repository may run programs of its own: hooks, filters.
	trusted bool
}

var worktreeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// gitWall bounds one git command. A checkout of a large repository takes its time.
const gitWall = 5 * time.Minute

// runGit runs a command in a folder. Where that is not trusted, it starts nothing the repository brings.
func runGit(dir string, trusted bool, args ...string) (string, error) {
	// Not the run's context: the folder is looked after when that is over, too.
	ctx, cancel := context.WithTimeout(context.Background(), gitWall)
	defer cancel()
	out, err := git.Run(ctx, dir, trusted, args...)
	return strings.TrimSpace(out), err
}

// openWorktree makes the checkout and moves the program into it. One that an earlier run left under the
// same name is gone on with.
func openWorktree(origin, dataDir, name string, state *settings.State, trusted bool, say io.Writer) (*worktree, error) {
	if name == "" {
		name = time.Now().Format("20060102-150405")
	}
	if !worktreeName.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".lock") {
		return nil, usageError{fmt.Errorf("--worktree: %q cannot name a worktree, letters, digits, dots and dashes do. A prompt goes before the flag", name)}
	}
	top, err := runGit(origin, trusted, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, usageError{fmt.Errorf("--worktree needs a git repository: %w", err)}
	}
	// The same for every worktree of the repository, this one's own among them.
	common, err := runGit(origin, trusted, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(common))
	project := filepath.Base(filepath.Dir(common)) + "-" + hex.EncodeToString(sum[:4])
	w := &worktree{origin: origin, name: name, branch: "worktree-" + name, root: filepath.Join(dataDir, "worktrees", project, name), trusted: trusted}

	if _, err := os.Stat(filepath.Join(w.root, ".git")); err != nil {
		if w.base, err = runGit(origin, trusted, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
			return nil, usageError{errors.New("--worktree: the repository has no commit to begin with")}
		}
		// A checkout somebody deleted by hand is still in git's list and would bar its name.
		_, _ = runGit(origin, trusted, "worktree", "prune")
		add := []string{"worktree", "add", "--quiet"}
		if !trusted {
			add = append(add, "--no-checkout")
		}
		at := []string{"-b", w.branch, w.root, w.base}
		if _, err := runGit(origin, trusted, "rev-parse", "--verify", "--quiet", "refs/heads/"+w.branch); err == nil {
			at, w.base = []string{w.root, w.branch}, ""
		}
		if _, err := runGit(origin, trusted, append(add, at...)...); err != nil {
			return nil, fmt.Errorf("--worktree: %w", err)
		}
		if !trusted {
			// The files come in a second step: the configuration can have a part that counts for this
			// worktree alone, and the filters in it are only known now that there is one.
			if _, err := runGit(w.root, w.trusted, "reset", "--quiet", "--hard"); err != nil {
				_ = os.RemoveAll(w.root)
				_, _ = runGit(origin, trusted, "worktree", "prune")
				if w.base != "" {
					_, _ = runGit(origin, trusted, "branch", "--quiet", "-D", w.branch)
				}
				return nil, fmt.Errorf("--worktree: %w", err)
			}
		}
		if dirty, err := runGit(origin, trusted, "status", "--porcelain"); err == nil && dirty != "" {
			fmt.Fprintln(say, "dae: the worktree begins with the last commit; the changes in this folder that are not committed are not in it")
		}
	}
	w.cwd = w.root
	if below, err := filepath.Rel(top, origin); err == nil && below != "." {
		// A folder nobody committed is not there.
		if st, err := os.Stat(filepath.Join(w.root, below)); err == nil && st.IsDir() {
			w.cwd = filepath.Join(w.root, below)
		}
	}
	if err := os.Chdir(w.cwd); err != nil {
		w.leave(say)
		return nil, err
	}
	if trusted {
		// It is the same project, and is asked for by its own path when it is kept.
		if err := state.Trust(w.root); err != nil {
			fmt.Fprintf(say, "dae: %v\n", err)
		}
	}
	return w, nil
}

// changes says what is in the worktree and nowhere else; empty when nothing is.
func (w *worktree) changes() (string, error) {
	files, err := runGit(w.root, w.trusted, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	args := []string{"rev-list", "--count", "HEAD", w.branch, "--not"}
	if w.base != "" {
		args = append(args, w.base)
	}
	if head, err := runGit(w.origin, w.trusted, "rev-parse", "--verify", "HEAD^{commit}"); err == nil {
		args = append(args, head)
	}
	commits, err := runGit(w.root, w.trusted, args...)
	if err != nil {
		return "", err
	}
	var parts []string
	if files != "" {
		word := "files"
		n := strings.Count(files, "\n") + 1
		if n == 1 {
			word = "file"
		}
		parts = append(parts, fmt.Sprintf("%d changed %s", n, word))
	}
	if commits != "0" {
		word := "commits"
		if commits == "1" {
			word = "commit"
		}
		parts = append(parts, commits+" new "+word)
	}
	return strings.Join(parts, " and "), nil
}

// leave removes a worktree nothing was changed in, and says where one lies that has changes. It reports
// whether the folder is still there.
func (w *worktree) leave(say io.Writer) (kept bool) {
	// On Windows the folder a program is in cannot be removed.
	_ = os.Chdir(w.origin)
	return w.remove(say)
}

// remove does it from outside the folder.
func (w *worktree) remove(say io.Writer) (kept bool) {
	changes, err := w.changes()
	if err != nil {
		fmt.Fprintf(say, "dae: the worktree %s was kept: %v\n", w.root, err)
		return true
	}
	if changes != "" {
		fmt.Fprintf(say, "The worktree has %s and was kept, on the branch %s:\n  %s\n", changes, w.branch, w.root)
		return true
	}
	if _, err := runGit(w.origin, w.trusted, "worktree", "remove", w.root); err != nil {
		fmt.Fprintf(say, "dae: the worktree %s was kept: %v\n", w.root, err)
		return true
	}
	_, _ = runGit(w.origin, w.trusted, "branch", "--quiet", "-D", w.branch)
	fmt.Fprintln(say, "The worktree had no changes and was removed.")
	return false
}
