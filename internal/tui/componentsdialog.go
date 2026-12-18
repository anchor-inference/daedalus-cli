package tui

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

// componentsDialog is the screen of /components: all of them on the left, the chosen one on the right
// with its settings. A window too narrow for both shows one side at a time.
type componentsDialog struct {
	keeper ComponentKeeper
	list   []components.Component
	loaded bool
	chosen int
	// wanted is the component the screen was opened for.
	wanted string

	// inside is true while the keys go to the right side, where row is the one pointed at.
	inside bool
	row    int
	// top is the first line of the right side that is shown; follow brings the chosen row into view.
	top    int
	follow bool

	// editing is the setting whose new value is being chosen or typed.
	editing *feature.Setting
	option  int
	field   *textedit.Editor
	secret  string

	asking *componentQuestion
	// busy is the row something is being done for, and what that is.
	busy    string
	doing   string
	refused string
	done    bool

	// spots are what the last frame had to click on, in its own rows.
	spots []spot
	// middle is where the right side begins, 0 when only one side is shown.
	middle int
}

// componentQuestion is asked before something is lost.
type componentQuestion struct {
	title string
	lines []string
	// keep and lose are the two answers; keep is the one a stray enter gives.
	keep, lose string
	losing     bool
	answer     func(m *Model) tea.Cmd
}

// spot is a place to click on. Its label, from mark to end, shows it under the mouse.
type spot struct {
	y, from, to, mark, end int
	do                     func(m *Model) tea.Cmd
}

// choice is one row of the right side that can be pointed at.
type choice struct {
	key     string
	setting *feature.Setting
	do      func(m *Model) tea.Cmd
	draw    func(m *Model, width int, on bool) paneLine
	// under are the lines that belong to it: its options, its field.
	under func(m *Model, width int) []paneLine
}

// paneLine is a line of the right side.
type paneLine struct {
	text      string
	mark, end int // the part that is a label, when it can be clicked on
	do        func(m *Model) tea.Cmd
	current   bool
}

const (
	// twoPanes is the width from which both sides fit beside each other.
	twoPanes = 76
	// paneText keeps the lines of the right side short enough to read.
	paneText = 76
)

func (m *Model) openComponents(name string) tea.Cmd {
	keeper, ok := m.backend.(ComponentKeeper)
	if !ok {
		return nil
	}
	d := &componentsDialog{keeper: keeper, wanted: name}
	m.dialog = d
	return d.reload(m)
}

func (d *componentsDialog) reload(m *Model) tea.Cmd {
	return m.load("components", func(ctx context.Context) (any, error) { return d.keeper.Components(ctx), nil })
}

func (d *componentsDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	switch msg.kind {
	case "components":
		d.take(msg.data.([]components.Component))
		return m.pointSoon()
	case "changed":
		d.done = msg.err == nil && d.doing == "run"
		d.busy, d.doing = "", ""
		if msg.err != nil {
			d.refused = capital(msg.err.Error())
		}
		return d.reload(m)
	}
	return nil
}

// take puts the new list in the place of the old one, and stays at the row the person is at.
func (d *componentsDialog) take(list []components.Component) {
	id, key := d.wanted, ""
	if c := d.current(); c != nil {
		id = c.ID
		if rows := d.choices(c); d.row < len(rows) {
			key = rows[d.row].key
		}
	}
	d.list, d.loaded = list, true
	if i := slices.IndexFunc(list, func(c components.Component) bool {
		return c.ID == id || d.wanted != "" && strings.EqualFold(c.Title, d.wanted)
	}); i >= 0 {
		d.chosen = i
	}
	d.wanted = ""
	c := d.current()
	if c == nil {
		return
	}
	rows := d.choices(c)
	if i := slices.IndexFunc(rows, func(r choice) bool { return r.key == key }); i >= 0 {
		d.row = i
	} else {
		// What was there is gone: an installation ended, or the component was removed.
		d.row, d.follow = 0, true
	}
	if d.editing != nil && !slices.ContainsFunc(c.Settings, func(s feature.Setting) bool { return s.Key == d.editing.Key }) {
		d.stopEditing()
	}
}

// installsChanged moves the bars, and asks for everything again when one began or ended.
func (d *componentsDialog) installsChanged(m *Model, running []Installation) tea.Cmd {
	same := true
	for i := range d.list {
		c := &d.list[i]
		at := slices.IndexFunc(running, func(r Installation) bool { return r.ID == c.ID })
		if same = same && c.Installing() == (at >= 0); at >= 0 && c.Installing() {
			c.Install = running[at].Record
		}
	}
	if same {
		return nil
	}
	return d.reload(m)
}

