package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

func (m *Model) renderContext(width int, expanded bool) renderContext {
	background := ""
	if _, ok := m.backend.(JobKeeper); ok {
		background = m.keyFor("Task", "task:background")
		if background == "ctrl+b" && m.options.Platform == "" && os.Getenv("TMUX") != "" {
			// tmux keeps the first for itself.
			background = "ctrl+b ctrl+b"
		}
	}
	return renderContext{
		width:        width,
		theme:        m.theme,
		look:         m.look,
		md:           m.md,
		cwd:          m.cwdForDisplay(),
		expanded:     expanded,
		detailed:     expanded,
		verbose:      m.prefs.Verbose,
		showThinking: m.prefs.ShowThinking,
		blink:        m.still() || m.frame%10 < 6,
		background:   background,
		asking:       blocking(m.dialog),
		now:          m.now(),
		agentName:    m.options.AgentName,
		header:       m.header(),
		flat:         m.screenReader(),
	}
}

func (m *Model) header() header {
	h := header{name: m.options.AgentName, version: m.options.Version, model: m.modelName(), effort: m.session.Effort, account: m.session.Account, folder: shortPath(m.cwdForDisplay()), branch: m.branch}
	if h.version != "" && h.version[0] >= '0' && h.version[0] <= '9' {
		h.version = "v" + h.version
	}
	if h.account == "" && m.session.Server != "" {
		h.account = m.session.Server
	}
	return h
}

func (m *Model) cwdForDisplay() string {
	if m.session.Cwd != "" {
		return m.session.Cwd
	}
	return m.options.Cwd
}

// drawn is where the last frame put its parts, which is how a click finds what it hit.
type drawn struct {
	// screen is every row as it was drawn, for the selection.
	screen []string
	// rows is the transcript's window and entries the item each of its rows belongs to; first and
	// firstRow are the place the window began at.
	rows            []string
	entries         []int
	first, firstRow int
	// prompt is the first row of the input, promptRows how many it has, promptTop the first of the
	// input's own rows that is shown, promptCol where its text begins.
	prompt, promptRows, promptTop, promptCol int
	// dialog is the first row of the open dialog.
	dialog int
}

// transcript is the conversation as the main screen shows it.
type transcript struct {
	items   []*item
	ctx     renderContext
	running bool
}

func (s transcript) count() int { return len(s.items) }
func (s transcript) lines(i int) []string {
	return s.items[i].render(s.ctx, s.running && i == len(s.items)-1)
}

func (m *Model) transcript() source {
	ctx := m.renderContext(m.width, false)
	if m.focusView {
		return m.focused(ctx)
	}
	return transcript{items: m.items, ctx: ctx, running: m.running}
}

// entriesOf is a source of lines that are ready.
type entriesOf [][]string

func (s entriesOf) count() int           { return len(s) }
func (s entriesOf) lines(i int) []string { return s[i] }

// focused is the focus view: the last prompt, one line about what was done, and the answer.
func (m *Model) focused(ctx renderContext) source {
	from := 0
	for i, b := range m.blocks {
		if b.kind == blockUser {
			from = i
		}
	}
	var done []*toolCall
	var answer, last *block
	added, removed, files := 0, 0, map[string]bool{}
	for _, b := range m.blocks[from:] {
		switch b.kind {
		case blockTool:
			done = append(done, b.tool)
			for _, c := range b.tool.change {
				a, r := changeCount(c)
				added, removed, files[c.Path] = added+a, removed+r, true
			}
		case blockAssistant:
			answer = b
		case blockDone, blockInterrupted, blockNotice:
			last = b
		}
	}
	out := entriesOf{m.blocks[from].render(ctx)}
	summary := tally(done)
	if len(files) > 0 {
		if summary != "" {
			summary += ", "
		}
		summary += fmt.Sprintf("changed %d %s (+%d -%d)", len(files), plural(len(files), "file", "files"), added, removed)
	}
	if summary != "" {
		out = append(out, []string{"  " + m.theme.Dim().Render(ansi.Truncate(capital(summary), max(ctx.width-2, 8), m.theme.Glyphs.Ellipsis))})
	}
	for _, b := range []*block{answer, last} {
		if b != nil {
			out = append(out, b.render(ctx))
		}
	}
	return out
}

