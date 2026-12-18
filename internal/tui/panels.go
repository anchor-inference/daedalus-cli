package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/diff"
	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

func ansiTruncate(m *Model, s string, width int) string {
	return ansi.Truncate(oneLine(s), max(width, 4), m.theme.Glyphs.Ellipsis)
}

// tryStatus runs a status line command once and gives its output or its error.
func tryStatus(ctx context.Context, command string, input map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, statusWall)
	defer cancel()
	data, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	cmd := shellCommand(ctx, command)
	cmd.Stdin = strings.NewReader(string(data))
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return "", errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	return strings.TrimRight(printableText(string(out)), "\n"), err
}

func printableText(s string) string { return strings.Join(printableLines(s), "\n") }

// fact is one row of a read-only page: a label and its value.
func (m *Model) fact(label, value string, width int) []string {
	t := m.theme
	var out []string
	for i, line := range wrapPlain(value, max(m.width-5-width, 10)) {
		if i > 0 {
			label = ""
		}
		out = append(out, t.Dim().Render(padRight(label, width))+t.Fg(t.Palette.Text).Render(line))
	}
	return out
}

// openSettings opens the panel of /status, /config and /usage at one of its pages.
func (m *Model) openSettings(name string) tea.Cmd {
	status := &panel{loading: true}
	status.loaded = func(m *Model, p *panel, data any) {
		s, _ := data.(Status)
		p.lines = func(m *Model) []string {
			items := append([]StatusItem(nil), s.Items...)
			// What the screen knows itself, unless the agent has said it already: one on this machine
			// keeps its settings where the screen does.
			for _, own := range []StatusItem{{"Permissions", guardWords[m.guard]}, {"Colours", m.themeLabel(m.prefs.Theme)}, {"Settings", shortPath(m.configHome())}} {
				said := slices.ContainsFunc(items, func(i StatusItem) bool { return i.Label == own.Label })
				if !said && own.Value != "" {
					items = append(items, own)
				}
			}
			width := 10
			for _, item := range items {
				width = max(width, len(item.Label)+2)
			}
			var out []string
			for _, item := range items {
				out = append(out, m.fact(item.Label, item.Value, width)...)
			}
			return out
		}
	}
	d := &tabbed{title: "Settings", names: []string{"Status", "Config", "Usage"}, pages: []page{status, m.configPage(), &panel{lines: (*Model).usageRows}}}
	for i, n := range d.names {
		if n == name {
			d.active = i
		}
	}
	m.dialog = d
	return m.load("Status", func(ctx context.Context) (any, error) { return m.backend.Status(ctx) })
}

var guardWords = map[Guard]string{
	GuardAsk: "manual: asks before edits and commands", GuardEdits: "accepts edits, asks before commands", GuardPlan: "plan: reads only",
	GuardAuto: "auto: decides what needs asking", GuardBypass: "bypasses every permission",
}

// usageRows is /usage: the cost, the time, and the tokens by model.
func (m *Model) usageRows() []string {
	t := m.theme
	u := m.usage
	money := func(v float64, unknown bool) string {
		switch {
		case unknown && v == 0:
			return "not known"
		case unknown:
			return fmt.Sprintf("more than $%.2f", v)
		}
		return fmt.Sprintf("$%.2f", v)
	}
	var out []string
	if u.CostUSD > 0 || u.CostUnknown {
		out = append(out, m.fact("Cost", money(u.CostUSD, u.CostUnknown), 18)...)
	}
	if u.Duration > 0 {
		out = append(out, m.fact("Time working", formatElapsed(u.Duration), 18)...)
	}
	if u.APIDuration > 0 {
		out = append(out, m.fact("Waiting for it", formatElapsed(u.APIDuration), 18)...)
	}
	if u.Requests > 0 {
		out = append(out, m.fact("Requests", itoa(u.Requests), 18)...)
	}
	if len(u.ByModel) == 0 {
		out = append(out, m.fact("Tokens in", formatTokens(u.InputTokens), 18)...)
		out = append(out, m.fact("Tokens out", formatTokens(u.OutputTokens), 18)...)
		if u.CacheRead > 0 {
			out = append(out, m.fact("From the cache", formatTokens(u.CacheRead), 18)...)
		}
		return out
	}
	if len(out) > 0 {
		out = append(out, "")
	}
	row := func(style lipgloss.Style, cells ...string) string {
		column := 10
		name := max(m.width-4-5*column, 12)
		if m.width < 70 {
			// A narrow window keeps what matters most: in, out and the cost.
			column = min(column, max((m.width-4-10)/3, 6))
			name = max(m.width-4-3*column, 6)
			cells = []string{cells[0], cells[1], cells[2], cells[5]}
		}
		line := padRight(ansi.Truncate(cells[0], name-1, t.Glyphs.Ellipsis), name)
		for _, c := range cells[1:] {
			line += strings.Repeat(" ", max(column-ansi.StringWidth(c), 0)) + c
		}
		return style.Render(line)
	}
	out = append(out, row(t.Dim(), "Model", "in", "out", "cached", "stored", "cost"))
	for _, by := range u.ByModel {
		cost := fmt.Sprintf("$%.2f", by.CostUSD)
		if by.CostUnknown {
			cost = "?"
		}
		out = append(out, row(t.Fg(t.Palette.Text), by.Model, formatTokens(by.InputTokens), formatTokens(by.OutputTokens), formatTokens(by.CacheRead), formatTokens(by.CacheWrite), cost))
	}
	return out
}

