package tui

import (
	"context"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// MemoryKeeper answers /memory: what the agent knows from earlier conversations.
type MemoryKeeper interface {
	Memory(ctx context.Context) (Memory, error)
	// FactEdited is told after the person changed the file of a fact, so that the agent hears of it.
	FactEdited(ctx context.Context, f Fact) error
	ForgetFact(ctx context.Context, f Fact) error
	// RestoreFact brings back what was forgotten last and returns its name.
	RestoreFact(ctx context.Context) (string, error)
	// SwitchMemory turns it on or off: for good, or for the conversation that is open.
	SwitchMemory(ctx context.Context, on, always bool) error
}

// Memory is all of it.
type Memory struct {
	Facts []Fact
	// On says that it is used at all, OnHere that this conversation uses it.
	On, OnHere bool
	// Own and Project are the folders the facts lie in.
	Own, Project string
	// Forgotten is the fact RestoreFact would bring back, empty when there is none.
	Forgotten string
}

// Fact is one thing remembered.
type Fact struct {
	Name, Description, Kind, Text string
	// Project is true for one of this project, false for one that counts everywhere.
	Project bool
	Updated string
	// From is the title of the conversation it was written in, empty when that is gone.
	From string
	Path string
}

// memoryData is what the screen is made of.
type memoryData struct {
	memory Memory
	files  []MemoryFile
}

// openMemory shows everything a conversation begins with knowing: the facts the agent keeps by itself,
// and the files of instructions a person writes. They were two things to look for in two places.
func (m *Model) openMemory() tea.Cmd {
	lister, ok := m.backend.(MemoryLister)
	if !ok {
		return nil
	}
	keeper, _ := m.backend.(MemoryKeeper)
	sep := " " + m.theme.Glyphs.Separator + " "
	reload := m.load("memory", func(ctx context.Context) (any, error) {
		files, err := lister.MemoryFiles(ctx)
		if err != nil || keeper == nil {
			return memoryData{files: files}, err
		}
		known, err := keeper.Memory(ctx)
		return memoryData{known, files}, err
	})
	// again does something about the facts and shows the list as it is then.
	again := func(m *Model, said string, fn func(ctx context.Context) error) tea.Cmd {
		return func() tea.Msg {
			if err := fn(m.ctx); err != nil {
				return dialogMsg{kind: "memory", err: err}
			}
			return thenMsg(func(m *Model) tea.Cmd {
				if said != "" {
					m.flash(said)
				}
				return tea.Batch(reload, m.tick())
			})
		}
	}

	files := &picker{title: "Memory", loading: true, subtitle: "You write these files, and they are in the prompt of every turn.", empty: "None yet. /init writes an AGENTS.md for this project.", footer: "enter to edit" + sep + "esc to close"}
	files.loaded = func(m *Model, p *picker, data any) {
		p.items = nil
		for _, f := range data.(memoryData).files {
			p.items = append(p.items, pickItem{label: shortPath(f.Path), detail: f.Scope, right: formatTokens(f.Tokens) + " tokens", value: f.Path})
		}
	}
	files.choose = func(m *Model, item pickItem) tea.Cmd {
		path := item.value.(string)
		m.closeDialog()
		return m.openInEditor(path, func(_ string, err error) tea.Msg {
			return sideMsg{line: "/memory", text: "Edited " + shortPath(path) + "; it is read again at the next message", err: err}
		})
	}
	if keeper == nil {
		m.dialog = files
		return reload
	}

	facts := func(project bool, about, empty string) *picker {
		p := &picker{loading: true, filterable: true, subtitle: about, empty: empty}
		forgotten := ""
		p.loaded = func(m *Model, p *picker, data any) {
			known := data.(memoryData).memory
			p.items, forgotten = nil, known.Forgotten
			p.subtitle = about
			switch {
			case !known.On:
				p.subtitle = "Memory is switched off: the agent does not see these."
			case !known.OnHere:
				p.subtitle = "Memory is switched off for this conversation: the agent does not see these."
			}
			for _, f := range known.Facts {
				if f.Project == project {
					p.items = append(p.items, pickItem{label: f.Name, detail: f.Description, right: f.Updated, value: f, find: f.Text})
				}
			}
			p.footer = "esc to close"
			if forgotten != "" {
				p.footer = "ctrl+z to bring back " + forgotten + sep + p.footer
			}
			if len(p.items) > 0 {
				p.footer = "enter to edit" + sep + "ctrl+d to forget" + sep + p.footer
			}
		}
		p.below = func(m *Model, item *pickItem) []string { return m.aboutFact(item.value.(Fact)) }
		p.choose = func(m *Model, item pickItem) tea.Cmd {
			f := item.value.(Fact)
			return m.openInEditor(f.Path, func(_ string, err error) tea.Msg {
				if err != nil && !os.IsNotExist(err) {
					return dialogMsg{kind: "memory", err: err}
				}
				return again(m, "", func(ctx context.Context) error { return keeper.FactEdited(ctx, f) })()
			})
		}
		p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
			switch msg.String() {
			case "ctrl+d", "delete":
				if item == nil {
					return nil, true
				}
				f := item.value.(Fact)
				return again(m, "Forgot "+f.Name+" "+m.theme.Glyphs.Separator+" ctrl+z brings it back", func(ctx context.Context) error { return keeper.ForgetFact(ctx, f) }), true
			case "ctrl+z":
				if forgotten == "" {
					return nil, true
				}
				return again(m, "Brought back "+forgotten, func(ctx context.Context) error {
					_, err := keeper.RestoreFact(ctx)
					return err
				}), true
			}
			return nil, false
		}
		return p
	}

	switches := &picker{loading: true, footer: "enter to switch" + sep + "esc to close"}
	switches.loaded = func(m *Model, p *picker, data any) {
		known := data.(memoryData).memory
		word := map[bool]string{true: "on", false: "off"}
		p.items = []pickItem{
			{label: "Use memory", right: word[known.On], value: known, second: "Off, the agent reads and keeps nothing, in any conversation. The facts stay where they are."},
			{label: "In this conversation", right: word[known.On && known.OnHere], value: known, second: "Off, this conversation begins as if nothing were known, also when you take it up again."},
		}
	}
	switches.choose = func(m *Model, item pickItem) tea.Cmd {
		known, always := item.value.(Memory), switches.cursor == 0
		return again(m, "", func(ctx context.Context) error {
			if always {
				return keeper.SwitchMemory(ctx, !known.On, true)
			}
			if !known.On {
				// It cannot be on here while it is off everywhere.
				if err := keeper.SwitchMemory(ctx, true, true); err != nil {
					return err
				}
				return keeper.SwitchMemory(ctx, true, false)
			}
			return keeper.SwitchMemory(ctx, !known.OnHere, false)
		})
	}
	switches.below = func(m *Model, item *pickItem) []string {
		known := item.value.(Memory)
		out := append([]string{""}, m.fact("About you", shortPath(known.Own), 14)...)
		return append(out, m.fact("This project", shortPath(known.Project), 14)...)
	}

	m.dialog = &tabbed{title: "Memory", names: []string{"About you", "This project", "Instructions", "Switches"}, pages: []page{
		facts(false, "The agent sees these lines at the beginning of every conversation, and reads a fact when it needs it.", "Nothing yet. Say “remember that "+m.theme.Glyphs.Ellipsis+"” and it is kept, here or with the project."),
		facts(true, "The same for this project alone, found again from every worktree of it.", "Nothing yet. What is decided here and stands in no file is worth keeping: “remember that "+m.theme.Glyphs.Ellipsis+"”."),
		files, switches,
	}}
	return reload
}

