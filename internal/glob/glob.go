// Package glob matches paths the way .gitignore, Claude Code's permission rules and its Glob tool
// write them, and walks a folder without what its ignore files leave out.
//
// Patterns and paths use forward slashes on every system; Slash turns a native path into that form.
package glob

import (
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Slash is a native path with forward slashes.
func Slash(p string) string { return filepath.ToSlash(p) }

// Compile turns a pattern into an expression over a whole path: `*` and `?` stay inside one path
// element, `**` crosses them, `[a-z]` and `[!a-z]` are classes, `{a,b}` alternatives. It is case-blind
// on Windows, whose file names are.
func Compile(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	if runtime.GOOS == "windows" {
		b.WriteString("(?i)")
	}
	b.WriteString(`(?s)\A`)
	translate(&b, []rune(pattern))
	b.WriteString(`\z`)
	return regexp.Compile(b.String())
}

func translate(b *strings.Builder, rs []rune) {
	braces := 0
	for i := 0; i < len(rs); i++ {
		switch c := rs[i]; c {
		case '*':
			if i+1 < len(rs) && rs[i+1] == '*' {
				i++
				if i+1 < len(rs) && rs[i+1] == '/' && (i < 2 || rs[i-2] == '/') {
					// `**/x` matches x itself too: no folder is any number of folders.
					i++
					b.WriteString(`(?:.*/)?`)
				} else {
					b.WriteString(`.*`)
				}
				continue
			}
			b.WriteString(`[^/]*`)
		case '?':
			b.WriteString(`[^/]`)
		case '[':
			end := i + 1
			if end < len(rs) && (rs[end] == '!' || rs[end] == '^') {
				end++
			}
			if end < len(rs) && rs[end] == ']' {
				end++
			}
			for end < len(rs) && rs[end] != ']' {
				end++
			}
			if end >= len(rs) {
				b.WriteString(`\[`)
				continue
			}
			class := strings.NewReplacer(`\`, `\\`, `[`, `\[`).Replace(string(rs[i+1 : end]))
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + class + "]")
			i = end
		case '{':
			if !closes(rs[i:]) {
				b.WriteString(`\{`)
				continue
			}
			braces++
			b.WriteString(`(?:`)
		case '}':
			if braces == 0 {
				b.WriteString(`\}`)
				continue
			}
			braces--
			b.WriteString(`)`)
		case ',':
			if braces > 0 {
				b.WriteString(`|`)
			} else {
				b.WriteString(`,`)
			}
		case '\\':
			if i+1 < len(rs) {
				i++
				b.WriteString(regexp.QuoteMeta(string(rs[i])))
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
}

func closes(rs []rune) bool {
	depth := 0
	for _, c := range rs {
		switch c {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return true
			}
		}
	}
	return false
}
