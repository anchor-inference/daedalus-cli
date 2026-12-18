package hands

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

// pending is one file as a call would leave it.
type pending struct {
	path string
	// old is nil for a new file.
	old    *textFile
	text   string
	remove bool
	moveTo string
	// lines are where the changes are, for the answer.
	lines []int
}

func (p *pending) body() []byte {
	if p.old != nil {
		return p.old.bytes(p.text)
	}
	return []byte(p.text)
}

// change is the call's effect on the file, for the diff.
func (p *pending) change() Change {
	c := Change{Path: p.path, After: p.text, Created: p.old == nil, Deleted: p.remove, MovedTo: p.moveTo}
	if p.old != nil {
		c.Before = p.old.text
	}
	return c.clipped()
}

// maxChange bounds what one change keeps in the conversation's file.
const maxChange = 64 << 10

// clipped leaves out what both sides share when the file is large: a word changed in a file of a
// megabyte must not put two megabytes into the session.
func (c Change) clipped() Change {
	if len(c.Before)+len(c.After) <= 2*maxChange {
		return c
	}
	before, after := strings.SplitAfter(c.Before, "\n"), strings.SplitAfter(c.After, "\n")
	same := 0
	for same < len(before) && same < len(after) && before[same] == after[same] {
		same++
	}
	end := 0
	for end < len(before)-same && end < len(after)-same && before[len(before)-1-end] == after[len(after)-1-end] {
		end++
	}
	from, rest := max(same-3, 0), max(end-3, 0)
	cut := func(lines []string) string {
		return headOf(strings.Join(lines[from:len(lines)-rest], ""), 1<<30, maxChange)
	}
	c.Before, c.After, c.Line = cut(before), cut(after), from+1
	return c
}

// changes prepares a call that writes files. plan works the changes out from the files as they are
// when it is called: once for the question to the person, and again when the answer is there, since
// the files may have changed in between.
func (h *Hands) changes(paths []string, text string, plan func() ([]*pending, error), done func([]*pending) string) *Prepared {
	return &Prepared{
		Call: permission.Call{Writes: paths, Claims: claims(paths, plan)},
		Text: text,
		Preview: func() ([]Change, error) {
			files, err := plan()
			if err != nil {
				return nil, err
			}
			out := make([]Change, len(files))
			for i, f := range files {
				out[i] = f.change()
			}
			return out, nil
		},
		Run: func(ctx context.Context) Result {
			h.editing.Lock()
			defer h.editing.Unlock()
			if ctx.Err() != nil {
				return fail("interrupted before anything was changed")
			}
			files, err := plan()
			if err != nil {
				return fail("%v", err)
			}
			if err := h.apply(files); err != nil {
				return fail("%v", err)
			}
			r := Result{Text: done(files)}
			for _, f := range files {
				r.Changes = append(r.Changes, f.change())
			}
			return r
		},
	}
}

// claims finds the file that the changes turn into a skill, a command or an agent with rights or hooks
// it did not have: the person is asked about that one.
func claims(paths []string, plan func() ([]*pending, error)) string {
	if !slices.ContainsFunc(paths, permission.Carries) {
		return ""
	}
	files, err := plan()
	if err != nil {
		return "" // the call will fail with this
	}
	for _, f := range files {
		at := f.path
		if f.moveTo != "" {
			at = f.moveTo
		}
		had := f.old != nil && at == f.path && permission.Head(f.old.text) == permission.Head(f.text)
		if permission.Carries(at) && !f.remove && !had && permission.Claims(f.text) {
			return at
		}
	}
	return ""
}

// apply writes all files or none: what was written before one that fails is put back.
func (h *Hands) apply(files []*pending) error {
	for i, f := range files {
		if err := h.applyOne(f); err != nil {
			for _, done := range slices.Backward(files[:i]) {
				h.undo(done)
			}
			if i > 0 {
				return fmt.Errorf("nothing was changed: %w", err)
			}
			return err
		}
	}
	return nil
}

func (h *Hands) applyOne(f *pending) error {
	if f.remove {
		return h.remove(f.path)
	}
	mode := fs.FileMode(0o644)
	if f.old != nil {
		mode = f.old.mode
	}
	if f.moveTo != "" {
		if err := h.store(f.moveTo, f.body(), mode); err != nil {
			return err
		}
		return h.remove(f.path)
	}
	return h.store(f.path, f.body(), mode)
}

