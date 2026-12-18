package glob

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompile(t *testing.T) {
	cases := []struct {
		pattern, path string
		match         bool
	}{
		{"*.go", "a.go", true},
		{"*.go", "x/a.go", false},
		{"**/*.go", "a.go", true},
		{"**/*.go", "x/y/a.go", true},
		{"src/**", "src/a/b", true},
		{"src/**", "src", false},
		{"src/**/b.ts", "src/b.ts", true},
		{"src/**/b.ts", "src/x/y/b.ts", true},
		{"src/**/b.ts", "src/xb.ts", false},
		{"*.{ts,tsx}", "a.tsx", true},
		{"*.{ts,tsx}", "a.js", false},
		{"a{b", "a{b", true},
		{"[!a]b", "cb", true},
		{"[!a]b", "ab", false},
		{"a.b", "aXb", false},
		{"?.c", "/.c", false},
	}
	for _, c := range cases {
		re, err := Compile(c.pattern)
		if err != nil {
			t.Fatalf("%q: %v", c.pattern, err)
		}
		if re.MatchString(c.path) != c.match {
			t.Errorf("%q on %q: %v", c.pattern, c.path, !c.match)
		}
	}
}

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func walked(t *testing.T, dir string) string {
	t.Helper()
	var got []string
	if _, err := Walk(context.Background(), dir, func(_, rel string, _ fs.DirEntry) bool {
		got = append(got, rel)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(got, " ")
}

func TestWalkRespectsTheIgnoreFiles(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		".git/HEAD":             "x",
		".git/info/exclude":     "private.txt\n",
		".gitignore":            "# built\n*.log\n/out/\ncache/\n!keep.log\ndocs/*.tmp\n",
		"a.go":                  "",
		"a.log":                 "",
		"keep.log":              "",
		"private.txt":           "",
		"out/x":                 "",
		"sub/out/y":             "",
		"sub/cache/z":           "",
		"sub/.gitignore":        "!a.log\nlocal\n",
		"sub/a.log":             "",
		"sub/b.log":             "",
		"sub/local":             "",
		"docs/a.tmp":            "",
		"docs/in/a.tmp":         "",
		"node_modules/x/i.js":   "",
		".github/workflows/a.y": "",
	})
	want := ".github/workflows/a.y .gitignore a.go docs/in/a.tmp keep.log sub/.gitignore sub/a.log sub/out/y"
	if got := walked(t, root); got != want {
		t.Errorf("walked\n %s\nwant\n %s", got, want)
	}
	// A folder inside the repository is under the rules of the folders above it.
	if got := walked(t, filepath.Join(root, "sub")); got != ".gitignore a.log out/y" {
		t.Errorf("from sub: %s", got)
	}
	// Asked for by name, an ignored folder is looked into.
	if got := walked(t, filepath.Join(root, "node_modules")); got != "x/i.js" {
		t.Errorf("from node_modules: %s", got)
	}
}
