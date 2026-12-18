package hands

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

// escapes are the colours, cursor moves and titles a program writes for a terminal.
var escapes = regexp.MustCompile("\x1b(?:\\[[0-9;:?<=>]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[PX^_][^\x1b]*\x1b\\\\|[()][0-9A-B]|[=>78cDEHMNOZ])")

// plain is output as a person sees it when the command is done: without escapes, a progress line
// that was written over itself a hundred times as its last state.
func plain(b []byte) string {
	s := strings.ToValidUTF8(string(b), "\uFFFD")
	if strings.ContainsRune(s, '\x1b') {
		s = escapes.ReplaceAllString(s, "")
	}
	if strings.ContainsRune(s, '\r') {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		lines := strings.Split(s, "\n")
		for i, l := range lines {
			l = strings.TrimRight(l, "\r")
			if at := strings.LastIndexByte(l, '\r'); at >= 0 {
				l = l[at+1:]
			}
			lines[i] = l
		}
		s = strings.Join(lines, "\n")
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// clipLine cuts a line that is data rather than text.
func clipLine(l string, limit int) string {
	if len(l) <= limit {
		return l
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(l[cut]) {
		cut--
	}
	return fmt.Sprintf("%s[… %d more characters]", l[:cut], utf8.RuneCountInString(l[cut:]))
}

func clipLines(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = clipLine(l, limit)
	}
	return strings.Join(lines, "\n")
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// shorten cuts a text to the limits, the beginning and the larger end kept, and says how much is
// missing and where the whole is. fits is true when nothing had to go.
func shorten(text, whole string) (out string, fits bool) {
	text = clipLines(text, maxLineChars)
	if len(text) <= maxOutputBytes && countLines(text) <= maxOutputLines {
		return text, true
	}
	head := headOf(text, maxOutputLines*headShare/100, maxOutputBytes*headShare/100)
	tail := tailOf(text[len(head):], maxOutputLines*(100-headShare)/100, maxOutputBytes*(100-headShare)/100)
	left := text[len(head) : len(text)-len(tail)]
	return head + gap(countLines(left), int64(len(left)), whole) + tail, false
}

func gap(lines int, size int64, whole string) string {
	where := ""
	if whole != "" {
		where = "; the whole output is in " + whole
	}
	return fmt.Sprintf("\n[… %d lines (%s) left out%s …]\n\n", lines, sizeOf(size), where)
}

func sizeOf(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// headOf is the whole lines text begins with, within both limits.
func headOf(text string, lines, size int) string {
	end := 0
	for range lines {
		next := strings.IndexByte(text[end:], '\n')
		if next < 0 {
			next = len(text) - end - 1
		}
		if end+next+1 > size {
			break
		}
		if end += next + 1; end >= len(text) {
			break
		}
	}
	return text[:end]
}

// tailOf is the whole lines it ends with.
func tailOf(text string, lines, size int) string {
	start := len(text)
	for range lines {
		if start == 0 {
			break
		}
		next := strings.LastIndexByte(text[:start-1], '\n') + 1
		if len(text)-next > size {
			break
		}
		start = next
	}
	return text[start:]
}

// spooled is a command's output as a result carries it, read from the file it was written to from
// byte `from` on. cut says the file must be kept, since the result names it.
func (h *Hands) spooled(path string, from int64) (text string, cut bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	size := st.Size() - from
	if size <= 0 {
		return "", false, nil
	}
	// Escapes and overwritten progress lines take room on disk and none in the result, so far more
	// than the limit is read before anything is given up.
	const window = 16 * maxOutputBytes
	read := func(at, n int64) ([]byte, error) {
		b := make([]byte, n)
		m, err := f.ReadAt(b, at)
		if err != nil && err != io.EOF {
			return nil, err
		}
		return b[:m], nil
	}
	if size <= 2*window {
		b, err := read(from, size)
		if err != nil {
			return "", false, err
		}
		text, fits := shorten(h.plain(b), path)
		return text, !fits, nil
	}
	first, err := read(from, window)
	if err != nil {
		return "", false, err
	}
	last, err := read(st.Size()-window, window)
	if err != nil {
		return "", false, err
	}
	if at := bytes.IndexByte(last, '\n'); at >= 0 {
		last = last[at+1:]
	}
	head := headOf(clipLines(h.plain(first), maxLineChars), maxOutputLines*headShare/100, maxOutputBytes*headShare/100)
	tail := tailOf(clipLines(h.plain(last), maxLineChars), maxOutputLines*(100-headShare)/100, maxOutputBytes*(100-headShare)/100)
	lines, err := newlines(f, from)
	if err != nil {
		return "", false, err
	}
	left := max(lines-countLines(head)-countLines(tail), 0)
	return head + gap(left, size-int64(len(head))-int64(len(tail)), path) + tail, true, nil
}

func newlines(f *os.File, from int64) (int, error) {
	r := io.NewSectionReader(f, from, 1<<62)
	buf := make([]byte, 1<<20)
	n := 0
	for {
		m, err := r.Read(buf)
		n += bytes.Count(buf[:m], []byte{'\n'})
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// lastLines is the end of a job's output.
func (h *Hands) lastLines(path string, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	const window = 64 << 10
	from := max(st.Size()-window, 0)
	b, err := io.ReadAll(io.NewSectionReader(f, from, window))
	if err != nil {
		return ""
	}
	return strings.TrimRight(tailOf(clipLines(h.plain(b), maxLineChars), n, 8<<10), "\n")
}
