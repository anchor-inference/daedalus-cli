package hands

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
)

// The patch format OpenAI's models are trained on:
//
//	*** Begin Patch
//	*** Update File: src/a.go
//	*** Move to: src/b.go
//	@@ func main() {
//	 a line that stays
//	-a line that goes
//	+a line that comes
//	*** Add File: src/new.go
//	+its text
//	*** Delete File: src/old.go
//	*** End Patch

type patchFile struct {
	kind   string // add, update, delete
	path   string
	moveTo string
	text   string
	hunks  []hunk
}

type hunk struct {
	// context are the lines after @@, each found after the one before it, to say where the hunk is.
	context  []string
	old, new []string
	// end anchors the hunk at the end of the file.
	end bool
}

var fileHeader = regexp.MustCompile(`^\*\*\* (Add|Update|Delete) File: (.+?)\s*$`)

func parsePatch(text string) ([]patchFile, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	// The patch may come wrapped in a shell's here-document or a code fence, and without its first or
	// last line: the files in it are what counts.
	first := slices.IndexFunc(lines, fileHeader.MatchString)
	if first < 0 {
		return nil, errors.New("the patch names no file: each one starts with `*** Update File: <path>`, `*** Add File: <path>` or `*** Delete File: <path>`")
	}
	var files []patchFile
	var h *hunk
	for n, l := range lines[first:] {
		if m := fileHeader.FindStringSubmatch(l); m != nil {
			files = append(files, patchFile{kind: strings.ToLower(m[1]), path: m[2]})
			h = nil
			continue
		}
		f := &files[len(files)-1]
		if strings.HasPrefix(l, "*** End Patch") {
			break
		}
		if to, ok := strings.CutPrefix(l, "*** Move to: "); ok && f.kind == "update" {
			f.moveTo = strings.TrimSpace(to)
			continue
		}
		switch f.kind {
		case "delete":
			if strings.TrimSpace(l) != "" {
				return nil, fmt.Errorf("line %d of the patch: nothing follows `*** Delete File`", first+n+1)
			}
		case "add":
			if added, ok := strings.CutPrefix(l, "+"); ok {
				f.text += added + "\n"
			} else if strings.TrimSpace(l) != "" {
				return nil, fmt.Errorf("line %d of the patch: every line of a new file starts with +", first+n+1)
			}
		case "update":
			switch {
			case strings.HasPrefix(l, "@@"):
				at := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(l, "@@")), "@@"))
				if h == nil || len(h.old)+len(h.new) > 0 {
					f.hunks = append(f.hunks, hunk{})
					h = &f.hunks[len(f.hunks)-1]
				}
				if at != "" && !numbersOnly.MatchString(at) {
					h.context = append(h.context, at)
				}
				continue
			case l == "*** End of File":
				if h != nil {
					h.end = true
				}
				continue
			}
			if h == nil {
				if strings.TrimSpace(l) == "" {
					continue
				}
				f.hunks = append(f.hunks, hunk{})
				h = &f.hunks[len(f.hunks)-1]
			}
			switch {
			case l == "":
				// An empty line that stays, whose leading space was lost.
				h.old, h.new = append(h.old, ""), append(h.new, "")
			case l[0] == ' ':
				h.old, h.new = append(h.old, l[1:]), append(h.new, l[1:])
			case l[0] == '-':
				h.old = append(h.old, l[1:])
			case l[0] == '+':
				h.new = append(h.new, l[1:])
			default:
				return nil, fmt.Errorf("line %d of the patch starts with neither a space, + nor -: %s", first+n+1, clipLine(l, 100))
			}
		}
	}
	for i := range files {
		f := &files[i]
		for j := range f.hunks {
			h := &f.hunks[j]
			// Empty lines between a hunk and what follows belong to the patch, not to the file.
			for len(h.old) > 0 && len(h.new) > 0 && h.old[len(h.old)-1] == "" && h.new[len(h.new)-1] == "" && !h.end {
				h.old, h.new = h.old[:len(h.old)-1], h.new[:len(h.new)-1]
			}
		}
		f.hunks = slices.DeleteFunc(f.hunks, func(h hunk) bool { return len(h.old)+len(h.new) == 0 })
		if f.kind == "update" && len(f.hunks) == 0 && f.moveTo == "" {
			return nil, fmt.Errorf("the patch changes nothing in %s", f.path)
		}
	}
	return files, nil
}

// numbersOnly is the position of an ordinary unified diff, which says where a hunk was and not what
// is there.
var numbersOnly = regexp.MustCompile(`^-\d+(,\d+)? \+\d+(,\d+)?$`)

