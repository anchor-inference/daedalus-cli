package tui

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/diff"
	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

// dialog is anything that takes the prompt's place to ask the person something: a permission
// request, a question, a picker, a panel. They are drawn where the input was, so the transcript above
// stays in view and the eye does not have to travel to an overlay.
type dialog interface {
	view(m *Model) []string
	key(m *Model, msg tea.KeyPressMsg) tea.Cmd
	// cancel is Ctrl+C: what dismissing this dialog means.
	cancel(m *Model) tea.Cmd
	update(m *Model, msg dialogMsg) tea.Cmd
}

// dialogMsg carries an asynchronous result back to the dialog that asked for it.
type dialogMsg struct {
	kind string
	data any
	err  error
	// asker is the dialog that was open when the question was put. A late answer must not land in the
	// one opened since; nil goes to whichever is open.
	asker dialog
}

type paster interface{ paste(string) }

// typingPause is how long a person must have stopped typing before a question may take the prompt's
// place. One that came up under their fingers would be answered by the next letter.
const typingPause = 1200 * time.Millisecond

// askPerson queues something the agent waits for. One is open at a time, in the order they came.
func (m *Model) askPerson(d dialog) {
	if len(m.asks) == 0 && !blocking(m.dialog) {
		m.asked = 0
	}
	m.asks = append(m.asks, d)
	m.asked++
	m.nextAsk()
}

// nextAsk opens the next waiting question, unless something is open or the person is typing or speaking.
func (m *Model) nextAsk() {
	if m.dialog != nil || len(m.asks) == 0 || m.pager != nil {
		return
	}
	if m.voice.spoken != nil || !m.editor.Empty() && m.now().Sub(m.lastKey) < typingPause {
		m.slot = "a question is waiting for you to pause"
		return
	}
	m.slot = ""
	m.dialog = m.asks[0]
	m.asks = m.asks[1:]
	m.comp, m.help = nil, false
}

func (m *Model) closeDialog() {
	m.dialog = nil
	m.nextAsk()
}

// dropAsk closes the questions that match, answered elsewhere or gone with their turn. It reports
// whether the open one was among them.
func (m *Model) dropAsk(match func(dialog) bool) bool {
	kept := m.asks[:0]
	for _, d := range m.asks {
		if !match(d) {
			kept = append(kept, d)
		}
	}
	m.asks = kept
	if m.dialog != nil && match(m.dialog) {
		m.closeDialog()
		return true
	}
	return false
}

// place says which of several waiting questions this is, "2 of 5", or "".
func (m *Model) askPlace() string {
	if m.asked < 2 {
		return ""
	}
	return fmt.Sprintf("%d of %d", m.asked-len(m.asks), m.asked)
}

// boxed draws a question: a rule across the window in its colour, the title with a note at the right,
// and the body indented under it.
func (m *Model) boxed(accent color.Color, title, note string, body []string) []string {
	t := m.theme
	head := " " + t.Fg(accent).Bold(true).Render(title)
	if note != "" {
		head = joinEnds(head, t.Faint().Render(note)+" ", m.width)
	}
	out := []string{head}
	if !m.screenReader() {
		out = []string{t.Fg(accent).Render(strings.Repeat(t.Glyphs.Rule, m.width)), head}
	}
	for _, line := range body {
		out = append(out, " "+line)
	}
	return out
}

func (m *Model) dashes() string {
	return m.theme.Faint().Render(strings.Repeat(m.theme.Glyphs.Dashed, max(m.width-2, 1)))
}

// option draws one numbered row of a choice, with the pointer on the selected one; a label too long
// for the window goes on under itself.
func (m *Model) option(n int, label string, selected bool) []string {
	t := m.theme
	style, lead := t.Fg(t.Palette.Text), "  "
	if selected {
		style, lead = t.Fg(t.Palette.Suggestion), t.Glyphs.Pointer+" "
	}
	number := fmt.Sprintf("%d. ", n)
	var out []string
	for i, line := range wrapPlain(label, max(m.width-4-len(number), 8)) {
		if i == 0 {
			out = append(out, style.Render(lead)+t.Dim().Render(number)+style.Render(line))
			if selected {
				out[0] = style.Render(lead + number + line)
			}
			continue
		}
		out = append(out, strings.Repeat(" ", 2+len(number))+style.Render(line))
	}
	return out
}

