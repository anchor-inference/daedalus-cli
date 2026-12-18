package tui

import (
	"fmt"
	"io"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// pager is a whole screen to read in, with the keys of less: the Ctrl+O transcript, where every entry
// is shown in full, and any text a dialog had no room for. It is a separate screen rather than an
// expansion in place, so toggling it never moves the live transcript the person was reading.
type pager struct {
	title string
	// text draws the content when it is not the transcript.
	text func(width int) []string

	port   viewport
	query  string
	typing bool
	hits   []place
	hit    int
}

// place is a row of an entry.
type place struct{ entry, row int }

// detailed is the transcript with every entry in full.
type detailed struct {
	blocks []*block
	ctx    renderContext
}

func (s detailed) count() int           { return len(s.blocks) }
func (s detailed) lines(i int) []string { return s.blocks[i].render(s.ctx) }

func (m *Model) openPager() {
	m.pager = &pager{port: viewport{follow: true}}
	if !m.port.follow && !m.focusView && m.port.entry < len(m.items) {
		// Opened from the middle of the conversation, it shows the same place.
		for i, b := range m.blocks {
			if b == m.items[m.port.entry].blocks[0] {
				m.pager.port = viewport{entry: i}
			}
		}
	}
}

func (m *Model) openText(title string, text func(width int) []string) {
	m.pager = &pager{title: title, text: text}
}

func (m *Model) closePager() {
	m.pager = nil
	m.nextAsk()
}

func (p *pager) source(m *Model) source {
	if p.text != nil {
		return entriesOf{p.text(m.width)}
	}
	return detailed{blocks: m.blocks, ctx: m.renderContext(m.width, true)}
}

func (p *pager) height(m *Model) int { return max(m.height-2, 1) }

func (p *pager) view(m *Model) []string {
	t := m.theme
	h := p.height(m)
	s := p.source(m)
	rows, entries := p.port.window(s, h)
	if p.query != "" && !p.typing {
		rows = p.mark(m, rows, entries)
	}
	rows = append([]string(nil), rows...)
	for len(rows) < h {
		rows = append(rows, "")
	}
	sep := " " + t.Glyphs.Separator + " "
	title := firstOf(p.title, "Showing the whole transcript")
	var left string
	switch {
	case p.typing:
		return append(append(rows, m.rule(t.Faint(), "")), "  "+t.Fg(t.Palette.Suggestion).Render("/")+p.query+t.Style().Reverse(true).Render(" "))
	case p.query != "" && len(p.hits) == 0:
		left = "nothing matches " + p.query + sep + "esc to close"
	case p.query != "":
		left = fmt.Sprintf("%d of %d for %s%sn/N for the next", p.hit+1, len(p.hits), p.query, sep)
	case p.text != nil:
		left = title + sep + "esc to go back" + sep + "/ to search"
	default:
		left = title + sep + "ctrl+o to go back" + sep + "/ to search" + sep + "{ } by prompt" + sep + "v in $EDITOR" + sep + "[ to the scrollback"
	}
	right := ""
	if n := s.count(); n > 1 && !p.port.follow {
		right = fmt.Sprintf("%d%% ", p.port.entry*100/n)
	}
	footer := joinEnds("  "+t.Dim().Render(ansi.Truncate(left, max(m.width-8, 8), t.Glyphs.Ellipsis)), t.Faint().Render(right), m.width)
	return append(append(rows, m.rule(t.Faint(), "")), footer)
}

// mark shows where the rows in view hold the query.
func (p *pager) mark(m *Model, rows []string, entries []int) []string {
	t := m.theme
	style := t.Bg(t.Palette.Selection).Foreground(t.Palette.Text)
	if t.Plain || t.Palette.Selection == nil {
		style = t.Style().Reverse(true)
	}
	needle := strings.ToLower(p.query)
	out := make([]string, len(rows))
	for i, row := range rows {
		plain := strings.ToLower(ansi.Strip(row))
		for from := 0; ; {
			at := strings.Index(plain[from:], needle)
			if at < 0 {
				break
			}
			left := ansi.StringWidth(plain[:from+at])
			right := left + ansi.StringWidth(needle)
			row = ansi.Cut(row, 0, left) + style.Render(ansi.Strip(ansi.Cut(row, left, right))) + ansi.Cut(row, right, m.width+1)
			from += at + len(needle)
		}
		out[i] = row
	}
	return out
}

func (p *pager) scroll(m *Model, delta int) { p.port.scroll(p.source(m), p.height(m), delta) }

func (p *pager) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	if p.typing {
		switch msg.String() {
		case "enter":
			p.typing = false
			p.search(m)
		case "esc", "ctrl+c":
			p.typing, p.query = false, ""
		case "backspace":
			if r := []rune(p.query); len(r) > 0 {
				p.query = string(r[:len(r)-1])
			} else {
				p.typing = false
			}
		default:
			if len(msg.Text) > 0 {
				p.query += msg.Text
			}
		}
		return nil
	}
	h := p.height(m)
	switch strokeOf(msg) {
	case "/":
		p.typing, p.query, p.hits = true, "", nil
		return nil
	case "n":
		p.jump(m, 1)
		return nil
	case "N":
		p.jump(m, -1)
		return nil
	case "{":
		p.prompt(m, -1)
		return nil
	case "}":
		p.prompt(m, 1)
		return nil
	case "v":
		return m.openTextInEditor(p.plain(m), func(_ string, err error) tea.Msg {
			if err != nil {
				return resultMsg{op: "editor", err: err}
			}
			return nil
		})
	case "[":
		return tea.Exec(&printer{text: strings.Join(p.all(m), "\n") + "\n"}, func(err error) tea.Msg {
			if err != nil {
				return resultMsg{op: "scrollback", err: err}
			}
			return nil
		})
	}
	action, taken := m.action(msg, "Transcript")
	if taken {
		return nil
	}
	switch action {
	case "transcript:exit":
		if p.query != "" && msg.String() == "esc" {
			p.query, p.hits = "", nil
			return nil
		}
		m.closePager()
	case "scroll:lineUp":
		p.scroll(m, -1)
	case "scroll:lineDown":
		p.scroll(m, 1)
	case "scroll:halfPageUp":
		p.scroll(m, -h/2)
	case "scroll:halfPageDown":
		p.scroll(m, h/2)
	case "scroll:fullPageUp":
		p.scroll(m, -(h - 1))
	case "scroll:fullPageDown":
		p.scroll(m, h-1)
	case "scroll:top":
		p.port.top()
	case "scroll:bottom":
		p.port.follow = true
	}
	return nil
}