// configPage lists the settings; enter or space changes the one under the pointer and saves at once.
func (m *Model) configPage() *picker {
	_, compacts := m.backend.(Compactor)
	_, goals := m.backend.(GoalKeeper)
	p := &picker{filterable: true, footer: "enter to change " + m.theme.Glyphs.Separator + " esc to close"}
	onOff := map[bool]string{true: "on", false: "off"}
	refresh := func(m *Model) {
		editor := "normal"
		if m.prefs.Vim {
			editor = "vim"
		}
		escape := firstOf(m.prefs.VimEscape, "off")
		p.items = []pickItem{
			{label: "Colours", right: m.themeLabel(m.prefs.Theme), value: "theme"},
			{label: "Editing", right: editor, value: "vim"},
			{label: "Two letters that leave vim's insert mode", right: escape, value: "escape"},
			{label: "Full screen", right: onOff[!m.prefs.Inline], value: "inline"},
			{label: "Show the model's thinking", right: onOff[m.prefs.ShowThinking], value: "thinking"},
			{label: "Show every call in full", right: onOff[m.prefs.Verbose], value: "verbose"},
			{label: "Answer the output of ! commands", right: onOff[m.prefs.AnswerShellOn()], value: "shell"},
			{label: "Notify when the window is in the background", right: onOff[m.prefs.NotifyOn()], value: "notify"},
			{label: "Tips under the spinner", right: onOff[m.prefs.TipsOn()], value: "tips"},
			{label: "Suggest the next prompt", right: onOff[m.prefs.SuggestionsOn()], value: "suggestions"},
			{label: "Reduce motion", right: onOff[m.prefs.ReducedMotion], value: "motion"},
			{label: "Screen reader", right: onOff[m.prefs.ScreenReader], value: "reader"},
		}
		if compacts {
			p.items = append(p.items, pickItem{label: "Summarise the conversation by itself", right: m.theme.Glyphs.Ellipsis, value: "compaction"})
		}
		if goals {
			p.items = append(p.items, pickItem{label: "When a goal pauses by itself", right: m.theme.Glyphs.Ellipsis, value: "goal"})
		}
	}
	flip := func(v bool) *bool {
		v = !v
		return &v
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		switch item.value {
		case "compaction":
			return m.openCompaction("")
		case "goal":
			return m.openUsualGoalLimits()
		case "theme":
			names := m.themeNames()
			i := 0
			for j, n := range names {
				if n == m.prefs.Theme {
					i = j
				}
			}
			m.prefs.Theme = names[(i+1)%len(names)]
			m.applyTheme()
		case "vim":
			m.setVim(!m.prefs.Vim)
		case "escape":
			m.prefs.VimEscape = map[string]string{"": "jj", "jj": "jk", "jk": ""}[m.prefs.VimEscape]
			m.editor.SetVimEscape(m.prefs.VimEscape)
		case "inline":
			m.prefs.Inline = !m.prefs.Inline
			m.committed = len(m.items)
		case "thinking":
			m.prefs.ShowThinking = !m.prefs.ShowThinking
		case "verbose":
			m.prefs.Verbose = !m.prefs.Verbose
		case "shell":
			m.prefs.AnswerShell = flip(m.prefs.AnswerShellOn())
		case "notify":
			m.prefs.Notify = flip(m.prefs.NotifyOn())
		case "tips":
			m.prefs.Tips = flip(m.prefs.TipsOn())
		case "suggestions":
			m.prefs.Suggestions = flip(m.prefs.SuggestionsOn())
			m.suggestion.drop()
		case "motion":
			m.prefs.ReducedMotion = !m.prefs.ReducedMotion
		case "reader":
			m.prefs.ScreenReader = !m.prefs.ScreenReader
			m.committed = len(m.items)
			m.applyTheme()
		}
		refresh(m)
		return m.savePrefs()
	}
	refresh(m)
	return p
}

func (m *Model) customThemes() map[string]theme.Custom {
	if dir := m.configHome(); dir != "" {
		return theme.LoadCustom(filepath.Join(dir, "themes"))
	}
	return nil
}

// themeNames are the themes to choose from; the empty name follows the terminal.
func (m *Model) themeNames() []string {
	return append(append([]string{""}, theme.Names...), sortedKeys(m.customThemes())...)
}

func (m *Model) themeLabel(name string) string {
	if label, ok := theme.Labels[name]; ok {
		return label
	}
	if c, ok := m.customThemes()[name]; ok {
		return c.Name
	}
	return name
}

// openThemes shows each theme on the screen as the pointer comes to it; leaving puts the old one back.
func (m *Model) openThemes(line string) {
	before := m.prefs.Theme
	p := &picker{title: "Colours", numbered: true}
	for i, name := range m.themeNames() {
		item := pickItem{label: m.themeLabel(name), value: name}
		if name == before {
			item.label += " " + m.theme.Glyphs.Check
			p.cursor = i
		}
		p.items = append(p.items, item)
	}
	p.moved = func(m *Model, item pickItem) {
		m.prefs.Theme = item.value.(string)
		m.applyTheme()
	}
	p.below = func(m *Model, item *pickItem) []string {
		sample := diff.Render(m.theme, diff.Source{Path: "greet.go", Before: themeBefore, After: themeAfter}, diff.Lines(themeBefore, themeAfter), min(m.width-4, 72), 0)
		return append([]string{""}, sample...)
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		return m.setTheme(line, firstOf(item.value.(string), "auto"))
	}
	p.closed = func(m *Model) tea.Cmd {
		m.prefs.Theme = before
		m.applyTheme()
		return nil
	}
	m.dialog = p
}