// typedOption is an option being written into: what the choice is, then the text.
func (m *Model) typedOption(n int, label string, e *textedit.Editor, placeholder string) []string {
	t := m.theme
	number := fmt.Sprintf("%d. ", n)
	lead := t.Glyphs.Pointer + " " + number + label
	indent := ansi.StringWidth(lead)
	rows := m.typed(e, m.width-indent-3, placeholder)
	for i, row := range rows {
		if i == 0 {
			rows[i] = t.Fg(t.Palette.Suggestion).Render(lead) + row
		} else {
			rows[i] = strings.Repeat(" ", indent) + row
		}
	}
	return rows
}

func (m *Model) hints(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return m.theme.Dim().Render(ansi.Truncate(strings.Join(kept, " "+m.theme.Glyphs.Separator+" "), max(m.width-2, 1), m.theme.Glyphs.Ellipsis))
}

// step moves a cursor without wrapping: on a question whose last answer is No, a wrap would put a
// person who leans on the Down key back on Yes.
func step(cursor, delta, n int) int { return min(max(cursor+delta, 0), max(n-1, 0)) }

// guards are those Shift+Tab goes through.
func (m *Model) guards() []Guard {
	if g, ok := m.backend.(GuardLister); ok {
		return g.Guards()
	}
	return []Guard{GuardAsk, GuardAuto, GuardPlan}
}

func (m *Model) hasGuard(want Guard) bool {
	for _, g := range m.guards() {
		if g == want {
			return true
		}
	}
	return false
}

// permissionDialog asks before a call: what it is, in full, and a numbered answer.
type permissionDialog struct {
	request PermissionRequest
	cursor  int
	// comment is the note opened with Tab on Yes or No; commenting is true while it is open.
	comment    *textedit.Editor
	commenting bool
}

func (m *Model) openPermission(request PermissionRequest) {
	// A file's text and name are somebody else's as much as a command is: a colour the background has
	// hides a line from the person who is asked about it.
	if c := request.Change; c != nil {
		shown := *c
		shown.Path, shown.Before, shown.After = visible(c.Path), Visible(c.Before), Visible(c.After)
		request.Change = &shown
	}
	request.Reason, request.Similar = Visible(request.Reason), Visible(request.Similar)
	m.askPerson(&permissionDialog{request: request, comment: textedit.New()})
}

// permissionChoice is one numbered answer; guard is set for the one that also changes the mode.
type permissionChoice struct {
	label string
	kind  DecisionKind
	guard Guard
	moves bool
}

func (d *permissionDialog) choices(m *Model) []permissionChoice {
	out := []permissionChoice{{label: "Yes", kind: Allow}}
	r := d.request
	// A change of mode helps only against a question this machine asked; the server's policy asks again.
	_, lists := m.backend.(GuardLister)
	local := r.Source == SourceLocal || lists
	switch {
	case r.Change != nil && local && m.guard == GuardAsk && m.hasGuard(GuardEdits):
		out = append(out, permissionChoice{label: "Yes, and accept all edits in this folder from now on (shift+tab)", kind: Allow, guard: GuardEdits, moves: true})
	case r.Similar != "":
		out = append(out, permissionChoice{label: "Yes, and don't ask again for: " + r.Similar, kind: AllowSimilar})
	}
	if r.Change == nil && r.Kind != KindConfirm && lists && m.guard != GuardAuto && m.hasGuard(GuardAuto) {
		out = append(out, permissionChoice{label: "Yes, and switch to auto mode, which decides this kind of thing for you", kind: Allow, guard: GuardAuto, moves: true})
	}
	return append(out, permissionChoice{label: "No", kind: Deny})
}

