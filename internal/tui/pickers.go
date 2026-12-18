package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// page is a screen inside the one frame every panel has: the settings, the lists, the read-only
// views. It draws its body; the frame, the title and the tabs around it are framed's.
type page interface {
	dialog
	body(m *Model) (rows []string, hint string)
}

// framed draws a panel: an edge, the title with its tabs on one line, the body and a dim line of keys.
func (m *Model) framed(title string, tabs []string, active int, rows []string, hint string) []string {
	t := m.theme
	head := "  " + t.Fg(t.Palette.Suggestion).Bold(true).Render(title)
	for i, name := range tabs {
		if i == 0 {
			head += "  "
		}
		head += m.tab(name, i == active)
	}
	if len(m.asks) > 0 {
		head = joinEnds(head, t.Fg(t.Palette.Warning).Render("a question is waiting")+" ", m.width)
	}
	var out []string
	if !m.screenReader() {
		out = append(out, t.Fg(t.Palette.Suggestion).Render(strings.Repeat(t.Glyphs.Edge, m.width)))
	}
	out = append(out, ansi.Truncate(head, m.width, t.Glyphs.Ellipsis), "")
	for _, row := range rows {
		if row == "" {
			out = append(out, "")
			continue
		}
		out = append(out, "  "+row)
	}
	return append(out, "", "  "+t.Dim().Render(ansi.Truncate(hint, max(m.width-3, 1), t.Glyphs.Ellipsis)))
}

// pageRoom is how many rows a page's body may take.
func (m *Model) pageRoom() int { return max(m.height-8, 4) }

// load runs a question to the backend off the update loop and brings the answer to the open dialog.
func (m *Model) load(kind string, fn func(ctx context.Context) (any, error)) tea.Cmd {
	return func() tea.Msg { return loadMsg{kind: kind, fn: fn} }
}

// loadMsg is a question on its way out. It passes through the update loop once, where the dialog that
// asks is known: the commands are made before their dialog is open.
type loadMsg struct {
	kind string
	fn   func(ctx context.Context) (any, error)
}

// tabbed is several pages under one title.
type tabbed struct {
	// title is drawn before the names; empty is that of the list that is open.
	title  string
	names  []string
	pages  []page
	active int
}

func (d *tabbed) view(m *Model) []string {
	rows, hint := d.pages[d.active].body(m)
	title := d.title
	if p, ok := d.pages[d.active].(*picker); ok && title == "" {
		title = p.title
	}
	return m.framed(title, d.names, d.active, rows, hint+" "+m.theme.Glyphs.Separator+" tab for the next page")
}

func (d *tabbed) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	if p, ok := d.pages[d.active].(*picker); !ok || !p.typing {
		action, taken := m.action(msg, "Tabs")
		switch {
		case taken:
			return nil
		case action == "tabs:next":
			d.active = (d.active + 1) % len(d.pages)
			return nil
		case action == "tabs:previous":
			d.active = (d.active + len(d.pages) - 1) % len(d.pages)
			return nil
		}
	}
	return d.pages[d.active].key(m, msg)
}

func (d *tabbed) cancel(m *Model) tea.Cmd { return d.pages[d.active].cancel(m) }

func (d *tabbed) update(m *Model, msg dialogMsg) tea.Cmd {
	for i, name := range d.names {
		if name == msg.kind {
			return d.pages[i].update(m, msg)
		}
	}
	// What is not for one page is for all: the rules fill four lists.
	var cmds []tea.Cmd
	for _, p := range d.pages {
		cmds = append(cmds, p.update(m, msg))
	}
	return tea.Batch(cmds...)
}

func (d *tabbed) paste(s string) {
	if p, ok := d.pages[d.active].(paster); ok {
		p.paste(s)
	}
}

// pickItem is one row of a picker.
type pickItem struct {
	label  string
	detail string
	value  any
	right  string
	// second is a dim row under the label, or several.
	second string
	// group is a heading drawn above the first row of it.
	group string
	// find is what else a search finds it by, beside what is drawn.
	find string
}

// picker is a list to choose from: the sessions, the models, the rewind points, the settings.
type picker struct {
	title string
	// about names the list for an event that changes what it shows.
	about    string
	subtitle string
	items    []pickItem
	cursor   int
	filter   string
	// filterable lets typed letters narrow the list; otherwise digits choose a row.
	filterable bool
	// numbered draws the digits.
	numbered bool
	loading  bool
	err      string
	// empty is what an empty list says.
	empty  string
	footer string
	choose func(m *Model, item pickItem) tea.Cmd
	// side handles left and right, for the model picker's effort.
	side func(m *Model, item *pickItem, delta int)
	// moved is called when the pointer comes to another row.
	moved func(m *Model, item pickItem)
	// extra handles a key of the list's own before the common ones.
	extra func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool)
	// below draws something under the list about the row pointed at.
	below func(m *Model, item *pickItem) []string
	// loaded receives the async result that fills the list.
	loaded func(m *Model, p *picker, data any)
	// closed runs when the list is left without a choice.
	closed func(m *Model) tea.Cmd
	// changed is called when the search has changed: more may be found elsewhere.
	changed func(m *Model) tea.Cmd
	// searching is true while that is looked for.
	searching bool
	// typing is true while extra reads a line of text, so that no other key is taken.
	typing bool
	// pasted receives what is pasted while typing is true.
	pasted func(s string)
}

