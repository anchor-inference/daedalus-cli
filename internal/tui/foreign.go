package tui

import (
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// Importer finds the conversations other agents keep on this machine (Claude Code, Codex, …) and makes
// sessions of them. The originals are never changed.
type Importer interface {
	// ForeignSessions are those of every folder, the newest first.
	ForeignSessions(ctx context.Context) ([]ForeignSession, error)
	// ImportSession brings one over, or finds the session it was made into before. That one takes in
	// what the original has gained, unless the person went on with it; with again a new one is made all
	// the same.
	ImportSession(ctx context.Context, agent, id string, again bool) (ImportedSession, error)
}

// ForeignSession is a conversation of another agent, before it is read.
type ForeignSession struct {
	// Agent is the program's id, AgentName what it is called.
	Agent     string
	AgentName string
	ID        string
	Title     string
	Cwd       string
	Branch    string
	Updated   time.Time
	Bytes     int64
	// Copy is the session it was made into, empty when there is none.
	Copy string
}

// ImportState says what an import came to.
type ImportState int

const (
	ImportNew ImportState = iota
	// ImportUpdated is the session that was there, with what the original had gained.
	ImportUpdated
	// ImportThere is the session that was there, as it was.
	ImportThere
	// ImportAhead is the same, when both went on since: the original has messages this one has not.
	ImportAhead
)

// ImportedSession is the session to go on with. Note says what is not as it was in the original.
type ImportedSession struct {
	ID    string
	Title string
	Cwd   string
	State ImportState
	Note  string
	// Elsewhere is true for a session of another folder, which is only opened there. Command is the line
	// that opens it.
	Elsewhere bool
	Command   string
}

const (
	ownSessions     = "In dae"
	foreignSessions = "From other agents"
)

// openResume shows the saved sessions, and the conversations of other agents on a page beside them.
func (m *Model) openResume() tea.Cmd {
	own, load := m.sessionsPage()
	importer, ok := m.backend.(Importer)
	if !ok {
		m.dialog = own
		return load
	}
	other, loadOther := m.foreignPage(importer)
	m.dialog = &tabbed{names: []string{ownSessions, foreignSessions}, pages: []page{own, other}}
	return tea.Batch(load, loadOther)
}

// foreignPage lists the conversations of other agents: this folder's at first, as the sessions are.
func (m *Model) foreignPage(importer Importer) (*picker, tea.Cmd) {
	sep := " " + m.theme.Glyphs.Separator + " "
	p := &picker{title: "Sessions of this folder", filterable: true, loading: true, empty: "No conversations of other agents here.", footer: "enter to go on with a copy" + sep + "ctrl+a every folder"}
	var all []ForeignSession
	everywhere := false
	fill := func(m *Model) {
		p.items, p.title = nil, "Sessions of this folder"
		if everywhere {
			p.title = "Sessions of every folder"
		}
		for _, s := range all {
			if !everywhere && s.Cwd != m.cwdForDisplay() {
				continue
			}
			about := []string{s.AgentName, relativeTime(m.now(), s.Updated)}
			if s.Branch != "" {
				about = append(about, s.Branch)
			}
			about = append(about, formatBytes(int(s.Bytes)))
			if everywhere {
				about = append(about, shortPath(s.Cwd))
			}
			if s.Copy != "" {
				about = append(about, "brought over")
			}
			p.items = append(p.items, pickItem{label: firstOf(oneLine(s.Title), "Untitled"), second: strings.Join(about, sep), value: s})
		}
	}
	p.loaded = func(m *Model, p *picker, data any) {
		all, _ = data.([]ForeignSession)
		fill(m)
		if len(p.items) == 0 && len(all) > 0 {
			everywhere = true
			fill(m)
		}
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		p.loading = true
		return m.importing(importer, item.value.(ForeignSession), false)
	}
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if msg.String() != "ctrl+a" {
			return nil, false
		}
		everywhere, p.cursor = !everywhere, 0
		fill(m)
		return nil, true
	}
	return p, m.load(foreignSessions, func(ctx context.Context) (any, error) { return importer.ForeignSessions(ctx) })
}

// importedMsg is an import that is done.
type importedMsg struct {
	from   ForeignSession
	made   ImportedSession
	err    error
	dialog dialog
}

func (m *Model) importing(importer Importer, s ForeignSession, again bool) tea.Cmd {
	asked := m.dialog
	return func() tea.Msg {
		made, err := importer.ImportSession(m.ctx, s.Agent, s.ID, again)
		return importedMsg{from: s, made: made, err: err, dialog: asked}
	}
}

// imported opens what an import made. Somebody who left the list meanwhile wanted something else.
func (m *Model) imported(msg importedMsg) tea.Cmd {
	if m.dialog == nil || m.dialog != msg.dialog {
		if msg.err == nil {
			m.flash("The conversation is among the sessions now")
		}
		return nil
	}
	if msg.err != nil {
		return m.dialog.update(m, dialogMsg{kind: foreignSessions, err: msg.err})
	}
	if msg.made.State == ImportAhead {
		m.askAgain(msg)
		return nil
	}
	return m.goOn(msg.made)
}

// goOn opens an imported session. One of another folder goes on there.
func (m *Model) goOn(s ImportedSession) tea.Cmd {
	m.closeDialog()
	switch {
	case s.ID == m.session.ID:
		m.flash("It is the conversation you are in")
		return nil
	case s.Elsewhere:
		return m.answer("/resume", "The conversation was brought over. Go on with it in its own folder:\n  "+s.Command)
	}
	return m.startAnother(StartRequest{Resume: s.ID})
}

// askAgain is for a conversation that was brought over and then went on both here and there.
func (m *Model) askAgain(msg importedMsg) {
	importer := m.backend.(Importer)
	p := &picker{title: "It was brought over before", numbered: true,
		subtitle: "Since then you have gone on with it here, and it has gone on in " + msg.from.AgentName + " as well.",
		items:    []pickItem{{label: "Go on with the one here", value: false}, {label: "Bring the other over as well", value: true}}}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		if item.value == false {
			return m.goOn(msg.made)
		}
		p.loading = true
		return m.importing(importer, msg.from, true)
	}
	m.dialog = p
}