func (d *componentsDialog) current() *components.Component {
	if d.chosen < 0 || d.chosen >= len(d.list) {
		return nil
	}
	return &d.list[d.chosen]
}

// choices are the rows of a component: its settings, and what can be done with it.
func (d *componentsDialog) choices(c *components.Component) []choice {
	button := func(key, label, note string, do func(m *Model) tea.Cmd) choice {
		return choice{key: key, do: do, draw: func(m *Model, width int, on bool) paneLine {
			if d.busy == key {
				return paneLine{text: "  " + m.spin() + " " + m.theme.Dim().Render(d.doing+m.theme.Glyphs.Ellipsis)}
			}
			return m.button(label, note, on)
		}}
	}
	install := func(label string) choice {
		note := ""
		if c.Size > 0 {
			note = formatBytes(int(c.Size)) + " to download"
		}
		return button("install", label, note, func(m *Model) tea.Cmd {
			return d.change(m, "install", "Starting", func(ctx context.Context) error { return d.keeper.InstallComponent(ctx, c.ID) })
		})
	}
	var out []choice
	switch {
	case c.Installing():
		return []choice{button("cancel", "Cancel", "", func(m *Model) tea.Cmd {
			return d.change(m, "cancel", "Stopping", func(context.Context) error { return d.keeper.CancelComponent(c.ID) })
		})}
	case c.State.Condition == feature.Missing && c.Installable:
		if c.Install.State == installs.Failed || c.Install.State == installs.Cancelled {
			return []choice{install("Try again")}
		}
		return []choice{install("Install")}
	case !c.Here():
		return nil
	case c.State.Condition == feature.Broken && c.Installable:
		out = append(out, install("Install it again"))
	}
	for i := range c.Settings {
		s := &c.Settings[i]
		out = append(out, choice{key: "set " + s.Key, setting: s,
			do:    func(m *Model) tea.Cmd { return d.use(m, c, s) },
			draw:  func(m *Model, width int, on bool) paneLine { return d.setting(m, s, width, on) },
			under: func(m *Model, width int) []paneLine { return d.beneath(m, c, s, width) },
		})
	}
	if c.Installable {
		out = append(out, button("remove", "Remove", "", func(m *Model) tea.Cmd {
			d.asking = &componentQuestion{title: "Remove " + c.Title + "?", keep: "Keep it", lose: "Remove it",
				lines: []string{"Its files are deleted from this machine. Its settings stay, and it can be installed again."},
				answer: func(m *Model) tea.Cmd {
					return d.change(m, "remove", "Removing", func(ctx context.Context) error { return d.keeper.RemoveComponent(ctx, c.ID) })
				}}
			return nil
		}))
	}
	return out
}

// change does something to the component off the update loop, and looks at all of them again.
func (d *componentsDialog) change(m *Model, key, doing string, fn func(ctx context.Context) error) tea.Cmd {
	if d.busy != "" {
		return nil
	}
	d.busy, d.doing, d.refused, d.done = key, doing, "", false
	return m.load("changed", func(ctx context.Context) (any, error) { return nil, fn(ctx) })
}

// set changes a setting, once it is known that nobody loses something by it that they did not expect.
func (d *componentsDialog) set(m *Model, c *components.Component, s *feature.Setting, value any) tea.Cmd {
	id, key, doing := c.ID, s.Key, "set"
	if s.Kind == feature.Action {
		doing = "run"
	}
	do := func(m *Model) tea.Cmd {
		return d.change(m, "set "+key, doing, func(ctx context.Context) error { return d.keeper.SetComponent(ctx, id, key, value) })
	}
	loss := d.keeper.ComponentLoss(id, key, value)
	if len(loss) == 0 {
		return do(m)
	}
	d.asking = &componentQuestion{title: "Switch off " + c.Title + "?", keep: "Keep it on", lose: "Switch it off", answer: do, lines: lossLines(m, loss)}
	return nil
}

func lossLines(m *Model, loss []string) []string {
	out := []string{"You lose:"}
	for _, l := range loss {
		out = append(out, m.theme.Glyphs.Cross+" "+l)
	}
	return out
}

// use is enter, space or a click on a setting.
func (d *componentsDialog) use(m *Model, c *components.Component, s *feature.Setting) tea.Cmd {
	if d.busy != "" {
		return nil
	}
	d.stopEditing()
	d.refused, d.done = "", false
	switch s.Kind {
	case feature.Toggle:
		on, _ := s.Value.(bool)
		return d.set(m, c, s, !on)
	case feature.Action:
		return d.set(m, c, s, nil)
	case feature.Open:
		line, _ := s.Value.(string)
		m.closeDialog()
		return m.runSlash(line)
	case feature.Choice:
		d.editing = s
		d.option = max(slices.IndexFunc(s.Options, func(o feature.Option) bool { return o.Value == s.Value }), 0)
	case feature.Secret:
		d.editing = s
	default:
		d.editing, d.field = s, textedit.New()
		d.field.InsertText(components.Show(s.Value))
	}
	d.follow = true
	return nil
}

