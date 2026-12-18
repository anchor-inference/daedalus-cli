// Package enginetest finds the real engine for the tests that run it.
package enginetest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
)

// Path is the engine: the one DAE_ENGINE names, or the debug build in engine/target. Without one the
// test is skipped, for who works on the client alone; where CI is set, as on every build machine, it
// fails, since a run that skipped these tests looks the same as one that passed them.
func Path(t *testing.T) string {
	t.Helper()
	path := os.Getenv(engine.Variable)
	if path == "" {
		_, file, _, _ := runtime.Caller(0)
		path = filepath.Join(filepath.Dir(file), "..", "..", "..", "engine", "target", "debug", "dae-engine")
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
	}
	if _, err := os.Stat(path); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("the engine is not built: %v", err)
		}
		t.Skip("the engine is not built: cargo build -p dae-engine in engine/")
	}
	return path
}

// Scripted is a program that starts the engine with a script of replies (docs/engine-testing.md), for
// DAE_ENGINE, which names a program and takes no arguments for it. It is written into dir.
func Scripted(t *testing.T, dir, script string) string {
	t.Helper()
	name, body := "engine.sh", "#!/bin/sh\nexec '%s' --script '%s'\n"
	if runtime.GOOS == "windows" {
		name, body = "engine.cmd", "@\"%s\" --script \"%s\"\r\n"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, fmt.Appendf(nil, body, Path(t), script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