func (d *permissionDialog) title() string {
	display, _ := toolTitle(d.request.Tool, nil, "")
	switch {
	case d.request.Change != nil && d.request.Change.Before == "":
		return "Create a file"
	case d.request.Change != nil:
		return "Edit a file"
	case d.request.Kind == "handoff":
		return "Your turn"
	case display == "":
		return "Permission"
	case kindOf(d.request.Tool) == kindShell:
		return "Run a command"
	}
	return display
}

// content is what would happen, whole.
func (d *permissionDialog) content(m *Model, width int) []string {
	t := m.theme
	if c := d.request.Change; c != nil {
		if c.Before == "" {
			return codeRows(t, c.Path, c.After, width, 0)
		}
		return diff.Render(t, diff.Source{Path: c.Path, Before: c.Before, After: c.After, Line: c.Line}, diff.Lines(c.Before, c.After), width, 0)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimRight(d.request.Text, "\n"), "\n") {
		for _, row := range wrapPlain(visible(line), width) {
			out = append(out, t.Fg(t.Palette.Text).Render(row))
		}
	}
	return out
}

// visible spells out the characters of a command that would draw as nothing, or reorder what is drawn.
// A person says yes to what they see.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\t' && (r < ' ' || r == 0x7f || invisible(r)) {
			fmt.Fprintf(&b, "<U+%04X>", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Visible is visible for a text of several lines.
func Visible(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = visible(line)
	}
	return strings.Join(lines, "\n")
}

func (d *permissionDialog) view(m *Model) []string {
	t := m.theme
	accent := t.Palette.Permission
	if d.request.Elevated {
		accent = t.Palette.Warning
	}
	var body []string
	if d.request.Change != nil {
		body = append(body, t.Fg(t.Palette.Text).Render(relPath(d.request.Change.Path, m.cwdForDisplay())))
	}
	if d.request.Description != "" {
		body = append(body, t.Dim().Render(ansi.Truncate(oneLine(d.request.Description), max(m.width-2, 8), t.Glyphs.Ellipsis)))
	}
	var tail []string
	if uses := d.request.Uses(); uses != "" {
		for _, line := range wrapPlain(uses, m.width-2) {
			tail = append(tail, t.Fg(t.Palette.Warning).Render(line))
		}
	}
	// Why this one is asked about at all: without it a question that usually does not come looks like a
	// fault, and is answered without a thought.
	reason, why := d.request.Reason, t.Dim()
	switch {
	case d.request.Elevated:
		reason, why = t.Glyphs.Warning+" "+firstOf(capital(reason), "This touches the machine itself, not only the project."), t.Fg(t.Palette.Warning)
	case reason != "":
		reason = "Asked because: " + reason
	}
	if reason != "" {
		for _, line := range wrapPlain(reason, m.width-2) {
			tail = append(tail, why.Render(line))
		}
	}
	question := "Do you want to go ahead?"
	if d.request.Change != nil {
		question = "Do you want to make this edit to " + baseName(d.request.Change.Path) + "?"
		if d.request.Change.Before == "" {
			question = "Do you want to create " + baseName(d.request.Change.Path) + "?"
		}
	}
	for _, line := range wrapPlain(question, m.width-2) {
		tail = append(tail, t.Fg(t.Palette.Text).Render(line))
	}
	for i, c := range d.choices(m) {
		switch {
		case i == d.cursor && d.commenting && c.kind == Deny:
			tail = append(tail, m.typedOption(i+1, "No, ", d.comment, "and say what to do instead")...)
		case i == d.cursor && d.commenting:
			tail = append(tail, m.typedOption(i+1, "Yes, ", d.comment, "and say what to do next")...)
		default:
			tail = append(tail, m.option(i+1, c.label, i == d.cursor)...)
		}
	}
	content := d.content(m, max(m.width-2, 8))
	more := ""
	if room := max(m.height-len(body)-len(tail)-8, 3); len(content) > room {
		more = "ctrl+o shows all " + itoa(len(content)) + " lines"
		content = append(content[:room-1:room-1], t.Dim().Render(fmt.Sprintf("%s +%d lines", t.Glyphs.Ellipsis, len(content)-room+1)))
	}
	body = append(append(append(body, m.dashes()), content...), m.dashes())
	body = append(body, tail...)
	body = append(body, "")
	if d.commenting {
		body = append(body, m.hints("enter to send", "esc to go back", more))
	} else {
		amend := ""
		if c := d.choices(m)[d.cursor]; !c.moves && c.kind != AllowSimilar {
			amend = "tab to add a comment"
		}
		body = append(body, m.hints(amend, "esc to say no and stop", more))
	}
	return m.boxed(accent, d.title(), m.askPlace(), body)
}