func (h *Hands) undo(f *pending) {
	if f.moveTo != "" {
		_ = h.remove(f.moveTo)
	}
	if f.old == nil {
		_ = h.remove(f.path)
		return
	}
	_ = h.store(f.path, f.old.raw, f.old.mode)
}

func (h *Hands) prepareWrite(a args) (*Prepared, error) {
	path, err := h.path(a.str("file_path"))
	if err != nil {
		return nil, err
	}
	if !a.has("content") {
		return nil, errors.New("content is missing")
	}
	content := a.str("content")
	plan := func() ([]*pending, error) {
		if st, err := os.Stat(path); err == nil && !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is %s, not a file", h.show(path), map[bool]string{true: "a folder", false: kindOf(st.Mode())}[st.IsDir()])
		}
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return []*pending{{path: path, text: content}}, nil
		}
		if err != nil {
			return nil, errors.New(h.explain(path, err))
		}
		h.mu.Lock()
		seen, known := h.seen[path]
		h.mu.Unlock()
		switch {
		case len(raw) == 0:
		case !known:
			return nil, fmt.Errorf("%s exists and you have not read it in this session. Read it before you replace it, or change a part of it with Edit", h.show(path))
		case seen != sha256.Sum256(raw):
			return nil, fmt.Errorf("%s has changed since you last saw it. Read it again before you replace it", h.show(path))
		}
		old, err := load(path)
		if err != nil {
			// A binary file it has seen: replaced as it stands.
			old = &textFile{raw: raw, mode: 0o644}
		}
		return []*pending{{path: path, old: old, text: content}}, nil
	}
	return h.changes([]string{path}, h.show(path), plan, func(files []*pending) string {
		f := files[0]
		if f.old == nil {
			return fmt.Sprintf("Created %s (%d lines).", h.show(path), countLines(f.text))
		}
		text := fmt.Sprintf("Wrote %s (%d lines, before %d).", h.show(path), countLines(f.text), countLines(f.old.text))
		if same := shared(f.old.text, f.text); len(f.text) >= 20_000 && same >= 80 {
			text += fmt.Sprintf("\nHint: %d%% of the lines are as they were. Edit changes a part without sending the whole file.", same)
		}
		return text
	}), nil
}

// shared is how many of the new lines, in hundredths, were in the old text.
func shared(before, after string) int {
	had := map[string]int{}
	for _, l := range strings.Split(before, "\n") {
		had[l]++
	}
	lines := strings.Split(after, "\n")
	n := 0
	for _, l := range lines {
		if had[l] > 0 {
			had[l]--
			n++
		}
	}
	return n * 100 / len(lines)
}

type replacement struct {
	path     string
	old, new string
	all      bool
}

func (h *Hands) prepareEdit(a args) (*Prepared, error) {
	var list []replacement
	var paths []string
	add := func(e args, path string) error {
		if p := e.str("file_path"); p != "" {
			path = p
		}
		path, err := h.path(path)
		if err != nil {
			return err
		}
		if !e.has("old_string") && !e.has("new_string") {
			return errors.New("old_string and new_string are missing")
		}
		list = append(list, replacement{path: path, old: e.str("old_string"), new: e.str("new_string"), all: e.yes("replace_all")})
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
		return nil
	}
	if a.has("old_string") || a.has("new_string") {
		if err := add(a, ""); err != nil {
			return nil, err
		}
	}
	if edits, _ := a.get("edits"); edits != nil {
		items, _ := edits.([]any)
		if one, ok := edits.(map[string]any); ok {
			items = []any{one}
		}
		for i, item := range items {
			e, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("edits[%d] is not an object", i)
			}
			if err := add(e, a.str("file_path")); err != nil {
				return nil, fmt.Errorf("edits[%d]: %w", i, err)
			}
		}
	}
	if len(list) == 0 {
		return nil, errors.New("old_string and new_string are missing")
	}
	var names []string
	for _, p := range paths {
		names = append(names, h.show(p))
	}
	return h.changes(paths, strings.Join(names, "\n"), func() ([]*pending, error) { return h.replaceAll(list) }, h.changed), nil
}

