package secrets

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// A value is looked for as it is and in the spellings it takes on its way through programs: inside
// base64 (which is what `curl -v` prints of a password), in a URL, in a JSON or shell string, in
// hexadecimal. Who wants to hide one from this can, by printing every second letter for instance; it
// is here for what happens by itself.

const (
	// minValue is the shortest value that is taken: a shorter one would turn up in every other word.
	minValue = 4
	// minAnywhere is the shortest that is replaced wherever it stands. A shorter one counts as a word
	// of its own only, so that the password "admin" does not cut up "administrator".
	minAnywhere = 8
	// minCoded is the shortest spelling in base64 or hexadecimal that is looked for.
	minCoded = 5
	// piece is how much of a long base64 text must be there to know it again when it was broken into
	// lines: 16 characters are 96 bits, which nothing else has by chance.
	piece = 16
)

// Placeholder is what stands in the place of a value.
func Placeholder(name string) string { return "«secret:" + name + "»" }

var placeholders = regexp.MustCompile(`«secret:([a-z][a-z0-9_]{0,47})»`)

type known struct{ text, shown string }

// cleaner replaces the values it was made with. It does not change, so many may use it at once.
type cleaner struct {
	exact *strings.Replacer
	// spelled are values with characters that URLs, JSON and shells write in another way.
	spelled []known
	// words are values too short to be replaced inside of others.
	words []known
	// coded are long base64 spellings, which programs break into lines.
	coded []known
	// forms is everything that is looked for as it is: how a stream knows what to wait for.
	forms []string
	// names are the placeholders it puts.
	names map[string]bool
}