func (d *permissionDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	choices := d.choices(m)
	if d.commenting {
		switch msg.String() {
		case "esc":
			d.commenting = false
			return nil
		case "tab":
			d.commenting = false
			return nil
		}
		if d.comment.HandleKey(msg) == textedit.Submit {
			return d.choose(m, d.cursor)
		}
		return nil
	}
	if msg.String() == "ctrl+o" {
		m.openText(d.title(), func(width int) []string { return d.content(m, width) })
		return nil
	}
	action, taken := m.action(msg, "Confirmation", "Select")
	if taken {
		return nil
	}
	switch action {
	case "confirm:previous", "select:previous":
		d.cursor = step(d.cursor, -1, len(choices))
	case "confirm:next", "select:next":
		d.cursor = step(d.cursor, 1, len(choices))
	case "confirm:yes", "select:accept":
		return d.choose(m, d.cursor)
	case "confirm:no", "select:cancel":
		return d.decide(m, Decision{Kind: Deny})
	case "confirm:nextField":
		if c := choices[d.cursor]; !c.moves && c.kind != AllowSimilar {
			d.commenting = true
		}
	case "confirm:cycleMode":
		for i, c := range choices {
			if c.moves {
				return d.choose(m, i)
			}
		}
	default:
		if i, ok := digit(msg); ok && i < len(choices) {
			return d.choose(m, i)
		}
	}
	return nil
}

// digit is the row a number key names, counting from zero.
func digit(msg tea.KeyPressMsg) (int, bool) {
	if k := msg.Text; len(k) == 1 && k[0] >= '1' && k[0] <= '9' && msg.Mod == 0 {
		return int(k[0] - '1'), true
	}
	return 0, false
}

func (d *permissionDialog) choose(m *Model, i int) tea.Cmd {
	c := d.choices(m)[i]
	decision := Decision{Kind: c.kind}
	if i == d.cursor && !c.moves && c.kind != AllowSimilar {
		decision.Feedback = strings.TrimSpace(d.comment.Expanded())
	}
	answered := d.decide(m, decision)
	if c.moves {
		return tea.Batch(m.setGuard(c.guard), answered)
	}
	return answered
}

func (d *permissionDialog) decide(m *Model, decision Decision) tea.Cmd {
	m.closeDialog()
	id := d.request.ID
	return m.call("permission", func(ctx context.Context) error { return m.backend.Decide(ctx, id, decision) })
}

func (d *permissionDialog) cancel(m *Model) tea.Cmd {
	return tea.Batch(d.decide(m, Decision{Kind: Deny}), m.interrupt())
}

func (d *permissionDialog) update(m *Model, msg dialogMsg) tea.Cmd { return nil }

func (d *permissionDialog) paste(s string) {
	if d.commenting {
		d.comment.Paste(s)
	}
}

// questionDialog is an AskUser call: one tab per question, numbered options, a sample of the option
// under the pointer where it has one, a typed answer where the question allows one, and a review when
// there is more than one question.
type questionDialog struct {
	question Question
	tab      int
	cursor   []int
	picked   []map[int]bool
	custom   []*textedit.Editor
	typing   bool
}

func (m *Model) openQuestion(q Question) {
	d := &questionDialog{question: q}
	for range q.Items {
		d.cursor = append(d.cursor, 0)
		d.picked = append(d.picked, map[int]bool{})
		d.custom = append(d.custom, textedit.New())
	}
	if len(q.Items) > 0 {
		m.askPerson(d)
	}
}

func (d *questionDialog) reviewing() bool {
	return len(d.question.Items) > 1 && d.tab == len(d.question.Items)
}

func (d *questionDialog) rows(i int) int {
	item := d.question.Items[i]
	n := len(item.Options)
	if item.Custom {
		n++
	}
	return n
}

