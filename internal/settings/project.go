package settings

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/glob"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

// Repository is the folder that stands for the project cwd belongs to, the same from every worktree of
// a repository: what is kept for a project is found again in any of them. Outside a repository it is
// the folder itself. The files are read by hand, because git may not be there and a conversation does
// not wait for a program to begin.
func Repository(cwd string) string {
	cwd = permission.Real(cwd)
	root := glob.RepositoryRoot(cwd)
	if root == "" {
		return cwd
	}
	raw, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		return root // a folder, as it is in the repository itself
	}
	within := func(base, path string) string {
		if path = filepath.FromSlash(strings.TrimSpace(path)); !filepath.IsAbs(path) {
			path = filepath.Join(base, path)
		}
		return path
	}
	link, ok := strings.CutPrefix(string(raw), "gitdir:")
	if !ok {
		return root
	}
	dir := within(root, link)
	raw, err = os.ReadFile(filepath.Join(dir, "commondir"))
	if err != nil {
		return root // a submodule, which is a repository of its own
	}
	common := permission.Real(within(dir, string(raw)))
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	return common
}