func (p *picker) visible() []int {
	var out []int
	for i, item := range p.items {
		if item.fits(p.filter) {
			out = append(out, i)
		}
	}
	return out
}

// fits reports whether every word of a search stands in the item.
func (item pickItem) fits(filter string) bool {
	text := strings.ToLower(item.label + " " + item.detail + " " + item.second + " " + item.group + " " + item.find)
	for _, w := range strings.Fields(strings.ToLower(filter)) {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

// search changes what is searched for.
func (p *picker) search(m *Model, filter string) tea.Cmd {
	p.filter, p.cursor = filter, 0
	if p.changed == nil {
		return nil
	}
	return p.changed(m)
}

func (p *picker) current() *pickItem {
	visible := p.visible()
	if p.cursor < 0 || p.cursor >= len(visible) {
		return nil
	}
	return &p.items[visible[p.cursor]]
}

func (p *picker) view(m *Model) []string {
	rows, hint := p.body(m)
	return m.framed(p.title, nil, 0, rows, hint)
}

func (p *picker) body(m *Model) ([]string, string) {
	t := m.theme
	var body []string
	inner := max(m.width-4, 10)
	if p.subtitle != "" {
		for _, line := range wrapPlain(p.subtitle, inner) {
			body = append(body, t.Dim().Render(line))
		}
		body = append(body, "")
	}
	if p.filterable {
		field := t.Style().Reverse(true).Render(" ")
		if p.filter != "" {
			field = t.Fg(t.Palette.Text).Render(p.filter) + field
		} else {
			field += t.Faint().Render("type to search")
		}
		body = append(body, t.Dim().Render(t.Glyphs.Prompt+" ")+field, "")
	}
	hint := p.footer
	if hint == "" {
		hint = "enter to choose " + t.Glyphs.Separator + " esc to cancel"
	}
	visible := p.visible()
	switch {
	case p.loading:
		return append(body, t.Dim().Render("Loading"+t.Glyphs.Ellipsis)), "esc to cancel"
	case p.err != "":
		for _, line := range wrapPlain(p.err, inner) {
			body = append(body, t.Fg(t.Palette.Error).Render(line))
		}
		return body, "esc to close"
	case len(p.items) == 0:
		return append(body, t.Dim().Render(firstOf(p.empty, "Nothing here yet"))), hint
	case len(visible) == 0 && p.searching:
		return append(body, t.Dim().Render("Searching"+t.Glyphs.Ellipsis)), hint
	case len(visible) == 0:
		return append(body, t.Dim().Render("Nothing matches")), hint
	}
	p.cursor = min(p.cursor, len(visible)-1)

	var under []string
	if p.below != nil {
		under = p.below(m, p.current())
	}
	room := max(m.pageRoom()-len(body)-len(under), 3)
	labels := 0
	for _, i := range visible {
		labels = max(labels, ansi.StringWidth(p.items[i].label))
	}
	labels = min(labels, max(inner*2/5, 12))

	// The rows are drawn from the pointer outwards until the room is full.
	draw := func(row int) []string {
		item := p.items[visible[row]]
		selected := row == p.cursor
		lead, label := "  ", t.Fg(t.Palette.Text)
		if selected {
			lead, label = t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" "), t.Fg(t.Palette.Suggestion)
		}
		room := inner - 2
		if p.numbered {
			number := fmt.Sprintf("%d. ", row+1)
			lead += t.Dim().Render(number)
			room -= len(number)
		}
		right := ""
		if item.right != "" {
			right = t.Dim().Render(ansi.Truncate(item.right, max(room/2, 6), t.Glyphs.Ellipsis))
			if selected && p.side != nil {
				right = t.Fg(t.Palette.Suggestion).Render(ansi.Strip(right))
			}
			room -= ansi.StringWidth(right) + 2
		}
		text := label.Render(ansi.Truncate(item.label, max(room, 4), t.Glyphs.Ellipsis))
		if item.detail != "" && room > labels+6 {
			text = label.Render(padRight(ansi.Truncate(item.label, labels, t.Glyphs.Ellipsis), labels)) + "  " +
				t.Dim().Render(ansi.Truncate(item.detail, room-labels-2, t.Glyphs.Ellipsis))
		}
		line := lead + text
		if right != "" {
			line = joinEnds(line, right, inner)
		}
		var out []string
		if item.group != "" && (row == 0 || p.items[visible[row-1]].group != item.group) {
			if row > 0 {
				out = append(out, "")
			}
			out = append(out, t.Dim().Render(item.group))
		}
		out = append(out, line)
		if item.second != "" {
			for _, line := range strings.Split(item.second, "\n") {
				out = append(out, "  "+t.Dim().Render(ansi.Truncate(line, max(inner-2, 4), t.Glyphs.Ellipsis)))
			}
		}
		return out
	}
	rows := draw(p.cursor)
	first, last := p.cursor, p.cursor
	for {
		grown := false
		if first > 0 {
			if more := draw(first - 1); len(more)+len(rows) <= room {
				rows, first, grown = append(more, rows...), first-1, true
			}
		}
		if last < len(visible)-1 {
			if more := draw(last + 1); len(more)+len(rows) <= room {
				rows, last, grown = append(rows, more...), last+1, true
			}
		}
		if !grown {
			break
		}
	}
	body = append(body, rows...)
	if first > 0 || last < len(visible)-1 {
		hint = fmt.Sprintf("%d of %d %s ", p.cursor+1, len(visible), t.Glyphs.Separator) + hint
	}
	return append(body, under...), hint
}

func (p *picker) move(m *Model, to int) {
	to = step(to, 0, len(p.visible()))
	if to != p.cursor {
		p.cursor = to
		if item := p.current(); p.moved != nil && item != nil {
			p.moved(m, *item)
		}
	}
}

func (p *picker) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	if p.extra != nil {
		if cmd, done := p.extra(m, msg, p.current()); done {
			return cmd
		}
	}
	// A letter typed into the search is a letter, whatever it means in a list without one.
	typed := p.filterable && len(msg.Text) > 0 && msg.Mod&^tea.ModShift == 0
	if !typed {
		action, taken := m.action(msg, "Select")
		if taken {
			return nil
		}
		n := len(p.visible())
		switch action {
		case "select:cancel":
			return p.cancel(m)
		case "select:previous":
			p.move(m, p.cursor-1)
			return nil
		case "select:next":
			p.move(m, p.cursor+1)
			return nil
		case "select:pageUp":
			p.move(m, p.cursor-m.pageRoom()/2)
			return nil
		case "select:pageDown":
			p.move(m, p.cursor+m.pageRoom()/2)
			return nil
		case "select:first":
			p.move(m, 0)
			return nil
		case "select:last":
			p.move(m, n-1)
			return nil
		case "select:accept":
			if item := p.current(); item != nil && p.choose != nil {
				return p.choose(m, *item)
			}
			return nil
		}
	}
	switch k := msg.String(); {
	case (k == "left" || k == "right") && p.side != nil:
		if item := p.current(); item != nil {
			p.side(m, item, map[string]int{"left": -1, "right": 1}[k])
		}
	case k == "backspace" && p.filter != "":
		r := []rune(p.filter)
		return p.search(m, string(r[:len(r)-1]))
	case typed:
		return p.search(m, p.filter+msg.Text)
	default:
		if i, ok := digit(msg); ok && i < len(p.visible()) && p.choose != nil {
			p.cursor = i
			return p.choose(m, *p.current())
		}
	}
	return nil
}