func (d *questionDialog) view(m *Model) []string {
	t := m.theme
	g := t.Glyphs
	accent := t.Palette.Permission
	title, note := "Question", m.askPlace()
	if len(d.question.Items) == 1 {
		if h := d.question.Items[0].Header; h != "" {
			title = "Question " + g.Separator + " " + h
		}
	}
	var body []string
	if len(d.question.Items) > 1 {
		var tabs []string
		for i, item := range d.question.Items {
			label := firstOf(item.Header, fmt.Sprintf("Question %d", i+1))
			mark := g.Box
			if d.answered(i) {
				mark = g.Check
			}
			tabs = append(tabs, m.tab(mark+" "+label, i == d.tab))
		}
		tabs = append(tabs, m.tab("Send", d.reviewing()))
		body = append(body, ansi.Truncate(strings.Join(tabs, " "), max(m.width-2, 8), g.Ellipsis), "")
	}
	if d.reviewing() {
		for i, item := range d.question.Items {
			body = append(body, t.Dim().Render(ansi.Truncate(item.Text, max(m.width-2, 8), g.Ellipsis)))
			for _, line := range wrapPlain(strings.Join(d.answer(i).labels(), ", "), m.width-6) {
				body = append(body, "  "+t.Fg(t.Palette.Text).Render(line))
			}
		}
		body = append(body, "", t.Fg(t.Palette.Suggestion).Render(g.Pointer+" Send the answers"), m.hints("enter to send", "← to change one", "esc to cancel"))
		return m.boxed(accent, title, note, body)
	}

	item := d.question.Items[d.tab]
	for _, line := range wrapPlain(item.Text, m.width-2) {
		body = append(body, t.Bold().Render(line))
	}
	body = append(body, "")
	preview := ""
	if c := d.cursor[d.tab]; c < len(item.Options) {
		preview = item.Options[c].Preview
	}
	hasPreview := false
	for _, o := range item.Options {
		hasPreview = hasPreview || o.Preview != ""
	}
	// Beside the list when there is room for both, under it otherwise.
	list, side := m.width, 0
	if hasPreview && m.width >= 90 {
		list = m.width * 2 / 5
		side = m.width - list - 3
	}
	narrow := *m
	narrow.width = list
	var rows []string
	for i, opt := range item.Options {
		label := opt.Label
		if item.Multi {
			mark := g.Box
			if d.picked[d.tab][i] {
				mark = g.BoxChecked
			}
			label = mark + " " + label
		}
		rows = append(rows, narrow.option(i+1, label, d.cursor[d.tab] == i)...)
		if opt.Description != "" {
			for _, line := range wrapPlain(opt.Description, max(list-8, 10)) {
				rows = append(rows, "     "+t.Dim().Render(line))
			}
		}
	}
	if item.Custom {
		n := len(item.Options)
		editor := d.custom[d.tab]
		switch {
		case d.cursor[d.tab] == n && d.typing:
			rows = append(rows, narrow.typedOption(n+1, "", editor, "type your answer")...)
		case !editor.Empty():
			rows = append(rows, narrow.option(n+1, oneLine(editor.Value()), d.cursor[d.tab] == n)...)
		default:
			rows = append(rows, narrow.option(n+1, "Type something else", d.cursor[d.tab] == n)...)
		}
	}
	if hasPreview {
		room := max(m.height-len(body)-9, 4)
		width := side
		if side == 0 {
			width, room = m.width-5, max(room-len(rows)-1, 3)
		}
		var sample []string
		for i, line := range strings.Split(strings.Trim(preview, "\n"), "\n") {
			if i == room {
				sample = append(sample, t.Faint().Render(g.Ellipsis))
				break
			}
			sample = append(sample, t.Fg(t.Palette.Text).Render(ansi.Truncate(printableLine(line), max(width-2, 4), g.Ellipsis)))
		}
		if side > 0 {
			for i := 0; i < max(len(rows), len(sample)); i++ {
				left, right := "", ""
				if i < len(rows) {
					left = rows[i]
				}
				if i < len(sample) {
					right = sample[i]
				}
				body = append(body, padRight(left, list)+t.Faint().Render(g.Bar)+" "+right)
			}
		} else {
			body = append(append(body, rows...), m.dashes())
			body = append(body, sample...)
			body = append(body, m.dashes())
		}
	} else {
		body = append(body, rows...)
	}
	choose := "enter to choose"
	if item.Multi {
		choose = "space to tick " + g.Separator + " enter to go on"
	}
	other := ""
	if len(d.question.Items) > 1 {
		other = "tab for the next question"
	}
	body = append(body, "", m.hints("↑/↓ to move", choose, other, "esc to cancel"))
	return m.boxed(accent, title, note, body)
}

