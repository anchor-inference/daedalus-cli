// Package foreigntest is a home folder with made-up conversations of every agent that can be read, for
// the tests of whoever shows or imports them.
package foreigntest

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//go:embed all:home
var files embed.FS

// Home is such a folder. Its conversations took place in cwd.
func Home(t testing.TB, cwd string) string {
	t.Helper()
	home := t.TempDir()
	Fill(t, home, cwd)
	return home
}

// Fill puts the conversations into a home folder that is there.
func Fill(t testing.TB, home, cwd string) {
	t.Helper()
	// The variables by which the programs keep their files elsewhere.
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "GROK_HOME", "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		t.Setenv(name, "")
	}
	err := fs.WalkDir(files, "home", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := files.ReadFile(path)
		if err != nil {
			return err
		}
		to := filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(path, "home/")))
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		return os.WriteFile(to, []byte(strings.ReplaceAll(string(raw), "/work/project", filepath.ToSlash(cwd))), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}
