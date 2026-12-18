package tui

import (
	"context"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/files"
)

// completion is the list above the prompt: commands after a `/`, what a command takes after its name,
// and files after an `@`.
type completion struct {
	items  []compItem
	cursor int
	// start and end are the rune range of the prompt the chosen item replaces.
	start, end int
	// note stands in an empty list's place.
	note string
}

type compItem struct {
	insert string
	label  string
	detail string
	tag    string
	// dir keeps the list open after it is taken, one folder further in.
	dir bool
	// runs sends the prompt when the item is taken with Enter.
	runs bool
}

// maxCompletionRows is how many rows the list shows before it scrolls, few enough to keep the
// transcript in view above it.
const maxCompletionRows = 5

func (c *completion) move(delta int) {
	c.cursor = (c.cursor + delta + len(c.items)) % len(c.items)
}

// refreshCompletion recomputes the list after the prompt changed.
func (m *Model) refreshCompletion() {
	m.comp = nil
	if m.shell {
		return
	}
	value := m.editor.Value()
	if strings.HasPrefix(value, "/") && !strings.Contains(value, "\n") {
		name, arg, spaced := strings.Cut(value[1:], " ")
		if !spaced {
			m.comp = m.slashCompletion(name, 0, len([]rune(value)), false)
			return
		}
		if c := m.argumentCompletion(name, arg); c != nil {
			m.comp = c
			return
		}
	}
	word, start := m.editor.WordBeforeCursor()
	end := start + len([]rune(word))
	switch {
	case strings.HasPrefix(word, "@"):
		m.comp = m.mentionCompletion(word[1:], start, end)
	case strings.HasPrefix(word, "/") && start > 0 && !strings.Contains(word[1:], "/"):
		// In the middle of a message only a skill means something: the agent reads its name there.
		m.comp = m.slashCompletion(word[1:], start, end, true)
	}
}

// commandScore says how well a command fits what was typed; below zero it does not.
func commandScore(c Command, query string) int {
	if query == "" {
		return 0
	}
	score := -1
	for i, name := range append([]string{c.Name}, c.Aliases...) {
		name = strings.ToLower(name)
		at := strings.Index(name, query)
		switch {
		case name == query:
			score = max(score, 1000-i)
		case at == 0:
			score = max(score, 800-len(name)-i)
		case at > 0 && strings.ContainsRune("-:_", rune(name[at-1])):
			score = max(score, 600-len(name)-i)
		case at > 0:
			score = max(score, 400-len(name)-i)
		case len(query) >= 2 && subsequence(name, query):
			score = max(score, 200-len(name)-i)
		}
	}
	if score < 0 && len(query) >= 3 && strings.Contains(strings.ToLower(c.Description), query) {
		// Descriptions are searched only from three letters on: "co" is in half of them.
		return 10
	}
	return score
}

// subsequence reports whether the letters of query stand in name in their order, the first of them at
// the start: what people type when they drop the vowels.
func subsequence(name, query string) bool {
	if name == "" || name[0] != query[0] {
		return false
	}
	for _, r := range name {
		if query != "" && r == rune(query[0]) {
			query = query[1:]
		}
	}
	return query == ""
}

