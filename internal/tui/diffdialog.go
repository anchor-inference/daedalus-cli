package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/diff"
)

// diffDialog is /diff: the files that differ from the last commit, and those each turn changed, with
// the changes of the one under the pointer.
type diffDialog struct {
	sources []diffSource
	at      int
	cursor  int
	top     int
}

type diffSource struct {
	name    string
	about   string
	files   []FileChange
	loading bool
	err     string
}

const (
	maxDiffFiles = 300
	maxDiffBytes = 512 << 10
)

func (m *Model) openDiff() tea.Cmd {
	d := &diffDialog{sources: []diffSource{{name: "Since the last commit", loading: true}}}
	n, prompt := 0, ""
	var files []FileChange
	flush := func() {
		if len(files) > 0 {
			d.sources = append(d.sources, diffSource{name: "Turn " + itoa(n), about: prompt, files: files})
		}
		files = nil
	}
	var collect func(b *block)
	collect = func(b *block) {
		for _, change := range b.tool.change {
			files = foldChange(files, change)
		}
		for _, c := range b.tool.children {
			collect(c)
		}
	}
	for _, b := range m.blocks {
		switch b.kind {
		case blockUser:
			flush()
			n++
			prompt = oneLine(b.text)
		case blockTool:
			collect(b)
		}
	}
	flush()
	m.dialog = d
	cwd := m.cwdForDisplay()
	return m.load("worktree", func(ctx context.Context) (any, error) { return workTree(ctx, cwd) })
}

// foldChange adds a change to a turn's files: a second edit that goes on from the first is one change.
func foldChange(files []FileChange, change FileChange) []FileChange {
	for i := range files {
		if files[i].Path == change.Path && files[i].Line == change.Line && files[i].After == change.Before {
			files[i].After = change.After
			return files
		}
	}
	return append(files, change)
}

// workTree is what git sees as changed under a folder, with the new files.
func workTree(ctx context.Context, cwd string) ([]FileChange, error) {
	ctx, cancel := context.WithTimeout(ctx, gitWall)
	defer cancel()
	git := func(args ...string) (string, error) {
		// Looking must not take the index lock the agent's own git may need.
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-C", cwd}, args...)...)
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", errors.New(firstLine(strings.TrimSpace(string(exit.Stderr))))
		}
		return string(out), err
	}
	changed, err := git("diff", "--name-only", "--relative", "-z", "HEAD")
	if err != nil {
		return nil, err
	}
	added, err := git("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	var out []FileChange
	for _, name := range strings.Split(changed+added, "\x00") {
		if name == "" {
			continue
		}
		if len(out) == maxDiffFiles {
			break
		}
		change := FileChange{Path: filepath.Join(cwd, filepath.FromSlash(name))}
		// A file that is not in the commit has nothing before.
		change.Before, _ = git("show", "HEAD:./"+name)
		if info, err := os.Lstat(change.Path); err == nil && info.Mode().IsRegular() && info.Size() <= maxDiffBytes {
			if data, err := os.ReadFile(change.Path); err == nil {
				change.After = string(data)
			}
		} else if err == nil {
			change.Before, change.After = "", fmt.Sprintf("(%s, not shown)", formatBytes(int(info.Size())))
		}
		if strings.ContainsRune(change.Before, 0) || strings.ContainsRune(change.After, 0) {
			change.Before, change.After = "(a binary file)", "(a binary file, changed)"
		}
		out = append(out, change)
	}
	return out, nil
}

func (d *diffDialog) source() *diffSource { return &d.sources[d.at] }