// aboutFact is the fact pointed at: its text, as much as fits, and where it comes from.
func (m *Model) aboutFact(f Fact) []string {
	t := m.theme
	lines := wrapPlain(strings.TrimSpace(f.Text), max(m.width-4, 10))
	if room := max(m.pageRoom()/3, 2); len(lines) > room {
		lines = append(lines[:room-1:room-1], t.Glyphs.Ellipsis)
	}
	out := []string{""}
	for _, line := range lines {
		out = append(out, t.Fg(t.Palette.Text).Render(line))
	}
	from := firstOf(map[string]string{"person": "who you are", "preference": "how you want the work done", "project": "what was decided or planned", "reference": "where something is"}[f.Kind], f.Kind)
	if f.Updated != "" {
		from += ", written " + f.Updated
	}
	if f.From != "" {
		from += " in “" + oneLine(f.From) + "”"
	}
	return append(out, t.Dim().Render(ansi.Truncate(capital(from), max(m.width-4, 10), t.Glyphs.Ellipsis)))
}

// drawRemembered is one quiet line: what the agent keeps of a person they should see, and it is not
// what they are waiting for.
func drawRemembered(ctx renderContext, call *toolCall) []string {
	if !call.finished {
		return nil
	}
	text, about := "Remembered: ", firstOf(oneLine(stringArg(call.input, "description")), oneLine(stringArg(call.input, "name")))
	if call.name == "Forget" {
		text, about = "Forgot: ", oneLine(stringArg(call.input, "name"))
	}
	if call.isError || call.stopped {
		first, _, _ := strings.Cut(call.output, ":")
		text, about = "Memory: ", oneLine(first)
	}
	t := ctx.theme
	return []string{t.Dim().Render(ansi.Truncate(t.Glyphs.Notice+" "+text+about, max(ctx.width-1, 10), t.Glyphs.Ellipsis))}
}
