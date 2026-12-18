package markdown

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

func plainly(t *testing.T, text string, width int) string {
	t.Helper()
	return ansi.Strip(New(theme.New(theme.Options{Name: "dark"})).Render(text, width))
}

func TestAListItemHangsUnderItsOwnBeginning(t *testing.T) {
	got := plainly(t, "Steps:\n\n9. The stream breaks and the reader waits\n10. It **asks again**\n    - with `Last-Event-ID`\n\nDone.", 24)
	want := "Steps:\n\n 9. The stream breaks\n    and the reader waits\n10. It asks again\n  - with Last-Event-ID\n\nDone."
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestAListWithCodeInItIsDrawnWhole(t *testing.T) {
	got := plainly(t, "1. Run this:\n\n   ```sh\n   make\n   ```\n\n2. Look", 40)
	for _, want := range []string{"1. Run this:", "make", "2. Look"} {
		if !strings.Contains(got, want) {
			t.Fatalf("lost %q:\n%s", want, got)
		}
	}
}

func TestAYearAfterALineOfTextIsNoList(t *testing.T) {
	if got := plainly(t, "It was in\n1986. A great year", 60); got != "It was in\n1986. A great year" {
		t.Fatalf("got %q", got)
	}
}

func TestEscapeSequencesOfTheTextDoNotReachTheTerminal(t *testing.T) {
	got := New(theme.New(theme.Options{Name: "dark"})).Render("- a\x1b]0;gone\x07b\n\n\x1b[2Jtext", 60)
	if strings.Contains(got, "\x1b]0") || strings.Contains(got, "\x1b[2J") {
		t.Fatalf("got %q", got)
	}
}
