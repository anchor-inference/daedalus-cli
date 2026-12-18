package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
)

// verbs are what the spinner says the agent is doing, with the form that says it is done.
//
// A trade's word rather than "Working…" because the line sits on screen for minutes at a time and a
// fixed word stops being read; a changing one is a small sign of life that costs nothing. They are the
// words of a workshop, after the craftsman the agent is named for.
var verbs = [][2]string{
	{"Forging", "Forged"}, {"Whittling", "Whittled"}, {"Drafting", "Drafted"}, {"Sketching", "Sketched"},
	{"Chiselling", "Chiselled"}, {"Soldering", "Soldered"}, {"Riveting", "Riveted"}, {"Plotting", "Plotted"},
	{"Mulling", "Mulled"}, {"Puzzling", "Puzzled"}, {"Untangling", "Untangled"}, {"Threading", "Threaded"},
	{"Charting", "Charted"}, {"Surveying", "Surveyed"}, {"Measuring", "Measured"}, {"Calibrating", "Calibrated"},
	{"Tuning", "Tuned"}, {"Polishing", "Polished"}, {"Burnishing", "Burnished"}, {"Honing", "Honed"},
	{"Tempering", "Tempered"}, {"Annealing", "Annealed"}, {"Smelting", "Smelted"}, {"Moulding", "Moulded"},
	{"Carving", "Carved"}, {"Engraving", "Engraved"}, {"Etching", "Etched"}, {"Stitching", "Stitched"},
	{"Braiding", "Braided"}, {"Tinkering", "Tinkered"}, {"Pondering", "Pondered"}, {"Reckoning", "Reckoned"},
	{"Tallying", "Tallied"}, {"Devising", "Devised"}, {"Contriving", "Contrived"}, {"Engineering", "Engineered"},
	{"Scaffolding", "Scaffolded"}, {"Assembling", "Assembled"}, {"Fettling", "Fettled"}, {"Pottering", "Pottered"},
	{"Excavating", "Excavated"}, {"Sleuthing", "Sleuthed"}, {"Deciphering", "Deciphered"}, {"Waxing wings", "Waxed wings"},
	{"Gluing feathers", "Glued feathers"}, {"Walking the maze", "Walked the maze"}, {"Planing", "Planed"},
	{"Dovetailing", "Dovetailed"}, {"Winding the clockwork", "Wound the clockwork"}, {"Testing the hinges", "Tested the hinges"},
}

// verbFor picks the verb of a turn. Seeded by the turn's start so it stays put for the whole turn:
// a verb that changed every tick would read as noise.
func verbFor(seed int64) [2]string {
	if seed < 0 {
		seed = -seed
	}
	return verbs[seed%int64(len(verbs))]
}

// tips are the keys worth knowing, shown one to a turn under the spinner.
var tips = []string{
	"enter sends a message into the running turn, tab keeps it for the next one",
	"ctrl+o shows every call in full, with the agent's thinking",
	"esc twice on an empty prompt goes back to an earlier message, files included",
	"@ names a file, ! runs a command here, / lists the commands",
	"ctrl+b moves a long command to the background",
	"/btw asks a side question without adding it to the conversation",
	"ctrl+s puts a draft aside and brings it back",
	"/context shows what fills the window",
	"ctrl+r searches everything you have asked before",
	"shift+tab changes what the agent may do without asking",
	"ctrl+g opens the prompt in your editor",
	"click a folded line to open it",
}

// formatElapsed is the turn's age as Claude Code shows it: seconds, then minutes and seconds.
func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	s := int(d / time.Second)
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	if s < 3600 {
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %dm", s/3600, (s%3600)/60)
}

// formatTokens is a token count at the precision a glance needs: 950, 1.2k, 34k, 1.3M.
func formatTokens(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 10_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1000), ".0") + "k"
	case n < 1_000_000:
		return fmt.Sprintf("%dk", n/1000)
	default:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1_000_000), ".0") + "M"
	}
}

// shimmer renders text with a lighter band sweeping across it. The band is three cells wide and moves
// one cell per frame. With no colour, or with motion reduced, the text stands still.
func (m *Model) shimmer(text string, frame int) string {
	t := m.theme
	if t.Plain || m.still() {
		return t.Fg(t.Palette.Accent).Render(text)
	}
	runes := []rune(text)
	at := frame % (len(runes) + 10)
	from, to := min(max(at-1, 0), len(runes)), min(at+2, len(runes))
	base, bright := t.Fg(t.Palette.Accent), t.Fg(t.Palette.AccentShimmer)
	out := ""
	for _, piece := range []struct {
		text  string
		style lipgloss.Style
	}{{string(runes[:from]), base}, {string(runes[from:to]), bright}, {string(runes[to:]), base}} {
		if piece.text != "" {
			out += piece.style.Render(piece.text)
		}
	}
	return out
}

// still reports that nothing on the screen should move by itself.
func (m *Model) still() bool { return m.prefs.ReducedMotion || m.screenReader() }

// spin is the crest at this moment of the turn.
func (m *Model) spin() string {
	t := m.theme
	if m.still() {
		return t.Fg(t.Palette.Accent).Render(t.Glyphs.Star)
	}
	return t.Fg(t.Palette.Accent).Render(t.Glyphs.SpinnerFrame(m.frame / 2))
}
