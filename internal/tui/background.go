package tui

import (
	"context"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// BackgroundPage names a list of /services.
type BackgroundPage string

const (
	ProgramPage  BackgroundPage = "Programs"
	SchedulePage BackgroundPage = "Schedules"
	logPage      BackgroundPage = "Log"
)

// BackgroundRow is one program that keeps running, or one schedule.
type BackgroundRow struct {
	Name string
	// State is how it stands, About a few words on it, Under the command or the prompt.
	State, About, Under string
	// On is one that runs or will run, Bad one that failed.
	On, Bad bool
}

// BackgroundAction is something to do with a row.
type BackgroundAction string

const (
	BackgroundStop    BackgroundAction = "stop"
	BackgroundRestart BackgroundAction = "restart"
	// BackgroundRun runs a schedule now, BackgroundSwitch switches it off or on again.
	BackgroundRun    BackgroundAction = "run"
	BackgroundSwitch BackgroundAction = "switch"
	BackgroundRemove BackgroundAction = "remove"
)

// Background is what goes on outside the conversation, in the background service, and the loop inside
// it. It is no part of Backend: the service is the same whatever conversation is shown.
type Background interface {
	Rows(ctx context.Context, page BackgroundPage) ([]BackgroundRow, error)
	// Detail is the output of a program, or the runs of a schedule.
	Detail(ctx context.Context, page BackgroundPage, name string) (string, error)
	Act(ctx context.Context, page BackgroundPage, action BackgroundAction, row BackgroundRow) error
	// Log is the state of the service and the end of its log.
	Log(ctx context.Context) (string, error)
	// Schedule makes a schedule of what was typed after /schedule. When it does not begin with a time,
	// prompt is what asks the agent to make it.
	Schedule(ctx context.Context, text string) (answer, prompt string, err error)
	// Loop begins a loop, ends it with "stop", and says how it stands without a text.
	Loop(text string) (string, error)
}

// openBackground is the screen of /services, at one of its pages.
func (m *Model) openBackground(at BackgroundPage) tea.Cmd {
	from := m.options.Background
	d := &tabbed{title: "Background", names: []string{string(ProgramPage), string(SchedulePage), string(logPage)}}
	var loads []tea.Cmd
	for _, page := range []BackgroundPage{ProgramPage, SchedulePage} {
		list, load := m.backgroundList(from, page)
		d.pages, loads = append(d.pages, list), append(loads, load)
	}
	log := &panel{loading: true}
	log.loaded = showText
	d.pages = append(d.pages, log)
	loads = append(loads, m.load(string(logPage), func(ctx context.Context) (any, error) { return from.Log(ctx) }))
	for i, name := range d.names {
		if name == string(at) {
			d.active = i
		}
	}
	m.dialog = d
	return tea.Batch(loads...)
}

// showText fills a panel with a text and goes to its end, where a log says what happened last.
func showText(m *Model, p *panel, data any) {
	text, _ := data.(string)
	lines := printableLines(text)
	p.lines = func(m *Model) []string {
		t := m.theme
		rows := make([]string, 0, len(lines))
		for _, line := range lines {
			for _, part := range wrapPlain(line, max(m.width-4, 10)) {
				rows = append(rows, t.Fg(t.Palette.Text).Render(part))
			}
		}
		return rows
	}
	p.top = 1 << 30
}

func (m *Model) backgroundList(from Background, page BackgroundPage) (*picker, tea.Cmd) {
	sep := " " + m.theme.Glyphs.Separator + " "
	reload := m.load(string(page), func(ctx context.Context) (any, error) { return from.Rows(ctx, page) })
	p := &picker{loading: true}
	if page == ProgramPage {
		p.empty = "No program is kept running. Ask for one: \"start the development server and keep it running\"."
		p.footer = "enter for the output" + sep + "r to restart" + sep + "x to stop" + sep + "esc to close"
	} else {
		p.empty = "Nothing is scheduled. Write what and when: /schedule weekdays 09:00 run the tests"
		p.footer = "enter for its runs" + sep + "r to run" + sep + "space to switch" + sep + "x to cancel" + sep + "esc to close"
	}
	// sure is the row whose removal was asked for once: what is removed does not come back.
	sure := ""
	p.loaded = func(m *Model, p *picker, data any) {
		rows, _ := data.([]BackgroundRow)
		sure = ""
		p.items = nil
		for _, r := range rows {
			state := r.State
			if r.Bad {
				state = m.theme.Glyphs.Cross + " " + state
			}
			p.items = append(p.items, pickItem{label: r.Name, detail: r.About, second: ansi.Truncate(oneLine(r.Under), 200, m.theme.Glyphs.Ellipsis), right: state, value: r})
		}
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		row := item.value.(BackgroundRow)
		out := &panel{title: row.Name, back: m.dialog, loading: true, loaded: showText}
		m.dialog = out
		return m.load("detail", func(ctx context.Context) (any, error) { return from.Detail(ctx, page, row.Name) })
	}
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if item == nil {
			return nil, false
		}
		row := item.value.(BackgroundRow)
		var action BackgroundAction
		switch key := msg.String(); {
		case key == "r" && page == ProgramPage:
			action = BackgroundRestart
		case key == "r":
			action = BackgroundRun
		case key == "space" && page == SchedulePage:
			action = BackgroundSwitch
		case key == "x" && page == ProgramPage && row.On:
			action = BackgroundStop
		case key == "x" && sure != row.Name:
			sure = row.Name
			item.right = "x again removes it"
			return nil, true
		case key == "x":
			action = BackgroundRemove
		default:
			return nil, false
		}
		item.right = m.theme.Glyphs.Ellipsis
		return func() tea.Msg {
			if err := from.Act(m.ctx, page, action, row); err != nil {
				return dialogMsg{kind: string(page), err: err}
			}
			return reload()
		}, true
	}
	return p, reload
}

// schedule is /schedule with a text.
func (m *Model) schedule(line, text string) tea.Cmd {
	from := m.options.Background
	return func() tea.Msg {
		answer, prompt, err := from.Schedule(m.ctx, text)
		if prompt != "" {
			return agentMsg{line: line, prompt: prompt}
		}
		return sideMsg{line: line, text: answer, err: err}
	}
}

// agentMsg is a command the agent has to see to.
type agentMsg struct{ line, prompt string }

func (m *Model) askAgent(msg agentMsg) tea.Cmd {
	return m.send(Prompt{Text: msg.prompt, Display: msg.line}, msg.line)
}

func (m *Model) loop(line, text string) tea.Cmd {
	answer, err := m.options.Background.Loop(text)
	return m.sideDone(sideMsg{line: line, text: answer, err: err})
}