func (d *componentsDialog) stopEditing() { d.editing, d.field, d.secret = nil, nil, "" }

// accept takes what was typed or chosen for the setting.
func (d *componentsDialog) accept(m *Model, c *components.Component) tea.Cmd {
	s := d.editing
	var value any
	switch s.Kind {
	case feature.Choice:
		if d.option >= len(s.Options) {
			d.stopEditing()
			return nil
		}
		value = s.Options[d.option].Value
	case feature.Secret:
		if value = strings.TrimSpace(d.secret); value == "" {
			d.stopEditing()
			return nil
		}
	default:
		var err error
		if value, err = components.Read(*s, d.field.Value()); err != nil {
			d.refused = capital(err.Error())
			return nil
		}
	}
	d.stopEditing()
	return d.set(m, c, s, value)
}

func (d *componentsDialog) paste(s string) {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
	switch {
	case d.editing == nil:
	case d.editing.Kind == feature.Secret:
		d.secret += s
	case d.field != nil:
		d.field.InsertText(s)
	}
}

func (d *componentsDialog) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	return nil
}

func (d *componentsDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	c := d.current()
	stroke := msg.String()
	if c == nil {
		if action, _ := m.action(msg, "Select"); action == "select:cancel" {
			return d.cancel(m)
		}
		return nil
	}
	if d.asking != nil {
		return d.answerKey(m, msg)
	}
	if d.editing != nil {
		return d.editKey(m, c, msg)
	}
	rows := d.choices(c)
	d.row = step(d.row, 0, len(rows))
	if stroke == "space" && !d.inside {
		for _, r := range rows {
			if r.setting != nil && r.setting.Key == feature.Enabled {
				d.row = slices.IndexFunc(rows, func(o choice) bool { return o.key == r.key })
				return r.do(m)
			}
		}
		return nil
	}
	switch stroke {
	case "space":
		stroke = "enter"
	case "tab", "shift+tab", "right", "left":
		in := stroke == "right" || stroke != "left" && !d.inside
		d.enter(m, in, rows)
		return nil
	case "ctrl+d", "delete":
		if d.inside && d.row < len(rows) && rows[d.row].setting != nil {
			d.forget(m, c, rows[d.row].setting)
		}
		return nil
	}
	action, taken := m.action(msg, "Select")
	if taken {
		return nil
	}
	if stroke == "enter" {
		action = "select:accept"
	}
	move := func(delta int) {
		d.refused, d.done = "", false
		if d.inside {
			if d.row = step(d.row, delta, len(rows)); len(rows) < 2 {
				d.top = max(d.top+delta, 0) // nothing to go through, but perhaps more to read
			} else {
				d.follow = true
			}
			return
		}
		d.choose(step(d.chosen, delta, len(d.list)))
	}
	switch action {
	case "select:cancel":
		if d.inside {
			d.inside, d.refused, d.done = false, "", false
			return nil
		}
		return d.cancel(m)
	case "select:previous":
		move(-1)
	case "select:next":
		move(1)
	case "select:pageUp":
		move(-5)
	case "select:pageDown":
		move(5)
	case "select:first":
		move(-1000)
	case "select:last":
		move(1000)
	case "select:accept":
		if !d.inside {
			d.enter(m, true, rows)
		} else if d.row < len(rows) {
			return rows[d.row].do(m)
		}
	}
	return nil
}

func (d *componentsDialog) choose(i int) {
	if i != d.chosen {
		d.chosen, d.row, d.top, d.refused, d.done = i, 0, 0, "", false
		d.stopEditing()
		d.asking = nil
	}
}

// enter moves between the sides. Beside the list there is nothing to go to when nothing can be done; on
// its own the right side is worth reading.
func (d *componentsDialog) enter(m *Model, in bool, rows []choice) {
	d.inside = in && (len(rows) > 0 || !d.wide(m))
	d.follow, d.refused, d.done = d.inside && len(rows) > 0, "", false
}

// forget asks before a stored secret goes.
func (d *componentsDialog) forget(m *Model, c *components.Component, s *feature.Setting) {
	if kept, _ := s.Value.(bool); s.Kind != feature.Secret || !kept {
		return
	}
	d.asking = &componentQuestion{title: "Forget the stored " + lowerFirst(s.Label) + "?", keep: "Keep it", lose: "Forget it",
		answer: func(m *Model) tea.Cmd { return d.set(m, c, s, "") }}
}