func (p *pager) search(m *Model) {
	p.hits, p.hit = nil, 0
	if p.query == "" {
		return
	}
	needle := strings.ToLower(p.query)
	s := p.source(m)
	for i := range s.count() {
		if d, ok := s.(detailed); ok && !d.blocks[i].mentions(needle) {
			// Drawing every entry of a long conversation to search it would stop the screen for seconds.
			continue
		}
		for row, line := range rowsOf(s, i) {
			if strings.Contains(strings.ToLower(ansi.Strip(line)), needle) {
				p.hits = append(p.hits, place{i, row})
			}
		}
	}
	if len(p.hits) > 0 {
		// Start from the last match: the transcript is read from the bottom, where the person was.
		p.hit = len(p.hits) - 1
		p.port.show(s, p.height(m), p.hits[p.hit].entry, p.hits[p.hit].row)
	}
}

// mentions says whether the text of a block may hold needle, which is lower case.
func (b *block) mentions(needle string) bool {
	has := func(s string) bool { return strings.Contains(strings.ToLower(s), needle) }
	if has(b.text) || has(b.origin) || has(b.model) || (b.stream != nil && has(b.stream.Text())) || b.paint != nil || b.kind == blockWelcome {
		return true
	}
	// A call is drawn as more than its text (a title, a diff), so it is always drawn to be searched.
	return b.tool != nil
}

func (p *pager) jump(m *Model, delta int) {
	if len(p.hits) == 0 {
		return
	}
	p.hit = (p.hit + delta + len(p.hits)) % len(p.hits)
	p.port.show(p.source(m), p.height(m), p.hits[p.hit].entry, p.hits[p.hit].row)
}

// prompt goes to the next or the previous message of the person.
func (p *pager) prompt(m *Model, delta int) {
	if p.text != nil {
		return
	}
	at := p.port.entry
	if p.port.follow {
		at = len(m.blocks)
	}
	for i := at + delta; i >= 0 && i < len(m.blocks); i += delta {
		if m.blocks[i].kind == blockUser {
			p.port.follow, p.port.entry, p.port.row = false, i, min(i, 1)
			return
		}
	}
	if delta > 0 {
		p.port.follow = true
	}
}

func (p *pager) all(m *Model) []string {
	var out []string
	s := p.source(m)
	for i := range s.count() {
		out = append(out, rowsOf(s, i)...)
	}
	return out
}

func (p *pager) plain(m *Model) string {
	if p.text == nil {
		return m.markdown()
	}
	return ansi.Strip(strings.Join(p.all(m), "\n")) + "\n"
}

func (p *pager) wheel(m *Model, msg tea.MouseWheelMsg) tea.Cmd {
	if msg.Button == tea.MouseWheelUp {
		p.scroll(m, -3)
	} else if msg.Button == tea.MouseWheelDown {
		p.scroll(m, 3)
	}
	return nil
}

// printer writes text to the terminal's own screen while the interface steps aside, so it stays in
// the scrollback, where the terminal's search and selection work on it.
type printer struct {
	text string
	out  io.Writer
}

func (p *printer) Run() error {
	_, err := io.WriteString(p.out, p.text)
	return err
}
func (p *printer) SetStdin(io.Reader)    {}
func (p *printer) SetStdout(w io.Writer) { p.out = w }
func (p *printer) SetStderr(io.Writer)   {}
