package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

// foundSessions are those that say something. An answer that comes after the next letter is of no use.
type foundSessions struct {
	words string
	rows  []SessionSummary
}

// searchPause is how long a person stops typing before the conversations themselves are searched, and
// searchLimit how many of them are shown.
const (
	searchPause = 150 * time.Millisecond
	searchLimit = 30
)

// sessionsPage lists the saved sessions: this folder's at first, every folder's after ctrl+a. What is
// typed is looked for in the titles at once, and then in all that was said.
func (m *Model) sessionsPage() (*picker, tea.Cmd) {
	sep := " " + m.theme.Glyphs.Separator + " "
	keeper, keeps := m.backend.(SessionKeeper)
	searcher, searches := m.backend.(SessionSearcher)
	footer := "enter to go on" + sep + "ctrl+a every folder" + sep + "ctrl+b this branch"
	if keeps {
		footer += sep + "space to look inside" + sep + "ctrl+r rename" + sep + "delete"
	}
	var all, found []SessionSummary
	everywhere, branchOnly := false, false
	// wide is true once the list has those of every folder, latest the words typed last.
	wide := false
	var latest atomic.Pointer[string]
	renaming := ""
	name := textedit.New()
	p := &picker{title: "Sessions", filterable: true, loading: true, empty: "No earlier sessions.", footer: footer}
	fill := func(m *Model) {
		p.items = nil
		p.title = "Sessions of this folder"
		if everywhere {
			p.title = "Sessions of every folder"
		}
		if branchOnly {
			p.title += " on " + m.branch
		}
		row := func(s SessionSummary) *pickItem {
			if s.ID == m.session.ID || (!everywhere && s.Cwd != "" && s.Cwd != m.cwdForDisplay()) || (branchOnly && s.Branch != m.branch) {
				return nil
			}
			about := []string{relativeTime(m.now(), s.Updated)}
			if s.Branch != "" {
				about = append(about, s.Branch)
			}
			about = append(about, fmt.Sprintf("%d %s", s.Messages, plural(s.Messages, "message", "messages")))
			if s.CostUSD > 0 {
				about = append(about, fmt.Sprintf("$%.2f", s.CostUSD))
			}
			if everywhere {
				about = append(about, shortPath(s.Cwd))
			}
			if s.From != "" {
				about = append(about, "from "+s.From)
			}
			title := firstOf(s.Title, oneLine(s.LastPrompt), "Untitled")
			if s.Running {
				about = append(about, "working now")
			}
			return &pickItem{label: title, second: strings.Join(about, sep), value: s}
		}
		listed := map[string]bool{}
		for _, s := range all {
			if item := row(s); item != nil {
				p.items = append(p.items, *item)
				listed[s.ID] = item.fits(p.filter)
			}
		}
		if p.filter == "" {
			return
		}
		for _, s := range found {
			if item := row(s); item != nil && !listed[s.ID] {
				item.group, item.find = "In the conversation", p.filter
				if s.Said != "" {
					item.second += "\n" + s.Said
				}
				p.items = append(p.items, *item)
			}
		}
	}
	look := func(m *Model) tea.Cmd {
		words := p.filter
		latest.Store(&words)
		if !searches || strings.TrimSpace(words) == "" {
			found, p.searching = nil, false
			fill(m)
			return nil
		}
		p.searching = true
		fill(m)
		inAll := everywhere
		return m.load(ownSessions, func(ctx context.Context) (any, error) {
			select {
			case <-time.After(searchPause):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if latest.Load() != &words {
				return nil, nil
			}
			rows, err := searcher.SearchSessions(ctx, words, inAll, searchLimit)
			return foundSessions{words: words, rows: rows}, err
		})
	}
	p.changed = look
	p.loaded = func(m *Model, p *picker, data any) {
		switch data := data.(type) {
		case []SessionSummary:
			all = data
		case foundSessions:
			if data.words == p.filter {
				found, p.searching = data.rows, false
			}
		default:
			return
		}
		fill(m)
		if len(p.items) == 0 && !everywhere && len(all) > 0 {
			everywhere = true
			fill(m)
		}
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		id := item.value.(SessionSummary).ID
		m.closeDialog()
		return m.startAnother(StartRequest{Resume: id})
	}
	reload := m.load(ownSessions, func(ctx context.Context) (any, error) { return m.backend.Sessions(ctx, 200) })
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if p.typing {
			switch {
			case msg.String() == "esc":
				p.typing, p.subtitle = false, ""
			case name.HandleKey(msg) == textedit.Submit:
				p.typing, p.subtitle = false, ""
				if title := strings.TrimSpace(name.Value()); title != "" {
					for i := range all {
						if all[i].ID == renaming {
							all[i].Title = title
						}
					}
					fill(m)
					id := renaming
					return m.call("rename", func(ctx context.Context) error { return keeper.RenameSession(ctx, id, title) }), true
				}
			default:
				p.subtitle = "New name: " + name.Value() + "_"
			}
			return nil, true
		}
		switch msg.String() {
		case "ctrl+a":
			everywhere = !everywhere
			p.cursor = 0
			fill(m)
			cmds := []tea.Cmd{look(m)}
			if everywhere && searches && !wide {
				// The list came for this folder alone.
				wide = true
				cmds = append(cmds, m.load(ownSessions, func(ctx context.Context) (any, error) { return searcher.SearchSessions(ctx, "", true, 200) }))
			}
			return tea.Batch(cmds...), true
		case "ctrl+b":
			branchOnly = !branchOnly && m.branch != ""
			p.cursor = 0
			fill(m)
			return nil, true
		}
		if !keeps || item == nil {
			return nil, false
		}
		s := item.value.(SessionSummary)
		switch k := msg.String(); {
		case k == "ctrl+r":
			renaming = s.ID
			name.SetValue(s.Title)
			p.typing, p.subtitle = true, "New name: "+s.Title+"_"
			return nil, true
		case k == "ctrl+v" || (k == "space" && p.filter == ""):
			return m.preview(keeper, s), true
		case k == "delete":
			if !m.pressedTwice("delete "+s.ID, "") {
				p.footer = "press delete again to delete it for good"
				return nil, true
			}
			p.footer = footer
			for i := range all {
				if all[i].ID == s.ID {
					all = append(all[:i:i], all[i+1:]...)
					break
				}
			}
			fill(m)
			return m.call("delete", func(ctx context.Context) error { return keeper.DeleteSession(ctx, s.ID) }), true
		}
		p.footer = footer
		return nil, false
	}
	return p, reload
}

