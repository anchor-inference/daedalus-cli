package glob

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
)

// maxWalk bounds one walk: a folder with a million files must answer with what was found, not hold
// the agent until somebody stops it.
const maxWalk = 400_000

// always are folders never entered unless the walk starts in one: a repository's own store, and
// dependency trees in projects that have no ignore file to say so.
var always = map[string]bool{".git": true, "node_modules": true, ".venv": true, "__pycache__": true}

// Walk calls visit with every file below dir that the ignore files do not leave out, in name order,
// hidden ones included, links not followed. rel has forward slashes. visit returns false to stop.
// cut reports that the walk gave up at its bound.
func Walk(ctx context.Context, dir string, visit func(path, rel string, entry fs.DirEntry) bool) (cut bool, err error) {
	seen := 0
	var walk func(folder, rel string, ig Ignore) bool
	walk = func(folder, rel string, ig Ignore) bool {
		entries, err := os.ReadDir(folder)
		if err != nil {
			return true // one locked folder must not empty the answer
		}
		for _, e := range entries {
			if ctx.Err() != nil {
				return false
			}
			if seen++; seen > maxWalk {
				cut = true
				return false
			}
			p := filepath.Join(folder, e.Name())
			if ig.Ignored(p, e.IsDir()) || e.IsDir() && always[e.Name()] {
				continue
			}
			r := e.Name()
			if rel != "" {
				r = rel + "/" + r
			}
			if e.IsDir() {
				if !walk(p, r, ig.Enter(p)) {
					return false
				}
				continue
			}
			if !visit(p, r, e) {
				return false
			}
		}
		return true
	}
	walk(dir, "", IgnoreAt(dir))
	return cut, ctx.Err()
}