func (d *diffDialog) view(m *Model) []string {
	t := m.theme
	s := d.source()
	inner := max(m.width-4, 10)
	var body []string
	var tabs []string
	// The tabs near the open one are shown; a long session has more turns than a row has room.
	for i := max(d.at-2, 0); i < len(d.sources) && i < max(d.at-2, 0)+5; i++ {
		tabs = append(tabs, m.tab(d.sources[i].name, i == d.at))
	}
	body = append(body, ansi.Truncate(strings.Join(tabs, ""), inner, t.Glyphs.Ellipsis))
	if s.about != "" {
		body = append(body, t.Dim().Render(ansi.Truncate(" "+s.about, inner, t.Glyphs.Ellipsis)))
	}
	body = append(body, "")
	hint := "esc to close"
	if len(d.sources) > 1 {
		hint = "←/→ for another turn " + t.Glyphs.Separator + " " + hint
	}
	switch {
	case s.loading:
		return m.framed("Changes", nil, 0, append(body, t.Dim().Render("Loading"+t.Glyphs.Ellipsis)), hint)
	case s.err != "":
		return m.framed("Changes", nil, 0, append(body, t.Fg(t.Palette.Error).Render(ansi.Truncate(s.err, inner, t.Glyphs.Ellipsis))), hint)
	case len(s.files) == 0:
		return m.framed("Changes", nil, 0, append(body, t.Dim().Render("Nothing has changed.")), hint)
	}
	d.cursor = min(d.cursor, len(s.files)-1)
	room := m.pageRoom()
	shown := min(len(s.files), max(room/3, 2))
	first := min(max(d.cursor-shown/2, 0), len(s.files)-shown)
	for i := first; i < first+shown; i++ {
		f := s.files[i]
		added, removed := changeCount(f)
		lead, style := "  ", t.Fg(t.Palette.Text)
		if i == d.cursor {
			lead, style = t.Glyphs.Pointer+" ", t.Fg(t.Palette.Suggestion)
		}
		counts := t.Fg(t.Palette.Success).Render(fmt.Sprintf("+%d", added)) + " " + t.Fg(t.Palette.Error).Render(fmt.Sprintf("-%d", removed))
		path := relPath(f.Path, m.cwdForDisplay())
		if over := ansi.StringWidth(path) - (inner - ansi.StringWidth(counts) - 4); over > 0 {
			// The end of a path says more than its beginning.
			path = t.Glyphs.Ellipsis + ansi.Cut(path, over+1, ansi.StringWidth(path))
		}
		body = append(body, joinEnds(style.Render(lead+path), counts, inner))
	}
	body = append(body, m.dashes())
	rows := d.rows(m, inner)
	left := max(room-len(body), 3)
	d.top = min(max(d.top, 0), max(len(rows)-left, 0))
	more := ""
	if len(rows) > left {
		more = fmt.Sprintf("pgup/pgdn to scroll, %d of %d %s ", min(d.top+left, len(rows)), len(rows), t.Glyphs.Separator)
		rows = rows[d.top : d.top+left]
	}
	body = append(body, rows...)
	return m.framed("Changes", nil, 0, body, more+"enter for the whole screen "+t.Glyphs.Separator+" a to attach it to your message "+t.Glyphs.Separator+" "+hint)
}

func (d *diffDialog) rows(m *Model, width int) []string {
	f := d.source().files[d.cursor]
	return diff.Render(m.theme, diff.Source{Path: f.Path, Before: f.Before, After: f.After, Line: f.Line}, diff.Lines(f.Before, f.After), width, 0)
}

func (d *diffDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	files := len(d.source().files)
	switch msg.String() {
	case "esc", "q":
		return d.cancel(m)
	case "left", "h":
		d.at, d.cursor, d.top = step(d.at, -1, len(d.sources)), 0, 0
	case "right", "l", "tab":
		d.at, d.cursor, d.top = step(d.at, 1, len(d.sources)), 0, 0
	case "up", "k":
		d.cursor, d.top = step(d.cursor, -1, files), 0
	case "down", "j":
		d.cursor, d.top = step(d.cursor, 1, files), 0
	case "pgup":
		d.top -= max(m.pageRoom()/2, 1)
	case "pgdown", "space":
		d.top += max(m.pageRoom()/2, 1)
	case "enter":
		if files > 0 {
			f := d.source().files[d.cursor]
			m.openText(relPath(f.Path, m.cwdForDisplay()), func(width int) []string {
				return diff.Render(m.theme, diff.Source{Path: f.Path, Before: f.Before, After: f.After, Line: f.Line}, diff.Lines(f.Before, f.After), width, 0)
			})
		}
	case "a":
		if files > 0 {
			f := d.source().files[d.cursor]
			name := relPath(f.Path, m.cwdForDisplay())
			var text strings.Builder
			for _, row := range d.rows(m, 1000) {
				text.WriteString(strings.TrimRight(ansi.Strip(row), " ") + "\n")
			}
			m.attached = append(m.attached, ContextNote{Title: "diff of " + name, Text: text.String()})
			m.closeDialog()
		}
	}
	return nil
}

func (d *diffDialog) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	return nil
}

func (d *diffDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	if msg.kind != "worktree" {
		return nil
	}
	s := &d.sources[0]
	s.loading = false
	if msg.err != nil {
		s.err = msg.err.Error()
		return nil
	}
	s.files, _ = msg.data.([]FileChange)
	return nil
}