// tab draws one name of a row of tabs.
func (m *Model) tab(label string, active bool) string {
	t := m.theme
	if !active {
		return t.Dim().Render(" " + label + " ")
	}
	style := t.Fg(t.Palette.Text).Bold(true)
	if t.Plain || t.Palette.Selection == nil {
		return style.Reverse(true).Render(" " + label + " ")
	}
	return style.Background(t.Palette.Selection).Render(" " + label + " ")
}

type answerView Answer

func (a answerView) labels() []string {
	out := append([]string(nil), a.Selected...)
	if a.Custom != "" {
		out = append(out, a.Custom)
	}
	if len(out) == 0 {
		out = []string{"(no answer)"}
	}
	return out
}

func (d *questionDialog) answer(i int) answerView {
	item := d.question.Items[i]
	var a Answer
	if item.Multi {
		for j, opt := range item.Options {
			if d.picked[i][j] {
				a.Selected = append(a.Selected, opt.Label)
			}
		}
	} else if c := d.cursor[i]; d.picked[i][c] && c < len(item.Options) {
		a.Selected = []string{item.Options[c].Label}
	}
	if !d.custom[i].Empty() && (item.Multi || len(a.Selected) == 0) {
		a.Custom = strings.TrimSpace(d.custom[i].Expanded())
	}
	return answerView(a)
}

func (d *questionDialog) answered(i int) bool {
	a := d.answer(i)
	return len(a.Selected) > 0 || a.Custom != ""
}

func (d *questionDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	tabs := len(d.question.Items)
	if tabs > 1 {
		tabs++
	}
	if d.reviewing() {
		switch msg.String() {
		case "enter", "1":
			return d.submit(m)
		case "left", "shift+tab":
			d.tab--
		case "esc":
			return d.cancel(m)
		}
		return nil
	}
	item := d.question.Items[d.tab]
	n := d.rows(d.tab)
	onCustom := item.Custom && d.cursor[d.tab] == len(item.Options)
	if d.typing && onCustom {
		switch msg.String() {
		case "esc":
			d.typing = false
			return nil
		case "up", "tab":
			d.typing = false
		default:
			if d.custom[d.tab].HandleKey(msg) == textedit.Submit {
				d.typing = false
				d.picked[d.tab][d.cursor[d.tab]] = true
				return d.advance(m)
			}
			return nil
		}
	}
	action, taken := m.action(msg, "Select", "Confirmation")
	if taken {
		return nil
	}
	switch action {
	case "select:previous", "confirm:previous":
		d.cursor[d.tab] = step(d.cursor[d.tab], -1, n)
		return nil
	case "select:next", "confirm:next":
		d.cursor[d.tab] = step(d.cursor[d.tab], 1, n)
		return nil
	case "confirm:toggle":
		if item.Multi && !onCustom {
			d.picked[d.tab][d.cursor[d.tab]] = !d.picked[d.tab][d.cursor[d.tab]]
		}
		return nil
	case "select:cancel", "confirm:no":
		return d.cancel(m)
	case "select:accept", "confirm:yes":
		if onCustom {
			d.typing = true
			return nil
		}
		if item.Multi {
			if !d.answered(d.tab) {
				d.picked[d.tab][d.cursor[d.tab]] = true
			}
		} else {
			d.picked[d.tab] = map[int]bool{d.cursor[d.tab]: true}
		}
		return d.advance(m)
	}
	switch msg.String() {
	case "left", "shift+tab":
		d.tab = max(d.tab-1, 0)
		return nil
	case "right", "tab":
		d.tab = min(d.tab+1, tabs-1)
		return nil
	}
	i, ok := digit(msg)
	if !ok || i >= n {
		if onCustom && len(msg.Text) > 0 {
			// Typing on the row that takes an answer is the answer.
			d.typing = true
			d.custom[d.tab].HandleKey(msg)
		}
		return nil
	}
	d.cursor[d.tab] = i
	switch {
	case item.Custom && i == len(item.Options):
		d.typing = true
	case item.Multi:
		d.picked[d.tab][i] = !d.picked[d.tab][i]
	default:
		d.picked[d.tab] = map[int]bool{i: true}
		return d.advance(m)
	}
	return nil
}

