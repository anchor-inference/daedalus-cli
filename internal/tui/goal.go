package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Goal is what the agent works toward turn after turn, until a judge says that it is reached.
type Goal struct {
	Text  string
	State GoalState
	// Phase is what a running goal does at the moment.
	Phase GoalPhase
	Turns int
	// Worked is the time it ran up to At; while it runs the clock goes on from there.
	Worked  time.Duration
	At      time.Time
	CostUSD float64
	// CostUnknown is true when a model without a known price was used, so CostUSD is too low.
	CostUnknown bool
	Limits      GoalLimits
	// Reason says why it does not run: the limit, the judge's summary, its question.
	Reason string
}

// GoalState says whether a goal runs.
type GoalState string

const (
	GoalRunning GoalState = "running"
	GoalPaused  GoalState = "paused"
	// GoalAsking waits for an answer of the person; their next message goes on with it.
	GoalAsking     GoalState = "asking"
	GoalReached    GoalState = "reached"
	GoalImpossible GoalState = "impossible"
)

// GoalPhase is what happens while a goal runs.
type GoalPhase string

const (
	GoalWorking GoalPhase = "working"
	// GoalWaiting is the judge waiting for what still runs in the background.
	GoalWaiting GoalPhase = "waiting"
	GoalJudging GoalPhase = "judging"
)

// GoalLimits pause a goal when one is used up; zero is no limit.
type GoalLimits struct {
	Turns   int
	Time    time.Duration
	CostUSD float64
	// QuietTurns are turns in a row that called no tool.
	QuietTurns int
}

// GoalChanged is the goal as it now is, nil when there is none.
type GoalChanged struct{ Goal *Goal }

func (GoalChanged) isEvent() {}

// GoalVerdict is what a GoalNote tells.
type GoalVerdict string

const (
	VerdictContinue   GoalVerdict = "continue"
	VerdictReached    GoalVerdict = "reached"
	VerdictImpossible GoalVerdict = "impossible"
	VerdictAsking     GoalVerdict = "asking"
	VerdictPaused     GoalVerdict = "paused"
)

// GoalNote is a line of the transcript: what the judge said after a turn, or why the goal paused.
type GoalNote struct {
	Verdict GoalVerdict
	Text    string
	// Next is the step the agent was given.
	Next        string
	Turns       int
	Worked      time.Duration
	CostUSD     float64
	CostUnknown bool
}

func (GoalNote) isEvent() {}

// GoalKeeper is a backend whose agent can work toward a goal by itself. What becomes of it arrives as
// GoalChanged and GoalNote.
type GoalKeeper interface {
	// SetGoal takes the place of the goal there is, and begins.
	SetGoal(ctx context.Context, goal Prompt) error
	// PauseGoal lets the turn that runs come to its end; Interrupt pauses at once.
	PauseGoal(ctx context.Context) error
	ResumeGoal(ctx context.Context) error
	ClearGoal(ctx context.Context) error
	// LimitGoal changes the limits of the goal there is.
	LimitGoal(ctx context.Context, limits GoalLimits) error
	// UsualGoalLimits are those of the goals to come, which SetUsualGoalLimits keeps.
	UsualGoalLimits() GoalLimits
	SetUsualGoalLimits(ctx context.Context, limits GoalLimits) error
}

func (m *Model) goalRuns() bool { return m.goal != nil && m.goal.State == GoalRunning }

func (m *Model) goalChanged(goal *Goal) tea.Cmd {
	m.goal = goal
	if !m.goalRuns() {
		// The judge's request may have been the one that was tried again.
		m.retry = nil
	}
	if p, ok := m.dialog.(*picker); ok && p.about == goalPanel {
		if goal == nil {
			m.closeDialog()
		} else {
			p.items = m.goalItems()
		}
	}
	return m.tick()
}

// goalNoted puts a note into the transcript. One that comes while the turn still runs waits for its end:
// between two calls it would cut what belongs together.
func (m *Model) goalNoted(note GoalNote, replay bool) tea.Cmd {
	if m.running && !replay {
		m.lateGoalNotes = append(m.lateGoalNotes, note)
		return nil
	}
	m.appendBlock(&block{kind: blockGoal, goal: &note, at: m.now()})
	if replay || note.Verdict == VerdictContinue {
		return nil
	}
	return m.notify(goalHeads[note.Verdict])
}

func (m *Model) showLateGoalNotes() {
	notes := m.lateGoalNotes
	m.lateGoalNotes = nil
	for _, note := range notes {
		m.appendBlock(&block{kind: blockGoal, goal: &note, at: m.now()})
	}
}

