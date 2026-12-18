package guard

import (
	"regexp"
	"slices"
	"strings"
)

// Command is one simple command of a shell line: what stands between the `&&`, `;`, `|` and the
// shell's control words.
type Command struct {
	// Words are the program and its arguments with their quotes taken off. Empty for a bare
	// assignment or redirection.
	Words []string
	// Raw are the same words as they were written.
	Raw []string
	// Text is Raw with one space between words: what a permission rule is compared with. The
	// assignments before the program and the redirections are left out.
	Text        string
	Assignments []string
	Redirects   []Redirect
	// Data marks words that are no command: the list a `for` goes through.
	Data     bool
	ReadOnly bool
	// Inner is what `sh -c '…'` runs.
	Inner []Command
}

// Redirect is a redirection and its target ("2>&1" is {">&", "1"}).
type Redirect struct{ Op, Target string }

// Writes reports a redirection that changes a file.
func (r Redirect) Writes() bool {
	switch r.Op {
	case ">", ">>", ">|", "&>", "&>>":
		return r.Target != "/dev/null"
	case ">&":
		return r.Target != "-" && strings.Trim(r.Target, "0123456789") != ""
	}
	return false
}

// Split takes a shell line apart into every command it runs, those inside `$( )`, loops and
// conditions included. ok is false for what it does not follow: backticks, process substitution,
// `case`, functions, an unfinished quote.
//
// It reads the text, it does not run it: a variable, an alias or a script can stand for anything, so
// this is what the rules can be held against and not a boundary.
func Split(command string) (commands []Command, ok bool) { return split(command, 0) }

func split(command string, depth int) ([]Command, bool) {
	if depth > maxNesting {
		return nil, false
	}
	line, ok := tokenize(command)
	if !ok {
		return nil, false
	}
	src := []rune(command)
	var out []Command
	var simple []token
	flush := func(background bool) bool {
		c, ok := simpleCommand(src, simple, depth)
		simple = simple[:0]
		if !ok {
			return false
		}
		if background || line.opaque {
			// Something left running after the call returns is not a read the call can vouch for.
			c.ReadOnly = false
		}
		if len(c.Words) > 0 || len(c.Assignments) > 0 || len(c.Redirects) > 0 {
			out = append(out, c)
		}
		return true
	}
	for _, t := range line.toks {
		if t.op {
			switch t.text {
			case "|", "||", "&&", ";", "(", ")", "&":
				if !flush(t.text == "&") {
					return nil, false
				}
				continue
			}
		}
		simple = append(simple, t)
	}
	if !flush(false) {
		return nil, false
	}
	for _, sub := range line.subs {
		inner, ok := split(sub, depth+1)
		if !ok {
			return nil, false
		}
		out = append(out, inner...)
	}
	return out, true
}

func simpleCommand(src []rune, toks []token, depth int) (Command, bool) {
	c := Command{ReadOnly: true}
	var words []token
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if !t.op {
			words = append(words, t)
			continue
		}
		if i+1 >= len(toks) || toks[i+1].op {
			return c, false
		}
		i++
		r := Redirect{Op: t.text, Target: toks[i].text}
		c.Redirects = append(c.Redirects, r)
		// Bash opens /dev/tcp/host/port as a connection, whichever way the arrow points.
		if r.Writes() || strings.HasPrefix(r.Target, "/dev/tcp/") || strings.HasPrefix(r.Target, "/dev/udp/") {
			c.ReadOnly = false
		}
	}
	// Control words and assignments come first and carry no program.
	for len(words) > 0 {
		if w := words[0].text; isAssignment(w) {
			c.Assignments = append(c.Assignments, w)
			if steers(w) {
				c.ReadOnly = false
			}
		} else if !shellWords[w] {
			break
		}
		words = words[1:]
	}
	for _, w := range words {
		c.Words = append(c.Words, w.text)
		c.Raw = append(c.Raw, string(src[w.start:w.end]))
	}
	c.Text = strings.Join(c.Raw, " ")
	if len(words) == 0 {
		return c, true
	}
	switch c.Words[0] {
	case "for", "select":
		// `for name in words`: the words are data, and the body follows the next separator.
		c.Data = true
		c.ReadOnly = c.ReadOnly && len(words) > 1 && settable(words[1])
		return c, true
	case "case", "function", "coproc":
		return c, false
	}
	if script, ok := scriptOf(words); ok {
		c.Inner, _ = split(script, depth+1)
	}
	c.ReadOnly = c.ReadOnly && programReadOnly(words, depth)
	return c, true
}