func (p *picker) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	if p.closed != nil {
		return p.closed(m)
	}
	return nil
}

func (p *picker) update(m *Model, msg dialogMsg) tea.Cmd {
	p.loading, p.err = false, ""
	if msg.err != nil {
		p.err = msg.err.Error()
		return nil
	}
	if p.loaded != nil {
		p.loaded(m, p, msg.data)
	}
	return nil
}

func (p *picker) paste(s string) {
	switch {
	case p.typing && p.pasted != nil:
		p.pasted(strings.Join(strings.Fields(s), " "))
	case p.filterable:
		p.filter += strings.ReplaceAll(s, "\n", " ")
	}
}

// panel is something to read: the status, the usage, the help. Esc or enter closes it.
type panel struct {
	// back is the dialog it was opened from, which esc shows again.
	back    dialog
	title   string
	lines   func(m *Model) []string
	loading bool
	err     string
	footer  string
	top     int
	loaded  func(m *Model, p *panel, data any)
	// extra handles a key of the panel's own.
	extra func(m *Model, msg tea.KeyPressMsg) (tea.Cmd, bool)
}

func (p *panel) view(m *Model) []string {
	rows, hint := p.body(m)
	return m.framed(p.title, nil, 0, rows, hint)
}

func (p *panel) body(m *Model) ([]string, string) {
	t := m.theme
	switch {
	case p.loading:
		return []string{t.Dim().Render("Loading" + t.Glyphs.Ellipsis)}, "esc to close"
	case p.err != "":
		var rows []string
		for _, line := range wrapPlain(p.err, max(m.width-4, 10)) {
			rows = append(rows, t.Fg(t.Palette.Error).Render(line))
		}
		return rows, "esc to close"
	}
	rows := p.lines(m)
	hint := "esc to close"
	if p.back != nil {
		hint = "esc to go back"
	}
	if p.footer != "" {
		hint = p.footer + " " + t.Glyphs.Separator + " " + hint
	}
	room := m.pageRoom()
	p.top = min(max(p.top, 0), max(len(rows)-room, 0))
	if len(rows) > room {
		hint = fmt.Sprintf("↑/↓ to scroll, %d of %d %s ", min(p.top+room, len(rows)), len(rows), t.Glyphs.Separator) + hint
		rows = rows[p.top : p.top+room]
	}
	return rows, hint
}