const (
	themeBefore = "func greet(name string) string {\n\treturn \"Hello, \" + name\n}\n"
	themeAfter  = "func greet(name string) string {\n\t// Nobody is called nothing.\n\treturn \"Hello, \" + orFriend(name)\n}\n"
)

// showContext puts /context into the transcript: a grid of the window, one colour to a part.
func (m *Model) showContext(line string) tea.Cmd {
	source, ok := m.backend.(ContextSource)
	if !ok {
		u := m.usage
		if u.ContextWindow <= 0 {
			return m.answer(line, "How full the window is has not been reported yet.")
		}
		return m.drawContext(line, ContextUsage{Model: m.modelName(), Used: u.ContextTokens, Window: u.ContextWindow, Parts: []ContextPart{
			{Name: "messages", Label: "In use", Tokens: u.ContextTokens}, {Name: "free", Label: "Free", Tokens: u.ContextWindow - u.ContextTokens},
		}})
	}
	return func() tea.Msg {
		usage, err := source.Context(m.ctx)
		return contextMsg{line: line, usage: usage, err: err}
	}
}

type contextMsg struct {
	line  string
	usage ContextUsage
	err   error
}

func (m *Model) drawContext(line string, u ContextUsage) tea.Cmd {
	for _, o := range m.models {
		if o.ID == u.Model {
			u.Model = firstOf(o.Label, o.ID)
		}
	}
	m.appendBlock(&block{kind: blockCommand, text: line, at: m.now(), paint: func(ctx renderContext) []string { return contextRows(ctx, u) }})
	return m.commit()
}

// partShade is the colour of a part of the context.
func partShade(t *theme.Theme, name string, n int) color.Color {
	i, ok := map[string]int{"system": 3, "tools": 2, "mcp": 5, "instructions": 4, "skills": 6, "agents": 7, "messages": 1}[name]
	if !ok {
		i = n
	}
	return t.Agent(i)
}

// contextRows draws the window as ten rows of ten squares, each a hundredth of it, with the parts by
// name beside them or, in a narrow window, under them.
func contextRows(ctx renderContext, u ContextUsage) []string {
	t := ctx.theme
	g := t.Glyphs
	window := max(u.Window, 1)
	type square struct {
		mark  string
		shade color.Color
	}
	var squares []square
	reserved := 0
	// The mark of each part in the list is the one it has in the squares: a whole one, a part of one,
	// or none for what takes no room at all.
	marks := make([]string, len(u.Parts))
	for i, p := range u.Parts {
		marks[i] = " "
		if p.Name == "reserved" && p.Tokens > 0 {
			reserved, marks[i] = max((p.Tokens*100+window/2)/window, 1), g.CellHeld
		}
		if p.Name == "free" || p.Name == "reserved" || p.Tokens <= 0 {
			continue
		}
		n := p.Tokens * 100 / window
		marks[i] = g.CellPart
		if n > 0 {
			marks[i] = g.Cell
		}
		for range n {
			squares = append(squares, square{g.Cell, partShade(t, p.Name, i)})
		}
		if n == 0 || (p.Tokens*100)%window >= window/2 {
			squares = append(squares, square{g.CellPart, partShade(t, p.Name, i)})
		}
	}
	if len(squares) > 100 {
		squares = squares[:100]
	}
	if free := slices.IndexFunc(u.Parts, func(p ContextPart) bool { return p.Name == "free" }); free >= 0 && len(squares) < 100-reserved {
		marks[free] = g.CellFree
	}
	for len(squares) < 100-reserved {
		squares = append(squares, square{g.CellFree, t.Palette.Subtle})
	}
	for len(squares) < 100 {
		squares = append(squares, square{g.CellHeld, t.Palette.Secondary})
	}
	percent := func(n int) string {
		switch p := float64(n) * 100 / float64(window); {
		case p > 0 && p < 0.05:
			return "<0.1%"
		case p > 0 && p < 1:
			return fmt.Sprintf("%.1f%%", p)
		default:
			return fmt.Sprintf("%.0f%%", p)
		}
	}
	legend := []string{
		t.Bold().Render(u.Model),
		t.Fg(t.Palette.Text).Render(formatTokens(u.Used)+" of "+formatTokens(u.Window)+" tokens") + t.Dim().Render(" ("+percent(u.Used)+")"),
		"",
	}
	labels := 0
	for _, p := range u.Parts {
		labels = max(labels, ansi.StringWidth(p.Label))
	}
	// A count cut off at the window's edge reads as a smaller one; a name does not mislead.
	labels = min(labels, max(ctx.width-15, 6))
	for i, p := range u.Parts {
		shade := partShade(t, p.Name, i)
		switch p.Name {
		case "free":
			shade = t.Palette.Subtle
		case "reserved":
			shade = t.Palette.Secondary
		}
		count := formatTokens(p.Tokens)
		legend = append(legend, t.Fg(shade).Render(marks[i])+" "+t.Fg(t.Palette.Text).Render(padRight(ansi.Truncate(p.Label, labels, g.Ellipsis), labels))+t.Dim().Render(strings.Repeat(" ", max(7-len(count), 1))+count+"  "+percent(p.Tokens)))
	}
	if u.CompactAt > 0 {
		legend = append(legend, "", t.Dim().Render("Summarised by itself at "+formatTokens(u.CompactAt)))
	}
	if ctx.flat {
		return legend
	}
	var grid []string
	for row := range 10 {
		var b strings.Builder
		for col := range 10 {
			s := squares[row*10+col]
			b.WriteString(t.Fg(s.shade).Render(s.mark) + " ")
		}
		grid = append(grid, b.String())
	}
	if ctx.width < 20+3+labels+18 {
		return append(append(grid, ""), legend...)
	}
	var out []string
	for i := 0; i < max(len(grid), len(legend)); i++ {
		left, right := strings.Repeat(" ", 20), ""
		if i < len(grid) {
			left = grid[i]
		}
		if i < len(legend) {
			right = legend[i]
		}
		out = append(out, left+"   "+right)
	}
	return out
}

