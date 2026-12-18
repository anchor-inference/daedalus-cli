package permission

import (
	"regexp"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/guard"
)

// A rule that allows is held against a command as it was written, and one that forbids or asks
// against all it may be: a quote inside a word, `env` before it or `eval` around it run the same
// command, and a rule that they walk around protects from nobody. What the line only assembles while
// it runs (`g=git; $g push`) stays out of sight.

// wrappers run the words after their own options as a command.
var wrappers = map[string]bool{
	"time": true, "nohup": true, "command": true, "builtin": true, "noglob": true, "stdbuf": true, "nice": true, "timeout": true,
	"env": true, "sudo": true, "doas": true, "xargs": true, "exec": true, "setsid": true, "ionice": true, "chrt": true, "busybox": true,
	"strace": true, "ltrace": true, "unbuffer": true, "caffeinate": true, "chronic": true, "watch": true, "npx": true, "bunx": true,
}

// scripted are programs that take a whole command line in one argument.
var scripted = map[string]bool{"eval": true, "env": true, "su": true, "watch": true, "bash": true, "sh": true, "zsh": true, "dash": true}

var amount = regexp.MustCompile(`^[0-9.]+[smhd]?$|^[A-Za-z_][A-Za-z0-9_]*=`)

// spellings are the texts of every command that words run, themselves included.
func spellings(words []string, depth int) []string {
	var out []string
	for _, words := range run(words, depth) {
		name := guard.ProgramName(words[0])
		line := func(words []string) string { return strings.Join(append([]string{name}, words...), " ") }
		out = append(out, strings.Join(words, " "), line(words[1:]))
		if rest := words[1:]; name == "git" {
			// The options before the subcommand change where it runs and not what it is.
			for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
				if slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env"}, rest[0]) && len(rest) > 1 {
					rest = rest[1:]
				}
				rest = rest[1:]
			}
			out = append(out, line(rest))
		}
	}
	return out
}

// run are the commands that words run: themselves, and what they start.
func run(words []string, depth int) [][]string {
	if len(words) == 0 || depth > 4 {
		return nil
	}
	name := guard.ProgramName(words[0])
	out := [][]string{words}
	rest := words[1:]
	switch {
	case name == "find":
		for i, w := range rest {
			if slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, w) {
				out = append(out, run(rest[i+1:], depth+1)...)
			}
		}
	case name == "command" && len(rest) > 0 && strings.HasPrefix(strings.ToLower(rest[0]), "-v"):
		return out // it asks about a program and does not run it
	case wrappers[name]:
		for i, w := range rest {
			if strings.HasPrefix(w, "-") || amount.MatchString(w) {
				continue
			}
			out = append(out, run(rest[i:], depth+1)...)
			if i == 0 || !strings.HasPrefix(rest[i-1], "-") {
				break // else it may be the value of the option before it
			}
		}
	}
	if scripted[name] {
		for _, w := range append(slices.Clone(rest), strings.Join(rest, " ")) {
			if strings.Contains(w, " ") {
				for _, c := range pieces(w, false) {
					out = append(out, run(c, depth+1)...)
				}
			}
		}
	}
	return out
}

var (
	between       = regexp.MustCompile("[;|&\n(){}`]+")
	betweenQuoted = regexp.MustCompile("[;|&\n(){}`'\"]+")
)

// pieces are the commands of a line that could not be taken apart, cut wherever one may begin. With
// quoted, also inside quotes: for a text that another shell reads.
func pieces(line string, quoted bool) [][]string {
	var out [][]string
	if commands, ok := guard.Split(line); ok && !quoted {
		var all func([]guard.Command)
		all = func(commands []guard.Command) {
			for _, c := range commands {
				if !c.Data {
					out = append(out, c.Words)
				}
				all(c.Inner)
			}
		}
		all(commands)
		return out
	}
	cut := between
	if quoted {
		cut = betweenQuoted
	}
	for _, piece := range cut.Split(line, -1) {
		words := strings.Fields(strings.NewReplacer(`'`, "", `"`, "", `\`, "").Replace(piece))
		// The first may be a `then` or an assignment.
		for i := 0; i < 2 && i < len(words); i++ {
			out = append(out, words[i:])
		}
	}
	return out
}

// spelled reports that a line runs a command the rule names, under any spelling.
func (r Rule) spelled(line string, parsed bool, commands []guard.Command) bool {
	any := func(words []string) bool { return slices.ContainsFunc(spellings(words, 0), r.matchesText) }
	for _, c := range commands {
		if c.Data || len(c.Words) == 0 {
			continue
		}
		if r.matchesText(c.Text) || any(c.Words) || r.spelled("", true, c.Inner) {
			return true
		}
		if line != "" && feeds(c) && slices.ContainsFunc(pieces(line, true), any) {
			return true
		}
	}
	return !parsed && slices.ContainsFunc(pieces(line, false), any)
}

// feeds reports a shell that reads its commands from what is put into it.
func feeds(c guard.Command) bool {
	switch guard.ProgramName(c.Words[0]) {
	case "bash", "sh", "zsh", "dash":
		return len(c.Words) == 1 || slices.ContainsFunc(c.Redirects, func(r guard.Redirect) bool { return strings.HasPrefix(r.Op, "<") })
	}
	return false
}