func (d *componentsDialog) answerKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	q := d.asking
	switch msg.String() {
	case "left", "right", "up", "down", "tab", "shift+tab":
		q.losing = !q.losing
	case "enter", "space":
		return d.settle(m, q.losing)
	case "esc", "n":
		return d.settle(m, false)
	case "y":
		return d.settle(m, true)
	}
	return nil
}

func (d *componentsDialog) settle(m *Model, yes bool) tea.Cmd {
	q := d.asking
	d.asking = nil
	if !yes {
		return nil
	}
	return q.answer(m)
}

func (d *componentsDialog) editKey(m *Model, c *components.Component, msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		d.refused = ""
		d.stopEditing()
		return nil
	case "enter":
		return d.accept(m, c)
	}
	switch {
	case d.editing.Kind == feature.Choice:
		if i, ok := digit(msg); ok && i < len(d.editing.Options) {
			d.option = i
			return d.accept(m, c)
		}
		if msg.String() == "space" {
			return d.accept(m, c)
		}
		switch action, _ := m.action(msg, "Select"); action {
		case "select:previous":
			d.option = step(d.option, -1, len(d.editing.Options))
		case "select:next":
			d.option = step(d.option, 1, len(d.editing.Options))
		}
		d.follow = true
	case d.editing.Kind == feature.Secret:
		switch {
		case msg.String() == "ctrl+u":
			d.secret = ""
		case msg.String() == "backspace":
			if r := []rune(d.secret); len(r) > 0 {
				d.secret = string(r[:len(r)-1])
			}
		case msg.Text != "" && msg.Mod&^tea.ModShift == 0:
			d.secret += msg.Text
		}
	default:
		d.refused = ""
		d.field.HandleKey(msg)
	}
	return nil
}

func (d *componentsDialog) wide(m *Model) bool { return m.width >= twoPanes && !m.screenReader() }

// mark is how a component stands, in one character and in a word.
func (d *componentsDialog) mark(m *Model, c *components.Component) (sign, word string, shade lipgloss.Style) {
	t := m.theme
	g := t.Glyphs
	switch {
	case c.Installing():
		dial, word := g.Levels[1], "installing" // an empty one would look like what is off
		if share, ok := shareOf(c.Install.Progress); ok {
			dial, word = g.Levels[1+int(share*float64(len(g.Levels)-2))], fmt.Sprintf("%.0f%%", math.Floor(share*100))
		}
		return dial, word, t.Fg(t.Palette.Accent)
	case c.State.Condition == feature.Broken:
		return g.Cross, "broken", t.Fg(t.Palette.Error)
	case c.Install.State == installs.Failed && c.State.Condition == feature.Missing:
		return g.Cross, "failed", t.Fg(t.Palette.Error)
	case c.State.Condition == feature.Ready:
		return g.Check, "ready", t.Fg(t.Palette.Success)
	case c.State.Condition == feature.Off:
		return g.Levels[0], "off", t.Dim()
	case c.State.Condition == feature.Missing:
		return g.Separator, "not installed", t.Dim()
	}
	return g.Separator, "unavailable", t.Faint()
}

func shareOf(p feature.Progress) (float64, bool) {
	if p.Total <= 0 {
		return 0, false
	}
	return min(max(float64(p.Done)/float64(p.Total), 0), 1), true
}

func (d *componentsDialog) view(m *Model) []string {
	t := m.theme
	d.spots, d.middle = nil, 0
	// Around the rows of framed, and the empty one above every dialog.
	around := 6
	if m.screenReader() {
		around--
	}
	room := max(m.height-around, 4)
	c := d.current()
	if c == nil {
		text := "Looking at the components" + t.Glyphs.Ellipsis
		if d.loaded {
			text = "This build has no components."
		}
		return m.framed("Components", nil, 0, []string{t.Dim().Render(text)}, "esc to close")
	}
	var rows []string
	inner := max(m.width-4, 10)
	head := len(m.framed("", nil, 0, nil, "")) - 2 // the rows above the first one
	title := "Components"
	switch {
	case d.wide(m):
		left := min(d.leftWidth(m), inner*2/5)
		d.middle = left + 3
		bar := t.Faint().Render(t.Glyphs.Bar)
		list := d.left(m, left, room, head, 2)
		side := d.right(m, c, min(inner-left-3, paneText), room, head, 2+left+3)
		if m.inline() {
			room = min(room, max(len(list), len(side)))
		}
		for i := range room {
			l, r := "", ""
			if i < len(list) {
				l = list[i]
			}
			if i < len(side) {
				r = side[i]
			}
			rows = append(rows, padRight(l, left)+" "+bar+" "+r)
		}
	case d.inside:
		title += " " + t.Glyphs.Separator + " " + c.Title
		rows = d.right(m, c, inner, room, head, 2)
	default:
		rows = d.left(m, inner, room, head, 2)
	}
	if !m.inline() {
		for len(rows) < room {
			rows = append(rows, "")
		}
	}
	return d.pointed(m, m.framed(title, nil, 0, rows, d.hint(m, c)))
}