// scriptOf is the script of `sh -c '…'`, when its text is all the shell is given to run: a script
// made of variables is not there to be read, and `sh ./x -c '…'` runs ./x.
func scriptOf(words []token) (string, bool) {
	switch ProgramName(words[0].text) {
	case "bash", "sh", "zsh", "dash":
	default:
		return "", false
	}
	given := false
	for i := 1; i < len(words); i++ {
		w := words[i]
		if w.live || w.glob || strings.HasPrefix(w.text, "+") {
			return "", false
		}
		if !strings.HasPrefix(w.text, "-") {
			return w.text, given
		}
		letters := w.text[1:]
		if letters == "" || strings.Trim(letters, "ceuxvflon") != "" || strings.Count(letters, "o") > 1 {
			return "", false
		}
		given = given || strings.Contains(letters, "c")
		if strings.Contains(letters, "o") {
			i++ // -o pipefail
			if i == len(words) || words[i].text != "pipefail" && words[i].text != "errexit" && words[i].text != "nounset" {
				return "", false
			}
		}
	}
	return "", false
}

// ProgramName is what a program is called whatever path it was named by.
func ProgramName(p string) string {
	p = p[strings.LastIndexAny(p, `/\`)+1:]
	return strings.TrimSuffix(strings.ToLower(p), ".exe")
}

type token struct {
	text string
	op   bool
	// start and end are where a word stands in the source, quotes included.
	start, end int
	// live is a word with something in it the shell replaces when it runs, lead one that begins with
	// it and may so turn into an option, loose one the shell may take apart into several words, glob
	// one that may become the names of files.
	live, lead, loose, glob bool
}

// line is a command taken apart.
type line struct {
	toks []token
	// subs are the bodies of the command substitutions, for the caller to check on their own.
	subs []string
	// opaque is arithmetic with names in it and the like: the shell evaluates what a variable holds,
	// and `a[$(rm x)]` in one is a command nobody can see in the text.
	opaque bool
}

// heredoc is a here-document announced on a line whose body starts on the next.
type heredoc struct {
	delimiter string
	tabs      bool
	quoted    bool
}

// tokenize splits a POSIX shell command into words and operators. It refuses (ok false) backticks,
// process substitution, function definitions and quotes inside `${ }`: they are rare in what an agent
// runs, and following them properly is more grammar than a guard should trust itself with.
func tokenize(s string) (out line, ok bool) {
	var word strings.Builder
	var t token
	inWord := false
	rs := []rune(s)
	n := len(rs)
	var pending []heredoc
	begin := func(i int) {
		if !inWord {
			inWord, t = true, token{start: i}
		}
	}
	flushWord := func(end int) {
		if inWord {
			t.text, t.end = word.String(), end
			out.toks = append(out.toks, t)
			word.Reset()
			inWord = false
		}
	}
	emitOp := func(i int, op string) {
		flushWord(i)
		out.toks = append(out.toks, token{text: op, op: true})
	}
	// expand takes what begins with the `$` at i into the word.
	expand := func(i int, quoted bool) (end int, ok bool) {
		end, live, ok := out.dollar(rs, i)
		if !ok || len(pending) > 0 && slices.Contains(rs[i:end+1], '\n') {
			return 0, false // the here-document's body may begin inside
		}
		if live {
			t.lead = t.lead || word.Len() == 0
			t.live, t.loose = true, t.loose || !quoted
		}
		word.WriteString(string(rs[i : end+1]))
		return end, true
	}
	for i := 0; i < n; i++ {
		c := rs[i]
		switch {
		case c == '\\':
			if i+1 < n {
				if rs[i+1] != '\n' {
					begin(i)
					word.WriteRune(rs[i+1])
				}
				i++
			}
		case c == '\'':
			begin(i)
			j := i + 1
			for j < n && rs[j] != '\'' {
				j++
			}
			if j >= n {
				return out, false
			}
			word.WriteString(string(rs[i+1 : j]))
			i = j
		case c == '$' && i+1 < n && rs[i+1] == '\'':
			begin(i)
			text, end, ok := ansiQuoted(rs, i+2)
			if !ok {
				return out, false
			}
			word.WriteString(text)
			i = end
		case c == '$' && i+1 < n && rs[i+1] == '"':
			begin(i) // a text to be translated: the quotes that follow are ordinary ones
		case c == '"':
			begin(i)
			j := i + 1
			for ; j < n && rs[j] != '"'; j++ {
				switch {
				case rs[j] == '\\' && j+1 < n:
					j++
					if !strings.ContainsRune("$`\"\\\n", rs[j]) {
						word.WriteRune('\\')
					}
					if rs[j] != '\n' {
						word.WriteRune(rs[j])
					}
				case rs[j] == '`':
					return out, false
				case rs[j] == '$':
					if j, ok = expand(j, true); !ok {
						return out, false
					}
				default:
					word.WriteRune(rs[j])
				}
			}
			if j >= n {
				return out, false
			}
			i = j
		case c == '`':
			return out, false
		case c == '$':
			begin(i)
			if i, ok = expand(i, false); !ok {
				return out, false
			}
		case c == '#' && !inWord:
			for i < n && rs[i] != '\n' {
				i++
			}
			i--
		case c == ' ' || c == '\t':
			flushWord(i)
		case c == '\n':
			emitOp(i, ";")
			for _, h := range pending {
				from, to, next := body(rs, i+1, h)
				if !h.quoted && !out.within(rs[from:to]) {
					return out, false
				}
				i = next - 1
			}
			pending = nil
		case c == ';':
			if i+1 < n && rs[i+1] == ';' {
				return out, false // case arms
			}
			emitOp(i, ";")
		case c == '|':
			if i+1 < n && rs[i+1] == '|' {
				emitOp(i, "||")
				i++
			} else if i+1 < n && rs[i+1] == '&' {
				emitOp(i, "|")
				i++
			} else {
				emitOp(i, "|")
			}
		case c == '&':
			switch {
			case i+1 < n && rs[i+1] == '&':
				emitOp(i, "&&")
				i++
			case i+2 < n && rs[i+1] == '>' && rs[i+2] == '>':
				emitOp(i, "&>>")
				i += 2
			case i+1 < n && rs[i+1] == '>':
				emitOp(i, "&>")
				i++
			default:
				emitOp(i, "&")
			}
		case c == '(' || c == ')':
			if c == '(' && inWord {
				return out, false // a function definition or an array
			}
			if c == '(' && i+1 < n && rs[i+1] == '(' {
				out.opaque = true // `(( ))` is arithmetic
			}
			emitOp(i, string(c))
		case c == '>' || c == '<':
			// A word of digits right before is the descriptor the redirection applies to.
			if inWord && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset()
				inWord = false
			} else {
				flushWord(i)
			}
			if i+1 < n && rs[i+1] == '(' {
				return out, false // process substitution
			}
			op := string(c)
			if i+1 < n {
				next := rs[i+1]
				switch {
				case c == '>' && (next == '>' || next == '|' || next == '&'):
					op += string(next)
					i++
				case c == '<' && next == '<' && i+2 < n && rs[i+2] == '<':
					op = "<<<"
					i += 2
				case c == '<' && next == '<':
					h, end := delimiter(rs, i+2)
					if h.delimiter == "" {
						return out, false
					}
					pending = append(pending, h)
					out.toks = append(out.toks, token{text: "<<", op: true}, token{text: h.delimiter, start: i + 2, end: end})
					i = end - 1
					continue
				case c == '<' && (next == '&' || next == '>'):
					if next == '>' {
						return out, false // opened for writing too
					}
					op += "&"
					i++
				}
			}
			out.toks = append(out.toks, token{text: op, op: true})
		default:
			begin(i)
			t.glob = t.glob || strings.ContainsRune("*?[{", c)
			word.WriteRune(c)
		}
	}
	flushWord(n)
	return out, true
}