// View draws the frame: the transcript filling the window, and the live area pinned under it.
func (m *Model) View() tea.View {
	if m.quitting {
		return tea.NewView("")
	}
	if m.width == 0 || m.height == 0 {
		v := tea.NewView("")
		v.AltScreen = !m.inline()
		return v
	}
	if m.agents != nil {
		return m.agents.view(m)
	}
	if m.pager != nil {
		m.drawn.screen = m.fitted(m.pager.view(m))
		v := tea.NewView(strings.Join(m.highlight(m.drawn.screen), "\n"))
		v.AltScreen = true
		v.MouseMode = tea.MouseModeAllMotion
		v.WindowTitle = m.windowTitle()
		return v
	}
	if !m.viewed {
		m.viewed, m.viewedAt = true, time.Now()
	}
	bottom, cursorRow, cursorCol := m.bottom()
	below := len(bottom)
	if over := len(bottom) - m.height; over > 0 {
		// A window too small for all of it keeps the end, where the choice and the cursor are.
		bottom, cursorRow = bottom[over:], cursorRow-over
		m.drawn.prompt -= over
	}
	var lines []string
	if m.inline() {
		lines = m.liveLines(max(m.height-len(bottom)-1, 1))
	} else if room := m.height - len(bottom); room > 0 {
		lines = m.transcriptWindow(room)
	} else {
		m.drawn.entries = nil // a dialog as high as the window leaves nothing of it to click on
	}
	top := len(lines)
	m.drawn.prompt += top
	m.drawn.screen = m.fitted(append(lines, bottom...))
	m.drawn.dialog = len(m.drawn.screen) - below + 1
	v := tea.NewView(strings.Join(m.highlight(m.drawn.screen), "\n"))
	v.AltScreen = !m.inline()
	if !m.inline() {
		// Mouse reporting gives the wheel to the transcript. It takes plain drag-selection from the
		// terminal, which is why the help names Shift+drag, the override every terminal honours. Moves
		// without a button are wanted too: what can be clicked shows it under the mouse.
		v.MouseMode = tea.MouseModeAllMotion
	}
	v.ReportFocus = true
	// For the key that is held while one speaks. Asked for only then: not every terminal does it well.
	v.KeyboardEnhancements.ReportEventTypes = m.voice.ready.Condition == feature.Ready
	v.WindowTitle = m.windowTitle()
	v.ProgramStatus = m.programStatus()
	if m.running && progressBars() {
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarIndeterminate, 0)
	}
	if cursorRow >= 0 && m.focus {
		c := tea.NewCursor(cursorCol, top+cursorRow)
		c.Blink = false
		c.Shape = tea.CursorBar
		if mode := m.editor.VimMode(); mode != "" && mode != "INSERT" {
			c.Shape = tea.CursorBlock
		}
		v.Cursor = c
	}
	return v
}

// fitted cuts every row to the window. The parts are drawn to fit; this is for the row that was not,
// since one that wraps pushes the whole frame up by a line.
//
// Every row of the screen passes here, so this is also where control sequences end that came with
// somebody else's text: a command, a title, a file's name. Those that take untrusted text clean it
// where they can; this holds for the one that forgot.
func (m *Model) fitted(rows []string) []string {
	for i, row := range rows {
		row = onlyStyle(row)
		rows[i] = row
		if len(row) > m.width && ansi.StringWidth(row) > m.width {
			rows[i] = ansi.Truncate(row, m.width, "")
		}
	}
	return rows
}

// progressBars reports the terminals that draw OSC 9;4 as progress. Others read every OSC 9 as a
// notification and would pop one up at each turn.
func progressBars() bool {
	if os.Getenv("TMUX") != "" {
		return false
	}
	return os.Getenv("WT_SESSION") != "" || os.Getenv("ConEmuANSI") == "ON" || os.Getenv("TERM_PROGRAM") == "ghostty"
}

// programStatus tells a terminal that asks what this program is doing, for its tab or its overview.
func (m *Model) programStatus() *tea.ProgramStatus {
	s := &tea.ProgramStatus{State: tea.ProgramStateIdle}
	switch m.dialog.(type) {
	case *permissionDialog, *planDialog:
		s.State, s.Kind = tea.ProgramStateBlocked, tea.ProgramStatusKindPermission
		return s
	case *questionDialog:
		s.State, s.Kind = tea.ProgramStateBlocked, tea.ProgramStatusKindQuestion
		return s
	}
	if m.running {
		s.State = tea.ProgramStateWorking
	}
	return s
}

func (m *Model) windowTitle() string {
	title := m.session.Title
	if title == "" || title == "New session" {
		title = baseName(m.cwdForDisplay())
	}
	mark := m.theme.Glyphs.Star
	switch {
	case blocking(m.dialog):
		mark = "?"
	case m.running && !m.still():
		mark = m.theme.Glyphs.SpinnerFrame(m.frame / 5)
	}
	return mark + " " + printableLine(title)
}