// pointed draws the label under the mouse as something to click on.
func (d *componentsDialog) pointed(m *Model, rows []string) []string {
	s := d.spotAt(m.hover.x, m.hover.y-m.drawn.dialog)
	if !m.hover.on || m.sel != nil || s == nil || s.y >= len(rows) || s.end <= s.mark {
		return rows
	}
	t := m.theme
	row := rows[s.y]
	label := strings.TrimRight(ansi.Strip(ansi.Cut(row, s.mark, s.end)), " ")
	rows[s.y] = ansi.Cut(row, 0, s.mark) + t.Fg(t.Palette.Suggestion).Underline(true).Render(label) + ansi.Cut(row, s.mark+ansi.StringWidth(label), m.width)
	return rows
}

func (d *componentsDialog) spotAt(x, y int) *spot {
	for i, s := range d.spots {
		if s.y == y && x >= s.from && x < s.to {
			return &d.spots[i]
		}
	}
	return nil
}

func (d *componentsDialog) hint(m *Model, c *components.Component) string {
	sep := " " + m.theme.Glyphs.Separator + " "
	switch {
	case d.asking != nil:
		return "enter to choose" + sep + "esc to keep it"
	case d.editing != nil && d.editing.Kind == feature.Choice:
		return "enter to choose" + sep + "esc to leave it as it is"
	case d.editing != nil:
		return "enter to keep it" + sep + "esc to leave it as it was"
	case d.inside:
		back := sep + "esc to go back"
		rows := d.choices(c)
		if d.row >= len(rows) {
			return "esc to go back"
		}
		s := rows[d.row].setting
		switch {
		case s == nil:
			return map[string]string{"cancel": "enter to cancel it", "remove": "enter to remove it", "install": "enter to install it"}[rows[d.row].key] + back
		case s.Kind == feature.Action:
			return "enter to do it" + back
		case s.Kind == feature.Toggle:
			return "space to switch" + back
		case s.Kind == feature.Open:
			return "enter to open it" + back
		case s.Kind == feature.Secret && s.Value == true:
			return "enter to replace it" + sep + "ctrl+d to forget it" + back
		}
		return "enter to change it" + back
	}
	hint := "enter to choose it"
	switch {
	case c.Here() && !c.Installing():
		hint = "enter for settings"
	case d.wide(m) && len(d.choices(c)) == 0:
		hint = ""
	}
	if on, switched := c.Switch(); switched {
		hint += sep + "space to switch " + map[bool]string{true: "off", false: "on"}[on]
	}
	return strings.TrimPrefix(hint+sep+"esc to close", sep)
}

// leftWidth is what the longest name and its state need.
func (d *componentsDialog) leftWidth(m *Model) int {
	names := 0
	for i := range d.list {
		names = max(names, ansi.StringWidth(d.list[i].Title))
	}
	return 2 + 2 + names + 2 + len("not installed")
}

func (d *componentsDialog) left(m *Model, width, room, y, x int) []string {
	t := m.theme
	first := min(max(d.chosen-room/2, 0), max(len(d.list)-room, 0))
	var out []string
	for i := first; i < len(d.list) && len(out) < room; i++ {
		c := &d.list[i]
		sign, word, shade := d.mark(m, c)
		lead, label := "  ", t.Fg(t.Palette.Text)
		if i == d.chosen {
			lead, label = t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" "), t.Fg(t.Palette.Suggestion)
			if d.inside {
				lead = t.Dim().Render(t.Glyphs.Pointer + " ")
			}
		}
		word = shade.Render(word)
		names := max(width-4-ansi.StringWidth(word)-1, 4)
		d.spots = append(d.spots, spot{y: y + len(out), from: x, to: x + width, mark: x + 4, end: x + 4 + min(names, ansi.StringWidth(c.Title)), do: func(m *Model) tea.Cmd {
			d.choose(i)
			d.enter(m, !d.wide(m), nil)
			return nil
		}})
		out = append(out, joinEnds(lead+shade.Render(sign)+" "+label.Render(ansi.Truncate(c.Title, names, t.Glyphs.Ellipsis)), word, width))
	}
	return out
}