// preview shows a saved session in the pager without opening it.
func (m *Model) preview(keeper SessionKeeper, s SessionSummary) tea.Cmd {
	return func() tea.Msg {
		events, err := keeper.PreviewSession(m.ctx, s.ID)
		return previewMsg{session: s, events: events, err: err}
	}
}

type previewMsg struct {
	session SessionSummary
	events  []Event
	err     error
}

func (m *Model) showPreview(msg previewMsg) {
	if msg.err != nil {
		m.flash("It could not be read: " + msg.err.Error())
		return
	}
	// The session is drawn by a screen of its own that nobody looks at, so the same code folds the
	// same events.
	other := &Model{backend: m.backend, options: m.options, store: m.store, prefs: m.prefs, ctx: m.ctx, theme: m.theme, md: m.md, look: m.look,
		byID: map[string]*block{}, editor: textedit.New(), keys: m.keys, width: m.width, height: m.height, manual: true, session: SessionInfo{Cwd: msg.session.Cwd}}
	for _, event := range msg.events {
		other.applyEvent(event, true)
	}
	m.openText(firstOf(msg.session.Title, oneLine(msg.session.LastPrompt), "Session"), func(width int) []string {
		var out []string
		s := transcript{items: other.items, ctx: other.renderContext(width, false)}
		for i := range s.count() {
			out = append(out, rowsOf(s, i)...)
		}
		return out
	})
	m.pager.port.follow = true
}

// rewindTo is a prompt with what going back to it would put back: the changes made after it as well.
type rewindTo struct {
	Checkpoint
	changes []FileCount
	// earlier is true when something was said before it.
	earlier bool
}

// changedFiles is what a prompt did to the files, in a few words; empty when that is not known.
func changedFiles(files []FileCount) string {
	added, removed := lineCounts(files)
	switch {
	case files == nil:
		return ""
	case len(files) == 0:
		return "No code changes"
	case len(files) == 1:
		return fmt.Sprintf("%s +%d -%d", baseName(files[0].Path), added, removed)
	}
	return fmt.Sprintf("%d files +%d -%d", len(files), added, removed)
}

// changesSince adds up what the prompts of points did, file by file.
func changesSince(points []Checkpoint) []FileCount {
	var out []FileCount
	at := map[string]int{}
	for _, c := range points {
		for _, f := range c.Files {
			i, known := at[f.Path]
			if !known {
				i, at[f.Path] = len(out), len(out)
				out = append(out, FileCount{Path: f.Path})
			}
			out[i].Added += f.Added
			out[i].Removed += f.Removed
		}
	}
	return out
}

func lineCounts(files []FileCount) (added, removed int) {
	for _, f := range files {
		added, removed = added+f.Added, removed+f.Removed
	}
	return added, removed
}

