package tui

import (
	"context"
	"io"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Checklist asks in place which of the question's rows are wanted: space or a number switches one,
// enter takes them as they are. on says which are marked at first.
func Checklist(ctx context.Context, in io.Reader, out io.Writer, q StartQuestion, on []bool) ([]bool, error) {
	m := &checker{chooser: askerFor(q), on: slices.Clone(on)}
	if err := m.ask(ctx, m, in, out); err != nil {
		return nil, err
	}
	return m.on, nil
}

type checker struct {
	*chooser
	on []bool
}

func (m *checker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		rows := len(m.q.Choices)
		switch k := key.String(); k {
		case "space", "x":
			m.on[m.cursor] = !m.on[m.cursor]
			return m, nil
		case "up", "k", "ctrl+p":
			m.cursor = step(m.cursor, -1, rows)
			return m, nil
		case "down", "j", "ctrl+n":
			m.cursor = step(m.cursor, 1, rows)
			return m, nil
		case "enter":
			m.chosen = 0
			return m, tea.Quit
		case "esc", "q", "ctrl+c", "ctrl+d":
			// As in every question.
		default:
			if len(k) == 1 && k[0] >= '1' && int(k[0]-'0') <= rows {
				m.cursor = int(k[0] - '1')
				m.on[m.cursor] = !m.on[m.cursor]
			}
			return m, nil
		}
		if key.String() == "q" {
			m.left = true
			return m, tea.Quit
		}
	}
	_, cmd := m.chooser.Update(msg)
	return m, cmd
}

func (m *checker) View() tea.View {
	t := m.theme
	g := t.Glyphs
	if m.chosen >= 0 {
		var names []string
		for i, c := range m.q.Choices {
			if m.on[i] {
				names = append(names, c.Label)
			}
		}
		return m.answered(firstOf(strings.Join(names, ", "), "nothing"))
	}
	if m.left {
		return tea.NewView("")
	}
	width := max(min(m.width, cardWidth), 24)
	body := m.top(width)
	shown := max(min(m.height-len(body)-6, len(m.q.Choices)), 3)
	first := min(max(m.cursor-shown/2, 0), max(len(m.q.Choices)-shown, 0))
	widest := 0
	for _, c := range m.q.Choices {
		widest = max(widest, ansi.StringWidth(c.Label))
	}
	for i := first; i < min(first+shown, len(m.q.Choices)); i++ {
		c := m.q.Choices[i]
		lead, style := "  ", t.Fg(t.Palette.Text)
		if i == m.cursor {
			lead, style = g.Pointer+" ", t.Fg(t.Palette.Suggestion).Bold(true)
		}
		box := t.Dim().Render(g.Box)
		if m.on[i] {
			box = t.Fg(t.Palette.Success).Render(g.BoxChecked)
		}
		line := style.Render(lead) + box + " " + style.Render(padRight(c.Label, widest))
		if c.Note != "" {
			line += "  " + t.Faint().Render(c.Note)
		}
		body = append(body, " "+ansi.Truncate(line, width-5, g.Ellipsis))
	}
	hint := "space to switch " + g.Separator + " enter when it is as you like it " + g.Separator + " esc to " + map[bool]string{true: "go back", false: "leave"}[m.q.Back]
	return m.framed(append(body, ""), width, hint)
}