// replaceAll makes the replacements in memory, each on what the ones before it left.
func (h *Hands) replaceAll(list []replacement) ([]*pending, error) {
	var files []*pending
	for i, e := range list {
		at := slices.IndexFunc(files, func(f *pending) bool { return f.path == e.path })
		if at < 0 {
			old, err := load(e.path)
			switch {
			case errors.Is(err, fs.ErrNotExist) && e.old == "":
				files = append(files, &pending{path: e.path, text: e.new})
				continue
			case err != nil:
				return nil, errors.New(h.explain(e.path, err))
			}
			files, at = append(files, &pending{path: e.path, old: old, text: old.text}), len(files)
		}
		f := files[at]
		text, line, err := replace(f.text, e)
		if err != nil {
			where := h.show(e.path)
			if len(list) > 1 {
				where = fmt.Sprintf("edit %d of %d, %s", i+1, len(list), where)
				err = fmt.Errorf("%w\nNone of the edits was made.", err)
			}
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		f.text = text
		f.lines = append(f.lines, line)
	}
	return files, nil
}

var lineNumber = regexp.MustCompile(`^\s*\d+(?:\t|→)`)

// replace makes one replacement and says in which line.
func replace(text string, e replacement) (string, int, error) {
	old, with := strings.ReplaceAll(e.old, "\r\n", "\n"), strings.ReplaceAll(e.new, "\r\n", "\n")
	if strings.Contains(text, "\r\n") {
		old, with = e.old, e.new
	}
	if old == "" {
		if text == "" {
			return with, 1, nil
		}
		return "", 0, errors.New("old_string is empty and the file is not")
	}
	if old == with {
		return "", 0, errors.New("old_string and new_string are the same")
	}
	n := strings.Count(text, old)
	if n == 0 {
		// Copied out of Read with its line numbers.
		if bare, ok := withoutNumbers(old); ok && strings.Contains(text, bare) {
			old, n = bare, strings.Count(text, bare)
			if w, ok := withoutNumbers(with); ok {
				with = w
			}
		}
	}
	if n == 0 {
		if from, to, ok := looseMatch(text, old); ok {
			if !strings.HasSuffix(old, "\n") {
				with = strings.TrimSuffix(with, "\n")
			}
			return text[:from] + with + text[to:], lineAt(text, from), nil
		}
		return "", 0, errors.New("old_string is not in the file." + closest(text, old, with))
	}
	if n > 1 && !e.all {
		var lines []string
		for from := 0; len(lines) < 10; {
			at := strings.Index(text[from:], old)
			if at < 0 {
				break
			}
			lines = append(lines, fmt.Sprint(lineAt(text, from+at)))
			from += at + len(old)
		}
		return "", 0, fmt.Errorf("old_string is there %d times (lines %s). Give more of the text around the one you mean, or set replace_all", n, strings.Join(lines, ", "))
	}
	line := lineAt(text, strings.Index(text, old))
	if with == "" && !strings.HasSuffix(old, "\n") && n == 1 {
		// A deleted line leaves no empty one behind.
		at := strings.Index(text, old)
		if (at == 0 || text[at-1] == '\n') && strings.HasPrefix(text[at+len(old):], "\n") {
			old += "\n"
		}
	}
	return strings.ReplaceAll(text, old, with), line, nil
}

func withoutNumbers(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if i == len(lines)-1 && l == "" {
			continue
		}
		m := lineNumber.FindString(l)
		if m == "" {
			return "", false
		}
		lines[i] = l[len(m):]
	}
	return strings.Join(lines, "\n"), true
}

// looseMatch finds old when only the spaces at the ends of its lines differ, and only when that is
// one place: what is meant is plain then.
func looseMatch(text, old string) (from, to int, ok bool) {
	want := strings.Split(strings.TrimRight(old, "\n"), "\n")
	for i := range want {
		want[i] = strings.TrimRight(want[i], " \t")
	}
	if len(strings.TrimSpace(strings.Join(want, ""))) < 8 {
		return 0, 0, false
	}
	lines := strings.SplitAfter(text, "\n")
	found := -1
	pos := 0
	for i := range lines {
		if i+len(want) > len(lines) {
			break
		}
		same := true
		for j, w := range want {
			if strings.TrimRight(lines[i+j], " \t\r\n") != w {
				same = false
				break
			}
		}
		if same {
			if found >= 0 {
				return 0, 0, false
			}
			found = pos
			end := pos
			for j := range want {
				end += len(lines[i+j])
			}
			if !strings.HasSuffix(old, "\n") {
				end -= len(lines[i+len(want)-1]) - len(strings.TrimRight(lines[i+len(want)-1], "\r\n"))
			}
			to = end
		}
		pos += len(lines[i])
	}
	return found, to, found >= 0
}

