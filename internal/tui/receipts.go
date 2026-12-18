package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// Receipt is what a check came to: a claim, the command that was to prove it, and how that went.
type Receipt struct {
	Claim   string `json:"claim"`
	Command string `json:"command"`
	// ExitCode is nil when the command was stopped because its time was up.
	ExitCode *int `json:"exit_code"`
	// TestsRun and TestsSkipped are nil when the output had no count of tests.
	TestsRun     *int   `json:"tests_run,omitempty"`
	TestsSkipped *int   `json:"tests_skipped,omitempty"`
	DurationMs   int64  `json:"duration_ms"`
	Digest       string `json:"digest"`
	Verified     bool   `json:"verified"`
	// Why says what is against it, when the exit code does not.
	Why string    `json:"why,omitempty"`
	At  time.Time `json:"at"`
}

// facts are the receipt in a few words: "12 tests, 1 skipped · 3s".
func (r Receipt) facts(sep string) string {
	var facts []string
	switch {
	case r.Why != "":
		facts = append(facts, r.Why)
	case r.ExitCode != nil && *r.ExitCode != 0:
		facts = append(facts, fmt.Sprintf("exit code %d", *r.ExitCode))
	}
	if r.TestsRun != nil && *r.TestsRun > 0 {
		facts = append(facts, fmt.Sprintf("%d %s", *r.TestsRun, plural(*r.TestsRun, "test", "tests")))
	}
	if r.TestsSkipped != nil && *r.TestsSkipped > 0 {
		facts = append(facts, fmt.Sprintf("%d skipped", *r.TestsSkipped))
	}
	if d := time.Duration(r.DurationMs) * time.Millisecond; d >= time.Second {
		facts = append(facts, formatElapsed(d))
	}
	return strings.Join(facts, " "+sep+" ")
}

// seal is the receipt's mark and whether it counts, "✔ Verified".
func (r Receipt) seal(ctx renderContext) string {
	t := ctx.theme
	if r.Verified {
		return t.Fg(t.Palette.Success).Render(t.Glyphs.Check + " Verified")
	}
	return t.Fg(t.Palette.Error).Render(t.Glyphs.Cross + " Not verified")
}

// drawReceipt is a check that is done. What the command printed is shown in full view, and some of it
// when the check failed.
func drawReceipt(ctx renderContext, call *toolCall) []string {
	t := ctx.theme
	r := call.receipt
	whole := ctx.expanded || ctx.detailed || ctx.verbose
	display, claim := toolTitle(call.name, call.input, ctx.cwd)
	out := []string{bullet(ctx, call) + " " + callTitle(ctx, display, claim)}
	seal := r.seal(ctx)
	line := seal
	if facts := r.facts(t.Glyphs.Separator); facts != "" {
		line += t.Dim().Render(" " + t.Glyphs.Separator + " " + facts)
	}
	out = append(out, hangPrefix(ctx)+ansi.Truncate(line, max(ctx.width-resultIndent, 10), t.Glyphs.Ellipsis))
	indent := strings.Repeat(" ", resultIndent)
	if !whole {
		return append(out, indent+t.Dim().Render(ansi.Truncate("$ "+oneLine(r.Command), max(ctx.width-resultIndent, 10), t.Glyphs.Ellipsis)))
	}
	for _, l := range wrapPlain("$ "+r.Command, max(ctx.width-resultIndent, 10)) {
		out = append(out, indent+t.Fg(t.Palette.Text).Render(l))
	}
	// The first lines of the result say to the model what the lines above say to the person.
	_, printed, _ := strings.Cut(call.output, "\n\n")
	if printed = strings.TrimRight(printed, "\n"); printed != "" {
		for _, l := range strings.Split(printed, "\n") {
			out = append(out, indent+t.Dim().Render(ansi.Truncate(l, max(ctx.width-resultIndent, 10), t.Glyphs.Ellipsis)))
		}
	}
	return append(out, indent+t.Faint().Render("SHA-256 of the output: "+r.Digest))
}

// receiptRows are the checks of the conversation, for /status.
func (m *Model) receiptRows() []string {
	t := m.theme
	var out []string
	for _, b := range m.blocks {
		if b.tool == nil || b.tool.receipt == nil {
			continue
		}
		r := b.tool.receipt
		mark := t.Fg(t.Palette.Success).Render(t.Glyphs.Check)
		if !r.Verified {
			mark = t.Fg(t.Palette.Error).Render(t.Glyphs.Cross)
		}
		about := relativeTime(m.now(), r.At)
		if facts := r.facts(t.Glyphs.Separator); facts != "" {
			about = facts + " " + t.Glyphs.Separator + " " + about
		}
		room := max(m.width-6, 10)
		claim := ansi.Truncate(r.Claim, max(room-ansi.StringWidth(about)-3, room/2), t.Glyphs.Ellipsis)
		out = append(out, ansi.Truncate(mark+" "+t.Fg(t.Palette.Text).Render(claim)+t.Dim().Render("  "+about), m.width-4, t.Glyphs.Ellipsis))
	}
	if len(out) > 0 {
		out = append([]string{"", t.Dim().Render("Checked in this conversation")}, out...)
	}
	return out
}

// awaitedThing is what a WaitFor waits for.
func awaitedThing(input map[string]any, cwd string) string {
	number := func(key string) string {
		if v, ok := input[key].(float64); ok {
			return itoa(int(v))
		}
		if v, ok := input[key].(int); ok {
			return itoa(v)
		}
		return stringArg(input, key)
	}
	pattern := stringArg(input, "pattern")
	job := firstOf(stringArg(input, "bash_id"), stringArg(input, "job_id"))
	switch log := stringArg(input, "log"); {
	case pattern != "" && (log != "" || job != ""):
		return fmt.Sprintf("%q in %s", pattern, firstOf(relPath(log, cwd), job))
	case job != "":
		return job
	case number("port") != "":
		if host := stringArg(input, "host"); host != "" && host != "localhost" && host != "127.0.0.1" {
			return "port " + number("port") + " of " + host
		}
		return "port " + number("port")
	case number("pid") != "":
		return "process " + number("pid")
	}
	return relPath(stringArg(input, "path"), cwd)
}
