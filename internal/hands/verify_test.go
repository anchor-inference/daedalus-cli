package hands

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestVerifyKeepsAReceipt(t *testing.T) {
	r := newRig(t)
	got := r.call("Verify", map[string]any{"claim": "The  file\nis there", "command": "echo yes"})
	has(t, got, false, "Verified: The file is there", "exit code 0", "yes")
	c := got.Receipt
	if c == nil || !c.Verified || c.Claim != "The file is there" || c.Command != "echo yes" || *c.ExitCode != 0 || c.TestsRun != nil || len(c.Digest) != 64 || c.At == 0 {
		t.Fatalf("%+v", c)
	}
	if len(r.Jobs()) != 0 {
		t.Errorf("%+v", r.Jobs())
	}

	got = r.call("Verify", map[string]any{"claim": "It works", "command": "echo broken; exit 3"})
	has(t, got, true, "NOT verified: It works", "exit code 3", "broken")
	if got.Receipt.Verified || *got.Receipt.ExitCode != 3 || *got.ExitCode != 3 {
		t.Errorf("%+v", got.Receipt)
	}
	has(t, r.call("Verify", map[string]any{"command": "true"}), true, "claim is missing")
	has(t, r.call("Verify", map[string]any{"claim": "x"}), true, "command is missing")
}

func TestVerifySeesAFailureInsideAPipe(t *testing.T) {
	r := newRig(t)
	if !r.Posix() {
		t.Skip("a pipe of the POSIX shell")
	}
	for _, command := range []string{"(echo one; exit 4) | tail -1", "(exit 4) | cat && echo fine"} {
		if got := r.call("Verify", map[string]any{"claim": "x", "command": command}); got.Receipt == nil || got.Receipt.Verified || *got.Receipt.ExitCode != 4 {
			t.Errorf("%s: %+v", command, got.Receipt)
		}
	}
	has(t, r.call("Verify", map[string]any{"claim": "x", "command": "echo a | cat"}), false, "Verified")
}

func TestVerifyIsNotContentWithNoTests(t *testing.T) {
	r := newRig(t)
	got := r.call("Verify", map[string]any{"claim": "The tests pass", "command": "echo '===== 4 deselected in 0.01s ====='"})
	has(t, got, true, "NOT verified", "no test was run")
	got = r.call("Verify", map[string]any{"claim": "The tests pass", "command": "echo '===== 4 passed, 1 skipped in 0.01s ====='"})
	has(t, got, false, "tests run: 4, skipped: 1")
}

func TestVerifyStopsWhenTheTimeIsUpOrThePersonSaysSo(t *testing.T) {
	r := newRig(t)
	started := time.Now()
	got := r.call("Verify", map[string]any{"claim": "x", "command": "echo begun; sleep 60", "timeout_seconds": 1})
	has(t, got, true, "stopped after 1 s", "begun")
	if got.Receipt.ExitCode != nil || time.Since(started) > 20*time.Second {
		t.Errorf("%+v", got.Receipt)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	p, err := r.Prepare("c1", "Verify", map[string]any{"claim": "x", "command": "sleep 60"})
	if err != nil {
		t.Fatal(err)
	}
	if got = p.Run(ctx); got.Receipt != nil || !got.IsError {
		t.Errorf("%+v", got)
	}
}

func TestVerifyIsJudgedAsACommand(t *testing.T) {
	r := newRig(t)
	p, err := r.Prepare("c1", "Verify", map[string]any{"claim": "x", "command": "npm test"})
	if err != nil || p.Call.Command != "npm test" || p.Call.ReadOnly || p.Text != "npm test" || p.Description != "Checks: x" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestTestCounts(t *testing.T) {
	for _, c := range []struct{ name, output, want string }{
		{"pytest", "....\n======= 12 passed, 2 skipped, 1 warning in 3.41s =======", "12 2"},
		{"pytest -q", "12 passed in 61.20s (0:01:01)", "12 0"},
		{"pytest with failures", "== 1 failed, 3 passed, 1 xfailed in 0.10s ==", "5 0"},
		{"pytest without tests", "===== no tests ran in 0.00s =====", "0 0"},
		{"pytest that only collects", "7 tests collected in 0.02s", "0 0"},
		{"two runs", "3 passed in 0.10s\n4 passed in 0.10s", "7 0"},
		{"a text about tests", "I think 3 passed in the end\nsay '4 passed in 0.10s'", "unknown"},
		{"cargo", "test result: ok. 5 passed; 0 failed; 1 ignored; 0 measured; 0 filtered out; finished in 0.00s\n\ntest result: ok. 2 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s", "7 1"},
		{"cargo, all left out", "test result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 9 filtered out; finished in 0.00s", "0 0"},
		{"jest", "Test Suites: 2 passed, 2 total\nTests:       2 skipped, 5 passed, 7 total\nSnapshots:   0 total", "5 2"},
		{"vitest", " Test Files  2 passed (2)\n      Tests  9 passed | 1 skipped (10)\n", "9 1"},
		{"vitest without tests", "No test files found, exiting with code 0", "0 0"},
		{"unittest", "Ran 5 tests in 0.001s\n\nOK (skipped=2)", "3 2"},
		{"unittest without tests", "Ran 0 tests in 0.000s\n\nNO TESTS RAN", "0 0"},
		{"node", "# tests 4\n# suites 0\n# pass 3\n# fail 0\n# skipped 1", "3 1"},
		{"go", "ok  \texample.com/a\t0.012s\nok  \texample.com/b\t(cached) [no tests to run]", "unknown"},
		{"go -v", "=== RUN   TestA\n--- PASS: TestA (0.00s)\n    --- SKIP: TestA/b (0.00s)\nok  \texample.com/a\t0.012s", "1 1"},
		{"go without tests", "?   \texample.com/a\t[no test files]\nok  \texample.com/b\t0.010s [no tests to run]", "0 0"},
		{"nothing", "", "unknown"},
	} {
		got := "unknown"
		if ran, skipped := testCounts(c.output); ran != nil {
			got = fmt.Sprintf("%d %d", *ran, *skipped)
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestAPipeIsNotAnOr(t *testing.T) {
	for command, want := range map[string]bool{"a | b": true, "a || b": false, "a|b": true, "a || b | c": true, "a": false} {
		if onePipe.MatchString(command) != want {
			t.Errorf("%q", command)
		}
	}
	if before, _ := (shell{posix: true}).strict("a | b"); !strings.Contains(before, "exit 2") {
		t.Error(before)
	}
}