// transcriptWindow is the part of the transcript in view. A conversation shorter than the window
// starts at its top, as a page does, and the prompt stays at the bottom.
func (m *Model) transcriptWindow(height int) []string {
	s := m.transcript()
	rows, entries := m.port.window(s, height)
	m.drawn.rows, m.drawn.entries = rows, entries
	m.drawn.first, m.drawn.firstRow = m.port.entry, m.port.row
	if m.port.follow {
		m.drawn.first, m.drawn.firstRow = m.port.end(s, height)
	}
	if entry, ok := m.hoveredEntry(entries); ok {
		rows = m.linked(rows, entries, entry)
	}
	if m.port.follow {
		m.unseen = 0
	} else if len(rows) == height {
		label := " " + m.theme.Glyphs.ArrowDown + " Jump to the end"
		if m.unseen > 0 {
			label = fmt.Sprintf(" %s %d new %s", m.theme.Glyphs.ArrowDown, m.unseen, plural(m.unseen, "message", "messages"))
		}
		rows = append([]string(nil), rows...)
		rows[height-1] = m.theme.Fg(m.theme.Palette.Suggestion).Render(label) + m.theme.Faint().Render(" "+m.theme.Glyphs.Separator+" ctrl+end")
		m.drawn.entries[height-1] = jumpRow
	}
	for len(rows) < height {
		rows = append(rows, "")
	}
	return rows
}

// jumpRow marks the row of the window that offers the way back to the end.
const jumpRow = -1

// liveLines is what the inline view draws above the prompt: the items not yet committed to the
// scrollback, cut to their last lines so the live region stays shorter than the window. A live
// region taller than the window forces the terminal to scroll a redraw, which loses scrollback.
func (m *Model) liveLines(limit int) []string {
	ctx := m.renderContext(m.width, false)
	var lines []string
	for i := m.committed; i < len(m.items); i++ {
		it := m.items[i]
		if it.blocks[0].kind == blockWelcome {
			// The banner is printed straight into the scrollback a moment after start and never
			// drawn live: inserting it above a frame that already fills most of the window trips
			// Bubble Tea's inline renderer, which then leaves the banner's top rows behind twice.
			continue
		}
		rendered := it.render(ctx, m.running && i == len(m.items)-1)
		if printed := it.blocks[0].printed; printed > 0 {
			rendered = rendered[min(printed, len(rendered)):]
		} else if i > 0 && len(rendered) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, rendered...)
	}
	// Half the window at most: the open block of a streaming answer is usually a paragraph, and a
	// long code block shows its tail until it closes and is printed whole.
	limit = min(limit, max(m.height/2, 6))
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return lines
}

func (m *Model) transcriptHeight() int {
	// Measuring must not move what the mouse goes by.
	kept := m.drawn
	bottom, _, _ := m.bottom()
	m.drawn = kept
	return max(m.height-len(bottom), 1)
}

// bottom is the live area under the transcript: what is going on, then the dialog or the prompt with
// its menu above it, then the footer. It returns where the cursor goes, or -1 when the prompt does
// not have the focus.
func (m *Model) bottom() (lines []string, cursorRow, cursorCol int) {
	cursorRow = -1
	if m.dialog != nil {
		return append([]string{""}, m.dialog.view(m)...), -1, 0
	}
	lines = append(lines, m.statusRows()...)
	lines = append(lines, m.queueRows()...)
	lines = append(lines, m.installRow()...)
	lines = append(lines, m.talkRows()...)
	switch menu := m.completionRows(); {
	case len(menu) > 0:
		lines = append(append(lines, ""), menu...)
	default:
		if m.showsGoal() && len(lines) == 0 {
			lines = append(lines, "")
		}
		lines = append(lines, m.goalRow(m.slotRow()))
	}
	box, row, col := m.promptBox()
	cursorRow, cursorCol = len(lines)+row, col
	m.drawn.prompt = len(lines) + m.drawn.prompt
	lines = append(lines, box...)
	if m.help {
		lines = append(lines, m.helpRows()...)
		return lines, cursorRow, cursorCol
	}
	pad := 2
	if m.prefs.StatusLine != nil && m.prefs.StatusLine.Padding > 0 {
		pad = m.prefs.StatusLine.Padding
	}
	for _, line := range m.status.lines {
		lines = append(lines, strings.Repeat(" ", pad)+ansi.Truncate(line, max(m.width-pad, 1), m.theme.Glyphs.Ellipsis))
	}
	return append(lines, m.footerRow()), cursorRow, cursorCol
}