// dollar follows the expansion that begins at i to its last character. live is false for a `$` that
// stands for itself, or for a number.
func (l *line) dollar(rs []rune, i int) (end int, live, ok bool) {
	if i+1 >= len(rs) {
		return i, false, true
	}
	switch c := rs[i+1]; {
	case c == '(':
		end := closing(rs, i+1)
		if end < 0 {
			return 0, false, false
		}
		if i+2 >= len(rs) || rs[i+2] != '(' || closing(rs, i+2) != end-1 {
			l.subs = append(l.subs, string(rs[i+2:end]))
			return end, true, true
		}
		sum := rs[i+3 : end-1]
		if strings.Trim(string(sum), "0123456789 \t\n+-*/%()<>=!&|^~?:,") == "" {
			return end, false, true
		}
		l.opaque = true
		return end, true, l.within(sum)
	case c == '{':
		end := closingBrace(rs, i+1)
		if end < 0 || !l.within(rs[i+2:end]) {
			return 0, false, false
		}
		l.opaque = l.opaque || !plainParameter.MatchString(string(rs[i+2:end]))
		return end, true, true
	case c == '[':
		return 0, false, false // arithmetic as it was written long ago
	case nameRune(c):
		end = i + 1
		for end+1 < len(rs) && c > '9' && nameRune(rs[end+1]) {
			end++
		}
		return end, true, true
	case c == '@' || c == '*' || c == '-':
		return i + 1, true, true
	case c == '?' || c == '#' || c == '$' || c == '!':
		return i + 1, false, true
	}
	return i, false, true
}

