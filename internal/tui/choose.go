package tui

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

// Choice is a row of a StartQuestion.
type Choice struct {
	Label string
	// Note stands dimmed beside the label.
	Note string
}

// StartQuestion is asked before there is a session: whose folder this is, who provides the model.
type StartQuestion struct {
	Title   string
	Body    []string
	Choices []Choice
	Version string
	// Dir is the folder of the settings, where the person's theme is.
	Dir string
}

// ErrNotChosen is a question left with Esc or Ctrl+C.
var ErrNotChosen = errors.New("nothing was chosen")

// Choose asks a question in place, without taking the screen: arrows, a number or Enter answer it. It
// leaves one line of what was chosen behind.
func Choose(ctx context.Context, in io.Reader, out io.Writer, q StartQuestion) (int, error) {
	m := &chooser{q: q, dark: true, chosen: -1, width: 80, height: 24}
	if q.Dir != "" {
		m.name = (&FileStore{Dir: q.Dir}).LoadPrefs().Theme
		m.custom = theme.LoadCustom(filepath.Join(q.Dir, "themes"))
	}
	m.dress()
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out))
	if _, err := p.Run(); err != nil {
		if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, tea.ErrInterrupted) || ctx.Err() != nil {
			return 0, ErrNotChosen
		}
		return 0, err
	}
	if m.chosen < 0 {
		return 0, ErrNotChosen
	}
	return m.chosen, nil
}

type chooser struct {
	q             StartQuestion
	theme         *theme.Theme
	name          string
	custom        map[string]theme.Custom
	dark          bool
	cursor        int
	chosen        int
	left          bool
	width, height int
}

func (m *chooser) dress() {
	plain, ascii := theme.Environment()
	m.theme = theme.New(theme.Options{Name: m.name, Dark: m.dark, Plain: plain, ASCII: ascii, Custom: m.custom})
}

func (m *chooser) Init() tea.Cmd { return tea.RequestBackgroundColor }

func (m *chooser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		m.dress()
	case tea.KeyPressMsg:
		switch key := msg.String(); key {
		case "up", "k", "ctrl+p":
			m.cursor = step(m.cursor, -1, len(m.q.Choices))
		case "down", "j", "ctrl+n":
			m.cursor = step(m.cursor, 1, len(m.q.Choices))
		case "pgup", "home":
			m.cursor = 0
		case "pgdown", "end":
			m.cursor = len(m.q.Choices) - 1
		case "enter":
			m.chosen = m.cursor
			return m, tea.Quit
		case "esc", "ctrl+c", "ctrl+d", "q":
			m.left = true
			return m, tea.Quit
		default:
			// With more than nine rows a digit could be the first of two, and only moves there.
			if len(key) == 1 && key[0] >= '1' && key[0] <= '9' && int(key[0]-'0') <= len(m.q.Choices) {
				m.cursor = int(key[0] - '1')
				if len(m.q.Choices) <= 9 {
					m.chosen = m.cursor
					return m, tea.Quit
				}
			}
		}
	}
	return m, nil
}

func (m *chooser) View() tea.View {
	t := m.theme
	g := t.Glyphs
	title := t.Bold().Render("Daedalus")
	if v := m.q.Version; v != "" {
		if v[0] >= '0' && v[0] <= '9' {
			v = "v" + v
		}
		title += " " + t.Dim().Render(v)
	}
	if m.chosen >= 0 {
		return tea.NewView(t.Fg(t.Palette.Success).Render(g.Check) + " " + t.Dim().Render(m.q.Title) + " " + t.Fg(t.Palette.Code).Render(m.q.Choices[m.chosen].Label) + "\n")
	}
	if m.left {
		return tea.NewView("")
	}
	width := max(min(m.width, cardWidth), 24)
	room := width - 8
	row := func(s string) string { return "   " + s }
	body := []string{"", row(t.Fg(t.Palette.Suggestion).Bold(true).Render(ansi.Truncate(m.q.Title, room, g.Ellipsis)))}
	for _, text := range m.q.Body {
		for _, line := range wrapPlain(printableLine(text), room) {
			body = append(body, row(t.Dim().Render(line)))
		}
	}
	body = append(body, "")
	// What the frame, the hint and the text above leave of the window.
	shown := max(min(m.height-len(body)-6, len(m.q.Choices)), 3)
	first := min(max(m.cursor-shown/2, 0), max(len(m.q.Choices)-shown, 0))
	widest := 0
	for _, c := range m.q.Choices {
		widest = max(widest, ansi.StringWidth(c.Label))
	}
	for i := first; i < min(first+shown, len(m.q.Choices)); i++ {
		c := m.q.Choices[i]
		number := padLeft(itoa(i+1), len(itoa(len(m.q.Choices)))) + ". "
		label, lead, style := c.Label, "  ", t.Fg(t.Palette.Text)
		if i == m.cursor {
			lead, style = g.Pointer+" ", t.Fg(t.Palette.Suggestion).Bold(true)
		}
		line := style.Render(lead) + t.Dim().Render(number) + style.Render(label)
		if c.Note != "" {
			line += strings.Repeat(" ", widest-ansi.StringWidth(label)+2) + t.Faint().Render(c.Note)
		}
		body = append(body, " "+ansi.Truncate(line, width-5, g.Ellipsis))
	}
	body = append(body, "")
	hint := "↑↓ to move " + g.Separator + " enter to choose " + g.Separator + " esc to leave"
	lines := append(card(t, title, body, width), "  "+t.Faint().Render(hint))
	return tea.NewView("\n" + strings.Join(lines, "\n") + "\n")
}

func padLeft(s string, n int) string { return strings.Repeat(" ", max(n-len(s), 0)) + s }