func price(p *Price) string {
	if p == nil {
		return ""
	}
	short := func(v float64) string { return strings.TrimSuffix(fmt.Sprintf("%.2f", v), ".00") }
	return "$" + short(p.Input) + "/$" + short(p.Output)
}

// free reports a model that costs nothing, beside others of the same provider that do.
func (o ModelOption) free() bool {
	return !o.Plan && o.Price != nil && o.Price.Input == 0 && o.Price.Output == 0
}

// byProvider puts the models of each provider together, those that cost nothing first: among hundreds
// nobody would find them one by one. It gives the heading of each as well.
func byProvider(models []ModelOption, sep string) (sorted []ModelOption, groups []string) {
	var providers []string
	free, paid := map[string][]ModelOption{}, map[string][]ModelOption{}
	for _, o := range models {
		if len(free[o.Provider])+len(paid[o.Provider]) == 0 {
			providers = append(providers, o.Provider)
		}
		if o.free() {
			free[o.Provider] = append(free[o.Provider], o)
		} else {
			paid[o.Provider] = append(paid[o.Provider], o)
		}
	}
	for _, p := range providers {
		for _, o := range free[p] {
			heading := firstOf(o.ProviderLabel, p)
			if len(paid[p]) > 0 {
				heading += " " + sep + " free"
			}
			sorted, groups = append(sorted, o), append(groups, heading)
		}
		for _, o := range paid[p] {
			sorted, groups = append(sorted, o), append(groups, firstOf(o.ProviderLabel, p))
		}
	}
	return sorted, groups
}

// openModels lists the models; left and right change the effort of the one pointed at.
// Detail says in a row what a model is, what it costs and how much it can read.
func (o ModelOption) Detail(separator string) string {
	cost := price(o.Price)
	switch {
	case o.Plan:
		cost = "in the plan"
	case o.free():
		cost = "free"
	}
	window := ""
	if o.ContextWindow > 0 {
		window = formatTokens(o.ContextWindow) + " context"
	}
	parts := slices.DeleteFunc([]string{o.Description, cost, window}, func(s string) bool { return s == "" })
	return strings.Join(parts, " "+separator+" ")
}

func (m *Model) openModels(line string) tea.Cmd {
	p := &picker{title: "Model", loading: true, footer: "enter to choose " + m.theme.Glyphs.Separator + " ←/→ for the effort " + m.theme.Glyphs.Separator + " esc to cancel"}
	type choice struct {
		option ModelOption
		effort int
	}
	label := func(m *Model, c *choice) string {
		if len(c.option.Efforts) == 0 {
			return ""
		}
		return m.theme.Glyphs.Level(c.effort, len(c.option.Efforts)) + " " + c.option.Efforts[c.effort]
	}
	p.loaded = func(m *Model, p *picker, data any) {
		models, ok := data.([]ModelOption)
		if !ok {
			return
		}
		m.models = models
		// A list too long for its digits is searched instead.
		p.filterable = len(models) > 9
		p.numbered = !p.filterable
		sorted, groups := byProvider(models, m.theme.Glyphs.Separator)
		for at, o := range sorted {
			c := &choice{option: o, effort: max(slices.Index(o.Efforts, o.Effort), 0)}
			if i := slices.Index(o.Efforts, m.session.Effort); i >= 0 {
				c.effort = i
			}
			item := pickItem{label: firstOf(o.Label, o.ID), detail: firstOf(o.Detail(m.theme.Glyphs.Separator), o.ID), value: c, group: groups[at], find: o.ID, right: label(m, c)}
			if o.ID == m.session.Model {
				item.label += " " + m.theme.Glyphs.Check
				p.cursor = len(p.items)
			}
			p.items = append(p.items, item)
		}
	}
	p.side = func(m *Model, item *pickItem, delta int) {
		c := item.value.(*choice)
		c.effort = step(c.effort, delta, len(c.option.Efforts))
		item.right = label(m, c)
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		c := item.value.(*choice)
		effort := ""
		if len(c.option.Efforts) > 0 {
			effort = c.option.Efforts[c.effort]
		}
		return m.setModel(line, c.option.ID, effort)
	}
	m.dialog = p
	return m.load("models", func(ctx context.Context) (any, error) { return m.backend.Models(ctx) })
}

// effortDialog is a slider between a quick and a thorough answer.
type effortDialog struct {
	line   string
	levels []string
	at     int
}

// noEfforts is said of a model without levels to choose from.
const noEfforts = " has no levels of effort: it thinks as long as it finds right."

func (m *Model) openEffort(line string) tea.Cmd {
	d := &effortDialog{line: line, levels: m.efforts()}
	if len(d.levels) == 0 {
		return m.answer(line, m.modelName()+noEfforts)
	}
	for i, e := range d.levels {
		if e == m.session.Effort {
			d.at = i
		}
	}
	m.dialog = d
	return nil
}