// plainParameter is what stands between the braces of a `${ }` that only looks a value up: no
// assignment, no name taken from another, no subscript or offset to be calculated, no `@P`.
var plainParameter = regexp.MustCompile(`(?s)^#?(?:\w+|[@*?$!-])(?:\[(?:[@*]|\d+)\])?(?:$|:?[-+?]|[%#/^,]|: *-?\d+(?:: *-?\d+)?$)`)

func nameRune(r rune) bool {
	return r == '_' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z'
}

// within follows the expansions in a text the shell reads as it reads one in double quotes.
func (l *line) within(rs []rune) bool {
	for i := 0; i < len(rs); i++ {
		switch rs[i] {
		case '\\':
			i++
		case '`':
			return false
		case '$':
			end, _, ok := l.dollar(rs, i)
			if !ok {
				return false
			}
			i = end
		}
	}
	return true
}

// ansiQuoted reads a `$'…'` from after its quote to the closing one.
func ansiQuoted(rs []rune, i int) (text string, end int, ok bool) {
	var b strings.Builder
	for ; i < len(rs); i++ {
		switch {
		case rs[i] == '\'':
			return b.String(), i, true
		case rs[i] != '\\':
			b.WriteRune(rs[i])
		case i+1 < len(rs):
			i++
			at := strings.IndexRune(`nt\'"?`, rs[i])
			if at < 0 {
				return "", 0, false // a character by its number: whoever spells so hides something
			}
			b.WriteByte("\n\t\\'\"?"[at])
		}
	}
	return "", 0, false
}