func (d *componentsDialog) right(m *Model, c *components.Component, width, room, y, x int) []string {
	t := m.theme
	_, word, shade := d.mark(m, c)
	if c.Installing() {
		word = "installing"
	}
	var lines []paneLine
	say := func(style lipgloss.Style, text string) {
		for _, l := range wrapPlain(text, width) {
			lines = append(lines, paneLine{text: style.Render(strings.TrimRight(l, " "))})
		}
	}
	gap := func() { lines = append(lines, paneLine{}) }
	lines = append(lines, paneLine{text: joinEnds(t.Fg(t.Palette.Text).Bold(true).Render(ansi.Truncate(c.Title, max(width-len(word)-2, 4), t.Glyphs.Ellipsis)), shade.Render(word), width)})
	say(t.Dim(), c.Summary)
	switch {
	case d.asking != nil:
		gap()
		lines = append(lines, d.question(m, width)...)
		return d.placed(m, lines, width, room, y, x)
	case c.Installing():
		gap()
		lines = append(lines, d.progress(m, c, width)...)
	default:
		if c.Description != "" {
			gap()
			say(t.Fg(t.Palette.Secondary), c.Description)
		}
		if c.State.Text != "" && c.State.Condition != feature.Missing {
			gap()
			style := t.Dim()
			if c.State.Condition == feature.Broken {
				style = t.Fg(t.Palette.Error)
			}
			say(style, capital(c.State.Text))
		}
		if c.Install.State == installs.Failed && !c.Installing() && (c.State.Condition == feature.Missing || c.State.Condition == feature.Broken) {
			gap()
			say(t.Fg(t.Palette.Error), "The last installation failed: "+c.Install.Error+".")
			say(t.Dim(), "What it said is in "+c.Install.Log)
		}
	}
	rows := d.choices(c)
	if len(rows) > 0 {
		gap()
	}
	d.row = step(d.row, 0, len(rows))
	for i, r := range rows {
		if r.setting == nil && i > 0 && rows[i-1].setting != nil {
			gap()
		}
		on := d.inside && i == d.row
		line := r.draw(m, width, on)
		line.current = on
		line.do = func(m *Model) tea.Cmd {
			d.inside, d.row = true, i
			return r.do(m)
		}
		lines = append(lines, line)
		if r.under != nil {
			lines = append(lines, r.under(m, width)...)
		}
	}
	var last *feature.Setting
	if d.inside && d.row < len(rows) {
		last = rows[d.row].setting
	}
	if last != nil && last.Help != "" {
		gap()
		say(t.Dim(), last.Help)
	}
	if d.refused != "" {
		gap()
		say(t.Fg(t.Palette.Error), d.refused)
	} else if d.done {
		gap()
		say(t.Fg(t.Palette.Success), t.Glyphs.Check+" Done")
	}
	if c.Installing() {
		gap()
		say(t.Dim(), "You can close this screen, and dae as well: it goes on by itself.")
	}
	return d.placed(m, lines, width, room, y, x)
}

// placed cuts out the lines there is room for, and remembers where they can be clicked.
func (d *componentsDialog) placed(m *Model, lines []paneLine, width, room, y, x int) []string {
	t := m.theme
	if d.follow {
		d.follow = false
		first := slices.IndexFunc(lines, func(l paneLine) bool { return l.current })
		last := len(lines) - 1
		for last >= 0 && !lines[last].current {
			last--
		}
		if first >= 0 {
			// The help below the row is wanted as well, where it fits.
			d.top = min(max(d.top, min(last+4, len(lines)-1)-room+1), first)
			if last < room-1 && len(lines) <= room {
				d.top = 0
			}
		}
	}
	d.top = min(max(d.top, 0), max(len(lines)-room, 0))
	var out []string
	for i := d.top; i < len(lines) && len(out) < room; i++ {
		l := lines[i]
		text := l.text
		if i > d.top && len(out) == room-1 && i < len(lines)-1 {
			out = append(out, t.Faint().Render(fmt.Sprintf("%s %d more lines", t.Glyphs.ArrowDown, len(lines)-i)))
			break
		}
		if l.do != nil {
			d.spots = append(d.spots, spot{y: y + len(out), from: x, to: x + width, mark: x + l.mark, end: x + l.end, do: l.do})
		}
		out = append(out, text)
	}
	return out
}