func (d *effortDialog) view(m *Model) []string {
	t := m.theme
	gap := max(min((m.width-8)/max(len(d.levels), 1), 14), 7)
	var track, names strings.Builder
	for i, e := range d.levels {
		style, mark := t.Dim(), t.Glyphs.Level(0, len(d.levels))
		if i <= d.at {
			mark = t.Glyphs.Level(len(d.levels)-1, len(d.levels))
			style = t.Fg(t.Palette.Accent)
		}
		track.WriteString(style.Render(mark))
		if i < len(d.levels)-1 {
			line := t.Faint()
			if i < d.at {
				line = t.Fg(t.Palette.Accent)
			}
			track.WriteString(line.Render(strings.Repeat(t.Glyphs.Rule, gap-1)))
		}
		name := t.Dim()
		if i == d.at {
			name = t.Fg(t.Palette.Accent).Bold(true)
		}
		names.WriteString(name.Render(padRight(ansi.Truncate(e, gap-1, ""), gap)))
	}
	body := []string{
		t.Dim().Render("Quicker at the left, more thorough at the right."), "",
		track.String(), names.String(),
	}
	return m.framed("Effort", nil, 0, body, "←/→ to move "+t.Glyphs.Separator+" enter to choose "+t.Glyphs.Separator+" esc to cancel")
}

func (d *effortDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "left", "down", "h":
		d.at = step(d.at, -1, len(d.levels))
	case "right", "up", "l":
		d.at = step(d.at, 1, len(d.levels))
	case "enter":
		m.closeDialog()
		return m.setModel(d.line, m.session.Model, d.levels[d.at])
	case "esc", "q":
		return d.cancel(m)
	default:
		if i, ok := digit(msg); ok && i < len(d.levels) {
			d.at = i
		}
	}
	return nil
}

func (d *effortDialog) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	return nil
}
func (d *effortDialog) update(m *Model, msg dialogMsg) tea.Cmd { return nil }

// openPermissions shows the rules by kind, what was refused lately, and the folders.
func (m *Model) openPermissions() tea.Cmd {
	keeper, ok := m.backend.(RuleKeeper)
	if !ok {
		return nil
	}
	sep := " " + m.theme.Glyphs.Separator + " "
	reload := m.load("rules", func(ctx context.Context) (any, error) { return keeper.Permissions(ctx) })
	change := func(m *Model, fn func(ctx context.Context) error) tea.Cmd {
		return func() tea.Msg {
			if err := fn(m.ctx); err != nil {
				return dialogMsg{kind: "rules", err: err}
			}
			return reload()
		}
	}
	d := &tabbed{title: "Permissions", names: []string{"Refused lately", "Allow", "Ask", "Deny", "Folders"}}

	blocked := &picker{loading: true, empty: "Nothing was refused without asking you.", footer: "enter to allow it from now on" + sep + "o to allow it once" + sep + "esc to close"}
	blocked.loaded = func(m *Model, p *picker, data any) {
		rules, _ := data.(Permissions)
		p.items = nil
		for _, b := range rules.Blocked {
			p.items = append(p.items, pickItem{label: b.Tool + " " + oneLine(b.Text), second: b.Reason, right: relativeTime(m.now(), b.At), value: b.ID})
		}
	}
	blocked.choose = func(m *Model, item pickItem) tea.Cmd {
		return change(m, func(ctx context.Context) error { return keeper.AllowBlocked(ctx, item.value.(string), false) })
	}
	blocked.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if msg.String() != "o" || item == nil {
			return nil, false
		}
		id := item.value.(string)
		return change(m, func(ctx context.Context) error { return keeper.AllowBlocked(ctx, id, true) }), true
	}
	d.pages = append(d.pages, blocked)

	rulePage := func(kind RuleKind, about string) *picker {
		p := &picker{loading: true, subtitle: about, empty: "No rules yet.", footer: "a to add" + sep + "d to delete" + sep + "esc to close"}
		field := textedit.New()
		p.loaded = func(m *Model, p *picker, data any) {
			rules, _ := data.(Permissions)
			p.items = nil
			for _, r := range rules.Rules {
				if r.Kind == kind {
					p.items = append(p.items, pickItem{label: r.Rule, right: r.Scope, value: r})
				}
			}
		}
		p.below = func(m *Model, item *pickItem) []string { return nil }
		p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
			if p.typing {
				if msg.String() == "esc" {
					p.typing, p.subtitle = false, about
					return nil, true
				}
				if field.HandleKey(msg) != textedit.Submit {
					p.subtitle = "New rule: " + field.Value() + "_"
					return nil, true
				}
				rule := PermissionRule{Kind: kind, Rule: strings.TrimSpace(field.Value()), Scope: "local"}
				p.typing, p.subtitle = false, about
				field.Reset()
				if rule.Rule == "" {
					return nil, true
				}
				return change(m, func(ctx context.Context) error { return keeper.AddRule(ctx, rule) }), true
			}
			switch msg.String() {
			case "a":
				p.typing, p.subtitle = true, "New rule, such as Bash(npm test *) or Edit(src/**): _"
				return nil, true
			case "d", "delete", "backspace":
				if item != nil {
					rule := item.value.(PermissionRule)
					return change(m, func(ctx context.Context) error { return keeper.RemoveRule(ctx, rule) }), true
				}
			}
			return nil, false
		}
		return p
	}
	d.pages = append(d.pages,
		rulePage(RuleAllow, "These run without asking you."),
		rulePage(RuleAsk, "These ask you every time, whatever the mode."),
		rulePage(RuleDeny, "These never run. A rule here is stronger than the others."),
	)
	folders := &picker{loading: true, subtitle: "The agent works in these folders.", footer: "/add-dir adds one" + sep + "esc to close"}
	folders.loaded = func(m *Model, p *picker, data any) {
		rules, _ := data.(Permissions)
		p.items = nil
		for i, f := range rules.Folders {
			item := pickItem{label: shortPath(f)}
			if i == 0 {
				item.right = "this session's"
			}
			p.items = append(p.items, item)
		}
	}
	d.pages = append(d.pages, folders)
	d.active = 1
	m.dialog = d
	return reload
}

