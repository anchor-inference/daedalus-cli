package hands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/glob"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
)

// filter is the set of file patterns of one search. A pattern without a slash names files in any
// folder.
type filter []*regexp.Regexp

func newFilter(patterns string) (filter, error) {
	var f filter
	for _, p := range splitPatterns(patterns) {
		p = strings.TrimPrefix(glob.Slash(p), "./")
		if !strings.Contains(p, "/") {
			p = "**/" + p
		}
		p = strings.TrimPrefix(p, "/")
		re, err := glob.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("the pattern %q: %v", p, err)
		}
		f = append(f, re)
	}
	return f, nil
}

// splitPatterns takes `*.ts,*.tsx` and `*.ts *.tsx` apart and leaves `*.{ts,tsx}` whole.
func splitPatterns(s string) []string {
	depth := 0
	return strings.FieldsFunc(s, func(r rune) bool {
		switch r {
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			return depth == 0
		case ' ':
			return true
		}
		return false
	})
}

func (f filter) match(rel string) bool {
	if len(f) == 0 {
		return true
	}
	return slices.ContainsFunc(f, func(re *regexp.Regexp) bool { return re.MatchString(rel) })
}

type found struct {
	path  string
	entry fs.DirEntry
}

// newest sorts files by when they were changed, the latest first: what is being worked on is what is
// looked for.
func newest(files []found) {
	times := make(map[string]time.Time, len(files))
	for _, f := range files {
		if info, err := f.entry.Info(); err == nil {
			times[f.path] = info.ModTime()
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return times[files[i].path].After(times[files[j].path]) })
}

// searchRoot is the folder a search starts in.
func (h *Hands) searchRoot(a args) (string, error) {
	if !a.has("path") {
		return h.opt.Cwd, nil
	}
	return h.path(a.str("path"))
}

func (h *Hands) prepareGlob(a args) (*Prepared, error) {
	pattern := strings.TrimSpace(a.str("pattern"))
	if pattern == "" {
		return nil, errors.New("pattern is missing")
	}
	root, err := h.searchRoot(a)
	if err != nil {
		return nil, err
	}
	// `/abs/dir/**/*.go` and `../lib/*.go` start somewhere else than here.
	pattern = filepath.ToSlash(pattern)
	if strings.HasPrefix(pattern, "~/") || filepath.IsAbs(filepath.FromSlash(pattern)) || strings.HasPrefix(pattern, "../") {
		cut := strings.IndexAny(pattern, "*?[{")
		if cut < 0 {
			cut = len(pattern)
		}
		slash := strings.LastIndexByte(pattern[:cut], '/')
		if root, err = h.path(pattern[:slash+1]); err != nil {
			return nil, err
		}
		pattern = pattern[slash+1:]
		if !strings.Contains(pattern, "/") {
			pattern = "/" + pattern
		}
	}
	return &Prepared{
		Call: permission.Call{Reads: []string{root}},
		Text: pattern,
		Run: func(ctx context.Context) Result {
			if _, err := os.Stat(root); err != nil {
				return Result{Text: h.explain(root, err), IsError: true}
			}
			var match filter
			if rest, ok := strings.CutPrefix(pattern, "/"); ok {
				re, err := glob.Compile(rest)
				if err != nil {
					return fail("the pattern: %v", err)
				}
				match = filter{re}
			} else if match, err = newFilter(pattern); err != nil {
				return fail("%v", err)
			}
			var files []found
			cut, err := glob.Walk(ctx, root, func(p, rel string, e fs.DirEntry) bool {
				if match.match(rel) {
					files = append(files, found{p, e})
				}
				return true
			})
			if err != nil {
				return fail("interrupted")
			}
			if len(files) == 0 {
				return Result{Text: "No files match. Files named in .gitignore are left out."}
			}
			newest(files)
			var b strings.Builder
			for _, f := range files[:min(len(files), globResults)] {
				b.WriteString(h.show(f.path) + "\n")
			}
			if len(files) > globResults {
				fmt.Fprintf(&b, "[… %d more: narrow the pattern]\n", len(files)-globResults)
			}
			if cut {
				b.WriteString("[the folder is very large and was not searched to its end]\n")
			}
			return Result{Text: strings.TrimRight(b.String(), "\n")}
		},
	}, nil
}

type search struct {
	// secrets are taken out of the files before they are searched.
	secrets       *secrets.Keeper
	re            *regexp.Regexp
	mode          string
	before, after int
	multiline     bool
	numbers       bool
}