var goalHeads = map[GoalVerdict]string{
	VerdictContinue: "Not reached yet", VerdictReached: "Goal reached", VerdictImpossible: "The goal cannot be reached",
	VerdictAsking: "The goal needs your answer", VerdictPaused: "Goal paused",
}

func drawGoalNote(ctx renderContext, n GoalNote) []string {
	t, g := ctx.theme, ctx.theme.Glyphs
	sep := " " + g.Separator + " "
	width := max(ctx.width-resultIndent, 10)
	head := func(mark string, style lipgloss.Style, rest string) string {
		line := style.Render(mark) + " " + style.Bold(n.Verdict != VerdictContinue).Render(goalHeads[n.Verdict])
		if rest != "" {
			line += t.Dim().Render(sep + rest)
		}
		return ansi.Truncate(line, max(ctx.width, 10), g.Ellipsis)
	}
	used := strings.Join(goalUse(n.Turns, n.Worked, n.CostUSD, n.CostUnknown), sep)
	text := t.Fg(t.Palette.Text)
	switch n.Verdict {
	case VerdictReached:
		return append([]string{head(g.Check, t.Fg(t.Palette.Success), used)}, resultLines(ctx, wrapPlain(n.Text, width), text)...)
	case VerdictImpossible:
		return append([]string{head(g.Cross, t.Fg(t.Palette.Error), used)}, resultLines(ctx, wrapPlain(n.Text, width), text)...)
	case VerdictAsking:
		return append([]string{head(g.Bang, t.Fg(t.Palette.Warning), "write it below and the work goes on")}, resultLines(ctx, wrapPlain(n.Text, width), text)...)
	case VerdictPaused:
		return append([]string{head(g.Pause, t.Fg(t.Palette.Warning), n.Text)}, resultLines(ctx, wrapPlain(used+sep+"/goal resume goes on", width), t.Dim())...)
	}
	lines := wrapPlain("Next: "+n.Next, width)
	if most := 3; len(lines) > most && !ctx.detailed && !ctx.expanded {
		lines = append(lines[:most-1:most-1], ansi.Truncate(lines[most-1], max(width-2, 4), "")+" "+g.Ellipsis)
	}
	return append([]string{head(g.Notice, t.Dim(), oneLine(n.Text))}, resultLines(ctx, lines, t.Dim())...)
}

// goalUse is what a goal took: turns, time and money, where money was spent.
func goalUse(turns int, worked time.Duration, cost float64, unknown bool) []string {
	out := []string{fmt.Sprintf("%d %s", turns, plural(turns, "turn", "turns")), formatElapsed(worked)}
	switch {
	case cost > 0 && unknown:
		out = append(out, fmt.Sprintf("more than $%.2f", cost))
	case cost > 0:
		out = append(out, fmt.Sprintf("$%.2f", cost))
	}
	return out
}

func (m *Model) goalWorked() time.Duration {
	worked := m.goal.Worked
	if m.goalRuns() && !m.goal.At.IsZero() {
		worked += max(m.now().Sub(m.goal.At), 0)
	}
	return worked
}

// showsGoal reports whether there is a goal to go on with. One that came to its end stands in the
// transcript.
func (m *Model) showsGoal() bool {
	return m.goal != nil && m.goal.State != GoalReached && m.goal.State != GoalImpossible
}

// goalRow is the line above the prompt while there is a goal, with the hint that would stand there
// without one at its end.
func (m *Model) goalRow(hint string) string {
	if !m.showsGoal() {
		return hint
	}
	t, g := m.theme, m.theme.Glyphs
	sep := " " + g.Separator + " "
	use := goalUse(m.goal.Turns, m.goalWorked(), m.goal.CostUSD, m.goal.CostUnknown)
	mark, parts := t.Fg(t.Palette.Accent).Render(g.Star)+" Goal", use
	switch {
	case m.goal.State == GoalPaused:
		mark, parts = t.Fg(t.Palette.Warning).Render(g.Pause+" Goal paused"), append(use, "/goal resume goes on")
	case m.goal.State == GoalAsking:
		mark, parts = t.Fg(t.Palette.Warning).Render(g.Bang+" Goal waits for your answer"), use
	case m.goal.Phase == GoalJudging:
		mark, parts = m.spin()+" Goal", append(use, "checking whether it is reached"+g.Ellipsis)
	case m.goal.Phase == GoalWaiting:
		mark, parts = m.spin()+" Goal", append(use, "waiting for what runs in the background"+g.Ellipsis)
	}
	row := mark + t.Dim().Render(sep+strings.Join(parts, sep))
	if text := strings.TrimLeft(ansi.Strip(hint), " "); text != "" {
		return joinEnds(ansi.Truncate(row, m.width, g.Ellipsis), t.Faint().Render(text)+" ", m.width)
	}
	if room := m.width - ansi.StringWidth(row) - ansi.StringWidth(sep) - 1; room >= 12 {
		row += t.Faint().Render(sep + ansi.Truncate(oneLine(m.goal.Text), room, g.Ellipsis))
	}
	return ansi.Truncate(row, m.width, g.Ellipsis)
}