// closing returns the index of the parenthesis that closes the one at i, or -1. What stands in
// quotes, in comments and in here-documents closes nothing: an apostrophe in a commit message is no
// quote.
func closing(rs []rune, i int) int {
	depth := 0
	var pending []heredoc
	n := len(rs)
	for j := i; j >= 0 && j < n; j++ {
		c := rs[j]
		switch {
		case c == '\\':
			j++
		case c == '`':
			return -1
		case c == '\'':
			for j++; j < n && rs[j] != '\''; j++ {
			}
		case c == '$' && j+1 < n && rs[j+1] == '\'':
			_, end, ok := ansiQuoted(rs, j+2)
			if !ok {
				return -1
			}
			j = end
		case c == '"':
			for j++; j < n && rs[j] != '"'; j++ {
				if rs[j] == '\\' {
					j++
				} else if j = nested(rs, j); j < 0 {
					return -1
				}
			}
		case c == '$':
			if j = nested(rs, j); j < 0 {
				return -1
			}
		case c == '#' && strings.ContainsRune(" \t\n;&|()<>", rs[j-1]):
			for j+1 < n && rs[j+1] != '\n' {
				j++
			}
		case c == '<' && j+2 < n && rs[j+1] == '<' && rs[j+2] != '<' && rs[j-1] != '<':
			h, end := delimiter(rs, j+2)
			if h.delimiter != "" {
				pending = append(pending, h)
				j = end - 1
			}
		case c == '\n' && len(pending) > 0:
			for _, h := range pending {
				_, _, next := body(rs, j+1, h)
				j = next - 1
			}
			pending = nil
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// nested is the end of the `$( )` or `${ }` that begins at i, i itself when none does, or -1.
func nested(rs []rune, i int) int {
	switch {
	case rs[i] == '`':
		return -1
	case rs[i] != '$' || i+1 >= len(rs):
		return i
	case rs[i+1] == '(':
		return closing(rs, i+1)
	case rs[i+1] == '{':
		return closingBrace(rs, i+1)
	}
	return i
}

// closingBrace returns the index of the brace that closes the `${` at i, or -1, also for one with
// quotes in it: what those mean there depends on the quotes around.
func closingBrace(rs []rune, i int) int {
	for j := i + 1; j < len(rs); j++ {
		switch rs[j] {
		case '}':
			return j
		case '\'', '"', '\\', '`':
			return -1
		case '$':
			if j = nested(rs, j); j < 0 {
				return -1
			}
		}
	}
	return -1
}

// delimiter reads what follows `<<` and returns the index after it; it is empty when it is not plain
// text.
func delimiter(rs []rune, i int) (heredoc, int) {
	var h heredoc
	if i < len(rs) && rs[i] == '-' {
		h.tabs = true
		i++
	}
	for i < len(rs) && (rs[i] == ' ' || rs[i] == '\t') {
		i++
	}
	var b strings.Builder
	for ; i < len(rs); i++ {
		c := rs[i]
		if c == '\'' || c == '"' {
			h.quoted = true
			for i++; i < len(rs) && rs[i] != c; i++ {
				b.WriteRune(rs[i])
			}
			continue
		}
		if c == '\\' && i+1 < len(rs) {
			h.quoted = true
			i++
			b.WriteRune(rs[i])
			continue
		}
		if strings.ContainsRune(" \t\n;|&<>()", c) {
			break
		}
		b.WriteRune(c)
	}
	if h.delimiter = b.String(); strings.ContainsAny(h.delimiter, "$`\\\n") {
		h.delimiter = ""
	}
	return h, i
}

// body finds a here-document's body starting at i: its range, and where the line after the
// delimiter starts.
func body(rs []rune, i int, h heredoc) (from, to, next int) {
	from = i
	for i < len(rs) {
		end := i
		var text []rune
		for ; end < len(rs) && rs[end] != '\n'; end++ {
			if rs[end] == '\\' && !h.quoted && end+1 < len(rs) {
				// Two lines a backslash joins are one, also where they make up the delimiter.
				if end++; rs[end] != '\n' {
					text = append(text, '\\', rs[end])
				}
				continue
			}
			text = append(text, rs[end])
		}
		got := string(text)
		if h.tabs {
			got = strings.TrimLeft(got, "\t")
		}
		if got == h.delimiter {
			return from, i, min(end+1, len(rs))
		}
		i = end + 1
	}
	return from, len(rs), len(rs)
}
