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
	// Back is true where Esc goes back to the question before.
	Back    bool
	Version string
	// Dir is the folder of the settings, where the person's theme is.
	Dir string
}

// ErrNotChosen is a question left with Esc or Ctrl+C.
var ErrNotChosen = errors.New("nothing was chosen")

// ErrBack is a question with Back that was left with Esc.
var ErrBack = errors.New("back to the question before")

// Choose asks a question in place, without taking the screen: arrows, a number or Enter answer it. More
// than nine rows are searched by typing. It leaves one line of what was chosen behind.
func Choose(ctx context.Context, in io.Reader, out io.Writer, q StartQuestion) (int, error) {
	m := askerFor(q)
	if err := m.ask(ctx, m, in, out); err != nil {
		return 0, err
	}
	return m.chosen, nil
}

func askerFor(q StartQuestion) *chooser {
	m := &chooser{q: q, dark: true, chosen: -1, width: 80, height: 24}
	if q.Dir != "" {
		m.name = (&FileStore{Dir: q.Dir}).LoadPrefs().Theme
		m.custom = theme.LoadCustom(filepath.Join(q.Dir, "themes"))
	}
	m.dress()
	return m
}

// ask runs the question, drawn by a model that has this one in it, until it is answered or left.
func (m *chooser) ask(ctx context.Context, model tea.Model, in io.Reader, out io.Writer) error {
	p := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out))
	if _, err := p.Run(); err != nil {
		if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, tea.ErrInterrupted) || ctx.Err() != nil {
			return ErrNotChosen
		}
		return err
	}
	switch {
	case m.back:
		return ErrBack
	case m.chosen < 0:
		return ErrNotChosen
	}
	return nil
}

type chooser struct {
	q StartQuestion
	// filter narrows the rows; cursor counts those that are left.
	filter        string
	theme         *theme.Theme
	name          string
	custom        map[string]theme.Custom
	dark          bool
	cursor        int
	chosen        int
	left, back    bool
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
		rows := m.rows()
		key := msg.String()
		if m.searches() {
			if msg.Text != "" && msg.Mod&^tea.ModShift == 0 {
				m.filter, m.cursor = m.filter+msg.Text, 0
				return m, nil
			}
		} else {
			switch key {
			case "k":
				key = "up"
			case "j":
				key = "down"
			case "q":
				key = "ctrl+c"
			}
		}
		switch key {
		case "up", "ctrl+p":
			m.cursor = step(m.cursor, -1, len(rows))
		case "down", "ctrl+n":
			m.cursor = step(m.cursor, 1, len(rows))
		case "pgup":
			m.cursor = step(m.cursor, -10, len(rows))
		case "pgdown":
			m.cursor = step(m.cursor, 10, len(rows))
		case "home":
			m.cursor = 0
		case "end":
			m.cursor = max(len(rows)-1, 0)
		case "backspace":
			r := []rune(m.filter)
			m.filter, m.cursor = string(r[:max(len(r)-1, 0)]), 0
		case "ctrl+u":
			m.filter, m.cursor = "", 0
		case "enter":
			if len(rows) > 0 {
				m.chosen = rows[m.cursor]
				return m, tea.Quit
			}
		case "esc":
			m.left, m.back = true, m.q.Back
			return m, tea.Quit
		case "ctrl+c", "ctrl+d":
			m.left = true
			return m, tea.Quit
		default:
			if len(key) == 1 && key[0] >= '1' && int(key[0]-'0') <= len(rows) {
				m.chosen = int(key[0] - '1')
				return m, tea.Quit
			}
		}
	case tea.PasteMsg:
		if m.searches() {
			m.filter, m.cursor = m.filter+printableLine(msg.Content), 0
		}
	}
	return m, nil
}

// searches reports whether there are too many rows to choose by a digit.
func (m *chooser) searches() bool { return len(m.q.Choices) > 9 }

// rows are the numbers of the choices that match the search.
func (m *chooser) rows() []int {
	var out []int
	for i, c := range m.q.Choices {
		if c.Matches(m.filter) {
			out = append(out, i)
		}
	}
	return out
}