// hits are one file's matches: the lines as they will be shown, and how many of them matched.
type hits struct {
	lines []string
	count int
}

func (h *Hands) prepareGrep(a args) (*Prepared, error) {
	pattern := a.str("pattern")
	if pattern == "" {
		return nil, errors.New("pattern is missing")
	}
	root, err := h.searchRoot(a)
	if err != nil {
		return nil, err
	}
	flags := ""
	if a.yes("-i") {
		flags += "i"
	}
	s := search{mode: a.str("output_mode"), multiline: a.yes("multiline"), numbers: true, secrets: h.opt.Secrets}
	if s.multiline {
		flags += "s"
	}
	expression := pattern
	if s.multiline || flags != "" {
		expression = "(?" + flags + "m)" + pattern
	}
	if s.re, err = regexp.Compile(expression); err != nil {
		return nil, fmt.Errorf("the pattern: %v. It is RE2 syntax: no look-around, and a literal bracket or brace is escaped", strings.TrimPrefix(err.Error(), "error parsing regexp: "))
	}
	if v, ok := a.get("-n"); ok && v == false {
		s.numbers = false
	}
	around := a.num("-C", 0)
	s.before, s.after = max(a.num("-B", around), 0), max(a.num("-A", around), 0)
	switch s.mode {
	case "content", "count", "files_with_matches":
	case "":
		s.mode = "files_with_matches"
		if s.before+s.after > 0 {
			s.mode = "content"
		}
	default:
		return nil, fmt.Errorf("output_mode is one of files_with_matches, content, count, not %q", s.mode)
	}
	files := a.str("glob")
	if t := a.str("type"); t != "" {
		files = strings.TrimSpace(files + " " + typeGlob(t))
	}
	match, err := newFilter(files)
	if err != nil {
		return nil, err
	}
	limit := a.num("head_limit", grepResults)
	if limit <= 0 {
		limit = grepResults
	}
	return &Prepared{
		Call: permission.Call{Reads: []string{root}},
		Text: pattern,
		Run:  func(ctx context.Context) Result { return h.grep(ctx, root, match, s, limit) },
	}, nil
}

func typeGlob(t string) string {
	switch t {
	case "js":
		return "*.{js,jsx,mjs,cjs}"
	case "ts":
		return "*.{ts,tsx,mts,cts}"
	case "py", "python":
		return "*.{py,pyi}"
	case "rust":
		return "*.rs"
	case "cpp":
		return "*.{cpp,cc,cxx,hpp,hh,h}"
	case "c":
		return "*.{c,h}"
	case "md", "markdown":
		return "*.{md,markdown}"
	case "yaml":
		return "*.{yaml,yml}"
	case "ruby":
		return "*.rb"
	}
	return "*." + t
}