// openMCP lists the MCP servers, with what can be done about the one pointed at.
func (m *Model) openMCP() tea.Cmd {
	keeper, ok := m.backend.(MCPKeeper)
	if !ok {
		return nil
	}
	sep := " " + m.theme.Glyphs.Separator + " "
	reload := m.load("mcp", func(ctx context.Context) (any, error) { return keeper.MCPServers(ctx) })
	p := &picker{title: "MCP servers", loading: true, empty: "No MCP servers are set up. They are read from .mcp.json here and from your settings.",
		footer: "r to restart" + sep + "space to switch on or off" + sep + "l to sign in" + sep + "esc to close"}
	p.loaded = func(m *Model, p *picker, data any) {
		servers, _ := data.([]MCPServer)
		m.mcp = servers
		g := m.theme.Glyphs
		p.items = nil
		for _, s := range servers {
			state := map[MCPState]string{MCPConnected: g.Check + " connected", MCPConnecting: "connecting" + g.Ellipsis, MCPFailed: g.Cross + " failed", MCPDisabled: "off"}[s.State]
			if s.NeedsAuth {
				state = g.Warning + " sign in"
			}
			detail := s.Scope
			if n := len(s.Tools); n > 0 {
				detail = fmt.Sprintf("%d %s%s%s", n, plural(n, "tool", "tools"), sep, s.Scope)
			}
			p.items = append(p.items, pickItem{label: s.Name, detail: detail, right: state, value: s})
		}
	}
	p.below = func(m *Model, item *pickItem) []string {
		s, ok := item.value.(MCPServer)
		t := m.theme
		switch {
		case !ok:
			return nil
		case s.Err != "":
			out := []string{""}
			for _, line := range wrapPlain(s.Err, m.width-4) {
				out = append(out, t.Fg(t.Palette.Error).Render(line))
			}
			return out
		case len(s.Tools) > 0:
			out := []string{""}
			lines := wrapPlain(strings.Join(s.Tools, ", "), m.width-4)
			if len(lines) > 4 {
				lines = append(lines[:4], t.Glyphs.Ellipsis)
			}
			for _, line := range lines {
				out = append(out, t.Dim().Render(line))
			}
			return out
		}
		return nil
	}
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if item == nil {
			return nil, false
		}
		s := item.value.(MCPServer)
		var fn func(ctx context.Context) error
		switch msg.String() {
		case "r":
			fn = func(ctx context.Context) error { return keeper.RestartMCP(ctx, s.Name) }
		case "space", "enter":
			if s.NeedsAuth && msg.String() == "enter" {
				return m.loginMCP(keeper, s.Name), true
			}
			fn = func(ctx context.Context) error { return keeper.EnableMCP(ctx, s.Name, s.State == MCPDisabled) }
		case "l":
			return m.loginMCP(keeper, s.Name), true
		default:
			return nil, false
		}
		item.right = "…"
		return func() tea.Msg {
			if err := fn(m.ctx); err != nil {
				return dialogMsg{kind: "mcp", err: err}
			}
			return reload()
		}, true
	}
	m.dialog = p
	return reload
}

func (m *Model) loginMCP(keeper MCPKeeper, name string) tea.Cmd {
	m.closeDialog()
	return m.side("/mcp", func(ctx context.Context) (string, error) {
		url, err := keeper.LoginMCP(ctx, name)
		if err != nil {
			return "", err
		}
		if url == "" {
			return "Sign in to " + name + " in the browser that has opened.", nil
		}
		return "Open this to sign in to " + name + ":\n" + url, nil
	})
}

func (m *Model) openAgents() tea.Cmd {
	lister, ok := m.backend.(AgentLister)
	if !ok {
		return nil
	}
	p := &picker{title: "Agents", loading: true, empty: "No agents are defined. They are Markdown files in .claude/agents or your own agents folder.", footer: "enter to mention one in the prompt " + m.theme.Glyphs.Separator + " esc to close"}
	p.loaded = func(m *Model, p *picker, data any) {
		agents, _ := data.([]AgentInfo)
		for _, a := range agents {
			p.items = append(p.items, pickItem{label: a.Name, detail: a.Description, right: firstOf(a.Model, "same model"), value: a})
		}
	}
	p.below = func(m *Model, item *pickItem) []string {
		a, ok := item.value.(AgentInfo)
		if !ok {
			return nil
		}
		tools := "every tool"
		if len(a.Tools) > 0 {
			tools = strings.Join(a.Tools, ", ")
		}
		out := append([]string{""}, m.fact("May use", tools, 10)...)
		if a.Source != "" {
			out = append(out, m.fact("From", shortPath(a.Source), 10)...)
		}
		return out
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		m.editor.InsertText("Use the " + item.value.(AgentInfo).Name + " agent to ")
		return nil
	}
	m.dialog = p
	return m.load("agents", func(ctx context.Context) (any, error) { return lister.Agents(ctx) })
}

