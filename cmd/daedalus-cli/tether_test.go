package main

import (
	"os"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/feature/featuretest"
	"github.com/anchor-inference/daedalus-cli/internal/tether"
)

// TestMain lets this test binary be the watchdog the commands under test start (tether.Start runs
// the program it is in again), as main does; without it the watchdog would run every test again.
func TestMain(m *testing.M) {
	if tether.Child() {
		os.Exit(tether.Watch(os.Stdin))
	}
	// And the background service with the runs of its schedules and its agents, which are started the
	// same way.
	if len(os.Args) == 3 && os.Args[1] == "service" && os.Args[2] == "run" || len(os.Args) > 1 && (os.Args[1] == "-p" || strings.HasPrefix(os.Args[1], "--agent-host=")) {
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	if os.Getenv(featuretest.Variable) != "" {
		fakeComponents() // the installer a test has started
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}
