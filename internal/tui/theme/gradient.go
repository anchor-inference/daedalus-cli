package theme

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// gradientStep is how many cells of a long line share a shade: the eye sees no edge between two of
// them, and a rule across a wide window is a few dozen colour changes instead of hundreds.
const gradientStep = 4

// Glow draws text in the product's two colours, the accent running into the suggestion's. Where the
// colours are the terminal's own sixteen there is nothing between two of them, and it is the accent.
func (t *Theme) Glow(text string) string { return t.GlowPart(text, 0, ansi.StringWidth(text)) }

// GlowPart draws text as the part of a line of whole cells that begins at from, so the pieces of one
// frame share one run of colour.
func (t *Theme) GlowPart(text string, from, whole int) string {
	if t.Plain || text == "" {
		return text
	}
	if t.flat() {
		return t.Fg(t.Palette.Accent).Render(text)
	}
	step := 1
	if whole > 8*gradientStep {
		step = gradientStep
	}
	shades := lipgloss.Blend1D(max(whole/step+1, 2), t.Palette.Accent, t.Palette.Suggestion)
	var out, run strings.Builder
	at, shade := from, -1
	flush := func() {
		if run.Len() > 0 {
			out.WriteString(t.Fg(shades[shade]).Render(run.String()))
			run.Reset()
		}
	}
	for _, r := range text {
		if next := min(max(at/step, 0), len(shades)-1); next != shade {
			flush()
			shade = next
		}
		run.WriteRune(r)
		at += ansi.StringWidth(string(r))
	}
	flush()
	return out.String()
}

// flat reports a palette whose colours the terminal decides.
func (t *Theme) flat() bool {
	for _, c := range []color.Color{t.Palette.Accent, t.Palette.Suggestion} {
		switch c.(type) {
		case nil, ansi.BasicColor, ansi.IndexedColor:
			return true
		}
	}
	return false
}
