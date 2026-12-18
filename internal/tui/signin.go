package tui

import (
	"context"
	"errors"
	"io"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

// AwaitSignIn waits for the browser before there is a session, in place as Choose does, and takes the
// address it ended at when that ran on another machine.
func AwaitSignIn(ctx context.Context, in io.Reader, out io.Writer, attempt SignInAttempt) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	plain, ascii := theme.Environment()
	m := &awaiter{attempt: attempt, theme: theme.New(theme.Options{Dark: true, Plain: plain, ASCII: ascii}), width: 80}
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out))
	go func() { p.Send(signInDone{attempt, attempt.Wait(ctx)}) }()
	if _, err := p.Run(); err != nil || m.left {
		return ErrNotChosen
	}
	return m.err
}

type awaiter struct {
	attempt SignInAttempt
	theme   *theme.Theme
	typed   string
	refused string
	err     error
	// taken is true once a pasted address was accepted, and is being exchanged.
	taken bool
	// ended is true when the attempt is over, left when the person did not wait for it.
	ended, left bool
	width       int
}

func (m *awaiter) Init() tea.Cmd { return nil }

func (m *awaiter) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
	case signInDone:
		m.err, m.ended = msg.err, true
		return m, tea.Quit
	case tea.PasteMsg:
		m.typed += strings.TrimSpace(msg.Content)
	case tea.KeyPressMsg:
		switch key := msg.String(); {
		case key == "esc", key == "ctrl+c", key == "ctrl+d":
			m.left = true
			return m, tea.Quit
		case key == "ctrl+u", key == "backspace":
			m.typed = ""
		case key == "enter" && m.typed != "":
			m.refused = ""
			if err := m.attempt.Paste(m.typed); err != nil {
				m.refused = err.Error()
			} else {
				m.taken = true
			}
			m.typed = ""
		case msg.Text != "" && msg.Mod&^tea.ModShift == 0:
			m.typed += msg.Text
		}
	}
	return m, nil
}

func (m *awaiter) View() tea.View {
	if m.ended || m.left {
		return tea.NewView("")
	}
	t := m.theme
	field := t.Style().Reverse(true).Render(" ") + t.Faint().Render("paste the address here")
	if m.typed != "" {
		field = "an address, not shown" + t.Style().Reverse(true).Render(" ")
	}
	lines := []string{"", "Waiting for the browser" + t.Glyphs.Ellipsis, ""}
	lines = append(lines, wrapPlain("If it ends at a page that does not load, copy the address of that page, paste it here and press enter.", max(m.width-4, 20))...)
	lines = append(lines, "", t.Glyphs.Pointer+" "+field)
	if m.refused != "" {
		lines = append(lines, "", t.Fg(t.Palette.Error).Render(m.refused))
	}
	if m.taken {
		lines = []string{"", "Signing you in" + t.Glyphs.Ellipsis}
	}
	lines = append(lines, "", t.Faint().Render("esc to leave"))
	for i, line := range lines {
		lines[i] = "  " + ansi.Truncate(line, max(m.width-3, 10), t.Glyphs.Ellipsis)
	}
	return tea.NewView(strings.Join(lines, "\n") + "\n")
}

// OpenPage opens an address in the browser of this machine. Through SSH it is the wrong machine, and
// nothing is opened.
func OpenPage(ctx context.Context, url string) error {
	if overSSH() {
		return errors.New("this is a session over SSH")
	}
	return runBrowser(ctx, url)
}
