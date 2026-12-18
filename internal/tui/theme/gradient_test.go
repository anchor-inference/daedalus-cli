package theme

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestTheGlowChangesColourAndNeverTheText(t *testing.T) {
	line := strings.Repeat("─", 120)
	dark := New(Options{Name: "dark"})
	if got := dark.Glow(line); ansi.Strip(got) != line || strings.Count(got, "\x1b[38") < 20 {
		t.Errorf("the rule is not drawn through the colours: %q", got)
	}
	if whole, parts := dark.Glow("ab"), dark.GlowPart("a", 0, 2)+dark.GlowPart("b", 1, 2); whole != parts {
		t.Errorf("a line and its parts differ: %q and %q", whole, parts)
	}
	if got := New(Options{Name: "ansi"}).Glow("ab"); strings.Count(got, "\x1b[") != 2 {
		t.Errorf("sixteen colours have nothing between two of them: %q", got)
	}
	if got := New(Options{Name: "dark", Plain: true}).Glow("ab"); got != "ab" {
		t.Errorf("a plain terminal got %q", got)
	}
}