func (m *Model) openHooks() tea.Cmd {
	lister, ok := m.backend.(HookLister)
	if !ok {
		return nil
	}
	p := &picker{title: "Hooks", loading: true, empty: "No hooks are set up. They are read from the settings files.", footer: "esc to close"}
	p.loaded = func(m *Model, p *picker, data any) {
		hooks, _ := data.([]HookInfo)
		for _, h := range hooks {
			p.items = append(p.items, pickItem{group: h.Event, label: firstOf(h.Matcher, "every call"), detail: oneLine(h.Command), right: shortPath(h.Source)})
		}
	}
	m.dialog = p
	return m.load("hooks", func(ctx context.Context) (any, error) { return lister.Hooks(ctx) })
}

// openSkills lists the skills, to use one or, where the backend can, to switch it off and on.
func (m *Model) openSkills() tea.Cmd {
	sep := " " + m.theme.Glyphs.Separator + " "
	p := &picker{title: "Skills", filterable: true, empty: "No skills were found. They are folders with a SKILL.md, here or in your own skills folder.", footer: "enter to use one" + sep + "esc to close"}
	m.dialog = p
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		s := item.value.(SkillInfo)
		if !s.Enabled || !s.Typed {
			return nil
		}
		m.closeDialog()
		m.editor.SetValue("/" + s.Name + " ")
		return nil
	}
	keeper, ok := m.backend.(SkillKeeper)
	if !ok {
		for _, c := range m.commands {
			if c.Source == CommandSkill {
				p.items = append(p.items, pickItem{label: "/" + c.Name, detail: c.Description, right: c.Scope, value: SkillInfo{Name: c.Name, Enabled: true, Typed: true}})
			}
		}
		return nil
	}
	p.loading, p.footer = true, "enter to use one"+sep+"space to switch on or off"+sep+"esc to close"
	reload := m.load("skills", func(ctx context.Context) (any, error) { return keeper.Skills(ctx) })
	p.loaded = func(m *Model, p *picker, data any) {
		skills, _ := data.([]SkillInfo)
		p.items = nil
		for _, s := range skills {
			item := pickItem{label: s.Name, detail: s.Description, right: s.Scope, value: s}
			if s.Typed {
				item.label = "/" + s.Name
			}
			if !s.Enabled {
				item.right = "off"
			}
			p.items = append(p.items, item)
		}
	}
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if item == nil || msg.String() != "space" {
			return nil, false
		}
		s := item.value.(SkillInfo)
		return func() tea.Msg {
			if err := keeper.EnableSkill(m.ctx, s.Name, !s.Enabled); err != nil {
				return dialogMsg{kind: "skills", err: err}
			}
			// One that is off is not in the menu of commands either.
			return thenMsg(func(m *Model) tea.Cmd { return tea.Batch(reload, m.loadCommands()) })
		}, true
	}
	p.below = func(m *Model, item *pickItem) []string {
		s := item.value.(SkillInfo)
		out := append([]string{""}, m.fact("From", shortPath(s.Source), 10)...)
		switch {
		case !s.Enabled:
			out = append(out, m.fact("Off", "in this folder: it does not start, and the next conversation is not told of it", 10)...)
		case !s.Typed:
			out = append(out, m.fact("Starts", "by the model alone", 10)...)
		}
		return out
	}
	return reload
}

func (m *Model) openMemory() tea.Cmd {
	lister, ok := m.backend.(MemoryLister)
	if !ok {
		return nil
	}
	p := &picker{title: "Memory", loading: true, subtitle: "These files are in the prompt of every turn.", empty: "None yet. /init writes an AGENTS.md for this project.", footer: "enter to edit " + m.theme.Glyphs.Separator + " esc to close"}
	p.loaded = func(m *Model, p *picker, data any) {
		files, _ := data.([]MemoryFile)
		for _, f := range files {
			p.items = append(p.items, pickItem{label: shortPath(f.Path), detail: f.Scope, right: formatTokens(f.Tokens) + " tokens", value: f.Path})
		}
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		path := item.value.(string)
		m.closeDialog()
		return m.openInEditor(path, func(_ string, err error) tea.Msg {
			return sideMsg{line: "/memory", text: "Edited " + shortPath(path) + "; it is read again at the next message", err: err}
		})
	}
	m.dialog = p
	return m.load("memory", func(ctx context.Context) (any, error) { return lister.MemoryFiles(ctx) })
}

