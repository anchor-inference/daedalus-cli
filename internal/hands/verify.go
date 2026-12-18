package hands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

// Receipt is what a check came to, as it is kept with the conversation.
type Receipt struct {
	Claim   string `json:"claim"`
	Command string `json:"command"`
	// ExitCode is missing when the command was stopped because its time was up.
	ExitCode *int `json:"exit_code,omitempty"`
	// TestsRun and TestsSkipped are what the test runner said, missing when none was understood.
	TestsRun     *int  `json:"tests_run,omitempty"`
	TestsSkipped *int  `json:"tests_skipped,omitempty"`
	DurationMs   int64 `json:"duration_ms"`
	// Digest is the SHA-256 of the output.
	Digest   string `json:"digest"`
	Verified bool   `json:"verified"`
	// Why says what is against it, when the exit code does not.
	Why string `json:"why,omitempty"`
	At  int64  `json:"at"`
}

func (h *Hands) prepareVerify(callID string, a args) (*Prepared, error) {
	claim := strings.Join(strings.Fields(a.str("claim")), " ")
	if claim == "" {
		return nil, errors.New("claim is missing: say in one sentence what is so when the command succeeds")
	}
	command, err := h.command(a)
	if err != nil {
		return nil, err
	}
	limit := checkTime
	if n := a.num("timeout_seconds", 0); n > 0 {
		limit = min(time.Duration(n)*time.Second, maxCheckTime)
	}
	return &Prepared{
		Call: permission.Call{Command: command}, Text: command, Description: "Checks: " + claim,
		Run: func(ctx context.Context) Result { return h.verify(ctx, callID, claim, command, limit) },
	}, nil
}

// strict makes a failure inside a pipe the failure of the line.
func (s shell) strict(command string) (before, after string) {
	switch {
	case !s.posix:
		// PowerShell ends with 0 when the last statement could be run, whatever the program in it said.
		return "", "\nif (-not $?) { if ($LASTEXITCODE) { exit $LASTEXITCODE }; exit 1 }\nif ($LASTEXITCODE) { exit $LASTEXITCODE }"
	case s.bash:
		return "set -o pipefail\n", ""
	case onePipe.MatchString(command):
		return "if (set -o pipefail) 2>/dev/null; then set -o pipefail; else echo 'This shell does not report a failure inside a pipe: do without one here.'; exit 2; fi\n", ""
	}
	return "", ""
}

var onePipe = regexp.MustCompile(`(?:^|[^|])\|(?:[^|]|$)`)

func (h *Hands) verify(ctx context.Context, callID, claim, command string, limit time.Duration) Result {
	var tee func([]byte)
	if h.opt.OnOutput != nil {
		tee = func(p []byte) { h.opt.OnOutput(callID, h.plain(p)) }
	}
	before, after := h.shell.strict(command)
	j, err := h.startAs(command, before, after, claim, tee)
	if err != nil {
		return fail("the command could not be started: %v", err)
	}
	r := Receipt{Claim: claim, Command: command, At: j.Started.UnixMilli()}
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-j.done:
		r.ExitCode = j.ExitCode
	case <-ctx.Done():
		h.stop(j)
		out, _ := h.collect(j)
		return Result{Text: join(out, "[interrupted by the person]"), IsError: true}
	case <-t.C:
		h.stop(j)
		r.Why = "stopped after " + short(limit)
	}
	r.DurationMs = j.Ended.Sub(j.Started).Milliseconds()
	digest, printed := digested(j.log)
	r.Digest = digest
	r.TestsRun, r.TestsSkipped = testCounts(plain(printed))
	switch {
	case r.Why != "":
	case j.result.Signal != "":
		r.Why = "ended by " + j.result.Signal
		if j.result.OOMKills > 0 {
			r.Why += ": the memory ran out"
		}
	case *r.ExitCode != 0:
	case r.TestsRun != nil && *r.TestsRun == 0:
		r.Why = "no test was run"
	default:
		r.Verified = true
	}
	out, _ := h.collect(j)
	head := "NOT verified: "
	if r.Verified {
		head = "Verified: "
	}
	return Result{Text: strings.TrimRight(head+claim+"\n["+r.facts()+"]\n\n"+strings.TrimRight(out, "\n"), "\n"), IsError: !r.Verified, ExitCode: r.ExitCode, Receipt: &r}
}

func (r Receipt) facts() string {
	var facts []string
	if r.Why != "" {
		facts = append(facts, r.Why)
	}
	if r.ExitCode != nil {
		facts = append(facts, "exit code "+strconv.Itoa(*r.ExitCode))
	}
	if r.TestsRun != nil {
		facts = append(facts, fmt.Sprintf("tests run: %d, skipped: %d", *r.TestsRun, *r.TestsSkipped))
	}
	return strings.Join(append(facts, short(time.Duration(r.DurationMs)*time.Millisecond), "digest "+r.Digest[:min(12, len(r.Digest))]), ", ")
}