// openRewind lists the prompts of the session, the latest last and under the pointer.
func (m *Model) openRewind() tea.Cmd {
	p := &picker{title: "Go back", loading: true, subtitle: "Choose a prompt, then what to do from there.", empty: "There is nothing to go back to yet.", footer: "enter to choose " + m.theme.Glyphs.Separator + " esc to cancel"}
	p.loaded = func(m *Model, p *picker, data any) {
		points, _ := data.([]Checkpoint)
		for i, c := range points {
			about := relativeTime(m.now(), c.At)
			if what := changedFiles(c.Files); what != "" {
				about += " " + m.theme.Glyphs.Separator + " " + what
			}
			p.items = append(p.items, pickItem{label: oneLine(c.Prompt), second: about, value: rewindTo{c, changesSince(points[i:]), i > 0}})
		}
		p.cursor = max(len(p.items)-1, 0)
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.openRewindScope(item.value.(rewindTo))
		return nil
	}
	m.dialog = p
	return m.load("checkpoints", func(ctx context.Context) (any, error) { return m.backend.Checkpoints(ctx) })
}

// openRewindScope asks what to restore.
func (m *Model) openRewindScope(c rewindTo) {
	p := &picker{title: "Go back", numbered: true, subtitle: "Prompt: " + ansiTruncate(m, c.Prompt, m.width-20)}
	if c.Code {
		p.items = append(p.items, pickItem{label: "The files and the conversation", value: RewindBoth})
	}
	p.items = append(p.items, pickItem{label: "The conversation only", value: RewindConversation})
	if c.Code {
		p.items = append(p.items, pickItem{label: "The files only", value: RewindCode})
	}
	p.items = append(p.items, pickItem{label: "Summarise from here", value: RewindSummarize})
	if c.earlier {
		p.items = append(p.items, pickItem{label: "Summarise up to here", value: RewindSummarizeBefore})
	}
	p.items = append(p.items, pickItem{label: "Never mind"})
	p.below = func(m *Model, item *pickItem) []string {
		t := m.theme
		var out []string
		if len(c.changes) > 0 {
			out = append(out, "")
			for i, f := range c.changes {
				if i == 5 {
					out = append(out, t.Dim().Render(fmt.Sprintf("and %d more", len(c.changes)-i)))
					break
				}
				out = append(out, t.Dim().Render(relPath(f.Path, m.cwdForDisplay())+" ")+t.Fg(t.Palette.Success).Render(fmt.Sprintf("+%d", f.Added))+t.Fg(t.Palette.Error).Render(fmt.Sprintf(" -%d", f.Removed)))
			}
		}
		if c.Code {
			out = append(out, "")
			for _, line := range wrapPlain(t.Glyphs.Warning+" Files changed by hand or by a command are not put back.", m.width-4) {
				out = append(out, t.Fg(t.Palette.Warning).Render(line))
			}
		}
		return out
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		scope, ok := item.value.(RewindScope)
		if !ok {
			return nil
		}
		if scope == RewindSummarize {
			// A model reads the part that goes, which takes a while.
			m.compacting, m.compactAt = true, m.now()
		}
		return tea.Batch(m.tick(), func() tea.Msg {
			return rewoundMsg{point: c.Checkpoint, scope: scope, err: m.backend.Rewind(m.ctx, c.ID, scope)}
		})
	}
	m.dialog = p
}

type rewoundMsg struct {
	point Checkpoint
	scope RewindScope
	err   error
}

// rewound puts the prompt that was gone back to into the editor: most often the person wants to say it
// differently.
func (m *Model) rewound(msg rewoundMsg) tea.Cmd {
	if msg.scope == RewindSummarize {
		m.compacting = false
	}
	if msg.err != nil {
		m.addNotice(NoticeError, "Going back did not work: "+msg.err.Error())
		return m.commit()
	}
	m.suggestion.drop()
	if msg.scope == RewindSummarizeBefore {
		return nil // how it goes comes as events
	}
	if msg.scope != RewindCode && m.editor.Empty() {
		m.editor.SetValue(msg.point.Prompt)
	}
	if msg.scope == RewindSummarize {
		return m.tick()
	}
	m.flash(map[RewindScope]string{RewindBoth: "The files and the conversation are back", RewindConversation: "The conversation is back", RewindCode: "The files are back"}[msg.scope])
	return m.tick()
}