func (p *panel) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	if p.extra != nil {
		if cmd, done := p.extra(m, msg); done {
			return cmd
		}
	}
	action, taken := m.action(msg, "Select")
	if taken {
		return nil
	}
	switch action {
	case "select:cancel", "select:accept":
		return p.cancel(m)
	case "select:previous":
		p.top--
	case "select:next":
		p.top++
	case "select:pageUp":
		p.top -= m.pageRoom() - 1
	case "select:pageDown":
		p.top += m.pageRoom() - 1
	case "select:first":
		p.top = 0
	case "select:last":
		p.top = 1 << 30
	default:
		switch msg.String() {
		case "q":
			return p.cancel(m)
		case "space":
			p.top += m.pageRoom() - 1
		}
	}
	return nil
}

func (p *panel) cancel(m *Model) tea.Cmd {
	if p.back != nil {
		m.dialog = p.back
		return nil
	}
	m.closeDialog()
	return nil
}

func (p *panel) update(m *Model, msg dialogMsg) tea.Cmd {
	p.loading = false
	if msg.err != nil {
		p.err = msg.err.Error()
		return nil
	}
	if p.loaded != nil {
		p.loaded(m, p, msg.data)
	}
	return nil
}

// loginDialog shows the pairing code and waits for the app to approve it.
type loginDialog struct {
	challenge LoginChallenge
	loading   bool
	err       string
	state     LoginState
	device    string
}

func (d *loginDialog) view(m *Model) []string {
	t := m.theme
	var body []string
	switch {
	case d.loading:
		body = append(body, t.Dim().Render("Asking the server for a code"+t.Glyphs.Ellipsis))
	case d.err != "":
		for _, line := range wrapPlain(d.err, max(m.width-4, 10)) {
			body = append(body, t.Fg(t.Palette.Error).Render(line))
		}
	case d.state == LoginApproved:
		body = append(body, t.Fg(t.Palette.Success).Render(t.Glyphs.Check+" Paired as "+d.device))
	case d.state == LoginRefused:
		body = append(body, t.Fg(t.Palette.Error).Render(t.Glyphs.Cross+" The pairing was refused in the app."))
	case d.state == LoginExpired:
		body = append(body, t.Fg(t.Palette.Error).Render(t.Glyphs.Cross+" The code expired. Run /login again."))
	default:
		body = append(body,
			t.Fg(t.Palette.Text).Render("Approve this code in the app:"),
			"",
			"    "+t.Fg(t.Palette.Accent).Bold(true).Render(d.challenge.Code),
			"",
			t.Dim().Render("or open ")+ansi.SetHyperlink(d.challenge.URL)+t.Fg(t.Palette.Suggestion).Underline(true).Render(d.challenge.URL)+ansi.ResetHyperlink(),
			"",
			m.spin()+t.Dim().Render(" Waiting for approval"+t.Glyphs.Ellipsis),
		)
		if !d.challenge.ExpiresAt.IsZero() {
			left := d.challenge.ExpiresAt.Sub(m.now())
			body = append(body, t.Faint().Render("The code expires in "+formatElapsed(left)+"."))
		}
	}
	return m.framed("Pair this terminal", nil, 0, body, "esc to close")
}

func (d *loginDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc", "enter", "q":
		m.closeDialog()
	}
	return nil
}

func (d *loginDialog) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	return nil
}

func (d *loginDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	d.loading = false
	if msg.err != nil {
		d.err = msg.err.Error()
		return nil
	}
	if c, ok := msg.data.(LoginChallenge); ok {
		d.challenge = c
	}
	return m.tick()
}