// statusRows are the spinner's line and what stands under it: the todo list, a request being tried
// again, or a tip.
func (m *Model) statusRows() []string {
	t := m.theme
	g := t.Glyphs
	sep := " " + g.Separator + " "
	fit := func(s string) string { return ansi.Truncate(s, m.width, g.Ellipsis) }
	below := func(style lipgloss.Style, s string) string {
		return hangPrefix(renderContext{theme: t}) + style.Render(ansi.Truncate(s, max(m.width-resultIndent, 8), g.Ellipsis))
	}
	var out []string
	switch {
	case m.running && m.waitingDevice != "" && m.conn == Online:
		out = append(out, "", fit(t.Fg(t.Palette.Warning).Render(g.Pause+" Waiting for "+m.waitingDevice+" to reconnect"+g.Ellipsis+" turn paused")),
			below(t.Dim(), "its tools run there"+sep+"esc to stop"))
		return out
	case m.running && m.conn == Reconnecting:
		detail := fmt.Sprintf("attempt %d", m.connAttempt)
		if m.connRetry > 0 {
			detail += sep + "next in " + formatElapsed(m.connRetry)
		}
		out = append(out, "", fit(t.Fg(t.Palette.Warning).Render(g.Pause+" Reconnecting"+g.Ellipsis+" turn paused")),
			below(t.Dim(), detail+sep+"the server keeps the turn"))
		return out
	case m.compacting:
		out = append(out, "", fit(m.spin()+" "+m.shimmer("Summarising the conversation"+g.Ellipsis, m.frame)+t.Dim().Render(" ("+formatElapsed(m.now().Sub(m.compactAt))+")")))
		return out
	case m.running:
		out = append(out, "", fit(m.spin()+" "+m.shimmer(m.verb[0]+g.Ellipsis, m.frame)+t.Dim().Render(m.turnDetail())))
	}
	todos := m.showTodo && len(m.todos) > 0 && (m.running || m.todosOpen())
	switch {
	case m.retry != nil:
		reason := map[string]string{"overloaded": "The model is overloaded", "rate_limited": "The model's limit is reached"}[m.retry.Reason]
		line := firstOf(reason, oneLine(m.retry.Message), "The request failed")
		if left := m.retry.In - m.now().Sub(m.retryAt); left > 0 {
			line += sep + "trying again in " + formatElapsed(left+time.Second-1)
		} else {
			line += sep + "trying again"
		}
		out = append(out, below(t.Fg(t.Palette.Warning), line+fmt.Sprintf("%sattempt %d of %d", sep, m.retry.Attempt, m.retry.Max)))
	case todos:
		done := 0
		for _, item := range m.todos {
			if item.Status == TodoDone {
				done++
			}
		}
		count := t.Faint().Render(fmt.Sprintf("%d of %d done", done, len(m.todos)))
		idle := len(out) == 0
		if idle {
			// With no spinner to hang from, the list says itself what it is.
			out = append(out, "", strings.Repeat(" ", gutter)+t.Dim().Render("Left to do"+sep)+count)
		}
		shown := visibleTodos(m.todos, 5)
		out = append(out, drawTodoLines(m.renderContext(m.width, false), shown, resultIndent, true)...)
		if len(m.todos) > len(shown) && !idle {
			out = append(out, strings.Repeat(" ", resultIndent)+count)
		}
	case m.running && m.prefs.TipsOn() && m.now().Sub(m.turnStart) >= 4*time.Second:
		out = append(out, below(t.Faint(), "Tip: "+m.tip))
	}
	return out
}

// turnDetail is the bracket after the verb. It comes after two seconds: most turns that short have
// nothing to say, and text that appears only to go is a flicker.
func (m *Model) turnDetail() string {
	elapsed := m.now().Sub(m.turnStart)
	if elapsed < 2*time.Second {
		return ""
	}
	sep := " " + m.theme.Glyphs.Separator + " "
	detail := formatElapsed(elapsed)
	if tokens := max(m.turnTokens, m.turnChars/4); tokens > 0 {
		detail += sep + m.theme.Glyphs.ArrowDown + " " + formatTokens(tokens) + " tokens"
	}
	switch {
	case !m.thinkingAt.IsZero():
		detail += sep + "thinking"
	case m.thoughtFor >= time.Second:
		detail += sep + "thought for " + formatElapsed(m.thoughtFor)
	}
	return " (" + detail + ")"
}

func (m *Model) todosOpen() bool {
	for _, item := range m.todos {
		if item.Status != TodoDone {
			return true
		}
	}
	return false
}

// visibleTodos picks n items around the active one, so the panel shows what is happening now rather
// than the first five of a long list.
func visibleTodos(items []Todo, n int) []Todo {
	if len(items) <= n {
		return items
	}
	active := len(items) - 1
	for i, item := range items {
		if item.Status != TodoDone {
			active = i
			break
		}
	}
	start := max(min(active-1, len(items)-n), 0)
	return items[start : start+n]
}

// queueRows are the messages the agent has not read yet.
func (m *Model) queueRows() []string {
	t := m.theme
	g := t.Glyphs
	var out []string
	for i, q := range m.queue {
		if i == 0 {
			out = append(out, "")
		}
		if i == 4 && len(m.queue) > 5 {
			out = append(out, t.Faint().Render(fmt.Sprintf("  %s and %d more", g.Ellipsis, len(m.queue)-i)))
			break
		}
		out = append(out, t.Dim().Render(g.Prompt+" "+ansi.Truncate(oneLine(q.Text), max(m.width-2, 8), g.Ellipsis)))
		if i+1 < len(m.queue) && m.queue[i+1].Mode == q.Mode {
			continue
		}
		when := "read at the next step"
		if q.Mode == SendQueue {
			when = "after this turn"
		}
		out = append(out, hangPrefix(renderContext{theme: t})+t.Faint().Render(ansi.Truncate("Queued "+g.Separator+" "+when+" "+g.Separator+" ctrl+x ctrl+s to send now", max(m.width-resultIndent, 8), g.Ellipsis)))
	}
	return out
}