// openTasks lists what runs in the background; enter shows the output and x stops the command.
func (m *Model) openTasks() {
	keeper, ok := m.backend.(JobKeeper)
	if !ok {
		return
	}
	m.footerFocus = false
	sep := " " + m.theme.Glyphs.Separator + " "
	p := &picker{title: "In the background", empty: "Nothing runs in the background. ctrl+b moves a running command there.", footer: "enter for the output" + sep + "x to stop" + sep + "esc to close"}
	fill := func(m *Model) {
		p.items = nil
		for _, j := range m.jobs {
			state := string(j.State)
			switch j.State {
			case JobRunning:
				state = "running " + formatElapsed(m.now().Sub(j.Started))
			case JobExited:
				state = "done"
			case JobFailed:
				state = fmt.Sprintf("failed, exit %d", j.ExitCode)
			case JobKilled:
				state = "stopped"
			}
			p.items = append(p.items, pickItem{label: firstOf(j.Description, oneLine(j.Command)), second: "$ " + oneLine(j.Command), right: state, value: j})
		}
		for _, b := range m.blocks {
			if b.kind == blockTool && b.tool.agent.Background {
				_, arg := toolTitle(b.tool.name, b.tool.input, "")
				p.items = append(p.items, pickItem{label: firstOf(b.tool.agent.Description, arg), second: "an agent", right: b.tool.agent.State})
			}
		}
	}
	fill(m)
	p.below = func(m *Model, item *pickItem) []string {
		// The list is drawn anew with every frame, so the times go on.
		cursor := p.cursor
		fill(m)
		p.cursor = min(cursor, max(len(p.items)-1, 0))
		return nil
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		j, ok := item.value.(Job)
		if !ok {
			return nil
		}
		out := &panel{title: firstOf(j.Description, oneLine(j.Command)), loading: true}
		out.loaded = func(m *Model, p *panel, data any) {
			text, _ := data.(string)
			p.lines = func(m *Model) []string {
				t := m.theme
				rows := []string{t.Dim().Render("$ " + ansiTruncate(m, j.Command, m.width-6)), ""}
				for _, line := range printableLines(text) {
					rows = append(rows, t.Fg(t.Palette.Text).Render(ansi.Truncate(line, max(m.width-4, 4), t.Glyphs.Ellipsis)))
				}
				return rows
			}
			p.top = 1 << 30
		}
		m.dialog = out
		return m.load("job", func(ctx context.Context) (any, error) { return keeper.JobOutput(ctx, j.ID) })
	}
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if msg.String() != "x" || item == nil {
			return nil, false
		}
		j, ok := item.value.(Job)
		if !ok || j.State != JobRunning {
			return nil, true
		}
		return m.call("stop", func(ctx context.Context) error { return keeper.KillJob(ctx, j.ID) }), true
	}
	m.dialog = p
}

func (m *Model) openLogin() tea.Cmd {
	if keeper, ok := m.backend.(ProviderKeeper); ok {
		return m.openProviders(keeper)
	}
	m.dialog = &loginDialog{loading: true}
	return m.load("login", func(ctx context.Context) (any, error) { return m.backend.Login(ctx) })
}

// openHelp is the long form of `?`: the keys, the commands, and those the project adds.
func (m *Model) openHelp() {
	list := func(rows [][2]string) func(m *Model) []string {
		return func(m *Model) []string {
			t := m.theme
			width := 10
			for _, r := range rows {
				width = max(width, ansi.StringWidth(r[0])+2)
			}
			width = min(width, max(m.width/2, 12))
			var out []string
			for _, r := range rows {
				if r[1] == "" {
					if len(out) > 0 {
						out = append(out, "")
					}
					out = append(out, t.Bold().Render(r[0]))
					continue
				}
				for i, line := range wrapPlain(r[1], max(m.width-5-width, 10)) {
					left := ""
					if i == 0 {
						left = ansi.Truncate(r[0], width-1, t.Glyphs.Ellipsis)
					}
					out = append(out, t.Fg(t.Palette.Text).Render(padRight(left, width))+t.Dim().Render(line))
				}
			}
			return out
		}
	}
	keys := [][2]string{
		{"Sending", ""},
		{"enter", "send; while the agent works, it reads the message at its next step"},
		{"tab", "while the agent works, keep the message for after the turn"},
		{"tab, right", "in the empty prompt, take over the suggested one"},
		{"ctrl+x ctrl+s", "send now: what runs goes to the background"},
		{"shift+enter, ctrl+j, \\ enter", "a new line"},
		{"up", "earlier prompts; first, take back a queued message"},
		{"ctrl+r", "search every prompt"},
		{"ctrl+s", "put the draft aside, and bring it back"},
		{"ctrl+g", "write the prompt in $EDITOR"},
		{"ctrl+v", "paste an image"},
		{"The turn", ""},
		{"esc", "stop it, and keep what is done"},
		{"esc esc", "clear the prompt; on an empty one, go back to an earlier prompt"},
		{"ctrl+b", "move the running command to the background"},
		{"shift+tab", "change what runs without asking"},
		{"alt+p, shift+up, shift+down", "the model, and its effort"},
		{"alt+t", "show or hide the thinking"},
		{"ctrl+t", "show or hide the todo list"},
		{"Reading", ""},
		{"ctrl+o", "the whole transcript: every call and the thinking"},
		{"pgup, pgdn, wheel", "scroll; ctrl+end goes back to the end"},
		{"click", "open a folded line; drag to copy, or hold shift for the terminal's own selection"},
		{"The prompt", ""},
		{"! / @", "a command in this folder; a command of this program; a file"},
		{"ctrl+c", "stop, then clear, then leave"},
	}
	var own, theirs [][2]string
	for _, c := range m.allCommands() {
		name := "/" + c.Name
		if c.Args != "" {
			name += " " + c.Args
		}
		if c.Source == CommandBuiltin {
			own = append(own, [2]string{name, c.Description})
		} else {
			theirs = append(theirs, [2]string{name, firstOf(c.Description, "no description") + sourceTag(c.Source)})
		}
	}
	if len(theirs) == 0 {
		theirs = [][2]string{{"None yet.", "Skills are folders with a SKILL.md; commands are Markdown files."}}
	}
	m.dialog = &tabbed{title: m.options.AgentName, names: []string{"Keys", "Commands", "Skills and your own"}, pages: []page{&panel{lines: list(keys)}, &panel{lines: list(own)}, &panel{lines: list(theirs)}}}
}

func sourceTag(s CommandSource) string {
	switch s {
	case CommandSkill:
		return " (skill)"
	case CommandServer:
		return " (server)"
	}
	return ""
}