// goalCommand is /goal: a goal to set, a word for the one there is, or the panel that shows it.
func (m *Model) goalCommand(line, args string) tea.Cmd {
	keeper := m.backend.(GoalKeeper)
	none := func() tea.Cmd {
		return m.answer(line, "There is no goal. Write one after the command: /goal make the tests of the store pass")
	}
	switch strings.ToLower(args) {
	case "":
		if m.goal == nil {
			return none()
		}
		m.openGoal()
		return m.tick()
	case "pause", "resume", "clear", "stop", "off":
		if m.goal == nil {
			return none()
		}
		word := strings.ToLower(args)
		if word == "stop" || word == "off" {
			word = "clear"
		}
		return m.changeGoal(line, word)
	case "limits":
		if m.goal == nil {
			return m.openUsualGoalLimits()
		}
		return m.openGoalLimits()
	}
	if m.shut {
		return m.answer(line, "Nothing is open to send this to. /model chooses a model, /login adds a provider.")
	}
	goal := Prompt{Text: args, Context: m.attached, ClientID: m.nextID()}
	m.attached = nil
	return tea.Batch(m.call("goal", func(ctx context.Context) error { return keeper.SetGoal(ctx, goal) }), m.commit())
}

// changeGoal does one of pause, resume and clear. What it came to is seen in the line above the prompt
// and in the transcript, so only a clear, which takes both away, is answered.
func (m *Model) changeGoal(line, word string) tea.Cmd {
	keeper := m.backend.(GoalKeeper)
	do := map[string]func(context.Context) error{"pause": keeper.PauseGoal, "resume": keeper.ResumeGoal, "clear": keeper.ClearGoal}[word]
	if word == "clear" {
		return m.side(line, func(ctx context.Context) (string, error) { return "The goal is taken back", do(ctx) })
	}
	return m.call("goal", do)
}

// goalPanel marks the panel of /goal, so that an event can draw it anew.
const goalPanel = "goal"

func (m *Model) openGoal() {
	p := &picker{title: "Goal", about: goalPanel, items: m.goalItems(), numbered: true}
	p.subtitle = m.goal.Text
	if lines := wrapPlain(m.goal.Text, max(m.width-4, 10)); len(lines) > 8 {
		p.subtitle = strings.Join(lines[:8], "\n") + m.theme.Glyphs.Ellipsis
	}
	p.below = func(m *Model, _ *pickItem) []string {
		if m.goal == nil {
			return nil
		}
		t := m.theme
		sep := " " + t.Glyphs.Separator + " "
		state := map[GoalState]string{GoalRunning: "Running", GoalPaused: "Paused", GoalAsking: "Waiting for your answer", GoalReached: "Reached", GoalImpossible: "Cannot be reached"}[m.goal.State]
		out := []string{"", t.Dim().Render(state + sep + strings.Join(goalUse(m.goal.Turns, m.goalWorked(), m.goal.CostUSD, m.goal.CostUnknown), sep))}
		if m.goal.Reason != "" {
			for _, line := range wrapPlain(m.goal.Reason, max(m.width-4, 10)) {
				out = append(out, t.Dim().Render(line))
			}
		}
		return out
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		switch word := item.value.(string); word {
		case "change":
			m.editor.SetValue("/goal " + m.goal.Text)
			return nil
		case "limits":
			return m.openGoalLimits()
		default:
			return m.changeGoal("/goal "+word, word)
		}
	}
	m.dialog = p
}

func (m *Model) goalItems() []pickItem {
	var out []pickItem
	switch m.goal.State {
	case GoalRunning:
		out = append(out, pickItem{label: "Pause", detail: "after the turn that runs; esc stops at once", value: "pause"})
	case GoalPaused, GoalImpossible:
		out = append(out, pickItem{label: "Resume", detail: "with its limits counted anew", value: "resume"})
	case GoalAsking:
		out = append(out, pickItem{label: "Resume", detail: "without an answer", value: "resume"})
	}
	out = append(out, pickItem{label: "Change", detail: "its text, in the prompt; it begins anew", value: "change"})
	if m.goal.State != GoalReached {
		out = append(out, pickItem{label: "Limits", detail: m.describeLimits(m.goal.Limits), value: "limits"})
	}
	return append(out, pickItem{label: "Clear", detail: "the conversation stays as it is", value: "clear"})
}