// slotRow is the one short hint at the right above the prompt, or a blank row.
func (m *Model) slotRow() string {
	t := m.theme
	text := ""
	switch {
	case m.chord != "":
		text = m.chord + " " + t.Glyphs.Ellipsis
	case m.slot != "":
		text = m.slot
	case m.stash != nil:
		text = "a draft is put aside until you send this " + t.Glyphs.Separator + " " + m.keyFor("Chat", "chat:stash") + " on an empty prompt brings it back"
	case len(m.attached) > 0:
		text = fmt.Sprintf("%s goes with the next message", attachedNames(m.attached))
	case !m.hasPrompted() && m.session.Effort != "":
		text = m.effortDial(m.session.Effort) + " " + m.session.Effort + " " + t.Glyphs.Separator + " /effort"
	}
	if text == "" {
		return ""
	}
	text = ansi.Truncate(text, max(m.width-2, 1), t.Glyphs.Ellipsis)
	return strings.Repeat(" ", max(m.width-ansi.StringWidth(text)-1, 0)) + t.Faint().Render(text)
}

func attachedNames(notes []ContextNote) string {
	var names []string
	for _, n := range notes {
		if n.Title == shellInputTitle {
			names = append(names, "the output of "+oneLine(n.Text))
		} else if n.Title != shellOutputTitle {
			names = append(names, n.Title)
		}
	}
	return strings.Join(names, ", ")
}

func (m *Model) efforts() []string {
	for _, o := range m.models {
		if o.ID == m.session.Model {
			return o.Efforts
		}
	}
	return nil
}

func (m *Model) effortDial(effort string) string {
	levels := m.efforts()
	for i, e := range levels {
		if e == effort {
			return m.theme.Glyphs.Level(i, len(levels))
		}
	}
	return m.theme.Glyphs.Level(1, 3)
}

// The kinds of text the prompt colours, beyond those the editor marks itself.
const (
	kindMention = textedit.KindUser + iota
	kindCommand
)

// promptMarks finds the files, the command and the skills named in the prompt.
func (m *Model) promptMarks() []textedit.Mark {
	if m.shell {
		return nil
	}
	var marks []textedit.Mark
	runes := []rune(m.editor.Value())
	for i := 0; i < len(runes); i++ {
		if i > 0 && runes[i-1] != ' ' && runes[i-1] != '\n' {
			continue
		}
		if runes[i] != '@' && runes[i] != '/' {
			continue
		}
		j := i
		for j < len(runes) && runes[j] != ' ' && runes[j] != '\n' {
			j++
		}
		switch word := string(runes[i:j]); {
		case runes[i] == '@' && j-i > 1:
			marks = append(marks, textedit.Mark{Start: i, End: j, Kind: kindMention})
		case runes[i] == '/' && j-i > 1:
			if c, ok := m.findCommand(word[1:]); ok && (i == 0 || c.Source == CommandSkill) {
				marks = append(marks, textedit.Mark{Start: i, End: j, Kind: kindCommand})
			}
		}
	}
	return marks
}

func (m *Model) drawSpans(spans []textedit.Span) string {
	t := m.theme
	var b strings.Builder
	for _, s := range spans {
		style := t.Fg(t.Palette.Text)
		switch s.Kind {
		case textedit.KindToken, kindMention, kindCommand:
			style = t.Fg(t.Palette.Suggestion)
		case textedit.KindSelected:
			style = t.Bg(t.Palette.Selection).Foreground(t.Palette.Text)
			if t.Plain || t.Palette.Selection == nil {
				style = t.Style().Reverse(true)
			}
		}
		b.WriteString(style.Render(s.Text))
	}
	return b.String()
}

// typed draws a text field inside a dialog, with a cursor of its own: the terminal has one cursor, and
// it belongs to the prompt.
func (m *Model) typed(e *textedit.Editor, width int, placeholder string) []string {
	t := m.theme
	width = max(width, 4)
	caret := t.Style().Reverse(true)
	if e.Empty() {
		first, rest := " ", ""
		if placeholder != "" {
			r := []rune(ansi.Truncate(placeholder, width, t.Glyphs.Ellipsis))
			first, rest = string(r[:1]), string(r[1:])
		}
		return []string{caret.Render(first) + t.Faint().Render(rest)}
	}
	spans, row, col := e.Spans(width, nil)
	var out []string
	for i, s := range spans {
		line := m.drawSpans(s)
		if i == row {
			under := ansi.Strip(ansi.Cut(line, col, col+1))
			if under == "" {
				under = " "
			}
			line = ansi.Cut(line, 0, col) + caret.Render(under) + ansi.Cut(line, col+1, width+1)
		}
		out = append(out, line)
	}
	return out
}

