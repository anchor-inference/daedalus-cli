package guard

import (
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
	toks, subs, ok := tokenize(command)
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
		if background {
			// Something left running after the call returns is not a read the call can vouch for.
			c.ReadOnly = false
		}
		if len(c.Words) > 0 || len(c.Assignments) > 0 || len(c.Redirects) > 0 {
			out = append(out, c)
		}
		return true
	}
	for _, t := range toks {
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
	for _, sub := range subs {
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
		if r.Writes() {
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
		return c, true
	case "case", "function", "coproc":
		return c, false
	}
	c.Inner = innerOf(c.Words, depth)
	c.ReadOnly = c.ReadOnly && programReadOnly(c.Words, depth)
	return c, true
}

// innerOf is what a shell given its script as an argument runs; nil when it is not one, or the
// script cannot be followed.
func innerOf(words []string, depth int) []Command {
	switch ProgramName(words[0]) {
	case "bash", "sh", "zsh", "dash":
	default:
		return nil
	}
	for i, a := range words[1:] {
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.HasSuffix(a, "c") && i+2 < len(words) {
			inner, _ := split(words[i+2], depth+1)
			return inner
		}
	}
	return nil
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
}

// heredoc is a here-document announced on a line whose body starts on the next.
type heredoc struct {
	delimiter string
	tabs      bool
	quoted    bool
}

// tokenize splits a POSIX shell command into words and operators, and returns the bodies of its
// command substitutions for the caller to check on their own. It refuses (ok false) backticks,
// process substitution and function definitions: they are rare in what an agent runs, and following
// them properly is more grammar than a guard should trust itself with.
func tokenize(s string) (toks []token, subs []string, ok bool) {
	var word strings.Builder
	inWord := false
	start := 0
	rs := []rune(s)
	n := len(rs)
	var pending []heredoc
	begin := func(i int) {
		if !inWord {
			inWord, start = true, i
		}
	}
	flushWord := func(end int) {
		if inWord {
			toks = append(toks, token{text: word.String(), start: start, end: end})
			word.Reset()
			inWord = false
		}
	}
	emitOp := func(i int, op string) {
		flushWord(i)
		toks = append(toks, token{text: op, op: true})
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
				return nil, nil, false
			}
			word.WriteString(string(rs[i+1 : j]))
			i = j
		case c == '"':
			begin(i)
			j := i + 1
			for ; j < n && rs[j] != '"'; j++ {
				switch {
				case rs[j] == '\\' && j+1 < n:
					j++
					word.WriteRune(rs[j])
				case rs[j] == '`':
					return nil, nil, false
				case rs[j] == '$' && j+1 < n && rs[j+1] == '(':
					end := substitution(rs, j+1)
					if end < 0 {
						return nil, nil, false
					}
					if !(j+2 < n && rs[j+2] == '(') {
						subs = append(subs, string(rs[j+2:end]))
					}
					word.WriteString(string(rs[j : end+1]))
					j = end
				default:
					word.WriteRune(rs[j])
				}
			}
			if j >= n {
				return nil, nil, false
			}
			i = j
		case c == '`':
			return nil, nil, false
		case c == '$' && i+1 < n && rs[i+1] == '(':
			end := substitution(rs, i+1)
			if end < 0 {
				return nil, nil, false
			}
			// $(( )) is arithmetic, data and not a command.
			if !(i+2 < n && rs[i+2] == '(') {
				subs = append(subs, string(rs[i+2:end]))
			}
			begin(i)
			word.WriteString(string(rs[i : end+1]))
			i = end
		case c == '#' && !inWord:
			for i < n && rs[i] != '\n' {
				i++
			}
			i--
		case c == ' ' || c == '\t' || c == '\r':
			flushWord(i)
		case c == '\n':
			emitOp(i, ";")
			for _, h := range pending {
				from, to, next := body(rs, i+1, h)
				if !h.quoted {
					inner, ok := expansions(rs[from:to])
					if !ok {
						return nil, nil, false
					}
					subs = append(subs, inner...)
				}
				i = next - 1
			}
			pending = nil
		case c == ';':
			if i+1 < n && rs[i+1] == ';' {
				return nil, nil, false // case arms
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
				return nil, nil, false // a function definition or an array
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
				return nil, nil, false // process substitution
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
						return nil, nil, false
					}
					pending = append(pending, h)
					toks = append(toks, token{text: "<<", op: true}, token{text: h.delimiter, start: i + 2, end: end})
					i = end - 1
					continue
				case c == '<' && (next == '&' || next == '>'):
					if next == '>' {
						return nil, nil, false // opened for writing too
					}
					op += "&"
					i++
				}
			}
			toks = append(toks, token{text: op, op: true})
		default:
			begin(i)
			word.WriteRune(c)
		}
	}
	flushWord(n)
	return toks, subs, true
}

// substitution reads a balanced ( ... ) starting at the '(' at i and returns the index of its
// closing parenthesis, or -1. The body of a here-document inside is skipped: an apostrophe in a
// commit message is no quote.
func substitution(rs []rune, i int) int {
	depth := 0
	quote := rune(0)
	var pending []heredoc
	n := len(rs)
	for j := i; j < n; j++ {
		c := rs[j]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case quote == '"':
			if c == '\\' {
				j++
			} else if c == '"' {
				quote = 0
			}
		case c == '\\':
			j++
		case c == '\'' || c == '"':
			quote = c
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

// delimiter reads what follows `<<` and returns the index after it.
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
		if c == '\\' {
			h.quoted = true
			continue
		}
		if strings.ContainsRune(" \t\n;|&<>()", c) {
			break
		}
		b.WriteRune(c)
	}
	h.delimiter = b.String()
	return h, i
}

// body finds a here-document's body starting at i: its range, and where the line after the
// delimiter starts.
func body(rs []rune, i int, h heredoc) (from, to, next int) {
	from = i
	for i < len(rs) {
		end := i
		for end < len(rs) && rs[end] != '\n' {
			end++
		}
		line := string(rs[i:end])
		if h.tabs {
			line = strings.TrimLeft(line, "\t")
		}
		if line == h.delimiter {
			return from, i, min(end+1, len(rs))
		}
		i = end + 1
	}
	return from, len(rs), len(rs)
}

// expansions are the commands an unquoted here-document runs while it is read.
func expansions(rs []rune) (subs []string, ok bool) {
	for i := 0; i < len(rs); i++ {
		switch {
		case rs[i] == '\\':
			i++
		case rs[i] == '`':
			return nil, false
		case rs[i] == '$' && i+1 < len(rs) && rs[i+1] == '(':
			end := substitution(rs, i+1)
			if end < 0 {
				return nil, false
			}
			if !(i+2 < len(rs) && rs[i+2] == '(') {
				subs = append(subs, string(rs[i+2:end]))
			}
			i = end
		}
	}
	return subs, true
}
