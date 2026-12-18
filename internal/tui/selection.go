package tui

import (
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// selection is text being selected with the mouse on the fullscreen screen.
//
// Fullscreen takes mouse reporting so the wheel scrolls the transcript, and with it the terminal's
// own drag-selection goes. Claude Code's fullscreen answers that by selecting itself, and so does
// this: a drag highlights the cells it covers and the release copies their text with OSC 52, which
// reaches the local clipboard even through SSH and tmux. Shift+drag still gets the terminal's own
// selection in every terminal that honours it.
type selection struct {
	fromX, fromY int
	toX, toY     int
	// word is a double click, which selects even when the word is one cell.
	word bool
}

// click is the last press, to tell a double click.
type click struct {
	x, y int
	at   time.Time
}

const doubleClick = 400 * time.Millisecond

// ordered returns the selection's ends in reading order.
func (s *selection) ordered() (x0, y0, x1, y1 int) {
	x0, y0, x1, y1 = s.fromX, s.fromY, s.toX, s.toY
	if y1 < y0 || (y1 == y0 && x1 < x0) {
		x0, y0, x1, y1 = x1, y1, x0, y0
	}
	return x0, y0, x1, y1
}

func (m *Model) mouseClick(msg tea.MouseClickMsg) tea.Cmd {
	if msg.Button != tea.MouseLeft || (m.inline() && m.pager == nil) || msg.Y >= len(m.drawn.screen) {
		return nil
	}
	d, clicks := m.clickableDialog()
	clicks = clicks && d.hovers(msg.X, msg.Y-m.drawn.dialog) // where a second click is one more of the first
	double := !clicks && m.clicked.x == msg.X && m.clicked.y == msg.Y && m.now().Sub(m.clicked.at) <= doubleClick
	m.clicked = click{msg.X, msg.Y, m.now()}
	m.sel = &selection{fromX: msg.X, fromY: msg.Y, toX: msg.X, toY: msg.Y}
	if double {
		m.sel.fromX, m.sel.toX, m.sel.word = wordAt(m.drawn.screen[msg.Y], msg.X)
	}
	return nil
}

// wordAt finds the cells of the word at a column; a path or an address counts as one word.
func wordAt(row string, x int) (from, to int, ok bool) {
	type cell struct{ at, width int }
	var cells []cell
	col, found := 0, false
	plain := ansi.Strip(row)
	for len(plain) > 0 {
		cluster, width := ansi.FirstGraphemeCluster(plain, ansi.GraphemeWidth)
		plain = plain[len(cluster):]
		r := []rune(cluster)[0]
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-./~:@#%+=", r) || width > 1 {
			cells = append(cells, cell{col, width})
			found = found || (x >= col && x < col+width)
		} else {
			if found {
				break
			}
			cells = cells[:0]
		}
		col += width
	}
	if !found {
		return x, x, false
	}
	last := cells[len(cells)-1]
	return cells[0].at, last.at + last.width - 1, true
}

func (m *Model) mouseMotion(msg tea.MouseMotionMsg) tea.Cmd {
	if m.sel == nil && msg.Button == tea.MouseNone {
		return m.pointAt(msg.X, msg.Y)
	}
	if m.sel == nil || m.sel.word || msg.Button != tea.MouseLeft {
		return nil
	}
	m.sel.toX = max(msg.X, 0)
	m.sel.toY = min(max(msg.Y, 0), max(len(m.drawn.screen)-1, 0))
	return nil
}

func (m *Model) mouseRelease(msg tea.MouseReleaseMsg) tea.Cmd {
	s := m.sel
	m.sel = nil
	if s == nil {
		return nil
	}
	if s.fromX == s.toX && s.fromY == s.toY && !s.word {
		m.hover.x, m.hover.y, m.hover.on = msg.X, msg.Y, true
		return tea.Batch(m.clickOn(s.fromX, s.fromY), m.pointSoon())
	}
	text := selectedText(m.drawn.screen, s, m.width)
	if strings.TrimSpace(text) == "" {
		return nil
	}
	m.flash("Copied " + itoa(len([]rune(text))) + " characters")
	return tea.Batch(tea.SetClipboard(text), m.tick())
}