// rule is a line across the window in a colour, with a label near its right end.
func (m *Model) rule(shade *lipgloss.Style, label string) string {
	dash := m.theme.Glyphs.Rule
	if shade == nil {
		// Nothing to warn of: the product's own colours.
		if label == "" || m.width < ansi.StringWidth(label)+12 {
			return m.theme.Glow(strings.Repeat(dash, m.width))
		}
		at := m.width - ansi.StringWidth(label) - 5
		return m.theme.GlowPart(strings.Repeat(dash, at), 0, m.width) + " " + m.theme.GlowPart(label, at+1, m.width) + " " + m.theme.GlowPart(strings.Repeat(dash, 3), m.width-3, m.width)
	}
	if label == "" || m.width < ansi.StringWidth(label)+12 {
		return shade.Render(strings.Repeat(dash, m.width))
	}
	return shade.Render(strings.Repeat(dash, m.width-ansi.StringWidth(label)-5)) + " " + shade.Render(label) + " " + shade.Render(strings.Repeat(dash, 3))
}

// promptShade is the colour of the prompt's rules in a mode that has one; nil is the ordinary state.
func (m *Model) promptShade() *lipgloss.Style {
	t := m.theme
	shade := t.Style()
	switch {
	case m.shell:
		shade = t.Fg(t.Palette.ShellBorder)
	case m.guard == GuardAsk:
		shade = t.Fg(t.Palette.Border)
	case m.guard == GuardPlan:
		shade = t.Fg(t.Palette.Plan)
	case m.guard == GuardEdits:
		shade = t.Fg(t.Palette.Edits)
	case m.guard == GuardBypass:
		shade = t.Fg(t.Palette.Bypass)
	default:
		return nil
	}
	return &shade
}

// promptBox is the input between its two rules, and where the cursor sits in it.
func (m *Model) promptBox() (lines []string, cursorRow, cursorCol int) {
	t := m.theme
	marker, mark := t.Glyphs.Prompt, t.Fg(t.Palette.Accent).Bold(true)
	if m.shell {
		marker, mark = t.Glyphs.Bang, t.Fg(t.Palette.ShellBorder)
	}
	if m.running && !m.shell {
		mark = t.Dim()
	}
	const indent = 2
	// The last column stays free: the cursor after a full row needs a place to stand.
	width := max(m.width-indent-1, 4)
	rows, row, col := m.editor.Spans(width, m.promptMarks())
	// A long prompt shows the part around the cursor and leaves the conversation some room.
	limit, top := max(m.height/3, 3), 0
	if len(rows) > limit {
		top = min(max(row-limit+1, 0), len(rows)-limit)
		rows = rows[top : top+limit]
	}
	var body []string
	for i, spans := range rows {
		lead := strings.Repeat(" ", indent)
		if i == 0 {
			lead = mark.Render(marker) + " "
		}
		line := m.drawSpans(spans)
		if i == 0 && m.editor.Empty() {
			line = t.Faint().Render(ansi.Truncate(m.placeholder(), width, t.Glyphs.Ellipsis))
		}
		if i == len(rows)-1 {
			if ghost := m.argumentHint(); ghost != "" {
				line += t.Faint().Render(ansi.Truncate(ghost, max(width-ansi.StringWidth(line), 0), ""))
			}
		}
		body = append(body, lead+line)
	}
	cursorRow, cursorCol = row-top, indent+col
	m.drawn.prompt, m.drawn.promptRows, m.drawn.promptTop, m.drawn.promptCol = 0, len(body), top, indent
	if m.screenReader() {
		return body, cursorRow, cursorCol
	}
	label := ""
	if m.named {
		label = m.session.Title
	}
	shade := m.promptShade()
	lines = append(append(append(lines, m.rule(shade, ansi.Truncate(label, max(m.width/2, 1), t.Glyphs.Ellipsis))), body...), m.rule(shade, ""))
	m.drawn.prompt = 1
	return lines, cursorRow + 1, cursorCol
}

func (m *Model) placeholder() string {
	switch {
	case m.shell:
		return "a command to run in this folder"
	case len(m.queue) > 0:
		return "Press up to edit queued messages"
	case m.running:
		return ""
	case m.suggestion.text != "":
		if m.screenReader() {
			// Nobody hears that it is dim.
			return "suggested, tab to take it: " + m.suggestion.text
		}
		return m.suggestion.text
	case !m.hasPrompted():
		return `Try "explain what this project does"`
	}
	return ""
}

// argumentHint shows what a command takes while nothing has been typed after it.
func (m *Model) argumentHint() string {
	value := m.editor.Value()
	if m.shell || !strings.HasPrefix(value, "/") || strings.ContainsAny(strings.TrimRight(value, " "), " \n") {
		return ""
	}
	c, ok := m.findCommand(strings.TrimSpace(value[1:]))
	if !ok || c.Args == "" || m.comp != nil && !strings.HasSuffix(value, " ") {
		return ""
	}
	if strings.HasSuffix(value, " ") {
		return c.Args
	}
	return " " + c.Args
}