// advance moves to the next question, or submits after the last one when there is only one.
func (d *questionDialog) advance(m *Model) tea.Cmd {
	if len(d.question.Items) == 1 {
		return d.submit(m)
	}
	d.tab++
	return nil
}

func (d *questionDialog) submit(m *Model) tea.Cmd {
	answers := make([]Answer, len(d.question.Items))
	var lines []string
	for i, item := range d.question.Items {
		answers[i] = Answer(d.answer(i))
		lines = append(lines, item.Text+" "+m.theme.Glyphs.ArrowRight+" "+strings.Join(d.answer(i).labels(), ", "))
	}
	m.showAnswers(lines)
	m.closeDialog()
	id := d.question.ID
	return m.call("answer", func(ctx context.Context) error { return m.backend.Answer(ctx, id, answers) })
}

// showAnswers puts what the person chose into the transcript: on the call that asked, when the backend
// shows one, or as an entry of its own.
func (m *Model) showAnswers(lines []string) {
	for i := len(m.blocks) - 1; i >= 0 && i >= len(m.blocks)-20; i-- {
		if b := m.blocks[i]; b.kind == blockTool && kindOf(b.tool.name) == kindAsk && !b.tool.finished {
			b.tool.answers = lines
			b.touch()
			return
		}
	}
	m.appendBlock(&block{kind: blockAnswers, at: m.now(), tool: &toolCall{answers: lines, finished: true}})
}

// cancel leaves the question unanswered and stops the turn: the agent is waiting on it and would
// otherwise wait forever.
func (d *questionDialog) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	return m.interrupt()
}

func (d *questionDialog) update(m *Model, msg dialogMsg) tea.Cmd { return nil }

func (d *questionDialog) paste(s string) {
	if d.typing {
		d.custom[d.tab].Paste(s)
	}
}

// planDialog shows what the agent means to do and starts it, or sends it back with a comment.
type planDialog struct {
	plan    Plan
	cursor  int
	top     int
	comment *textedit.Editor
	typing  bool
}

func (m *Model) openPlan(plan Plan) {
	m.askPerson(&planDialog{plan: plan, comment: textedit.New()})
}

type planChoice struct {
	label string
	guard Guard
}

func (d *planDialog) choices(m *Model) []planChoice {
	var out []planChoice
	for _, c := range []planChoice{
		{"Yes, and work in auto mode", GuardAuto},
		{"Yes, and accept edits without asking", GuardEdits},
		{"Yes, and ask me before each edit", GuardAsk},
	} {
		if m.hasGuard(c.guard) {
			out = append(out, c)
		}
	}
	return out
}