// Matches reports whether all words of a search are in a row.
func (c Choice) Matches(search string) bool {
	text := strings.ToLower(c.Label + " " + c.Note)
	for _, word := range strings.Fields(strings.ToLower(search)) {
		if !strings.Contains(text, word) {
			return false
		}
	}
	return true
}

// answered is the line that stays of a question.
func (m *chooser) answered(answer string) tea.View {
	t := m.theme
	return tea.NewView(t.Fg(t.Palette.Success).Render(t.Glyphs.Check) + " " + t.Dim().Render(m.q.Title) + " " + t.Fg(t.Palette.Code).Render(answer) + "\n")
}

// top is what stands above the rows: what is asked and what there is to know about it.
func (m *chooser) top(width int) []string {
	t := m.theme
	room := width - 8
	body := []string{"", "   " + t.Fg(t.Palette.Suggestion).Bold(true).Render(ansi.Truncate(m.q.Title, room, t.Glyphs.Ellipsis))}
	for _, text := range m.q.Body {
		for _, line := range wrapPlain(printableLine(text), room) {
			body = append(body, "   "+t.Dim().Render(line))
		}
	}
	return append(body, "")
}

// framed puts the rows into the card with the program's name, over a line of keys.
func (m *chooser) framed(body []string, width int, hint string) tea.View {
	t := m.theme
	title := t.Bold().Render("Daedalus")
	if v := m.q.Version; v != "" {
		if v[0] >= '0' && v[0] <= '9' {
			v = "v" + v
		}
		title += " " + t.Dim().Render(v)
	}
	lines := append(card(t, title, body, width), "  "+t.Faint().Render(hint))
	return tea.NewView("\n" + strings.Join(lines, "\n") + "\n")
}

func (m *chooser) View() tea.View {
	t := m.theme
	g := t.Glyphs
	if m.chosen >= 0 {
		return m.answered(m.q.Choices[m.chosen].Label)
	}
	if m.left {
		return tea.NewView("")
	}
	width := max(min(m.width, cardWidth), 24)
	room := width - 8
	row := func(s string) string { return "   " + s }
	body := m.top(width)
	if m.searches() {
		field := t.Fg(t.Palette.Text).Render(m.filter) + t.Style().Reverse(true).Render(" ")
		if m.filter == "" {
			field += t.Faint().Render("type to search")
		}
		body = append(body, row(t.Dim().Render(g.Prompt+" ")+field), "")
	}
	rows := m.rows()
	if len(rows) == 0 {
		body = append(body, row(t.Dim().Render("Nothing matches")))
	}
	// What the frame, the hint and the text above leave of the window.
	shown := max(min(m.height-len(body)-6, len(rows)), 3)
	first := min(max(m.cursor-shown/2, 0), max(len(rows)-shown, 0))
	widest := 0
	for _, i := range rows {
		widest = max(widest, ansi.StringWidth(m.q.Choices[i].Label))
	}
	// A long name must not push the notes of all others out of sight.
	widest = min(widest, room*3/5)
	for i := first; i < min(first+shown, len(rows)); i++ {
		c := m.q.Choices[rows[i]]
		number := ""
		if !m.searches() {
			number = itoa(i+1) + ". "
		}
		label, lead, style := c.Label, "  ", t.Fg(t.Palette.Text)
		if i == m.cursor {
			lead, style = g.Pointer+" ", t.Fg(t.Palette.Suggestion).Bold(true)
		}
		line := style.Render(lead) + t.Dim().Render(number) + style.Render(label)
		if c.Note != "" {
			line += strings.Repeat(" ", max(widest-ansi.StringWidth(label), 0)+2) + t.Faint().Render(c.Note)
		}
		body = append(body, " "+ansi.Truncate(line, width-5, g.Ellipsis))
	}
	body = append(body, "")
	hint := "↑↓ to move " + g.Separator + " enter to choose " + g.Separator + " esc to leave"
	if m.q.Back {
		hint = strings.Replace(hint, "to leave", "to go back", 1)
	}
	if len(rows) > shown {
		hint = itoa(m.cursor+1) + " of " + itoa(len(rows)) + " " + g.Separator + " " + hint
	}
	return m.framed(body, width, hint)
}