func (m *Model) hasPrompted() bool {
	for _, b := range m.blocks {
		if b.kind == blockUser {
			return true
		}
	}
	return false
}

// footerRow is one dim line: what the agent may do, what can be pressed now, and at the right the
// model and the room left in its window.
func (m *Model) footerRow() string {
	t := m.theme
	now := m.now()
	sep := t.Dim().Render(" " + t.Glyphs.Separator + " ")
	switch {
	case m.hint != "" && now.Before(m.hintUntil):
		return "  " + t.Dim().Render(m.hint)
	case m.toast != "" && now.Before(m.toastUntil):
		return "  " + t.Fg(t.Palette.Suggestion).Render(ansi.Truncate(m.toast, max(m.width-2, 1), t.Glyphs.Ellipsis))
	case m.footerFocus:
		return "  " + t.Fg(t.Palette.Suggestion).Render(m.jobsLabel()) + sep + t.Dim().Render("enter to view")
	}
	var parts []string
	switch mode := m.editor.VimMode(); {
	case m.shell:
		parts = append(parts, t.Fg(t.Palette.ShellBorder).Render("! for shell mode"))
	case mode != "" && (mode != "INSERT" || !m.editor.Empty()):
		parts = append(parts, t.Dim().Render("-- "+mode+" --"), m.guardMark())
	default:
		parts = append(parts, m.guardMark())
	}
	if label := m.connLabel(); label != "" {
		parts = append(parts, label)
	}
	if mark := m.remoteMark(); mark != "" {
		parts = append(parts, mark)
	}
	if label := m.jobsLabel(); label != "" {
		parts = append(parts, t.Dim().Render(label), t.Dim().Render("↓ to manage"))
	}
	if waiting := m.asides.label(); waiting != "" {
		parts = append(parts, t.Fg(t.Palette.Suggestion).Render(waiting)+t.Dim().Render(" in /questions"))
	}
	switch {
	case m.shell:
		parts = append(parts, t.Dim().Render("esc to leave"))
	case m.running && !m.editor.Empty():
		parts = append(parts, t.Dim().Render("enter to steer"), t.Dim().Render("tab to queue"))
	case m.running:
		parts = append(parts, t.Dim().Render("esc to interrupt"))
	case m.guard != GuardAsk && m.editor.Empty() && m.hasPrompted():
		parts = append(parts, t.Dim().Render("shift+tab to cycle"))
	case m.editor.Empty():
		parts = append(parts, t.Dim().Render("? for shortcuts"))
	}
	left := "  "
	for i, part := range parts {
		if i > 0 && ansi.StringWidth(left)+ansi.StringWidth(part)+3 > m.width {
			break
		}
		if i > 0 {
			left += sep
		}
		left += part
	}
	return joinEnds(left, m.contextMeter(m.width-ansi.StringWidth(left)-2)+" ", m.width)
}

func (m *Model) jobsLabel() string {
	shells, agents := m.runningJobs(), 0
	for _, b := range m.blocks {
		if b.kind == blockTool && b.tool.agent.Background && b.tool.agent.State == "running" {
			agents++
		}
	}
	var parts []string
	if shells > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", shells, plural(shells, "shell", "shells")))
	}
	if agents > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", agents, plural(agents, "agent", "agents")))
	}
	return strings.Join(parts, ", ")
}

// guardMark is the local guard in a few words, with the sign and the colour of its kind.
func (m *Model) guardMark() string {
	t := m.theme
	g := t.Glyphs
	switch m.guard {
	case GuardAsk:
		return t.Dim().Render(g.Pause + " manual mode on")
	case GuardPlan:
		return t.Fg(t.Palette.Plan).Render(g.Pause + " plan mode on")
	case GuardEdits:
		return t.Fg(t.Palette.Edits).Render(g.Play + " accept edits on")
	case GuardBypass:
		return t.Fg(t.Palette.Bypass).Render(g.Play + " bypass permissions on")
	}
	return t.Fg(t.Palette.Auto).Render(g.Play + " auto mode on")
}

// gaugeCells is the length of the meter of the window.
const gaugeCells = 6