// describeLimits is "20 turns · 3h · $5.00".
func (m *Model) describeLimits(l GoalLimits) string {
	var out []string
	for _, row := range goalLimitRows {
		if at := row.get(l); at > 0 && row.short {
			out = append(out, row.show(at))
		}
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, " "+m.theme.Glyphs.Separator+" ")
}

// goalLimitRow is one limit, stepped through with the arrows. The last step, 0, is none.
type goalLimitRow struct {
	label string
	short bool
	steps []float64
	show  func(float64) string
	get   func(GoalLimits) float64
	set   func(*GoalLimits, float64)
}

var goalLimitRows = []goalLimitRow{
	{label: "Turns", short: true, steps: []float64{3, 5, 10, 20, 30, 50, 100, 0},
		show: func(v float64) string { return fmt.Sprintf("%g %s", v, plural(int(v), "turn", "turns")) },
		get:  func(l GoalLimits) float64 { return float64(l.Turns) },
		set:  func(l *GoalLimits, v float64) { l.Turns = int(v) }},
	{label: "Time", short: true, steps: []float64{10, 30, 60, 120, 180, 360, 720, 1440, 0},
		show: func(v float64) string {
			if v < 60 {
				return fmt.Sprintf("%g min", v)
			}
			return fmt.Sprintf("%.3g h", v/60)
		},
		get: func(l GoalLimits) float64 { return l.Time.Minutes() },
		set: func(l *GoalLimits, v float64) { l.Time = time.Duration(v * float64(time.Minute)) }},
	{label: "Money, where a model has a price", short: true, steps: []float64{0.5, 1, 2, 5, 10, 20, 50, 100, 0},
		show: func(v float64) string { return fmt.Sprintf("$%.2f", v) },
		get:  func(l GoalLimits) float64 { return l.CostUSD },
		set:  func(l *GoalLimits, v float64) { l.CostUSD = v }},
	{label: "Turns in a row that only talked", steps: []float64{2, 3, 5, 10, 0},
		show: func(v float64) string { return fmt.Sprintf("%g", v) },
		get:  func(l GoalLimits) float64 { return float64(l.QuietTurns) },
		set:  func(l *GoalLimits, v float64) { l.QuietTurns = int(v) }},
}

func (r goalLimitRow) value(l GoalLimits) string {
	if at := r.get(l); at > 0 {
		return r.show(at)
	}
	return "no limit"
}

// next is the step after or before what is chosen, which may be a number of the person's own.
func (r goalLimitRow) next(at float64, delta int) float64 {
	order := func(v float64) float64 {
		if v == 0 {
			return 1e12
		}
		return v
	}
	if delta > 0 {
		for _, s := range r.steps {
			if order(s) > order(at) {
				return s
			}
		}
		return at
	}
	for i := len(r.steps) - 1; i >= 0; i-- {
		if order(r.steps[i]) < order(at) {
			return r.steps[i]
		}
	}
	return at
}

func (m *Model) openGoalLimits() tea.Cmd {
	keeper := m.backend.(GoalKeeper)
	m.pickGoalLimits("Limits of this goal", m.goal.Limits, func(ctx context.Context, l GoalLimits) (string, error) {
		return "This goal pauses after " + m.describeLimits(l), keeper.LimitGoal(ctx, l)
	})
	return nil
}

func (m *Model) openUsualGoalLimits() tea.Cmd {
	keeper := m.backend.(GoalKeeper)
	m.pickGoalLimits("When a goal pauses by itself", keeper.UsualGoalLimits(), func(ctx context.Context, l GoalLimits) (string, error) {
		return "A new goal pauses after " + m.describeLimits(l), keeper.SetUsualGoalLimits(ctx, l)
	})
	return nil
}

func (m *Model) pickGoalLimits(title string, limits GoalLimits, keep func(context.Context, GoalLimits) (string, error)) {
	g := m.theme.Glyphs
	sep := " " + g.Separator + " "
	p := &picker{title: title, subtitle: "Whichever is reached first pauses the goal. You can let it go on, and it counts anew.",
		footer: "←/→ to change" + sep + "enter to keep" + sep + "esc to cancel"}
	for _, row := range goalLimitRows {
		p.items = append(p.items, pickItem{label: row.label, right: row.value(limits), value: row})
	}
	p.side = func(m *Model, item *pickItem, delta int) {
		row := item.value.(goalLimitRow)
		row.set(&limits, row.next(row.get(limits), delta))
		item.right = row.value(limits)
	}
	p.choose = func(m *Model, _ pickItem) tea.Cmd {
		m.closeDialog()
		return m.side("/goal limits", func(ctx context.Context) (string, error) { return keep(ctx, limits) })
	}
	m.dialog = p
}