// question draws what is asked in the place of the settings.
func (d *componentsDialog) question(m *Model, width int) []paneLine {
	t := m.theme
	q := d.asking
	out := []paneLine{{text: t.Fg(t.Palette.Warning).Bold(true).Render(ansi.Truncate(q.title, width, t.Glyphs.Ellipsis))}}
	if len(q.lines) > 0 {
		out = append(out, paneLine{})
	}
	for _, l := range q.lines {
		for i, part := range wrapPlain(l, width-2) {
			if i > 0 && strings.HasPrefix(l, t.Glyphs.Cross) {
				part = "  " + part
			}
			out = append(out, paneLine{text: t.Fg(t.Palette.Secondary).Render(part)})
		}
	}
	out = append(out, paneLine{})
	for _, losing := range []bool{false, true} {
		label := map[bool]string{false: q.keep, true: q.lose}[losing]
		lead, style := "  ", t.Fg(t.Palette.Text)
		if q.losing == losing {
			lead, style = t.Glyphs.Pointer+" ", t.Fg(t.Palette.Suggestion)
		}
		out = append(out, paneLine{text: style.Render(lead + label), mark: 2, end: 2 + ansi.StringWidth(label), current: q.losing == losing,
			do: func(m *Model) tea.Cmd { return d.settle(m, losing) }})
	}
	return out
}

// button is a row that does something. It looks like one whether it is pointed at or not.
func (m *Model) button(label, note string, on bool) paneLine {
	t := m.theme
	lead, style := "  ", t.Fg(t.Palette.Text)
	if on {
		lead, style = t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" "), t.Fg(t.Palette.Suggestion).Bold(true)
	}
	body := " " + label + " "
	if t.Plain || t.Palette.Selection == nil {
		if body = "[" + label + "]"; on {
			style = style.Reverse(true)
		}
	} else {
		style = style.Background(t.Palette.Selection)
	}
	text := lead + style.Render(body)
	if note != "" {
		text += "  " + t.Dim().Render(note)
	}
	return paneLine{text: text, mark: 3, end: 3 + ansi.StringWidth(label)}
}

// setting draws the row of one, its value at the right.
func (d *componentsDialog) setting(m *Model, s *feature.Setting, width int, on bool) paneLine {
	t := m.theme
	lead, label := "  ", t.Fg(t.Palette.Text)
	if on {
		lead, label = t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" "), t.Fg(t.Palette.Suggestion)
	}
	value, shade := components.Label(*s), t.Fg(t.Palette.Secondary)
	switch {
	case d.busy == "set "+s.Key:
		value = ansi.Strip(m.spin())
	case s.Kind == feature.Toggle && value == "on":
		value, shade = t.Glyphs.Check+" on", t.Fg(t.Palette.Success)
	case s.Kind == feature.Toggle, s.Kind == feature.Secret && value == "none":
		shade = t.Dim()
	case s.Kind == feature.Text && value == "":
		value, shade = "empty", t.Faint()
	case s.Kind == feature.Open:
		value, shade = t.Glyphs.ArrowRight, t.Dim()
	}
	names := min(ansi.StringWidth(s.Label), width*3/5)
	value = ansi.Truncate(oneLine(value), max(width-2-names-2, 4), t.Glyphs.Ellipsis)
	return paneLine{text: joinEnds(lead+label.Render(ansi.Truncate(s.Label, names, t.Glyphs.Ellipsis)), shade.Render(value), width), mark: 2, end: 2 + names}
}

// beneath is the list of options or the field under the setting that is being changed.
func (d *componentsDialog) beneath(m *Model, c *components.Component, s *feature.Setting, width int) []paneLine {
	if d.editing == nil || d.editing.Key != s.Key {
		return nil
	}
	t := m.theme
	const indent = 4
	if s.Kind == feature.Choice {
		names := 0
		for _, o := range s.Options {
			names = max(names, ansi.StringWidth(firstOf(o.Label, o.Value)))
		}
		names = min(names, width-indent-4)
		var out []paneLine
		for i, o := range s.Options {
			on := i == d.option
			lead, style := "  ", t.Fg(t.Palette.Text)
			if on {
				lead, style = t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" "), t.Fg(t.Palette.Suggestion)
			}
			text := strings.Repeat(" ", indent-2) + lead + style.Render(padRight(ansi.Truncate(firstOf(o.Label, o.Value), names, t.Glyphs.Ellipsis), names))
			if o.Value == s.Value {
				text += " " + t.Fg(t.Palette.Success).Render(t.Glyphs.Check)
			} else {
				text += strings.Repeat(" ", 1+ansi.StringWidth(t.Glyphs.Check))
			}
			if o.Note != "" {
				text += " " + t.Dim().Render(o.Note)
			}
			out = append(out, paneLine{text: ansi.Truncate(text, width, t.Glyphs.Ellipsis), mark: indent, end: indent + names, current: on, do: func(m *Model) tea.Cmd {
				d.option = i
				return d.accept(m, c)
			}})
		}
		return out
	}
	caret := t.Style().Reverse(true).Render(" ")
	rows := []string{caret + t.Faint().Render("paste it here")}
	switch {
	case d.field != nil:
		rows = m.typed(d.field, width-indent-1, "type it here")
	case d.secret != "":
		rows = []string{t.Dim().Render(fmt.Sprintf("%d characters, not shown", len([]rune(d.secret)))) + caret}
	}
	var out []paneLine
	for i, row := range rows {
		lead := strings.Repeat(" ", indent)
		if i == 0 {
			lead = "  " + t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Prompt+" ")
		}
		out = append(out, paneLine{text: lead + row, current: true})
	}
	return out
}