// contextMeter names the model, what the conversation has cost and how much room is left in its
// window, louder as that runs out. In a narrow window the less telling parts give way.
func (m *Model) contextMeter(room int) string {
	t := m.theme
	sep := t.Faint().Render(" " + t.Glyphs.Separator + " ")
	var model, effort, cost, gauge string
	if name := m.modelName(); name != "" {
		model = t.Fg(t.Palette.Code).Render(name)
		if m.session.Effort != "" {
			effort = t.Dim().Render(m.session.Effort)
		}
	}
	if m.usage.CostUSD >= 0.01 {
		cost = t.Dim().Render(fmt.Sprintf("$%.2f", m.usage.CostUSD))
	}
	if m.usage.ContextWindow > 0 {
		left := max(100-m.usage.ContextTokens*100/m.usage.ContextWindow, 0)
		switch {
		case left <= 10:
			return t.Fg(t.Palette.Error).Render(fmt.Sprintf("%d%% of the window left %s /compact", left, t.Glyphs.Separator))
		case left <= 20:
			return t.Fg(t.Palette.Warning).Render(fmt.Sprintf("%d%% of the window left", left))
		}
		gauge = t.Dim().Render(fmt.Sprintf("%d%% left", left))
		if !m.screenReader() {
			full := min((left*gaugeCells+50)/100, gaugeCells)
			gauge = t.Fg(t.Palette.Accent).Render(strings.Repeat(t.Glyphs.Gauge[0], full)) + t.Faint().Render(strings.Repeat(t.Glyphs.Gauge[1], gaugeCells-full)) + " " + gauge
		}
	}
	var line string
	for _, parts := range [][]string{{model, effort, cost, gauge}, {model, effort, gauge}, {model, gauge}, {gauge}} {
		line = ""
		for _, p := range parts {
			if p != "" && line != "" {
				line += sep
			}
			line += p
		}
		if ansi.StringWidth(line) <= room {
			break
		}
	}
	return line
}

// connLabel is the link to the server, when there is something to say about it.
func (m *Model) connLabel() string {
	t := m.theme
	switch m.conn {
	case Online:
		return ""
	case Connecting:
		if m.shut {
			return t.Fg(t.Palette.Warning).Render("nothing open")
		}
		return t.Fg(t.Palette.Warning).Render("connecting" + t.Glyphs.Ellipsis)
	case Reconnecting:
		return t.Fg(t.Palette.Warning).Render("reconnecting" + t.Glyphs.Ellipsis)
	case Unauthorized:
		return t.Fg(t.Palette.Error).Render("signed out " + t.Glyphs.Separator + " /login")
	}
	return t.Fg(t.Palette.Error).Render("offline")
}

// shortPath writes the home folder as ~.
func shortPath(p string) string {
	if home := homeDir(); home != "" && (p == home || strings.HasPrefix(p, home+string(filepath.Separator))) {
		return "~" + p[len(home):]
	}
	return p
}

// joinEnds puts left and right on one row of width, dropping the right side when they do not fit.
func joinEnds(left, right string, width int) string {
	lw, rw := ansi.StringWidth(left), ansi.StringWidth(right)
	if lw+rw+1 > width {
		return ansi.Truncate(left, width, "")
	}
	return left + strings.Repeat(" ", width-lw-rw) + right
}

// helpRows is the `?` panel: in three columns, two or one, as the window allows.
func (m *Model) helpRows() []string {
	t := m.theme
	entries := []string{
		"! for shell mode", "/ for commands", "@ for file paths", "/btw for a side question", "shift+← to select text", `\ then enter for a new line`,
		"esc twice to clear, or rewind", "shift+tab to cycle modes", "ctrl+o for the full transcript", "ctrl+t to toggle todos", "ctrl+r to search prompts", "tab to queue a message",
		"ctrl+v to paste an image", "alt+p to switch model", "ctrl+s to put a draft aside", "ctrl+g to edit in $EDITOR", "ctrl+b to run in background", "/keybindings to customize",
	}
	if key := m.keyFor("Chat", voiceAction); key != "" && m.voice.ready.Condition == feature.Ready {
		entries = slices.Insert(entries, 4, key+" to speak")
	}
	columns := max(min(m.width/32, 3), 1)
	if columns == 2 {
		entries = entries[:16]
	} else if columns == 1 {
		entries = entries[:10]
	}
	perColumn := (len(entries) + columns - 1) / columns
	width := (m.width - 2) / columns
	var out []string
	for row := range perColumn {
		line := "  "
		for c := range columns {
			if i := c*perColumn + row; i < len(entries) {
				line += padRight(ansi.Truncate(entries[i], width-1, t.Glyphs.Ellipsis), width)
			}
		}
		out = append(out, t.Dim().Render(strings.TrimRight(line, " ")))
	}
	return out
}

var homeDirCache = struct {
	value string
	set   bool
}{}

func homeDir() string {
	if !homeDirCache.set {
		homeDirCache.value, _ = os.UserHomeDir()
		homeDirCache.set = true
	}
	return homeDirCache.value
}

// relativeTime is how long ago, in the words of a session list: "25m ago", "3h ago", "2d ago".
func relativeTime(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
}

// blocking reports a dialog the running turn waits on.
func blocking(d dialog) bool {
	switch d.(type) {
	case *permissionDialog, *questionDialog, *planDialog:
		return true
	}
	return false
}
