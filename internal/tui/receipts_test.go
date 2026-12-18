package tui

import (
	"strings"
	"testing"
	"time"
)

func number(n int) *int { return &n }

// checks are a check that went well, one that did not, and a wait.
func checks(now time.Time) []Event {
	digest := strings.Repeat("ab", 32)
	return []Event{
		ToolStarted{ID: "c1", Name: "Verify", Input: map[string]any{"claim": "The tests of the store pass", "command": "go test ./internal/store/... -count=1 -v"}, At: now},
		ToolFinished{ID: "c1", Output: "Verified: The tests of the store pass\n[exit code 0]\n\n=== RUN TestCursor\nok", At: now.Add(3 * time.Second),
			Receipt: &Receipt{Claim: "The tests of the store pass", Command: "go test ./internal/store/... -count=1 -v", ExitCode: number(0), TestsRun: number(12), TestsSkipped: number(1), DurationMs: 3200, Digest: digest, Verified: true, At: now}},
		ToolStarted{ID: "c2", Name: "Verify", Input: map[string]any{"claim": "The page answers", "command": "curl -fsS localhost:3000 | head"}, At: now},
		ToolFinished{ID: "c2", Output: "NOT verified: The page answers\n[exit code 7]\n\ncurl: could not connect", IsError: true, At: now,
			Receipt: &Receipt{Claim: "The page answers", Command: "curl -fsS localhost:3000 | head", ExitCode: number(7), DurationMs: 40, Digest: digest, At: now}},
		ToolStarted{ID: "c3", Name: "WaitFor", Input: map[string]any{"port": 3000.0}, At: now},
		ToolFinished{ID: "c3", Output: "Port 3000 accepts connections. (after 2 s)", At: now},
		TextDelta{MessageID: "m1", Text: "And the report."}, MessageDone{MessageID: "m1"},
		ToolStarted{ID: "c4", Name: "WaitFor", Input: map[string]any{"path": "report.txt", "background": true}, At: now},
		ToolFinished{ID: "c4", Output: "Waits for report.txt in the background as wait_5, for 10 min at most.", At: now},
	}
}

func TestAReceiptIsShownWithItsSeal(t *testing.T) {
	h := newHarness(t, 90, 30)
	h.apply(checks(testEpoch)...)
	h.golden("receipts")
	h.key("ctrl+o")
	h.contains("SHA-256 of the output: abab")
	h.contains("=== RUN TestCursor")
	h.contains("curl: could not connect")
}

func TestStatusListsTheReceipts(t *testing.T) {
	h := newHarness(t, 90, 40)
	h.apply(checks(testEpoch)...)
	h.typeText("/status")
	h.key("enter")
	h.golden("receipts-status")
}

func TestAWaitSaysWhatFor(t *testing.T) {
	for _, c := range []struct {
		input map[string]any
		want  string
	}{
		{map[string]any{"port": 80.0, "host": "example.com"}, "port 80 of example.com"},
		{map[string]any{"bash_id": "bash_2"}, "bash_2"},
		{map[string]any{"bash_id": "bash_2", "pattern": "ready"}, `"ready" in bash_2`},
		{map[string]any{"log": "/work/project/a.log", "pattern": "ready"}, `"ready" in a.log`},
		{map[string]any{"pid": 12.0}, "process 12"},
		{map[string]any{"path": "/work/project/made"}, "made"},
	} {
		if got := doing("WaitFor", c.input, "/work/project"); got != "Waiting for "+c.want {
			t.Errorf("%v: %q", c.input, got)
		}
	}
}