// markdown is the conversation as a document, for /export and for the editor.
func (m *Model) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", firstOf(m.session.Title, "Conversation"))
	for _, entry := range m.blocks {
		switch entry.kind {
		case blockUser:
			fmt.Fprintf(&b, "\n## You\n\n%s\n", entry.text)
		case blockAssistant:
			fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(entry.stream.Text()))
		case blockTool:
			name, arg := toolTitle(entry.tool.name, entry.tool.input, m.cwdForDisplay())
			fmt.Fprintf(&b, "\n**%s** `%s`\n", name, strings.ReplaceAll(oneLine(arg), "`", "'"))
			if out := strings.TrimSpace(entry.tool.output); out != "" {
				fmt.Fprintf(&b, "\n%s\n", fenced(out))
			}
		case blockShell:
			fmt.Fprintf(&b, "\n%s\n", fenced("$ "+entry.text+"\n"+strings.TrimSpace(entry.tool.output)))
		case blockPlan:
			fmt.Fprintf(&b, "\n## Plan\n\n%s\n", strings.TrimSpace(entry.stream.Text()))
		case blockAnswers:
			fmt.Fprintf(&b, "\n%s\n", strings.Join(entry.tool.answers, "\n"))
		case blockCompact:
			fmt.Fprintf(&b, "\n---\n\n%s\n", firstOf(entry.tool.output, entry.text))
		}
	}
	return b.String()
}

// fenced puts text into a code block whose fence is longer than any inside it.
func fenced(text string) string {
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	return fence + "\n" + text + "\n" + fence
}

func (m *Model) export(line, name string) tea.Cmd {
	text := m.markdown()
	write := func(m *Model, path string) tea.Cmd {
		full := path
		if !filepath.IsAbs(full) {
			full = filepath.Join(m.cwdForDisplay(), full)
		}
		return m.side(line, func(context.Context) (string, error) {
			// A name that is taken is kept: what is there may be the only copy of something.
			f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if errors.Is(err, os.ErrExist) {
				return "", errors.New(path + " exists already; choose another name")
			}
			if err != nil {
				return "", err
			}
			if _, err := f.WriteString(text); err != nil {
				_ = f.Close()
				return "", err
			}
			return "The conversation was written to " + shortPath(full), f.Close()
		})
	}
	if name != "" {
		return write(m, name)
	}
	suggested := "conversation-" + m.now().Format("2006-01-02-150405") + ".md"
	p := &picker{title: "Export the conversation", numbered: true, items: []pickItem{
		{label: "To the clipboard", value: "clipboard"},
		{label: "To a file", detail: suggested, value: "file"},
	}}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		if item.value == "file" {
			return write(m, suggested)
		}
		return tea.Batch(tea.SetClipboard(text), m.answer(line, "The conversation was copied as Markdown"))
	}
	m.dialog = p
	return nil
}

var codeBlock = regexp.MustCompile("(?ms)^[ \t]*(`{3,}|~{3,})([^\n`]*)\n(.*?)^[ \t]*(`{3,}|~{3,})[ \t]*$")

// copyAnswer copies an answer, the last or the Nth from the end. One with code in it asks which part.
func (m *Model) copyAnswer(line, args string) tea.Cmd {
	n := 1
	if args != "" {
		if _, err := fmt.Sscanf(args, "%d", &n); err != nil || n < 1 {
			return m.answer(line, "Say which answer from the end: /copy 2")
		}
	}
	text := ""
	for i := len(m.blocks) - 1; i >= 0 && n > 0; i-- {
		if b := m.blocks[i]; b.kind == blockAssistant {
			if n--; n == 0 {
				text = strings.TrimSpace(b.stream.Text())
			}
		}
	}
	if text == "" {
		return m.answer(line, "There is no such answer to copy.")
	}
	copied := func(m *Model, what, text string) tea.Cmd {
		return tea.Batch(tea.SetClipboard(text), m.answer(line, what+" was copied, "+itoa(len([]rune(text)))+" characters"))
	}
	blocks := codeBlock.FindAllStringSubmatch(text, -1)
	if len(blocks) == 0 {
		return copied(m, "The answer", text)
	}
	p := &picker{title: "Copy", numbered: true, items: []pickItem{{label: "The whole answer", detail: oneLine(text), value: text}}}
	for _, b := range blocks {
		p.items = append(p.items, pickItem{label: firstOf(strings.TrimSpace(b[2]), "code"), detail: oneLine(b[3]), right: fmt.Sprintf("%d %s", strings.Count(b[3], "\n"), plural(strings.Count(b[3], "\n"), "line", "lines")), value: strings.TrimRight(b[3], "\n")})
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		what := "The answer"
		if item.label != p.items[0].label {
			what = "The code"
		}
		return copied(m, what, item.value.(string))
	}
	m.dialog = p
	return nil
}

// gitWall bounds a git command started for /diff.
const gitWall = 15 * time.Second