// progress draws an installation under way.
func (d *componentsDialog) progress(m *Model, c *components.Component, width int) []paneLine {
	t := m.theme
	p := c.Install.Progress
	out := []paneLine{{text: t.Fg(t.Palette.Text).Render(ansi.Truncate(firstOf(p.Step, "Starting")+t.Glyphs.Ellipsis, width, ""))}}
	if share, ok := shareOf(p); ok {
		percent := fmt.Sprintf(" %3.0f%%", math.Floor(share*100))
		out = append(out, paneLine{text: m.gauge(share, min(width-len(percent), 50)) + t.Fg(t.Palette.Text).Render(percent)})
	}
	if text := howFar(c.Install, " "+t.Glyphs.Separator+" "); text != "" {
		out = append(out, paneLine{text: t.Dim().Render(ansi.Truncate(text, width, t.Glyphs.Ellipsis))})
	}
	return out
}

// gauge is a bar that is full to a share.
func (m *Model) gauge(share float64, cells int) string {
	t := m.theme
	cells = max(cells, 4)
	full := int(share * float64(cells))
	return t.Fg(t.Palette.Accent).Render(strings.Repeat(t.Glyphs.Gauge[0], full)) + t.Faint().Render(strings.Repeat(t.Glyphs.Gauge[1], cells-full))
}

// howFar says in words how much is done, how fast it goes and how long it may still take.
func howFar(r installs.Record, sep string) string {
	p := r.Progress
	if p.Unit != "" {
		if p.Total <= 0 {
			return ""
		}
		return fmt.Sprintf("%d of %d %s", p.Done, p.Total, p.Unit)
	}
	if p.Done <= 0 && p.Total <= 0 {
		return ""
	}
	parts := []string{formatBytes(int(p.Done))}
	if p.Total > 0 {
		parts[0] += " of " + formatBytes(int(p.Total))
	}
	if r.Rate > 0 {
		parts = append(parts, formatBytes(int(r.Rate))+" a second")
		if left := (p.Total - p.Done) / r.Rate; p.Total > 0 && left > 0 {
			parts = append(parts, "about "+formatElapsed(time.Duration(left)*time.Second)+" left")
		}
	}
	return strings.Join(parts, sep)
}

// installRow is the line of the conversation that says an installation goes on.
func (m *Model) installRow() []string {
	if len(m.installs) == 0 {
		return nil
	}
	t := m.theme
	r := m.installs[0]
	sep := " " + t.Glyphs.Separator + " "
	text := t.Dim().Render("Installing " + r.Title)
	if share, ok := shareOf(r.Progress); ok {
		text += " " + m.gauge(share, 12) + t.Dim().Render(fmt.Sprintf(" %.0f%%", math.Floor(share*100)))
	}
	if n := len(m.installs) - 1; n > 0 {
		text += t.Dim().Render(fmt.Sprintf("%sand %d more", sep, n))
	}
	text += t.Faint().Render(sep + "/components")
	return []string{"", "  " + ansi.Truncate(text, max(m.width-3, 8), t.Glyphs.Ellipsis)}
}

// click, hovers and wheel are the mouse in the screen, in its own rows.
func (d *componentsDialog) click(m *Model, x, y int) tea.Cmd {
	if s := d.spotAt(x, y); s != nil {
		return s.do(m)
	}
	return nil
}

func (d *componentsDialog) hovers(x, y int) bool { return d.spotAt(x, y) != nil }

func (d *componentsDialog) wheel(m *Model, x, delta int) {
	if d.middle > 0 && x < d.middle {
		d.choose(step(d.chosen, delta, len(d.list)))
		return
	}
	if d.middle > 0 || d.inside {
		d.top = max(d.top+3*delta, 0)
		return
	}
	d.choose(step(d.chosen, delta, len(d.list)))
}

func lowerFirst(s string) string {
	r := []rune(s)
	if len(r) > 1 && strings.ToUpper(string(r[1])) != string(r[1]) {
		r[0] = []rune(strings.ToLower(string(r[0])))[0]
	}
	return string(r)
}