// clickOn is a click without a drag: it opens a link, unfolds an entry, goes back to the end, or puts
// the cursor into the prompt.
func (m *Model) clickOn(x, y int) tea.Cmd {
	if y < len(m.drawn.screen) {
		if url := linkAt(m.drawn.screen[y], x); strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") {
			return m.openBrowser(url)
		}
	}
	if m.pager != nil {
		return nil
	}
	if d, ok := m.clickableDialog(); ok && y >= m.drawn.dialog {
		return tea.Batch(d.click(m, x, y-m.drawn.dialog), m.pointSoon())
	}
	if y < len(m.drawn.entries) {
		switch i := m.drawn.entries[y]; {
		case i == jumpRow:
			m.port.follow, m.unseen = true, 0
		case m.unfolds(i):
			if m.port.follow {
				// What opens grows downwards, from where the person clicked.
				m.port = viewport{entry: m.drawn.first, row: m.drawn.firstRow}
			}
			m.items[i].open = !m.items[i].open
		}
		return nil
	}
	if row := y - m.drawn.prompt; m.dialog == nil && row >= 0 && row < m.drawn.promptRows {
		m.editor.MoveTo(max(m.width-m.drawn.promptCol-1, 4), row+m.drawn.promptTop, max(x-m.drawn.promptCol, 0))
		m.refreshCompletion()
	}
	return nil
}

// linkAt is the address of the hyperlink a row has at a column, or "".
func linkAt(row string, x int) string {
	if !strings.Contains(row, "\x1b]8;") {
		return ""
	}
	url, col := "", 0
	var state byte
	for len(row) > 0 {
		seq, width, n, next := ansi.DecodeSequence(row, state, nil)
		state, row = next, row[n:]
		if body, ok := strings.CutPrefix(seq, "\x1b]8;"); ok {
			_, url, _ = strings.Cut(strings.TrimRight(body, "\x07\x1b\\"), ";")
			continue
		}
		if width > 0 && x >= col && x < col+width {
			return url
		}
		col += width
	}
	return ""
}

// selectedText is the plain text a selection covers: from its start to the end of the first row,
// whole rows between, and up to its end on the last row, as a terminal selects.
func selectedText(lines []string, s *selection, width int) string {
	x0, y0, x1, y1 := s.ordered()
	var rows []string
	for y := max(y0, 0); y <= y1 && y < len(lines); y++ {
		left, right := 0, width
		if y == y0 {
			left = x0
		}
		if y == y1 {
			right = x1 + 1
		}
		rows = append(rows, strings.TrimRight(ansi.Strip(ansi.Cut(lines[y], left, right)), " "))
	}
	return strings.Join(rows, "\n")
}

// highlight draws the selection over the screen's lines.
func (m *Model) highlight(lines []string) []string {
	if m.sel == nil || (m.sel.fromX == m.sel.toX && m.sel.fromY == m.sel.toY && !m.sel.word) {
		return lines
	}
	x0, y0, x1, y1 := m.sel.ordered()
	style := m.theme.Bg(m.theme.Palette.Selection).Foreground(m.theme.Palette.Text)
	if m.theme.Plain || m.theme.Palette.Selection == nil {
		style = m.theme.Style().Reverse(true)
	}
	out := append([]string(nil), lines...)
	for y := max(y0, 0); y <= y1 && y < len(out); y++ {
		left, right := 0, m.width
		if y == y0 {
			left = x0
		}
		if y == y1 {
			right = x1 + 1
		}
		line := padRight(out[y], m.width)
		mid := ansi.Strip(ansi.Cut(line, left, right))
		out[y] = ansi.Cut(line, 0, left) + style.Render(mid) + ansi.Cut(line, right, m.width)
	}
	return out
}