// digested is the digest of a command's output and the end of it, where a test runner sums up.
func digested(path string) (string, []byte) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil
	}
	defer f.Close()
	sum := sha256.New()
	size, err := io.Copy(sum, f)
	if err != nil {
		return "", nil
	}
	const window = 4 << 20
	end, _ := io.ReadAll(io.NewSectionReader(f, max(size-window, 0), window))
	return hex.EncodeToString(sum.Sum(nil)), end
}

// runner is how one test runner sums up. Its line is matched whole, so that a text which only speaks of
// tests is not taken for a count.
type runner struct {
	line *regexp.Regexp
	// ran and skipped are the words behind the numbers that are added up.
	ran, skipped []string
}

var (
	runners = []runner{
		// pytest: ===== 3 passed, 1 skipped in 0.12s =====
		{regexp.MustCompile(`(?m)^[= ]*((?:\d+ [a-z]+(?:, )?)+) in \d+\.\d+s(?: \([\d:]+\))?[= ]*$`), []string{"passed", "failed", "error", "errors", "xfailed", "xpassed"}, []string{"skipped"}},
		// cargo test, once for every crate
		{regexp.MustCompile(`(?m)^test result: \w+\. (\d+ passed; \d+ failed; \d+ ignored);.*$`), []string{"passed", "failed"}, []string{"ignored"}},
		// Jest: Tests:       1 failed, 2 skipped, 5 passed, 8 total
		{regexp.MustCompile(`(?m)^Tests: +((?:\d+ [a-z]+, )+\d+ total)$`), []string{"passed", "failed"}, []string{"skipped", "todo"}},
		// Vitest: Tests  1 failed | 5 passed | 2 skipped (8)
		{regexp.MustCompile(`(?m)^ *Tests +((?:\d+ [a-z]+(?: \| )?)+) \(\d+\)$`), []string{"passed", "failed"}, []string{"skipped", "todo"}},
	}
	counted = regexp.MustCompile(`(\d+) ([a-z]+)`)

	// go test -v names every test; without it there is no count.
	goTest = regexp.MustCompile(`(?m)^ *--- (PASS|FAIL|SKIP): `)
	// unittest: Ran 5 tests in 0.001s … OK (skipped=1)
	unittest        = regexp.MustCompile(`(?m)^Ran (\d+) tests? in \d+\.\d+s$`)
	unittestSkipped = regexp.MustCompile(`(?m)^(?:OK|FAILED) \(.*?skipped=(\d+)`)
	// node --test: # tests 5 … # skipped 1
	nodeTest = regexp.MustCompile(`(?m)^(?:#|ℹ) (tests|skipped|todo) (\d+)$`)

	none = regexp.MustCompile(`(?m)^[= ]*(?:no tests ran|no tests collected|\d+ tests? collected)(?: in \d+\.\d+s)?[= ]*$|^No test(?: file)?s found, exiting with code 0$|^NO TESTS RAN$`)
	// A package of go test without tests says so behind its name; one with tests has only its time there.
	goNone  = regexp.MustCompile(`(?m)^(?:ok|\?) +\t.*\[no test(?:s to run| files)\]$`)
	goTests = regexp.MustCompile(`(?m)^ok +\t\S+\t(?:\d+\.\d+s|\(cached\))(?:\tcoverage: .*)?$`)
)

// testCounts are the tests that were run and skipped, by the summary of the runner; nil when no summary
// was found, which is not the same as none run.
func testCounts(output string) (ran, skipped *int) {
	r, s, found := 0, 0, false
	add := func(to *int, n string) {
		v, _ := strconv.Atoi(n)
		*to += v
		found = true
	}
	for _, k := range runners {
		for _, line := range k.line.FindAllStringSubmatch(output, -1) {
			found = true
			for _, n := range counted.FindAllStringSubmatch(line[1], -1) {
				if slices.Contains(k.ran, n[2]) {
					add(&r, n[1])
				} else if slices.Contains(k.skipped, n[2]) {
					add(&s, n[1])
				}
			}
		}
	}
	for _, t := range goTest.FindAllStringSubmatch(output, -1) {
		if t[1] == "SKIP" {
			add(&s, "1")
		} else {
			add(&r, "1")
		}
	}
	for _, t := range unittest.FindAllStringSubmatch(output, -1) {
		add(&r, t[1])
	}
	for _, t := range unittestSkipped.FindAllStringSubmatch(output, -1) {
		n, _ := strconv.Atoi(t[1])
		s, r = s+n, r-n // unittest counts those among the ones it ran
	}
	for _, t := range nodeTest.FindAllStringSubmatch(output, -1) {
		n, _ := strconv.Atoi(t[2])
		if found = true; t[1] == "tests" {
			r += n
		} else {
			s, r = s+n, r-n
		}
	}
	if !found && !none.MatchString(output) && !(goNone.MatchString(output) && !goTests.MatchString(output)) {
		return nil, nil
	}
	r = max(r, 0)
	return &r, &s
}
