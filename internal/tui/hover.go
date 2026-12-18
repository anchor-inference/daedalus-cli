package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// hover is where the mouse is, so that what a click would open looks like something to click.
type hover struct {
	x, y int
	on   bool
	// hand is true while the terminal has been asked for the pointing hand.
	hand bool
	// asked and folds remember the answer for the entry last pointed at: to know whether an entry
	// hides something it is drawn in full, which is too much for every frame.
	asked foldAsked
	folds bool
}

type foldAsked struct {
	item    *item
	open    bool
	version int
	width   int
}

// hoveredEntry is the transcript's entry under the mouse that a click would open or close.
func (m *Model) hoveredEntry(entries []int) (int, bool) {
	h := &m.hover
	if !h.on || m.sel != nil || m.pager != nil || h.y >= len(entries) {
		return 0, false
	}
	i := entries[h.y]
	return i, i >= 0 && m.unfolds(i)
}

// unfolds reports whether an entry is more than it shows, or has been opened.
func (m *Model) unfolds(i int) bool {
	if i >= len(m.items) || m.focusView {
		return false
	}
	it := m.items[i]
	switch {
	case it.open || it.fold != foldNone:
		return true
	case it.blocks[0].tool == nil:
		return false
	}
	h := &m.hover
	asked := foldAsked{item: it, open: it.open, version: it.blocks[0].version, width: m.width}
	if h.asked != asked {
		ctx := m.renderContext(m.width, false)
		short := it.blocks[0].draw(ctx)
		ctx.expanded = true
		h.asked, h.folds = asked, !slices.Equal(short, it.blocks[0].draw(ctx))
	}
	return h.folds
}

// linked draws an entry's title and its "… +12 lines" the way a link is drawn.
func (m *Model) linked(rows []string, entries []int, entry int) []string {
	title := ""
	if lines := m.transcript().lines(entry); len(lines) > 0 {
		title = lines[0]
	}
	t := m.theme
	out := append([]string(nil), rows...)
	for y, row := range out {
		if y >= len(entries) || entries[y] != entry || (row != title && !strings.Contains(row, unfoldHint)) {
			continue
		}
		plain := ansi.Strip(row)
		lead := len(plain) - len(strings.TrimLeft(plain, " "))
		if row == title {
			lead = max(lead, gutter)
		}
		width := ansi.StringWidth(row)
		out[y] = ansi.Cut(row, 0, lead) + t.Fg(t.Palette.Suggestion).Underline(true).Render(strings.TrimRight(ansi.Strip(ansi.Cut(row, lead, width)), " "))
	}
	return out
}

// pointAt remembers where the mouse is and changes its shape when it comes over something to click.
func (m *Model) pointAt(x, y int) tea.Cmd {
	m.hover.x, m.hover.y, m.hover.on = x, y, true
	return m.point()
}

// pointSoon is for what moves the screen under a mouse that stands still: the next frame is not
// drawn yet.
func (m *Model) pointSoon() tea.Cmd {
	if !m.hover.on {
		return nil
	}
	return func() tea.Msg { return thenMsg((*Model).point) }
}

func (m *Model) point() tea.Cmd {
	h := &m.hover
	hand := false
	if h.y < len(m.drawn.screen) {
		hand = strings.HasPrefix(linkAt(m.drawn.screen[h.y], h.x), "http")
	}
	if m.pager == nil && h.y < len(m.drawn.entries) {
		_, folds := m.hoveredEntry(m.drawn.entries)
		hand = hand || folds || m.drawn.entries[h.y] == jumpRow
	}
	if d, ok := m.clickableDialog(); ok && h.y >= m.drawn.dialog {
		hand = hand || d.hovers(h.x, h.y-m.drawn.dialog)
	}
	if hand == h.hand {
		return nil
	}
	h.hand = hand
	if hand {
		return tea.Raw(pointingHand)
	}
	return tea.Raw(usualPointer)
}

// release gives the usual pointer back before the screen is somebody else's.
func (m *Model) releasePointer(next tea.Cmd) tea.Cmd {
	if !m.hover.hand {
		return next
	}
	m.hover.hand, m.hover.on = false, false
	return tea.Sequence(tea.Raw(usualPointer), next)
}

// Terminals disagree about the names. kitty and those after it take those of CSS; iTerm2 and xterm
// take those of X11 and go back to the usual pointer at any other, so theirs comes last. A terminal
// without pointer shapes passes over all of it, and has the colour.
const (
	pointingHand = "\x1b]22;pointer\x1b\\\x1b]22;hand2\x1b\\"
	usualPointer = "\x1b]22;default\x1b\\\x1b]22;\x1b\\"
)