func (h *Hands) preparePatch(text string) (*Prepared, error) {
	files, err := parsePatch(text)
	if err != nil {
		return nil, err
	}
	var paths, names []string
	for i := range files {
		f := &files[i]
		if f.path, err = h.path(f.path); err != nil {
			return nil, err
		}
		paths, names = append(paths, f.path), append(names, h.show(f.path))
		if f.moveTo != "" {
			if f.moveTo, err = h.path(f.moveTo); err != nil {
				return nil, err
			}
			paths = append(paths, f.moveTo)
			names[len(names)-1] += " -> " + h.show(f.moveTo)
		}
	}
	return h.changes(paths, strings.Join(names, "\n"), func() ([]*pending, error) { return h.patch(files) }, h.changed), nil
}

func (h *Hands) patch(files []patchFile) ([]*pending, error) {
	var out []*pending
	for _, f := range files {
		if slices.ContainsFunc(out, func(p *pending) bool { return p.path == f.path }) {
			return nil, fmt.Errorf("%s is in the patch twice: put its hunks under one header", h.show(f.path))
		}
		if f.kind == "add" {
			if st, err := os.Stat(f.path); err == nil && (st.IsDir() || st.Size() > 0) {
				return nil, fmt.Errorf("%s exists already: use `*** Update File`", h.show(f.path))
			}
			out = append(out, &pending{path: f.path, text: f.text})
			continue
		}
		old, err := load(f.path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || f.kind == "update" {
				return nil, errors.New(h.explain(f.path, err) + " Nothing was changed.")
			}
			raw, rerr := os.ReadFile(f.path) // a binary file can be deleted too
			if rerr != nil {
				return nil, rerr
			}
			old = &textFile{raw: raw, mode: 0o644}
		}
		p := &pending{path: f.path, old: old, text: old.text, remove: f.kind == "delete", moveTo: f.moveTo}
		if p.remove {
			p.text = ""
		} else if err := p.patch(f.hunks); err != nil {
			return nil, fmt.Errorf("%s: %w\nNothing was changed.", h.show(f.path), err)
		}
		out = append(out, p)
	}
	return out, nil
}

// patch puts the hunks in, each after the one before it.
func (p *pending) patch(hunks []hunk) error {
	ends := strings.HasSuffix(p.text, "\n") || p.text == ""
	lines := strings.Split(strings.TrimSuffix(p.text, "\n"), "\n")
	if p.text == "" {
		lines = nil
	}
	at := 0
	var result []string
	done := 0
	for i, h := range hunks {
		for _, c := range h.context {
			found := find(lines, []string{c}, at, false)
			if found < 0 {
				found = slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, c) })
			}
			if found < 0 {
				return fmt.Errorf("hunk %d: no line %q", i+1, clipLine(c, 200))
			}
			at = found + 1
		}
		var pos int
		switch {
		case len(h.old) == 0 && len(h.context) == 0:
			pos = len(lines)
		case len(h.old) == 0:
			pos = at
		default:
			pos = find(lines, h.old, at, h.end)
			if pos < 0 && len(h.context) == 0 && at > 0 {
				// Out of order. Before the last hunk, but not over it.
				if back := find(lines, h.old, 0, h.end); back >= done {
					pos = back
				}
			}
			if pos < 0 {
				return fmt.Errorf("hunk %d does not fit.%s", i+1, strings.ReplaceAll(closest(p.text, strings.Join(h.old, "\n"), strings.Join(h.new, "\n")), "old_string", "the hunk's old text"))
			}
		}
		if pos < done {
			return fmt.Errorf("hunk %d lies before the one above it", i+1)
		}
		result = append(result, lines[done:pos]...)
		// Lines that stay are taken from the file, whose spaces may differ from the patch's.
		p.lines = append(p.lines, len(result)+1)
		result = append(result, keepOwn(lines[pos:pos+len(h.old)], h.old, h.new)...)
		done = pos + len(h.old)
		at = done
	}
	result = append(result, lines[done:]...)
	p.text = strings.Join(result, "\n")
	if ends && len(result) > 0 {
		p.text += "\n"
	}
	return nil
}

// keepOwn is the new text of a hunk, with the lines that stay as the file has them.
func keepOwn(have, old, with []string) []string {
	out := make([]string, 0, len(with))
	j := 0
	for _, l := range with {
		own := l
		for k := j; k < len(old); k++ {
			if old[k] == l {
				own, j = have[k], k+1
				break
			}
		}
		out = append(out, own)
	}
	return out
}

// find looks for want in lines from a place on: first as it is, then without the spaces at the ends
// of the lines, then without those at their beginning either.
func find(lines, want []string, from int, end bool) int {
	trims := []func(string) string{
		func(s string) string { return s },
		func(s string) string { return strings.TrimRight(s, " \t\r") },
		strings.TrimSpace,
	}
	for _, trim := range trims {
		match := func(i int) bool {
			for j, w := range want {
				if trim(lines[i+j]) != trim(w) {
					return false
				}
			}
			return true
		}
		if end && len(lines) >= len(want) && len(lines)-len(want) >= from && match(len(lines)-len(want)) {
			return len(lines) - len(want)
		}
		for i := from; i+len(want) <= len(lines); i++ {
			if match(i) {
				return i
			}
		}
	}
	return -1
}
