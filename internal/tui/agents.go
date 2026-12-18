package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

// AgentState is where a conversation of the list stands.
type AgentState string

const (
	AgentWorks AgentState = "works"
	// The next three wait for the person.
	AgentPermission AgentState = "permission"
	AgentQuestion   AgentState = "question"
	AgentPlan       AgentState = "plan"
	// AgentQueued waits until fewer agents work.
	AgentQueued AgentState = "queued"
	// AgentIdle is open and has nothing to do.
	AgentIdle        AgentState = "idle"
	AgentDone        AgentState = "done"
	AgentFailed      AgentState = "failed"
	AgentInterrupted AgentState = "interrupted"
)

// Waits reports a conversation that cannot go on without the person.
func (s AgentState) Waits() bool {
	return s == AgentPermission || s == AgentQuestion || s == AgentPlan
}

// AgentKind says whose conversation it is.
type AgentKind string

const (
	AgentInTerminal   AgentKind = "terminal"
	AgentInBackground AgentKind = "background"
	AgentScheduled    AgentKind = "schedule"
)

// AgentRow is one conversation of this machine as the list shows it.
type AgentRow struct {
	// ID stays the same when the conversation is cleared or another one takes its place.
	ID      string    `json:"id"`
	Kind    AgentKind `json:"kind"`
	Session string    `json:"session,omitempty"`
	Title   string    `json:"title,omitempty"`
	Folder  string    `json:"folder"`
	// Branch is that of a worktree the agent has to itself, and Origin the folder it was made from.
	Branch string `json:"branch,omitempty"`
	Origin string `json:"origin,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	AgentGrants
	State AgentState `json:"state"`
	// Doing is the last step in words, or what is asked of the person.
	Doing string `json:"doing,omitempty"`
	// Prompt is what was asked last, Said the last answer or what went wrong, both cut.
	Prompt string `json:"prompt,omitempty"`
	Said   string `json:"said,omitempty"`
	// Since is when it came into this state.
	Since       time.Time `json:"since"`
	CostUSD     float64   `json:"cost_usd,omitempty"`
	CostUnknown bool      `json:"cost_unknown,omitempty"`
	// Goal is what it works toward by itself, empty without one.
	Goal string `json:"goal,omitempty"`
	// Asides are the questions it left for the person and went on without.
	Asides int `json:"asides,omitempty"`
	// Viewers is how many other terminals have it open.
	Viewers int `json:"viewers,omitempty"`
	// Address is where it is followed, empty while no process has it.
	Address string `json:"address,omitempty"`
	Pid     int    `json:"pid,omitempty"`
}

// AgentGrants is what a conversation may do by now, as far as no settings say it. It is in no history
// either, so a process that goes on with the conversation has to be told: what the person has changed
// counts, and not what the conversation was started with.
type AgentGrants struct {
	// Mode is the permission mode, by the name Options.Guard takes.
	Mode string `json:"mode,omitempty"`
	// Bypass is whether the person may switch to working without any question.
	Bypass bool `json:"bypass,omitempty"`
	// Folders are those added to the working one.
	Folders []string `json:"folders,omitempty"`
	// Rules are those of this conversation alone.
	Rules []PermissionRule `json:"rules,omitempty"`
}

// Name is what a row is called: its title, or its first words.
func (r AgentRow) Name() string {
	if name := oneLine(firstOf(r.Title, r.Prompt)); name != "" {
		return ansi.Truncate(name, 80, "…")
	}
	return "New conversation"
}

// group is where a row stands when the list goes by state: what waits for the person first.
func (r AgentRow) group() int {
	switch {
	case r.State.Waits():
		return 0
	case r.State == AgentWorks, r.State == AgentQueued:
		return 1
	case r.State == AgentFailed, r.State == AgentInterrupted:
		return 2
	case r.State == AgentDone:
		return 3
	}
	return 4
}

var agentGroups = []string{"Waits for you", "At work", "Stopped", "Done", "Open"}

// place is the folder a row is grouped under: that a worktree was made from, not the worktree.
func (r AgentRow) place() string { return firstOf(r.Origin, r.Folder) }

// AgentRows are all conversations, or why they cannot be had.
type AgentRows struct {
	Rows []AgentRow
	Err  error
}

// NewAgent is one to start in the background. Empty fields are as in the person's settings.
type NewAgent struct {
	Prompt, Folder, Model, Mode string
	Worktree                    bool
}

// AgentView is a conversation another process has, opened here.
type AgentView interface {
	Backend
	// Close lets go of it; it goes on.
	Close()
}

// Agents are the conversations of this machine. It is no part of Backend, as Background is none.
type Agents interface {
	// Own is the row of the conversation of this program, empty without one.
	Own() string
	// Watch gives the rows, now and after each change, until ctx ends.
	Watch(ctx context.Context) <-chan AgentRows
	// Open opens a conversation, and starts its process again when it has none. With whole false only
	// its end is wanted, to be looked at.
	Open(ctx context.Context, row AgentRow, whole bool) (AgentView, error)
	Begin(ctx context.Context, n NewAgent) (AgentRow, error)
	// GoOn takes up what was interrupted, Interrupt ends a turn, Stop the process of an agent in the
	// background.
	GoOn(ctx context.Context, row AgentRow) error
	Interrupt(ctx context.Context, row AgentRow) error
	Stop(ctx context.Context, row AgentRow) error
	// Remove takes an agent off the list, and says what is left of it.
	Remove(ctx context.Context, row AgentRow) (string, error)
	// Models are those a new agent can be started with.
	Models(ctx context.Context) ([]ModelOption, error)
}

// agentsScreen is /agents: the conversations on the left, the chosen one on the right, live. A narrow
// window has the list alone. The chosen one can also be opened over the whole window, and left again.
type agentsScreen struct {
	from Agents
	stop context.CancelFunc
	rows <-chan AgentRows

	all     []AgentRow
	loaded  bool
	problem string
	// only is a program that shows nothing else: closing the screen leaves it.
	only bool
	// wanted is a conversation to open as soon as it is in the list.
	wanted string

	byFolder  bool
	filter    string
	searching bool
	chosen    string
	top       int

	// inside is true while the keys go to the conversation, full while it has the whole window.
	inside, full bool
	nested       *Model
	// nestedID is the row nested belongs to, opening the one being opened, with its number: an answer to
	// an earlier one is of no use.
	nestedID, opening string
	number            int

	form *agentForm
	// sure is the row whose deletion was asked for once; busy says what is being done.
	sure, busy string
	ticking    bool

	// lines are the rows of the list as drawn last: which conversation each belongs to.
	lines  []string
	middle int
}

// nestedMsg is a message of a conversation inside the screen.
type nestedMsg struct {
	to  *Model
	msg tea.Msg
}

// agentsMsg is the result of something the screen did.
type agentsMsg func(m *Model, s *agentsScreen) tea.Cmd

// widePane is the narrowest window that shows a conversation beside the list, lookPause how long the
// choice must rest before one is looked at.
const (
	widePane  = 100
	lookPause = 120 * time.Millisecond
)

// openAgentsScreen shows the conversations of this machine.
func (m *Model) openAgentsScreen() tea.Cmd {
	ctx, stop := context.WithCancel(m.ctx)
	s := &agentsScreen{from: m.options.Agents, stop: stop, only: m.options.AgentsOnly, wanted: m.options.OpenAgent}
	s.rows = s.from.Watch(ctx)
	m.options.OpenAgent = ""
	m.agents = s
	return tea.Batch(s.read(m), s.clock(m))
}

func (s *agentsScreen) read(m *Model) tea.Cmd {
	if m.manual {
		return nil
	}
	rows := s.rows
	return func() tea.Msg {
		got, ok := <-rows
		if !ok {
			return nil
		}
		return agentsMsg(func(m *Model, s *agentsScreen) tea.Cmd {
			if s.rows != rows {
				return nil
			}
			return tea.Batch(s.take(m, got), s.read(m))
		})
	}
}

// clock keeps the times and the spinner of the list moving.
func (s *agentsScreen) clock(m *Model) tea.Cmd {
	if s.ticking || m.manual {
		return nil
	}
	s.ticking = true
	every := time.Second
	if !m.still() && slices.ContainsFunc(s.all, func(r AgentRow) bool { return r.State == AgentWorks }) {
		every = 200 * time.Millisecond
	}
	return tea.Tick(every, func(time.Time) tea.Msg {
		return agentsMsg(func(m *Model, s *agentsScreen) tea.Cmd {
			s.ticking = false
			m.frame++
			return s.clock(m)
		})
	})
}

// close leaves the screen.
func (s *agentsScreen) close(m *Model) tea.Cmd {
	s.drop()
	s.stop()
	m.agents = nil
	if s.only {
		return m.quit()
	}
	return m.tickIfNeeded()
}

// drop lets go of the conversation that is shown.
func (s *agentsScreen) drop() {
	if s.nested != nil {
		s.nested.backend.(AgentView).Close()
		s.nested.cancel()
	}
	s.nested, s.nestedID, s.opening, s.inside, s.full = nil, "", "", false, false
	s.number++
}

// take puts new rows in the place of those there were.
func (s *agentsScreen) take(m *Model, got AgentRows) tea.Cmd {
	s.all, s.loaded, s.problem = got.Rows, true, ""
	if got.Err != nil {
		s.problem = got.Err.Error()
	}
	shown := s.shown()
	if !slices.ContainsFunc(shown, func(r AgentRow) bool { return r.ID == s.chosen }) {
		s.chosen = ""
		for _, r := range shown {
			if r.ID != s.from.Own() {
				s.chosen = r.ID
				break
			}
		}
		if s.chosen == "" && len(shown) > 0 {
			s.chosen = shown[0].ID
		}
	}
	if s.wanted != "" {
		if r, ok := s.row(s.wanted); ok {
			s.chosen, s.wanted = r.ID, ""
			return s.enter(m)
		}
	}
	if s.nested != nil {
		r, ok := s.row(s.nestedID)
		if !ok || r.Address == "" {
			if s.full {
				m.flash("The agent was stopped")
			}
			s.drop()
		} else if g, known := guardNamed(r.Mode); known {
			// Another terminal may have changed it, and no event tells.
			s.nested.guard = g
		}
	}
	return s.look(m)
}

func (s *agentsScreen) row(id string) (AgentRow, bool) {
	for _, r := range s.all {
		if r.ID == id {
			return r, true
		}
	}
	return AgentRow{}, false
}

// shown are the rows that fit the search, in their order.
func (s *agentsScreen) shown() []AgentRow {
	words := strings.Fields(strings.ToLower(s.filter))
	var out []AgentRow
	for _, r := range s.all {
		text := strings.ToLower(strings.Join([]string{r.Name(), r.Folder, r.Model, r.Doing, r.Prompt, r.Goal, r.Branch, string(r.State)}, " "))
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if s.byFolder && a.place() != b.place() {
			return a.place() < b.place()
		}
		if a.group() != b.group() {
			return a.group() < b.group()
		}
		if !a.Since.Equal(b.Since) {
			// Who waits longest is first, and what ended last.
			return a.Since.Before(b.Since) == (a.group() == 0)
		}
		return a.ID < b.ID
	})
	return out
}

// move changes the choice.
func (s *agentsScreen) move(m *Model, by int) tea.Cmd {
	shown := s.shown()
	at := slices.IndexFunc(shown, func(r AgentRow) bool { return r.ID == s.chosen })
	if len(shown) == 0 {
		s.chosen = ""
		return s.look(m)
	}
	s.chosen, s.sure = shown[step(at, by, len(shown))].ID, ""
	return s.look(m)
}

// look shows the chosen conversation beside the list, once the choice has rested.
func (s *agentsScreen) look(m *Model) tea.Cmd {
	if s.full || s.form != nil {
		return nil
	}
	r, ok := s.row(s.chosen)
	if m.width < widePane || !ok || r.Address == "" || r.ID == s.from.Own() {
		if s.nested != nil {
			s.drop()
		}
		return nil
	}
	if r.ID == s.nestedID || r.ID == s.opening {
		return nil
	}
	s.opening = r.ID
	s.number++
	number := s.number
	due := func() tea.Msg {
		return agentsMsg(func(m *Model, s *agentsScreen) tea.Cmd {
			if s.number != number {
				return nil
			}
			return s.open(m, r, false)
		})
	}
	if m.manual {
		return due
	}
	return tea.Tick(lookPause, func(time.Time) tea.Msg { return due() })
}

// open opens a conversation beside the list, or over the whole window.
func (s *agentsScreen) open(m *Model, r AgentRow, whole bool) tea.Cmd {
	s.number++
	s.opening = r.ID
	number, ctx := s.number, m.ctx
	return func() tea.Msg {
		view, err := s.from.Open(ctx, r, whole)
		return thenMsg(func(m *Model) tea.Cmd {
			if m.agents != s || s.number != number {
				if err == nil {
					view.Close()
				}
				return nil
			}
			s.busy, s.opening = "", ""
			if err != nil {
				m.flash(err.Error())
				return m.tick()
			}
			s.drop()
			s.nested, s.nestedID, s.inside, s.full = m.nest(view, r, whole), r.ID, whole, whole
			s.fit(m)
			return nest(s.nested, s.nested.Init())
		})
	}
}

// enter opens the chosen conversation over the whole window.
func (s *agentsScreen) enter(m *Model) tea.Cmd {
	r, ok := s.row(s.chosen)
	switch {
	case !ok:
		return nil
	case r.ID == s.from.Own():
		return s.close(m)
	case r.State == AgentQueued:
		m.flash("It begins when another one is done or needs you")
		return m.tick()
	}
	if r.Address == "" {
		s.busy = "Opening it"
	}
	return s.open(m, r, true)
}

// nest makes the screen of a conversation inside this one.
func (m *Model) nest(view AgentView, r AgentRow, whole bool) *Model {
	dark, inline := m.dark, false
	n := New(view, Options{Cwd: r.Folder, AgentName: m.options.AgentName, Version: m.options.Version, Dark: &dark, Plain: m.options.Plain, ASCII: m.options.ASCII,
		Platform: m.options.Platform, Store: m.options.Store, Now: m.options.Now, Editor: m.options.Editor, Clipboard: m.options.Clipboard, Guard: r.Mode, Inline: &inline, Voice: m.options.Voice})
	n.manual, n.focus, n.voice.releases = m.manual, m.focus, m.voice.releases
	n.visiting, n.looking = true, !whole
	return n
}

// nest marks what a command of a conversation inside the screen gives, so that it finds its way back
// there. What is meant for the program goes to the program.
func nest(to *Model, cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() tea.Msg {
		msg := cmd()
		each := func(all []tea.Cmd) []tea.Cmd {
			out := make([]tea.Cmd, 0, len(all))
			for _, c := range all {
				out = append(out, nest(to, c))
			}
			return out
		}
		switch msg := msg.(type) {
		case nil:
			return nil
		case tea.BatchMsg:
			return tea.BatchMsg(each(msg))
		case tea.QuitMsg:
			return nestedMsg{to, msg}
		}
		if v := reflect.ValueOf(msg); v.Type().PkgPath() == reflect.TypeFor[tea.QuitMsg]().PkgPath() {
			if v.Kind() == reflect.Slice && v.Type().Elem() == reflect.TypeFor[tea.Cmd]() {
				// A sequence, whose type has no name outside.
				return tea.Sequence(each(v.Convert(reflect.TypeFor[[]tea.Cmd]()).Interface().([]tea.Cmd))...)()
			}
			return msg
		}
		return nestedMsg{to, msg}
	}
}

// give passes a message to the conversation inside.
func (s *agentsScreen) give(m *Model, msg tea.Msg) tea.Cmd {
	if s.nested == nil {
		return nil
	}
	_, cmd := s.nested.Update(msg)
	return nest(s.nested, cmd)
}

// leave goes back from the conversation to the list.
func (s *agentsScreen) leave(m *Model) tea.Cmd {
	if !s.full {
		s.inside = false
		return nil
	}
	pointer := s.nested.releasePointer(nil)
	s.drop()
	return tea.Batch(pointer, s.look(m))
}

// fit gives the conversation inside its part of the window.
func (s *agentsScreen) fit(m *Model) {
	if s.nested == nil {
		return
	}
	width := m.width
	if !s.full {
		width = m.width - s.left(m) - 1
	}
	_, _ = s.nested.Update(tea.WindowSizeMsg{Width: width, Height: max(m.height-headRows, 1)})
}

// headRows are the rows over a conversation that say which one it is.
const headRows = 2

// left is the width of the list.
func (s *agentsScreen) left(m *Model) int {
	if m.width < widePane {
		return m.width
	}
	return min(max(m.width*2/5, 44), 64)
}

// update takes the messages of the window. done is false for those that are not the screen's.
func (s *agentsScreen) update(m *Model, msg tea.Msg) (cmd tea.Cmd, done bool) {
	switch msg := msg.(type) {
	case nestedMsg:
		if msg.to != s.nested {
			return nil, true
		}
		if _, left := msg.msg.(tea.QuitMsg); left {
			// It has shut itself, so beside the list it is looked at anew.
			s.full = true
			return s.leave(m), true
		}
		return s.give(m, msg.msg), true
	case agentsMsg:
		return msg(m, s), true
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		s.fit(m)
		return s.look(m), true
	case tea.FocusMsg, tea.BlurMsg:
		_, m.focus = msg.(tea.FocusMsg)
		return s.give(m, msg), true
	case tea.PasteMsg:
		switch {
		case s.form != nil:
			s.form.paste(msg.Content)
		case s.inside:
			return s.give(m, msg), true
		case s.searching:
			s.filter += oneLine(msg.Content)
		}
		return nil, true
	case tea.KeyPressMsg:
		return s.key(m, msg), true
	case tea.KeyReleaseMsg:
		return s.give(m, msg), true
	case tea.KeyboardEnhancementsMsg:
		m.voice.releases = msg.SupportsEventTypes()
		return s.give(m, msg), true
	case tea.MouseClickMsg:
		msg.X, msg.Y = s.within(msg.X, msg.Y)
		if s.full || msg.X >= 0 && s.form == nil && s.nested != nil {
			s.inside = true
			return s.give(m, msg), true
		}
		return s.click(m, msg.Y+headRows), true
	case tea.MouseMotionMsg:
		msg.X, msg.Y = s.within(msg.X, msg.Y)
		if msg.X >= 0 {
			return s.give(m, msg), true
		}
		return nil, true
	case tea.MouseReleaseMsg:
		msg.X, msg.Y = s.within(msg.X, msg.Y)
		if msg.X >= 0 {
			return s.give(m, msg), true
		}
		return nil, true
	case tea.MouseWheelMsg:
		if msg.X, msg.Y = s.within(msg.X, msg.Y); msg.X >= 0 {
			return s.give(m, msg), true
		}
		return s.move(m, map[tea.MouseButton]int{tea.MouseWheelUp: -1, tea.MouseWheelDown: 1}[msg.Button]), true
	}
	return nil, false
}

// within is a place of the window as the conversation inside counts; its column is negative over the list.
func (s *agentsScreen) within(x, y int) (int, int) {
	switch {
	case s.full:
		return x, y - headRows
	case s.nested == nil:
		return -1, y - headRows
	}
	return x - s.middle, y - headRows
}

func (s *agentsScreen) click(m *Model, y int) tea.Cmd {
	if s.form != nil || y < 0 || y >= len(s.lines) || s.lines[y] == "" {
		return nil
	}
	again := s.chosen == s.lines[y] && !s.inside
	s.chosen, s.sure, s.inside = s.lines[y], "", false
	if again {
		return s.enter(m)
	}
	return s.look(m)
}

func (s *agentsScreen) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	key := strokeOf(msg)
	if s.form != nil {
		return s.form.key(m, s, msg)
	}
	if s.inside && s.nested != nil {
		n := s.nested
		free := n.dialog == nil && n.pager == nil && !n.shell && n.editor.Empty()
		if key == "ctrl+z" || key == "left" && free {
			return s.leave(m)
		}
		return s.give(m, msg)
	}
	if s.searching {
		switch key {
		case "esc":
			s.searching, s.filter = false, ""
		case "enter":
			s.searching = false
		case "backspace":
			if r := []rune(s.filter); len(r) > 0 {
				s.filter = string(r[:len(r)-1])
			}
		case "up", "down":
			return s.move(m, map[string]int{"up": -1, "down": 1}[key])
		default:
			s.filter += msg.Text
		}
		return s.move(m, 0)
	}
	sure := s.sure
	s.sure = ""
	r, ok := s.row(s.chosen)
	switch key {
	case "esc":
		if s.filter != "" {
			s.filter = ""
			return s.move(m, 0)
		}
		return s.close(m)
	case "q", "ctrl+c", "ctrl+d":
		return s.close(m)
	case "up", "k", "ctrl+p":
		return s.move(m, -1)
	case "down", "j", "ctrl+n":
		return s.move(m, 1)
	case "home", "pgup":
		return s.move(m, -1000)
	case "end", "pgdown":
		return s.move(m, 1000)
	case "enter":
		return s.enter(m)
	case "tab", "right", "space":
		if s.nested == nil {
			return s.enter(m)
		}
		s.inside = true
		return nil
	case "/":
		s.searching = true
		return nil
	case "f":
		s.byFolder = !s.byFolder
		return nil
	case "n":
		return s.compose(m, r)
	case "d":
		if _, has := m.backend.(AgentLister); has && !s.only {
			return tea.Batch(s.close(m), m.openAgents())
		}
		return nil
	case "ctrl+z":
		return m.releasePointer(tea.Suspend)
	}
	if !ok {
		return nil
	}
	switch key {
	case "g":
		if r.Kind != AgentInBackground || r.State != AgentInterrupted && r.State != AgentFailed {
			return nil
		}
		return s.do(m, "Starting it again", "It goes on", func(ctx context.Context) error { return s.from.GoOn(ctx, r) })
	case "i":
		if r.State != AgentWorks && !r.State.Waits() || r.Address == "" {
			return nil
		}
		return s.do(m, "Interrupting it", "Interrupted", func(ctx context.Context) error { return s.from.Interrupt(ctx, r) })
	case "x", "delete":
		return s.end(m, r, sure == r.ID)
	}
	return nil
}

// end stops an agent that works, and takes one off the list that does not, when that was said twice.
func (s *agentsScreen) end(m *Model, r AgentRow, sure bool) tea.Cmd {
	switch {
	case r.Kind == AgentInTerminal:
		m.flash("It is open in another terminal; it ends when that is closed")
		if r.ID == s.from.Own() {
			m.flash("This is the conversation you came from")
		}
		return m.tick()
	case r.Kind == AgentScheduled:
		m.flash("It is the run of a schedule; i interrupts it, /services has the schedule")
		return m.tick()
	case r.State == AgentWorks || r.State == AgentQueued || r.State.Waits():
		return s.do(m, "Stopping it", "Stopped. Its conversation is kept; g goes on with it", func(ctx context.Context) error { return s.from.Stop(ctx, r) })
	case !sure:
		s.sure = r.ID
		return nil
	}
	if s.nestedID == r.ID {
		s.drop()
	}
	note := ""
	return s.doing(m, "Deleting it", func() string { return firstOf(note, "Deleted. `dae sessions` still has the conversation") }, func(ctx context.Context) error {
		var err error
		note, err = s.from.Remove(ctx, r)
		return err
	})
}

func (s *agentsScreen) do(m *Model, busy, done string, what func(ctx context.Context) error) tea.Cmd {
	return s.doing(m, busy, func() string { return done }, what)
}

// doing does something in the background and says how it went.
func (s *agentsScreen) doing(m *Model, busy string, done func() string, what func(ctx context.Context) error) tea.Cmd {
	s.busy = busy
	ctx := m.ctx
	return func() tea.Msg {
		err := what(ctx)
		return agentsMsg(func(m *Model, s *agentsScreen) tea.Cmd {
			s.busy = ""
			text := done()
			if err != nil {
				text = err.Error()
			}
			m.toast, m.toastUntil = text, m.now().Add(time.Duration(3+len(text)/20)*time.Second)
			return m.tick()
		})
	}
}

// view draws the screen.
func (s *agentsScreen) view(m *Model) tea.View {
	var rows []string
	var cursor *tea.Cursor
	s.lines, s.middle = nil, 0
	switch {
	case s.full && s.nested != nil:
		inner := s.nested.View()
		rows = append(s.head(m, m.width), strings.Split(inner.Content, "\n")...)
		cursor = inner.Cursor
	case m.width < widePane:
		if s.form != nil {
			rows = s.form.view(m, m.width, m.height)
			break
		}
		rows = s.list(m, m.width)
	default:
		left := s.left(m)
		s.middle = left + 1
		list, right := s.list(m, left), []string(nil)
		width := m.width - s.middle
		switch {
		case s.form != nil:
			right = s.form.view(m, width, m.height)
		case s.nested != nil:
			inner := s.nested.View()
			right = append(s.head(m, width), strings.Split(inner.Content, "\n")...)
			if s.inside {
				cursor = inner.Cursor
			}
		default:
			right = s.facts(m, width)
		}
		line := m.theme.Fg(m.theme.Palette.Border).Render(m.theme.Glyphs.Side)
		for i := range m.height {
			l, r := "", ""
			if i < len(list) {
				l = list[i]
			}
			if i < len(right) {
				r = right[i]
			}
			rows = append(rows, padRight(ansi.Truncate(l, left, ""), left)+line+r)
		}
		if cursor != nil {
			cursor.X += s.middle
		}
	}
	v := tea.NewView("")
	m.drawn.screen = m.fitted(rows[:min(len(rows), m.height)])
	v.Content = strings.Join(m.drawn.screen, "\n")
	v.AltScreen, v.ReportFocus, v.MouseMode = true, true, tea.MouseModeAllMotion
	// The key one holds to speak belongs to the conversation inside.
	v.KeyboardEnhancements.ReportEventTypes = s.nested != nil && s.nested.voice.ready.Condition == feature.Ready
	v.WindowTitle = s.title(m)
	if cursor != nil {
		cursor.Y += headRows
		v.Cursor = cursor
	}
	return v
}

// title names the window: how many wait, or the conversation that is open.
func (s *agentsScreen) title(m *Model) string {
	if s.full && s.nested != nil {
		return s.nested.windowTitle()
	}
	waits := 0
	for _, r := range s.all {
		if r.State.Waits() {
			waits++
		}
	}
	if waits > 0 {
		return fmt.Sprintf("? %d %s for you", waits, plural(waits, "agent waits", "agents wait"))
	}
	return m.theme.Glyphs.Star + " Agents"
}

// head says which conversation is below it and how to leave it.
func (s *agentsScreen) head(m *Model, width int) []string {
	t := m.theme
	r, _ := s.row(s.nestedID)
	sep := " " + t.Glyphs.Separator + " "
	hint := "tab to take part"
	if s.inside {
		hint = "ctrl+z or left to leave it"
	}
	name := t.Fg(t.Palette.Text).Bold(true).Render(ansi.Truncate(r.Name(), max(width-ansi.StringWidth(hint)-5, 12), t.Glyphs.Ellipsis))
	first := joinEnds(" "+name, t.Dim().Render(hint)+" ", width)
	parts := []string{shortPath(r.Folder)}
	if r.Branch != "" {
		parts = []string{shortPath(r.place()) + " on " + r.Branch}
	}
	if r.Goal != "" {
		parts = append(parts, "goal: "+r.Goal)
	}
	if s.full {
		parts = append(parts, map[AgentKind]string{AgentInTerminal: "open in another terminal", AgentScheduled: "a schedule's run", AgentInBackground: "goes on in the background"}[r.Kind])
	}
	return []string{first, " " + t.Dim().Render(ansi.Truncate(strings.Join(parts, sep), max(width-2, 1), t.Glyphs.Ellipsis))}
}

// list draws the conversations.
func (s *agentsScreen) list(m *Model, width int) []string {
	t := m.theme
	g := t.Glyphs
	shown := s.shown()
	working := 0
	for _, r := range s.all {
		if r.State == AgentWorks {
			working++
		}
	}
	count := fmt.Sprintf("%d at work", working)
	out := []string{joinEnds(" "+t.Fg(t.Palette.Text).Bold(true).Render("Agents on this machine"), t.Dim().Render(count)+" ", width)}
	switch {
	case s.searching:
		out = append(out, " "+t.Fg(t.Palette.Suggestion).Render("/")+s.filter+t.Style().Reverse(true).Render(" "))
	case s.filter != "":
		out = append(out, " "+t.Dim().Render("/"+s.filter+"  esc shows all"))
	default:
		out = append(out, "")
	}
	head := len(out)

	var body, ids []string
	from, to := 0, 0
	add := func(id string, lines ...string) {
		for _, line := range lines {
			body, ids = append(body, line), append(ids, id)
		}
	}
	last := ""
	for _, r := range shown {
		group, shade := agentGroups[r.group()], t.Dim()
		if r.group() == 0 {
			shade = t.Fg(t.Palette.Warning)
		}
		if s.byFolder {
			group, shade = shortPath(r.place()), t.Dim()
		}
		if group != last {
			if last != "" {
				add("", "")
			}
			add("", " "+shade.Bold(true).Render(ansi.Truncate(group, max(width-2, 1), g.Ellipsis)))
			last = group
		}
		if r.ID == s.chosen {
			from = len(body)
		}
		add(r.ID, s.entry(m, r, width)...)
		if r.ID == s.chosen {
			to = len(body)
		}
	}
	foot := s.foot(m, width)
	room := max(m.height-head-len(foot), 1)
	switch {
	case len(body) > 0:
	case s.problem != "" || !s.loaded:
		add("", "", "  "+t.Dim().Render(firstOf(s.problem, "Looking"+g.Ellipsis)))
	case s.filter != "":
		add("", "", "  "+t.Dim().Render("None of them fits."))
	default:
		add("", "", "  "+t.Dim().Render("Nothing is open. n starts an agent in the background."))
	}
	if to <= room {
		s.top = 0
	}
	s.top = min(max(s.top, to-room), max(from-1, 0))
	s.top = min(max(s.top, 0), max(len(body)-room, 0))
	end := min(s.top+room, len(body))
	out = append(out, body[s.top:end]...)
	s.lines = append(make([]string, head), ids[s.top:end]...)
	for len(out) < m.height-len(foot) {
		out = append(out, "")
	}
	return append(out, foot...)
}

// entry is one conversation: its name and how long it stands so, and what it does.
func (s *agentsScreen) entry(m *Model, r AgentRow, width int) []string {
	t := m.theme
	g := t.Glyphs
	mark, shade := g.Bullet, t.Faint()
	switch r.State {
	case AgentWorks:
		mark, shade = g.SpinnerFrame(m.frame), t.Fg(t.Palette.Accent)
		if m.still() {
			mark = g.Star
		}
	case AgentPermission, AgentQuestion, AgentPlan:
		mark, shade = "?", t.Fg(t.Palette.Warning)
	case AgentDone:
		mark, shade = g.Check, t.Fg(t.Palette.Success)
	case AgentFailed:
		mark, shade = g.Cross, t.Fg(t.Palette.Error)
	case AgentInterrupted, AgentQueued:
		mark, shade = g.Pause, t.Fg(t.Palette.Warning)
	}
	lead, name := "  ", t.Fg(t.Palette.Text)
	if r.ID == s.chosen {
		lead = t.Fg(t.Palette.Suggestion).Render(g.Pointer) + " "
		if !s.inside {
			name = t.Fg(t.Palette.Suggestion)
		}
	}
	right := agentAge(m.now().Sub(r.Since))
	if r.CostUSD >= 0.01 {
		right = fmt.Sprintf("$%.2f  %s", r.CostUSD, right)
	}
	room := width - 5 - ansi.StringWidth(right) - 1
	first := joinEnds(lead+shade.Render(mark)+" "+name.Render(ansi.Truncate(r.Name(), max(room, 8), g.Ellipsis)), t.Dim().Render(right)+" ", width)

	under, dim := "", t.Dim()
	switch r.State {
	case AgentWorks:
		under = firstOf(r.Doing, "Working")
	case AgentPermission:
		under, dim = "May it? "+r.Doing, t.Fg(t.Palette.Warning)
	case AgentQuestion:
		under, dim = firstOf(r.Doing, "It asks something"), t.Fg(t.Palette.Warning)
	case AgentPlan:
		under, dim = "It has a plan for you to read", t.Fg(t.Palette.Warning)
	case AgentQueued:
		under = "Begins when another one is done"
	case AgentFailed:
		under = oneLine(r.Said)
	case AgentInterrupted:
		under = firstOf(r.Doing, "Interrupted")
	default:
		under = firstOf(oneLine(r.Said), "Nothing to do yet")
	}
	if r.ID == s.sure {
		under, dim = "x again deletes it", t.Fg(t.Palette.Error)
	}
	var tags []string
	switch {
	case r.ID == s.from.Own():
		tags = append(tags, "this one")
	case r.Kind == AgentInTerminal:
		tags = append(tags, "terminal")
	case r.Kind == AgentScheduled:
		tags = append(tags, "schedule")
	}
	if r.Goal != "" {
		tags = append(tags, "goal")
	}
	if r.Asides > 0 {
		tags = append(tags, fmt.Sprintf("%d %s", r.Asides, plural(r.Asides, "question", "questions")))
	}
	if !s.byFolder {
		tags = append(tags, filepath.Base(r.place()))
	}
	if r.Branch != "" {
		tags = append(tags, "worktree")
	}
	tag := ansi.Truncate(strings.Join(tags, " "+g.Separator+" "), max(width/2, 8), g.Ellipsis)
	room = width - 4 - ansi.StringWidth(tag) - 3
	return []string{first, joinEnds("    "+dim.Render(ansi.Truncate(under, max(room, 8), g.Ellipsis)), t.Faint().Render(tag)+" ", width)}
}

// agentAge is how long, in one number.
func agentAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(int(d.Seconds()), 0))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// foot says what the keys do with the chosen one.
func (s *agentsScreen) foot(m *Model, width int) []string {
	t := m.theme
	sep := " " + t.Glyphs.Separator + " "
	note, shade := "", t.Fg(t.Palette.Suggestion)
	switch {
	case s.busy != "":
		note, shade = s.busy+t.Glyphs.Ellipsis, t.Fg(t.Palette.Accent)
	case m.now().Before(m.toastUntil):
		note = m.toast
	case s.problem != "" && len(s.all) > 0:
		note, shade = s.problem, t.Fg(t.Palette.Error)
	}
	keys := []string{"n new"}
	if r, ok := s.row(s.chosen); ok {
		keys = append([]string{"enter open"}, keys...)
		switch {
		case r.State == AgentWorks || r.State.Waits():
			if r.Address != "" {
				keys = append(keys, "i interrupt")
			}
			if r.Kind == AgentInBackground {
				keys = append(keys, "x stop")
			}
		case r.Kind == AgentInBackground:
			if r.State == AgentInterrupted || r.State == AgentFailed {
				keys = append(keys, "g go on")
			}
			keys = append(keys, "x delete")
		}
	}
	keys = append(keys, "/ search", map[bool]string{true: "f by state", false: "f by folder"}[s.byFolder])
	if _, has := m.backend.(AgentLister); has && !s.only {
		keys = append(keys, "d definitions")
	}
	keys = append(keys, map[bool]string{true: "esc leave", false: "esc back"}[s.only])
	out := []string{""}
	// Where a worktree was left is worth more than one row.
	lines := wrapPlain(oneLine(note), width-2)
	for _, line := range lines[:min(len(lines), 5)] {
		out = append(out, " "+shade.Render(printableLine(line)))
	}
	line := ""
	for _, k := range keys {
		if line != "" && ansi.StringWidth(line+sep+k) > width-2 {
			out = append(out, " "+t.Dim().Render(line))
			line = ""
		}
		if line != "" {
			line += sep
		}
		line += k
	}
	return append(out, " "+t.Dim().Render(line))
}

// facts stand beside the list for a conversation that cannot be looked at: no process has it, or it is
// the one this screen was opened from.
func (s *agentsScreen) facts(m *Model, width int) []string {
	t := m.theme
	r, ok := s.row(s.chosen)
	if !ok {
		return nil
	}
	if r.Address != "" && r.ID != s.from.Own() {
		return []string{"", "  " + t.Dim().Render("Opening it"+t.Glyphs.Ellipsis)}
	}
	out := []string{" " + t.Fg(t.Palette.Text).Bold(true).Render(ansi.Truncate(r.Name(), max(width-2, 1), t.Glyphs.Ellipsis)), ""}
	fact := func(label, value string) {
		if value == "" {
			return
		}
		for i, line := range wrapPlain(value, max(width-14, 10)) {
			if i > 0 {
				label = ""
			}
			out = append(out, " "+t.Dim().Render(padRight(label, 10))+t.Fg(t.Palette.Text).Render(line))
		}
	}
	state := map[AgentState]string{AgentQueued: "begins when another one is done or needs you", AgentInterrupted: "interrupted", AgentDone: "done", AgentFailed: "failed", AgentIdle: "nothing to do", AgentWorks: "at work"}[r.State]
	if r.ID == s.from.Own() {
		state = "the conversation you came from"
	}
	fact("State", state)
	fact("Folder", shortPath(r.place()))
	fact("Worktree", r.Branch)
	fact("Model", strings.TrimSpace(r.Model+" "+r.Effort))
	fact("Mode", r.Mode)
	if r.CostUSD > 0 || r.CostUnknown {
		fact("Cost", money(r.CostUSD, r.CostUnknown))
	}
	fact("Goal", r.Goal)
	part := func(title, text string, shade lipgloss.Style) {
		if text = strings.TrimSpace(text); text == "" {
			return
		}
		out = append(out, "", " "+t.Dim().Render(title))
		for _, line := range wrapPlain(text, max(width-4, 10)) {
			out = append(out, "  "+shade.Render(printableLine(line)))
		}
	}
	part("What it was asked", r.Prompt, t.Fg(t.Palette.Text))
	if r.State == AgentFailed {
		part("What went wrong", r.Said, t.Fg(t.Palette.Error))
	} else {
		part("What it said last", r.Said, t.Fg(t.Palette.Text))
	}
	return out
}

// agentForm asks for a new agent.
type agentForm struct {
	prompt, folder *textedit.Editor
	// search narrows the models; model is the place among those that fit, 0 for the usual one.
	search      string
	models      []ModelOption
	model, mode int
	worktree    bool
	row         int
	refused     string
	starting    bool
}

const (
	formPrompt = iota
	formFolder
	formModel
	formMode
	formWorktree
	formRows
)

var formModes = []struct{ name, label string }{
	{"", "as in your settings"},
	{"auto", "auto: what is safe runs, the rest is asked"},
	{"ask", "ask before each change and command"},
	{"edits", "accept edits: files are changed unasked"},
	{"plan", "plan: it only reads, and shows you a plan"},
}

// compose opens the form.
func (s *agentsScreen) compose(m *Model, like AgentRow) tea.Cmd {
	s.drop()
	f := &agentForm{prompt: textedit.New(), folder: textedit.New()}
	folder := m.cwdForDisplay()
	if s.only && like.ID != "" {
		folder = like.place()
	}
	f.folder.SetValue(shortPath(folder))
	s.form = f
	ctx := m.ctx
	return func() tea.Msg {
		// Without the list the usual model can still be had, so nothing is said of an error.
		models, _ := s.from.Models(ctx)
		return agentsMsg(func(*Model, *agentsScreen) tea.Cmd {
			f.models = models
			return nil
		})
	}
}

func (f *agentForm) paste(text string) {
	switch f.row {
	case formPrompt:
		f.prompt.InsertText(text)
	case formFolder:
		f.folder.InsertText(oneLine(text))
	case formModel:
		f.search, f.model = f.search+oneLine(text), 1
	}
}

// fitting are the models the search leaves.
func (f *agentForm) fitting() []ModelOption {
	var out []ModelOption
	for _, o := range f.models {
		if strings.Contains(strings.ToLower(o.ID+" "+o.Label), strings.ToLower(f.search)) {
			out = append(out, o)
		}
	}
	return out
}

func (f *agentForm) chosenModel() string {
	if fit := f.fitting(); f.model > 0 && f.model <= len(fit) {
		return fit[f.model-1].ID
	}
	return ""
}

func (f *agentForm) key(m *Model, s *agentsScreen, msg tea.KeyPressMsg) tea.Cmd {
	key := strokeOf(msg)
	if f.starting {
		return nil
	}
	f.refused = ""
	move := func(by int) { f.row = (f.row + by + formRows) % formRows }
	switch key {
	case "esc", "ctrl+c":
		s.form = nil
		return s.look(m)
	case "tab":
		move(1)
		return nil
	case "shift+tab":
		move(-1)
		return nil
	}
	if f.row == formPrompt {
		switch f.prompt.HandleKey(msg) {
		case textedit.Submit:
			return f.start(m, s)
		case textedit.HistoryNext:
			move(1)
		}
		return nil
	}
	turn := map[string]int{"left": -1, "right": 1, "space": 1}[key]
	switch {
	case key == "enter":
		return f.start(m, s)
	case key == "up":
		move(-1)
	case key == "down":
		move(1)
	case f.row == formFolder:
		f.folder.HandleKey(msg)
	case f.row == formModel && turn != 0:
		f.model = step(f.model, turn, len(f.fitting())+1)
	case f.row == formModel && key == "backspace":
		if r := []rune(f.search); len(r) > 0 {
			f.search = string(r[:len(r)-1])
		}
		f.model = min(len(f.search), 1)
	case f.row == formModel:
		if msg.Text != "" {
			f.search, f.model = f.search+msg.Text, 1
		}
	case f.row == formMode && turn != 0:
		f.mode = (f.mode + turn + len(formModes)) % len(formModes)
	case f.row == formWorktree && turn != 0:
		f.worktree = !f.worktree
	}
	return nil
}

func (f *agentForm) start(m *Model, s *agentsScreen) tea.Cmd {
	n := NewAgent{Prompt: strings.TrimSpace(f.prompt.Expanded()), Folder: strings.TrimSpace(f.folder.Value()), Model: f.chosenModel(), Mode: formModes[f.mode].name, Worktree: f.worktree}
	if home := homeDir(); home != "" && (n.Folder == "~" || strings.HasPrefix(n.Folder, "~/") || strings.HasPrefix(n.Folder, `~\`)) {
		n.Folder = home + n.Folder[1:]
	}
	switch {
	case n.Prompt == "":
		f.row, f.refused = formPrompt, "Say what it shall do"
		return nil
	case f.model > 0 && n.Model == "":
		f.row, f.refused = formModel, "No model is called that"
		return nil
	}
	f.starting = true
	ctx := m.ctx
	return func() tea.Msg {
		r, err := s.from.Begin(ctx, n)
		return agentsMsg(func(m *Model, s *agentsScreen) tea.Cmd {
			f.starting = false
			if err != nil {
				f.refused = err.Error()
				return nil
			}
			s.form, s.chosen, s.filter = nil, r.ID, ""
			if _, known := s.row(r.ID); !known {
				s.all = append(slices.Clone(s.all), r)
			}
			return s.look(m)
		})
	}
}

func (f *agentForm) view(m *Model, width, height int) []string {
	t := m.theme
	g := t.Glyphs
	out := []string{" " + t.Fg(t.Palette.Text).Bold(true).Render("A new agent in the background"), ""}
	label := func(row int, text string) string {
		if row == f.row {
			return " " + t.Fg(t.Palette.Suggestion).Render(g.Pointer+" "+padRight(text, 10))
		}
		return "   " + t.Dim().Render(padRight(text, 10))
	}
	field := func(row int, text string, e *textedit.Editor, placeholder string) {
		var lines []string
		if row == f.row {
			lines = m.typed(e, width-15, placeholder)
		} else if e.Empty() {
			lines = []string{t.Faint().Render(placeholder)}
		} else {
			lines = wrapPlain(e.Value(), width-15)
		}
		const most = 8
		if n := len(lines) - most; n > 0 {
			lines = lines[n:]
		}
		for i, line := range lines {
			if i == 0 {
				out = append(out, label(row, text)+line)
			} else {
				out = append(out, strings.Repeat(" ", 13)+line)
			}
		}
	}
	choice := func(row int, text, value string) {
		if row == f.row {
			value = t.Fg(t.Palette.Suggestion).Render(value)
		}
		out = append(out, label(row, text)+ansi.Truncate(value, max(width-15, 8), g.Ellipsis))
	}
	field(formPrompt, "Task", f.prompt, "What shall it do?")
	out = append(out, "")
	field(formFolder, "Folder", f.folder, "where it works")
	model := firstOf(f.chosenModel(), "as in your settings")
	if f.model > 0 && f.chosenModel() == "" {
		model = "none is called that"
	}
	choice(formModel, "Model", model)
	if f.row == formModel {
		hint := "left and right to choose, letters to search"
		if f.search != "" {
			hint = fmt.Sprintf("%q fits %d", f.search, len(f.fitting()))
		}
		out = append(out, strings.Repeat(" ", 13)+t.Faint().Render(hint))
	}
	choice(formMode, "Mode", formModes[f.mode].label)
	box := g.Box + " no, it works in the folder itself"
	if f.worktree {
		box = g.BoxChecked + " yes, a git worktree on a branch of its own"
	}
	choice(formWorktree, "Worktree", box)
	out = append(out, "")
	switch {
	case f.starting:
		out = append(out, "   "+t.Fg(t.Palette.Accent).Render("Starting it"+g.Ellipsis))
	case f.refused != "":
		for _, line := range wrapPlain(f.refused, max(width-6, 10)) {
			out = append(out, "   "+t.Fg(t.Palette.Error).Render(printableLine(line)))
		}
	default:
		out = append(out, "   "+t.Dim().Render("It asks you when it needs something, and waits."))
	}
	sep := " " + g.Separator + " "
	out = append(out, "", "   "+t.Dim().Render("enter start"+sep+"tab next field"+sep+"alt+enter new line"+sep+"esc cancel"))
	return out[:min(len(out), height)]
}

// leaveBehind is /background: the program ends and the conversation goes on without it.
func (m *Model) leaveBehind(line, prompt string) tea.Cmd {
	if m.visiting {
		// It is another process's already.
		if prompt == "" {
			return m.quit()
		}
		return tea.Sequence(m.send(Prompt{Text: prompt}, prompt), func() tea.Msg { return thenMsg((*Model).quit) })
	}
	if m.session.ID == "" || prompt == "" && !m.hasPrompted() {
		return m.answer(line, "There is nothing to go on with yet. Say what it shall do: /background run all tests and repair what fails")
	}
	m.options.Leave(prompt)
	return m.quit()
}