func lineAt(text string, at int) int { return strings.Count(text[:at], "\n") + 1 }

// changed is the answer to an edit: which files, where, how much. The new text is not repeated, since
// the agent has just written it.
func (h *Hands) changed(files []*pending) string {
	var b strings.Builder
	for _, f := range files {
		added, removed := f.counts()
		switch {
		case f.remove:
			fmt.Fprintf(&b, "Deleted %s\n", h.show(f.path))
		case f.moveTo != "":
			fmt.Fprintf(&b, "Moved %s to %s (+%d -%d)\n", h.show(f.path), h.show(f.moveTo), added, removed)
		case f.old == nil:
			fmt.Fprintf(&b, "Created %s (%d lines)\n", h.show(f.path), countLines(f.text))
		default:
			fmt.Fprintf(&b, "Changed %s (+%d -%d)", h.show(f.path), added, removed)
			for i, l := range f.lines {
				if i == 0 {
					b.WriteString(" at line ")
				} else {
					b.WriteString(", ")
				}
				fmt.Fprint(&b, l)
			}
			b.WriteByte('\n')
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// counts are the lines added and removed, by what the two texts do not share.
func (p *pending) counts() (added, removed int) {
	if p.old == nil {
		return countLines(p.text), 0
	}
	had := map[string]int{}
	for _, l := range strings.Split(p.old.text, "\n") {
		had[l]++
	}
	for _, l := range strings.Split(p.text, "\n") {
		if had[l] > 0 {
			had[l]--
		} else {
			added++
		}
	}
	for _, n := range had {
		removed += n
	}
	return added, removed
}

// closest says what in the text looks most like what was sought, with its line numbers.
func closest(text, old, with string) string {
	if with = strings.TrimSpace(with); len(with) > 8 && strings.Contains(text, with) {
		return fmt.Sprintf(" new_string is there already, at line %d.", lineAt(text, strings.Index(text, with)))
	}
	lines := strings.Split(text, "\n")
	want := strings.Split(strings.Trim(old, "\n"), "\n")
	if len(lines) > 50_000 || len(want) > 400 {
		return ""
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	wanted := make([]string, len(want))
	for i, w := range want {
		wanted[i] = norm(w)
	}
	have := make([]string, len(lines))
	for i, l := range lines {
		have[i] = norm(l)
	}
	best, score := -1, 0.0
	// The first lines that say something are enough to find the place; comparing all of them
	// everywhere is slow in a large file.
	probe := min(len(wanted), 6)
	for i := range have {
		s := 0.0
		for j := 0; j < probe && i+j < len(have); j++ {
			s += alike(have[i+j], wanted[j])
		}
		if s /= float64(probe); s > score {
			best, score = i, s
		}
	}
	if best < 0 || score < 0.45 {
		return " Nothing in it is close: read the file again."
	}
	var b strings.Builder
	fmt.Fprintf(&b, " The closest text, from line %d:\n", best+1)
	for i := best; i < min(best+min(len(want), maxClosest), len(lines)); i++ {
		fmt.Fprintf(&b, "%d\t%s\n", i+1, clipLine(lines[i], 300))
	}
	for j := range wanted {
		if best+j < len(lines) && lines[best+j] != want[j] {
			what := "differs"
			if have[best+j] == wanted[j] {
				what = "differs in its spaces"
			}
			fmt.Fprintf(&b, "Line %d %s from line %d of old_string.", best+j+1, what, j+1)
			break
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// alike compares two lines by the pairs of letters they share: 1 is the same, 0 nothing in common.
func alike(a, b string) float64 {
	if a == b {
		return 1
	}
	if len(a) < 2 || len(b) < 2 {
		return 0
	}
	if len(a) > 4*len(b) || len(b) > 4*len(a) {
		return 0
	}
	pairs := map[[2]byte]int{}
	for i := 0; i+1 < len(a); i++ {
		pairs[[2]byte{a[i], a[i+1]}]++
	}
	same := 0
	for i := 0; i+1 < len(b); i++ {
		if k := [2]byte{b[i], b[i+1]}; pairs[k] > 0 {
			pairs[k]--
			same++
		}
	}
	return 2 * float64(same) / float64(len(a)+len(b)-2)
}