func (d *planDialog) view(m *Model) []string {
	t := m.theme
	choices := d.choices(m)
	var tail []string
	tail = append(tail, t.Fg(t.Palette.Text).Render("Shall "+m.options.AgentName+" go ahead?"))
	for i, c := range choices {
		tail = append(tail, m.option(i+1, c.label, i == d.cursor)...)
	}
	change := "Say what to change"
	switch {
	case d.cursor == len(choices) && d.typing:
		tail = append(tail, m.typedOption(len(choices)+1, "", d.comment, "what should be different?")...)
	default:
		tail = append(tail, m.option(len(choices)+1, change, d.cursor == len(choices))...)
	}
	edit := ""
	if d.plan.Path != "" {
		edit = "ctrl+g to edit " + shortPath(d.plan.Path)
	}
	rows := strings.Split(m.md.Render(d.plan.Text, max(m.width-2, 10)), "\n")
	room := max(m.height-len(tail)-9, 3)
	scroll := ""
	d.top = min(max(d.top, 0), max(len(rows)-room, 0))
	if len(rows) > room {
		scroll = fmt.Sprintf("pgup/pgdn to read on, %d of %d lines", min(d.top+room, len(rows)), len(rows))
		rows = rows[d.top : d.top+room]
	}
	body := append([]string{m.dashes()}, rows...)
	body = append(append(body, m.dashes()), tail...)
	body = append(body, "", m.hints("enter to choose", "esc to cancel", scroll, edit))
	return m.boxed(t.Palette.Plan, "Ready to start? Here is the plan", m.askPlace(), body)
}

func (d *planDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	choices := d.choices(m)
	if d.typing {
		switch msg.String() {
		case "esc":
			d.typing = false
			return nil
		case "up":
			d.typing = false
			d.cursor = step(d.cursor, -1, len(choices)+1)
			return nil
		}
		if d.comment.HandleKey(msg) == textedit.Submit {
			if text := strings.TrimSpace(d.comment.Expanded()); text != "" {
				return d.decide(m, PlanDecision{Feedback: text})
			}
		}
		return nil
	}
	switch msg.String() {
	case "ctrl+g":
		return d.edit(m)
	case "pgdown", "space":
		d.top += max(m.height/3, 1)
		return nil
	case "pgup":
		d.top -= max(m.height/3, 1)
		return nil
	}
	action, taken := m.action(msg, "Confirmation", "Select")
	if taken {
		return nil
	}
	switch action {
	case "confirm:previous", "select:previous":
		d.cursor = step(d.cursor, -1, len(choices)+1)
	case "confirm:next", "select:next":
		d.cursor = step(d.cursor, 1, len(choices)+1)
	case "confirm:yes", "select:accept":
		return d.choose(m, d.cursor)
	case "confirm:no", "select:cancel":
		return d.decide(m, PlanDecision{})
	default:
		if i, ok := digit(msg); ok && i <= len(choices) {
			return d.choose(m, i)
		}
	}
	return nil
}

func (d *planDialog) choose(m *Model, i int) tea.Cmd {
	choices := d.choices(m)
	d.cursor = i
	if i == len(choices) {
		d.typing = true
		return nil
	}
	m.guard = choices[i].guard
	return d.decide(m, PlanDecision{Approved: true, Guard: choices[i].guard})
}

func (d *planDialog) decide(m *Model, decision PlanDecision) tea.Cmd {
	m.closeDialog()
	if decision.Approved {
		b := &block{kind: blockPlan, text: "You approved the plan", at: m.now(), stream: m.streamOf(d.plan.Text)}
		if d.plan.Path != "" {
			b.origin = "kept in " + shortPath(d.plan.Path)
		}
		m.appendBlock(b)
	}
	id := d.plan.ID
	return m.call("plan", func(ctx context.Context) error {
		if reviewer, ok := m.backend.(PlanReviewer); ok {
			return reviewer.DecidePlan(ctx, id, decision)
		}
		return nil
	})
}

// edit opens the plan's file; what is saved there is the plan from then on.
func (d *planDialog) edit(m *Model) tea.Cmd {
	if d.plan.Path == "" {
		return nil
	}
	path := d.plan.Path
	return m.openInEditor(path, func(text string, err error) tea.Msg { return dialogMsg{kind: "plan", data: text, err: err} })
}

func (d *planDialog) cancel(m *Model) tea.Cmd { return d.decide(m, PlanDecision{}) }

func (d *planDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	if text, ok := msg.data.(string); ok && msg.kind == "plan" && msg.err == nil {
		d.plan.Text = text
	} else if msg.err != nil {
		m.flash("editor: " + msg.err.Error())
	}
	return nil
}

func (d *planDialog) paste(s string) {
	if d.typing {
		d.comment.Paste(s)
	}
}