func (m *Model) slashCompletion(query string, start, end int, skills bool) *completion {
	query = strings.ToLower(query)
	type scored struct {
		c     Command
		score int
	}
	var hits []scored
	for _, c := range m.allCommands() {
		if skills && c.Source != CommandSkill {
			continue
		}
		if score := commandScore(c, query); score >= 0 {
			hits = append(hits, scored{c, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	comp := &completion{start: start, end: end}
	if !skills {
		comp.note = "No command matches"
	}
	for _, h := range hits {
		label := "/" + h.c.Name
		if h.c.Args != "" {
			label += " " + h.c.Args
		}
		// A command that cannot do without an argument is only completed.
		comp.items = append(comp.items, compItem{insert: "/" + h.c.Name, label: label, detail: h.c.Description, tag: strings.TrimSpace(sourceTag(h.c.Source)), runs: !skills && !strings.HasPrefix(h.c.Args, "<")})
	}
	return comp
}

// argumentCompletion offers the values of a command that has a list of them.
func (m *Model) argumentCompletion(name, arg string) *completion {
	c, ok := m.findCommand(name)
	if !ok || c.Source != CommandBuiltin {
		return nil
	}
	start := len([]rune(name)) + 2
	comp := &completion{start: start, end: start + len([]rune(arg))}
	add := func(value, detail string) {
		// "opus" is how a person calls what the list names "claude-opus".
		if strings.Contains(strings.ToLower(value), strings.ToLower(arg)) && !strings.EqualFold(value, arg) {
			comp.items = append(comp.items, compItem{insert: value, label: value, detail: detail, runs: true})
		}
	}
	switch c.Name {
	case "model":
		for _, o := range m.models {
			add(o.ID, firstOf(o.Description, o.Label))
		}
	case "effort":
		for _, e := range m.efforts() {
			add(e, "")
		}
	case "theme":
		for _, t := range m.themeNames() {
			add(firstOf(t, "auto"), m.themeLabel(t))
		}
	default:
		return nil
	}
	return comp
}

func (m *Model) mentionCompletion(query string, start, end int) *completion {
	comp := &completion{start: start, end: end, note: "No file matches"}
	if m.index == nil {
		comp.note = "Looking through the files" + m.theme.Glyphs.Ellipsis
		if !m.indexing {
			m.indexing = true
			cwd := m.cwdForDisplay()
			// The index is built off the update loop on the first `@`: a large folder takes a moment to
			// list, and the prompt must keep taking keys meanwhile.
			m.pendingIndex = func() tea.Msg {
				ix, err := files.Build(context.Background(), cwd, 50_000)
				if err != nil {
					return indexMsg{index: nil}
				}
				return indexMsg{index: ix}
			}
		}
		return comp
	}
	for _, match := range m.index.Match(query, 50) {
		comp.items = append(comp.items, compItem{insert: "@" + match.Path, label: match.Path, dir: strings.HasSuffix(match.Path, "/")})
	}
	return comp
}

// takePending returns the index build a completion asked for, once.
func (m *Model) takePending() tea.Cmd {
	cmd := m.pendingIndex
	m.pendingIndex = nil
	return cmd
}

// accept puts the chosen item into the prompt. Enter on a command runs it at once, as Claude Code
// does; Tab only completes, so arguments can follow.
func (m *Model) accept(run bool) tea.Cmd {
	c := m.comp
	item := c.items[c.cursor]
	m.comp = nil
	if run && item.runs {
		m.editor.ReplaceRange(c.start, c.end, item.insert)
		return m.submit(SendDefault)
	}
	insert := item.insert
	if !item.dir {
		insert += " "
	}
	m.editor.ReplaceRange(c.start, c.end, insert)
	if item.dir || item.runs {
		m.refreshCompletion()
	}
	return m.takePending()
}

func (m *Model) completionRows() []string {
	t := m.theme
	c := m.comp
	if c == nil {
		return nil
	}
	if len(c.items) == 0 {
		if c.note == "" {
			return nil
		}
		return []string{"  " + t.Dim().Render(c.note)}
	}
	start := max(min(c.cursor-maxCompletionRows/2, len(c.items)-maxCompletionRows), 0)
	end := min(start+maxCompletionRows, len(c.items))
	// The column is as wide as the longest of all, so the list does not jump as it scrolls.
	labels := 0
	for _, item := range c.items {
		labels = max(labels, ansi.StringWidth(item.label))
	}
	labels = min(labels, max((m.width-4)*2/5, 14))
	if c.items[0].detail == "" {
		labels = m.width - 4
	}
	var out []string
	for i := start; i < end; i++ {
		item := c.items[i]
		lead, label, detail := "  ", t.Fg(t.Palette.Text), t.Dim()
		if i == c.cursor {
			lead, label, detail = t.Glyphs.Pointer+" ", t.Fg(t.Palette.Suggestion), t.Fg(t.Palette.Suggestion)
		}
		row := label.Render(lead + padRight(ansi.Truncate(item.label, labels, t.Glyphs.Ellipsis), labels))
		about := item.detail
		if item.tag != "" {
			about += " " + item.tag
		}
		if about != "" {
			row += "  " + detail.Render(ansi.Truncate(about, max(m.width-labels-5, 1), t.Glyphs.Ellipsis))
		}
		out = append(out, row)
	}
	return out
}

// openHistory is Ctrl+R: every earlier prompt, narrowed by typing, of this session, of this folder or
// of all of them.
func (m *Model) openHistory() {
	m.comp = nil
	scopes := []string{"this session", "this folder", "everywhere"}
	scope := 1
	sep := " " + m.theme.Glyphs.Separator + " "
	p := &picker{filterable: true, filter: strings.ReplaceAll(m.editor.Value(), "\n", " "), empty: "No prompts yet.",
		footer: "enter to take it" + sep + "ctrl+r for the next" + sep + "ctrl+s to look elsewhere" + sep + "esc to cancel"}
	fill := func(m *Model) {
		p.title, p.items, p.cursor = "Earlier prompts "+m.theme.Glyphs.Separator+" "+scopes[scope], nil, 0
		seen := map[string]bool{}
		add := func(text, right string) {
			if text != "" && !seen[text] {
				seen[text] = true
				p.items = append(p.items, pickItem{label: oneLine(text), right: right, value: text})
			}
		}
		switch scope {
		case 0:
			for i := len(m.blocks) - 1; i >= 0; i-- {
				switch b := m.blocks[i]; b.kind {
				case blockUser:
					add(b.text, relativeTime(m.now(), b.at))
				case blockShell:
					add("!"+b.text, relativeTime(m.now(), b.at))
				}
			}
		case 1:
			for i := len(m.history) - 1; i >= 0; i-- {
				add(m.history[i], "")
			}
		case 2:
			all := m.store.AllHistory()
			for i := len(all) - 1; i >= 0; i-- {
				add(all[i].Text, baseName(all[i].Cwd))
			}
		}
	}
	fill(m)
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		m.recall(item.value.(string))
		return nil
	}
	p.below = func(m *Model, item *pickItem) []string {
		text := item.value.(string)
		lines := wrapPlain(text, max(m.width-6, 10))
		if len(lines) < 2 {
			return nil
		}
		if len(lines) > 6 {
			lines = append(lines[:6], m.theme.Glyphs.Ellipsis)
		}
		out := []string{"", m.dashes()}
		for _, line := range lines {
			out = append(out, m.theme.Dim().Render(line))
		}
		return out
	}
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		action, taken := m.action(msg, "HistorySearch")
		switch {
		case taken:
			return nil, true
		case action == "historySearch:next":
			p.move(m, p.cursor+1)
		case action == "historySearch:cycleScope":
			scope = (scope + 1) % len(scopes)
			fill(m)
		case action == "historySearch:accept", action == "historySearch:execute":
			if item != nil {
				return p.choose(m, *item), true
			}
		case action == "historySearch:cancel":
			return p.cancel(m), true
		default:
			return nil, false
		}
		return nil, true
	}
	m.dialog = p
}