func (h *Hands) grep(ctx context.Context, root string, match filter, s search, limit int) Result {
	st, err := os.Stat(root)
	if err != nil {
		return Result{Text: h.explain(root, err), IsError: true}
	}
	var files []found
	cut, keys := false, 0
	var unread func(string) bool
	if h.opt.Unread != nil {
		unread = h.opt.Unread()
	}
	if !st.IsDir() {
		if !st.Mode().IsRegular() {
			return fail("%s is %s, not a file", h.show(root), kindOf(st.Mode()))
		}
		files = []found{{root, fs.FileInfoToDirEntry(st)}}
	} else if cut, err = glob.Walk(ctx, root, func(p, rel string, e fs.DirEntry) bool {
		if e.Type().IsRegular() && match.match(rel) {
			if permission.HoldsKeys(p) || unread != nil && unread(p) {
				// Reading one of these asks the person, or is refused. A search of the folder must not be
				// the way around.
				keys++
				return true
			}
			files = append(files, found{p, e})
		}
		return true
	}); err != nil {
		return fail("interrupted")
	}
	if s.mode == "files_with_matches" {
		newest(files)
	}

	var b strings.Builder
	shown, matches, inFiles := 0, 0, 0
	more := false
	// A batch at a time, so that a search that has enough stops, and the order is the files'.
	batch := 64 * runtime.GOMAXPROCS(0)
	for at := 0; at < len(files) && !more; at += batch {
		part := files[at:min(at+batch, len(files))]
		results := make([]hits, len(part))
		var wg sync.WaitGroup
		next := make(chan int)
		for range runtime.GOMAXPROCS(0) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range next {
					if ctx.Err() == nil {
						results[i] = s.file(part[i].path)
					}
				}
			}()
		}
		for i := range part {
			next <- i
		}
		close(next)
		wg.Wait()
		if ctx.Err() != nil {
			return fail("interrupted")
		}
		for i, r := range results {
			if r.count == 0 {
				continue
			}
			name := h.show(part[i].path)
			inFiles++
			matches += r.count
			switch s.mode {
			case "files_with_matches":
				if shown == limit {
					more = true
					break
				}
				b.WriteString(name + "\n")
				shown++
			case "count":
				if shown == limit {
					more = true
					break
				}
				fmt.Fprintf(&b, "%s:%d\n", name, r.count)
				shown++
			case "content":
				for j, l := range r.lines {
					if shown == limit {
						more = true
						break
					}
					if j == 0 {
						// The name once, over its lines: in every line it would cost more than what is found.
						if shown > 0 {
							b.WriteByte('\n')
						}
						b.WriteString(name + "\n")
					}
					b.WriteString(l + "\n")
					shown++
				}
			}
			if more {
				break
			}
		}
	}
	if matches == 0 {
		text := "No matches."
		if len(files) == 0 {
			text = "No files to search: the filter matches none, or .gitignore leaves them out."
		}
		return Result{Text: text + keysNote(keys)}
	}
	switch {
	case more:
		fmt.Fprintf(&b, "[cut after %d: narrow the search or raise head_limit]\n", limit)
	case s.mode == "count":
		fmt.Fprintf(&b, "[%d matches in %d files]\n", matches, inFiles)
	}
	if cut {
		b.WriteString("[the folder is very large and was not searched to its end]\n")
	}
	return Result{Text: h.limited(strings.TrimRight(b.String(), "\n")) + keysNote(keys)}
}

func keysNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("\n[%d files that usually hold keys, or that a rule hides, were not searched; name one as path to search it]", n)
}

func (s search) file(path string) hits {
	var r hits
	f, st, err := openRegular(path)
	if err != nil {
		return r
	}
	defer f.Close()
	if st.Size() > maxGrepFile {
		return r
	}
	data, err := io.ReadAll(io.LimitReader(f, maxGrepFile))
	if err != nil || isBinary(data) {
		return r
	}
	if s.secrets.Any() {
		// Before the search: a pattern could ask for a secret letter by letter.
		data = []byte(s.secrets.Clean(string(data)))
	}
	if s.mode == "files_with_matches" && s.multiline {
		if s.re.Match(data) {
			r.count = 1
		}
		return r
	}
	// The whole text first: most files have no match, and that is told without looking at each line.
	if !s.multiline && !s.anchored() && !s.re.Match(data) {
		return r
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	matched := make([]bool, len(lines))
	if s.multiline {
		starts := make([]int, len(lines))
		pos := 0
		for i, l := range lines {
			starts[i] = pos
			pos += len(l) + 1
		}
		for _, m := range s.re.FindAllIndex(data, -1) {
			r.count++
			first := sort.SearchInts(starts, m[0]+1) - 1
			last := sort.SearchInts(starts, max(m[1], m[0]+1)) - 1
			for i := first; i <= min(last, len(lines)-1); i++ {
				matched[i] = true
			}
		}
	} else {
		for i, l := range lines {
			if s.re.Match(bytes.TrimSuffix(l, []byte("\r"))) {
				matched[i] = true
				r.count++
				if s.mode == "files_with_matches" {
					return r
				}
			}
		}
	}
	if s.mode != "content" || r.count == 0 {
		return r
	}
	last := -1
	for i := range lines {
		if !matched[i] {
			continue
		}
		for j := max(i-s.before, last+1); j <= min(i+s.after, len(lines)-1); j++ {
			if j > i && matched[j] {
				break // its own turn comes
			}
			if last >= 0 && j > last+1 && s.before+s.after > 0 {
				r.lines = append(r.lines, "--")
			}
			text := clipLine(validText(strings.TrimRight(string(lines[j]), "\r")), maxGrepLine)
			if s.numbers {
				sep := ":"
				if !matched[j] {
					sep = "-"
				}
				text = fmt.Sprintf("%d%s%s", j+1, sep, text)
			}
			r.lines = append(r.lines, text)
			last = j
		}
	}
	return r
}

// anchored reports a pattern whose ^ or $ mean a line's, which looking at the whole text would miss.
func (s search) anchored() bool { return strings.ContainsAny(s.re.String(), "^$") }