func newCleaner(values []known) *cleaner {
	if len(values) == 0 {
		return nil
	}
	c := &cleaner{names: map[string]bool{}}
	found := map[string]string{}
	add := func(form, shown string) {
		if _, ok := found[form]; !ok && form != "" {
			found[form] = shown
		}
	}
	plain := func(v known) {
		if len(v.text) < minAnywhere {
			c.words = append(c.words, v)
			c.forms = append(c.forms, v.text)
			return
		}
		add(v.text, v.shown)
		if strings.IndexFunc(v.text, func(r rune) bool { return !word(r) }) >= 0 {
			c.spelled = append(c.spelled, v)
			for _, form := range []string{url.QueryEscape(v.text), url.PathEscape(v.text), strings.ReplaceAll(url.QueryEscape(v.text), "+", "%20")} {
				add(form, v.shown)
			}
		}
	}
	for _, v := range values {
		c.names[v.shown] = true
		plain(v)
		// A file with line numbers, or a search, shows a certificate line by line.
		if lines := strings.FieldsFunc(v.text, func(r rune) bool { return r == '\n' || r == '\r' }); len(lines) > 1 {
			for _, line := range lines {
				if line = strings.TrimSpace(line); len(line) >= minAnywhere && !strings.HasPrefix(line, "-----") {
					plain(known{line, v.shown})
				}
			}
		}
		if h := hex.EncodeToString([]byte(v.text)); len(h) >= 2*minCoded {
			add(h, v.shown)
			add(strings.ToUpper(h), v.shown)
		}
		for _, core := range cores(v.text) {
			if len(core) < minCoded {
				continue
			}
			add(core, v.shown)
			add(strings.NewReplacer("+", "-", "/", "_").Replace(core), v.shown)
			if len(core) >= 2*piece {
				c.coded = append(c.coded, known{core, v.shown})
			}
		}
	}
	forms := make([]string, 0, len(found))
	for form := range found {
		forms = append(forms, form)
	}
	// The longest first: one value may begin with another.
	slices.SortFunc(forms, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	var pairs []string
	for _, form := range forms {
		pairs = append(pairs, form, found[form])
	}
	c.exact = strings.NewReplacer(pairs...)
	c.forms = append(c.forms, forms...)
	longest := func(a, b known) int { return len(b.text) - len(a.text) }
	slices.SortStableFunc(c.spelled, longest)
	slices.SortStableFunc(c.words, longest)
	return c
}

// cores are the parts of a value's base64 that do not depend on what stands around it: three, for the
// three places it can have in a group of three bytes. The characters at its ends that it shares with
// its neighbours are left out, and stay to be seen.
func cores(value string) []string {
	var out []string
	for shift := range 3 {
		text := base64.RawStdEncoding.EncodeToString(append(make([]byte, shift), value...))
		if (shift+len(value))*8%6 != 0 {
			text = text[:len(text)-1]
		}
		out = append(out, text[[]int{0, 2, 3}[shift]:])
	}
	return out
}

func word(r rune) bool {
	return r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= utf8.RuneSelf && r != '«' && r != '»' && r != utf8.RuneError
}

// clean replaces every value in text.
func (c *cleaner) clean(text string) string { return c.cleanAfter(0, text, false) }

// cleanAfter is clean for a part of a text: before is the character in front of it, and more says that
// it goes on.
func (c *cleaner) cleanAfter(before rune, text string, more bool) string {
	if c == nil || text == "" {
		return text
	}
	text = outside(text, c.exact.Replace)
	for _, v := range c.words {
		if strings.Contains(text, v.text) {
			text = outside(text, func(s string) string { return replaceWord(before, s, v, more) })
		}
	}
	if len(c.spelled) > 0 {
		if strings.Contains(text, "%") {
			text = c.through(text, func(s string) (string, []int) { return unpercent(s, false) })
			text = c.through(text, func(s string) (string, []int) { return unpercent(s, true) })
		}
		if strings.Contains(text, `\`) {
			text = c.through(text, unescape)
		}
	}
	if len(c.coded) > 0 {
		text = outside(text, c.pieces)
	}
	return text
}

// outside does something to the parts of a text that are not placeholders: a value may be a part of its
// own name, and a text is cleaned more than once on its way.
func outside(text string, do func(string) string) string {
	at := placeholders.FindAllStringIndex(text, -1)
	if at == nil {
		return do(text)
	}
	var b strings.Builder
	last := 0
	for _, m := range at {
		b.WriteString(do(text[last:m[0]]))
		b.WriteString(text[m[0]:m[1]])
		last = m[1]
	}
	b.WriteString(do(text[last:]))
	return b.String()
}

func replaceWord(before rune, text string, v known, more bool) string {
	var b strings.Builder
	last := 0
	for at := 0; ; {
		i := strings.Index(text[at:], v.text)
		if i < 0 {
			break
		}
		i += at
		end := i + len(v.text)
		if i > 0 {
			before, _ = utf8.DecodeLastRuneInString(text[:i])
		}
		after, _ := utf8.DecodeRuneInString(text[end:])
		if end == len(text) {
			after = 0
		}
		// Only the ends that are letters themselves can be in the middle of a word.
		first, _ := utf8.DecodeRuneInString(v.text)
		final, _ := utf8.DecodeLastRuneInString(v.text)
		if before != 0 && word(before) && word(first) || word(after) && word(final) || more && end == len(text) {
			at = i + 1
			continue
		}
		b.WriteString(text[last:i])
		b.WriteString(v.shown)
		last, at = end, end
	}
	return b.String() + text[last:]
}

// through looks for the values in a decoded text and replaces them in the text itself. The decoder
// gives, for each byte of what it read, where it began, and the length of the text at the end.
func (c *cleaner) through(text string, decode func(string) (string, []int)) string {
	return outside(text, func(text string) string {
		for _, v := range c.spelled {
			plain, from := decode(text)
			if len(plain) == len(text) || !strings.Contains(plain, v.text) {
				continue
			}
			var b strings.Builder
			last := 0
			for at := 0; ; {
				i := strings.Index(plain[at:], v.text)
				if i < 0 {
					break
				}
				i += at
				at = i + len(v.text)
				b.WriteString(text[last:from[i]])
				b.WriteString(v.shown)
				last = from[at]
			}
			text = b.String() + text[last:]
		}
		return text
	})
}

// unpercent reads the `%2F` of a URL, and in a form's data the + for a space.
func unpercent(s string, plus bool) (string, []int) {
	out, from := make([]byte, 0, len(s)), make([]int, 0, len(s)+1)
	for i := 0; i < len(s); {
		from = append(from, i)
		if s[i] == '%' && i+2 < len(s) {
			if b, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
				out = append(out, b[0])
				i += 3
				continue
			}
		}
		if plus && s[i] == '+' {
			out = append(out, ' ')
		} else {
			out = append(out, s[i])
		}
		i++
	}
	return string(out), append(from, len(s))
}

// unescape reads the backslashes of JSON and of shells.
func unescape(s string) (string, []int) {
	out, from := make([]byte, 0, len(s)), make([]int, 0, len(s)+1)
	put := func(at int, text string) {
		for j := range len(text) {
			out, from = append(out, text[j]), append(from, at)
		}
	}
	unit := func(at int) (rune, bool) {
		if at+6 > len(s) || s[at] != '\\' || s[at+1] != 'u' {
			return 0, false
		}
		b, err := hex.DecodeString(s[at+2 : at+6])
		if err != nil {
			return 0, false
		}
		return rune(b[0])<<8 | rune(b[1]), true
	}
	for i := 0; i < len(s); {
		if s[i] != '\\' || i+1 == len(s) {
			put(i, s[i:i+1])
			i++
			continue
		}
		if r, ok := unit(i); ok {
			n := 6
			if utf16.IsSurrogate(r) {
				if low, ok := unit(i + 6); ok {
					r, n = utf16.DecodeRune(r, low), 12
				}
			}
			put(i, string(r))
			i += n
			continue
		}
		if plain, ok := map[byte]string{'n': "\n", 't': "\t", 'r': "\r"}[s[i+1]]; ok {
			put(i, plain)
		} else {
			put(i, s[i+1:i+2])
		}
		i += 2
	}
	return string(out), append(from, len(s))
}

var runs = regexp.MustCompile(`[A-Za-z0-9+/_-]+`)

// pieces finds a long base64 spelling that was broken into lines, whatever stands between them.
func (c *cleaner) pieces(text string) string {
	var b strings.Builder
	last, inside, until := 0, "", 0
	for _, m := range runs.FindAllStringIndex(text, -1) {
		run := strings.NewReplacer("-", "+", "_", "/").Replace(text[m[0]:m[1]])
		if inside != "" && len(run) < 7 && strings.Trim(run, "0123456789") == "" {
			continue // the number of a line
		}
		from, to, shown := 0, 0, ""
		// The end of the last line may be too short to be known by itself.
		rest := inside != "" && len(strings.Trim(text[until:m[0]], " \t\r\n\\n0123456789→|:")) == 0
		if len(run) < piece && !rest {
			continue
		}
		for _, v := range c.coded {
			if len(run) >= piece && strings.Contains(v.text, run) || rest && len(run) > 1 && strings.HasSuffix(v.text, run) {
				from, to, shown = 0, len(run), v.shown
				break
			}
			if len(run) < piece {
				continue
			}
			if i := strings.Index(run, v.text[:piece]); i >= 0 && strings.HasPrefix(v.text, run[i:]) {
				from, to, shown = i, len(run), v.shown
				break
			}
			if i := strings.LastIndex(run, v.text[len(v.text)-piece:]); i >= 0 && strings.HasSuffix(v.text, run[:i+piece]) {
				from, to, shown = 0, i+piece, v.shown
				break
			}
		}
		if inside = shown; shown == "" {
			continue
		}
		b.WriteString(text[last : m[0]+from])
		b.WriteString(shown)
		last, until = m[0]+to, m[1]
	}
	return b.String() + text[last:]
}

// held is how much of the end of a text could be the beginning of a value whose rest is still to come.
func (c *cleaner) held(text string) int {
	most := 0
	for _, form := range c.forms {
		n := min(len(form)-1, len(text))
		if len(form) < minAnywhere {
			n = min(len(form), len(text)) // whole, it waits for what comes after the word
		}
		for ; n > most; n-- {
			if strings.HasSuffix(text, form[:n]) {
				most = n
				break
			}
		}
	}
	return most
}

// Stream cleans a text that comes in pieces, as a command prints it. What could be the beginning of a
// value is kept back until it is known, so a value cut in two by the pieces is found as well.
type Stream struct {
	now    func() *cleaner
	out    func([]byte)
	rest   string
	before rune
}

// Write gives on what can be given on. It is not for several goroutines at once.
func (s *Stream) Write(p []byte) (int, error) {
	c := s.now()
	if c == nil && s.rest == "" {
		s.out(p)
		return len(p), nil
	}
	text := s.rest + string(p)
	if c == nil {
		s.give(text, "")
		return len(p), nil
	}
	text = c.cleanAfter(s.before, text, true)
	cut := len(text) - c.held(text)
	s.give(text[:cut], text[cut:])
	return len(p), nil
}

func (s *Stream) give(text, rest string) {
	s.rest = rest
	if text != "" {
		s.before, _ = utf8.DecodeLastRuneInString(text)
		s.out([]byte(text))
	}
}

// Flush gives on what was kept back: nothing more comes.
func (s *Stream) Flush() { s.give(s.now().cleanAfter(s.before, s.rest, false), "") }

// String keeps a value that was printed by mistake, `%v` of a struct in a log, out of sight.
func (k known) String() string { return fmt.Sprintf("a value shown as %s", k.shown) }

// Everywhere cleans every text in a value, whatever it is made of, and leaves the value itself alone.
// It is for what goes to the engine and to the screen: results, events, questions.
func Everywhere[T any](k *Keeper, v T) T {
	c := k.cleaner()
	if c == nil {
		return v
	}
	out := reflect.ValueOf(&v).Elem()
	out.Set(c.deep(out))
	return v
}

func (c *cleaner) deep(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.String:
		out := reflect.New(v.Type()).Elem()
		out.SetString(c.clean(v.String()))
		return out
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return v
		}
		if v.Kind() == reflect.Interface {
			out := reflect.New(v.Type()).Elem()
			out.Set(c.deep(v.Elem()))
			if n, ok := v.Interface().(json.Number); ok && out.Interface() != v.Interface() {
				out.Set(reflect.ValueOf(c.clean(n.String()))) // no number any more
			}
			return out
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(c.deep(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := range v.NumField() {
			// A picture in base64 is no text.
			if f := v.Type().Field(i); f.IsExported() && f.Name != "DataB64" {
				out.Field(i).Set(c.deep(v.Field(i)))
			}
		}
		return out
	case reflect.Slice:
		if v.IsNil() || v.Type().Elem().Kind() == reflect.Uint8 {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(c.deep(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(c.deep(it.Key()), c.deep(it.Value()))
		}
		return out
	}
	return v
}
