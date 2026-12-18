package guard

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// ReadOnlyCommand reports whether a shell command only reads: every program in it is one that cannot
// change a file, run with no option that would make it, and no output is redirected anywhere but
// /dev/null. It answers false whenever it is unsure (a backtick, a `case`, a program it does
// not know), because plan mode runs what this calls read-only without asking and a wrong yes writes
// to the operator's disk.
//
// The server reads files through the shell too (tail, head, cut, wc, grep inside `if` and `for`), so
// the shell's own grammar, command substitution included, is followed far enough to let those
// through.
func ReadOnlyCommand(command string) bool { return readOnly(command, 0) }

const maxNesting = 4

func readOnly(command string, depth int) bool {
	commands, ok := split(command, depth)
	if !ok {
		return false
	}
	for _, c := range commands {
		if !c.ReadOnly {
			return false
		}
	}
	return true
}

// shellWords are the control words that carry no program of their own.
var shellWords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true, "do": true, "done": true,
	"while": true, "until": true, "!": true, "{": true, "}": true,
}

// harmless are builtins and programs that change nothing whatever their arguments.
var harmless = map[string]bool{
	":": true, "true": true, "false": true, "exit": true, "return": true, "break": true, "continue": true,
	"shift": true, "cd": true, "pwd": true, "echo": true, "]]": true,
	"ls": true, "cat": true, "head": true, "tail": true, "wc": true, "grep": true, "egrep": true, "fgrep": true,
	"which": true, "type": true, "whoami": true, "id": true,
	"uname": true, "printenv": true, "stat": true, "du": true, "df": true,
	"realpath": true, "readlink": true, "dirname": true, "basename": true, "diff": true, "cmp": true,
	"comm": true, "cut": true, "tr": true, "nl": true, "column": true, "fold": true, "rev": true, "tac": true,
	"od": true, "hexdump": true, "strings": true, "sha1sum": true, "sha256sum": true,
	"sha512sum": true, "md5sum": true, "cksum": true, "jq": true, "seq": true, "expr": true,
	"paste": true, "join": true, "look": true, "locale": true, "nproc": true, "free": true, "uptime": true,
	"ps": true, "lsof": true, "sleep": true, "shasum": true,
}

// gitReads are the git subcommands that only read the repository.
var gitReads = map[string]bool{
	"status": true, "log": true, "diff": true, "show": true, "blame": true, "rev-parse": true, "ls-files": true,
	"ls-tree": true, "cat-file": true, "grep": true, "describe": true, "shortlog": true, "merge-base": true,
	"name-rev": true, "for-each-ref": true, "count-objects": true, "whatchanged": true, "version": true,
	"help": true, "rev-list": true, "show-ref": true, "check-ignore": true,
}

func programReadOnly(words []token, depth int) bool {
	name := words[0].text
	prog := path.Base(name)
	if prog != name && !systemProgram(name) {
		// ./ls is whatever somebody called ls.
		return false
	}
	args := make([]string, len(words)-1)
	for i, w := range words[1:] {
		args[i] = w.text
		// These programs have an option that writes or runs something. One spelt by an expansion
		// (`$x`, `-{o,u}`) is not there to be read.
		if optionSensitive[prog] && (w.lead || w.loose || strings.HasPrefix(w.text, "{") || strings.HasPrefix(w.text, "-") && (w.live || strings.ContainsAny(w.text, "{*?["))) {
			return false
		}
	}
	has := func(prefixes ...string) bool {
		for _, a := range args {
			for _, p := range prefixes {
				if strings.HasPrefix(a, p) {
					return true
				}
			}
		}
		return false
	}
	// short reports a one-letter option, alone or in a cluster ("-uo out").
	short := func(letter string) bool {
		for _, a := range args {
			if len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.Contains(a[1:], letter) {
				return true
			}
		}
		return false
	}
	operands := func() int {
		n := 0
		for i, a := range args {
			if a == "--" {
				return n + len(args) - i - 1
			}
			if !strings.HasPrefix(a, "-") || a == "-" {
				n++
			}
		}
		return n
	}
	switch prog {
	case "env", "timeout", "nice", "time":
		// They run the rest as a command of its own.
		rest, ok := wrapped(prog, words[1:])
		if !ok {
			return false
		}
		if len(rest) == 0 {
			return prog == "env"
		}
		return programReadOnly(rest, depth)
	case "command":
		if len(args) > 0 && (args[0] == "-v" || args[0] == "-V") {
			return true
		}
		return len(args) > 0 && !strings.HasPrefix(args[0], "-") && programReadOnly(words[1:], depth)
	case "export", "local", "unset", "read", "set", "wait", "printf", "test", "[", "[[":
		return builtinReadOnly(prog, words[1:])
	case "rg":
		return !has("--pre", "--hostname-bin")
	case "tree":
		return !short("o") && !short("R") // -R writes a 00Tree.html into every folder
	case "date":
		for i, a := range args {
			// A bare row of digits is the time to set the clock to.
			if strings.Trim(a, "0123456789.") == "" && (i == 0 || !strings.HasPrefix(args[i-1], "-")) {
				return false
			}
		}
		return !short("s") && !has("--s")
	case "hostname":
		return operands() == 0 && !has("-F", "--file", "-b")
	case "file":
		return !short("C") && !has("--co")
	case "xxd":
		return !short("r") && operands() <= 1
	case "base64":
		return !short("o") && !has("--o") // macOS writes to a file with -o
	case "bash", "sh", "zsh", "dash":
		script, ok := scriptOf(words)
		return ok && readOnly(script, depth+1)
	case "exec":
		// `exec 2>&1` only moves descriptors; with a program it would become that program.
		return len(args) == 0
	case "git":
		return gitReadOnly(args)
	case "sed":
		return !slices.ContainsFunc(words[1:], func(w token) bool { return w.live }) && sedReadOnly(args)
	case "sort":
		// getopt takes any unambiguous beginning of a long option: --o is --output.
		return !short("o") && !has("--o", "--co")
	case "uniq":
		// A second operand is an output file.
		return operands() <= 1
	case "find":
		for _, a := range args {
			switch a {
			case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls":
				return false
			}
		}
		return true
	case "go":
		if len(args) == 0 {
			return false
		}
		// Its options take one dash or two, and `list` can be told to build.
		for _, a := range args[1:] {
			if !strings.HasPrefix(a, "-") {
				continue
			}
			option, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
			switch option {
			case "http", "toolexec", "export", "compiled", "mod", "modfile", "overlay":
				return false
			case "w", "u":
				if args[0] == "env" {
					return false
				}
			}
		}
		switch args[0] {
		case "version", "list", "doc", "env":
			return true
		}
		return false
	}
	return harmless[prog]
}

// wrapped is the command a program runs that runs another; ok is false when an option of it is not
// known here, since one that takes a value would hide where the command begins.
func wrapped(prog string, words []token) (rest []token, ok bool) {
	flags := map[string]string{
		"env":     " - -i -0 --ignore-environment --null ",
		"timeout": " -v -p -f --verbose --foreground --preserve-status ",
		"nice":    "",
		"time":    " -p -v -l --portability --verbose ",
	}[prog]
	values := map[string]string{"env": " -u --unset ", "timeout": " -k -s --kill-after --signal ", "nice": " -n --adjustment ", "time": " -f --format "}[prog]
	for len(words) > 0 {
		w := words[0].text
		name, _, glued := strings.Cut(w, "=")
		switch {
		case prog == "env" && isAssignment(w):
			if steers(w) {
				return nil, false
			}
		case !strings.HasPrefix(w, "-"):
			if prog == "timeout" {
				return words[1:], isDuration(w) && len(words) > 1
			}
			return words, true
		case strings.Contains(flags, " "+w+" "), glued && strings.HasPrefix(w, "--") && strings.Contains(values, " "+name+" "):
		case prog == "nice" && strings.Trim(w, "-0123456789") == "" && w != "-" && w != "--":
		case strings.Contains(values, " "+w+" "):
			if len(words) < 2 {
				return nil, false
			}
			words = words[1:]
		default:
			return nil, false
		}
		words = words[1:]
	}
	return nil, true
}

// builtinReadOnly judges the builtins that set variables or calculate. A variable can say which
// program runs next, and a subscript is calculated wherever bash takes a variable's name: the
// command in `read 'a[$(rm x)]'` runs.
func builtinReadOnly(prog string, words []token) bool {
	switch prog {
	case "export", "local":
		for _, w := range words {
			name, _, assigned := strings.Cut(w.text, "=")
			if strings.HasPrefix(w.text, "-") {
				if w.live {
					return false
				}
				continue
			}
			w.text = strings.TrimSuffix(name, "+")
			w.live = w.lead || w.live && !assigned
			if !settable(w) {
				return false
			}
		}
		return true
	case "read":
		for i := 0; i < len(words); i++ {
			w := words[i]
			if !strings.HasPrefix(w.text, "-") {
				if !settable(w) {
					return false
				}
				continue
			}
			if w.live {
				return false
			}
			if at := strings.IndexAny(w.text, "dinNptu"); at == len(w.text)-1 {
				i++ // its value
				if i < len(words) && words[i].loose {
					return false
				}
			}
		}
		return true
	case "unset":
		return !slices.ContainsFunc(words, func(w token) bool { return !settable(w) && w.text != "-v" && w.text != "-f" })
	case "set":
		// `set -k` makes a variable of every word with an equals sign, wherever it stands.
		return len(words) == 0 || !words[0].lead && !words[0].loose && (!strings.HasPrefix(words[0].text, "-") && !strings.HasPrefix(words[0].text, "+") ||
			len(words) == 1 && strings.Trim(words[0].text[1:], "aefuxCET") == "" || words[0].text == "--" ||
			len(words) == 2 && strings.Trim(words[0].text[1:], "aefuxCETo") == "" && words[1].text == "pipefail")
	case "wait":
		return !slices.ContainsFunc(words, func(w token) bool { return w.lead || w.loose || strings.HasPrefix(w.text, "-") && w.text != "-n" })
	case "printf":
		// -v puts the text into a variable.
		return len(words) == 0 || !words[0].lead && !words[0].loose && (!strings.HasPrefix(words[0].text, "-") || words[0].text == "--")
	case "[[":
		for i, w := range words {
			switch w.text {
			case "-v":
				return false
			case "-eq", "-ne", "-lt", "-le", "-gt", "-ge":
				// Both sides are calculated.
				if i == 0 || i+1 == len(words) || !number(words[i-1]) || !number(words[i+1]) {
					return false
				}
			}
		}
		return true
	}
	// test and [: an expansion can be the operator, or bring one along.
	for i, w := range words {
		if w.text == "-v" || w.loose || w.live && i+1 < len(words) && !testOperator[words[i+1].text] {
			return false
		}
	}
	return true
}

var testOperator = map[string]bool{"]": true, "=": true, "==": true, "!=": true, "-eq": true, "-ne": true, "-lt": true, "-le": true, "-gt": true,
	"-ge": true, "-a": true, "-o": true, "-nt": true, "-ot": true, "-ef": true, ")": true}

func number(w token) bool {
	return !w.live && strings.Trim(strings.TrimPrefix(w.text, "-"), "0123456789") == "" || w.text == "$?" || w.text == "$#"
}

// settable is the name of a variable that steers nothing.
func settable(w token) bool { return !w.live && isAssignment(w.text+"=") && !steers(w.text) }

// optionSensitive are the programs below whose options decide whether they only read.
var optionSensitive = map[string]bool{
	"env": true, "rg": true, "tree": true, "date": true, "hostname": true, "file": true, "xxd": true,
	"base64": true, "git": true, "sed": true, "sort": true, "uniq": true, "find": true, "go": true,
}

// systemProgram reports a program named by its whole path in a folder only the system writes to.
func systemProgram(p string) bool {
	dir := path.Dir(p)
	return dir == "/bin" || dir == "/usr/bin" || dir == "/usr/local/bin"
}

// steers reports an assignment that changes which program a name means or makes a reading program
// run another one: `PATH=. ls`, `GIT_EXTERNAL_DIFF=x git diff`, `LESSOPEN`.
func steers(assignment string) bool {
	name, _, _ := strings.Cut(assignment, "=")
	switch name {
	case "PATH", "IFS", "ENV", "HOME", "PAGER", "EDITOR", "VISUAL", "SHELLOPTS", "PROMPT_COMMAND", "PS4", "ZDOTDIR", "MANPAGER", "BROWSER",
		"RIPGREP_CONFIG_PATH", "GREP_OPTIONS", "FPATH", "CDPATH", "GOFLAGS", "GOENV", "GOROOT", "GOTOOLCHAIN", "GCONV_PATH", "TMPDIR":
		return true
	}
	for _, p := range []string{"LD_", "DYLD_", "GIT_", "BASH_", "LESS", "XDG_", "PERL"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// sedStep is one command of a sed script that prints, deletes or substitutes: an optional address or
// two, then the command. `w`, `e`, the `w` and `e` flags of `s`, and anything this does not
// recognise write files or run programs.
var sedStep = regexp.MustCompile(`^\s*(?:(?:\d+|\$|/(?:[^/\\]|\\.)*/)(?:\s*,\s*(?:[+~]?\d+|\$|/(?:[^/\\]|\\.)*/))?)?\s*!?\s*` +
	`(?:[pPdDqQnNgGhHx=l]?|s/(?:[^/\\]|\\.)*/(?:[^/\\]|\\.)*/[gpiIm0-9]*|s\|(?:[^|\\]|\\.)*\|(?:[^|\\]|\\.)*\|[gpiIm0-9]*|` +
	`s#(?:[^#\\]|\\.)*#(?:[^#\\]|\\.)*#[gpiIm0-9]*)\s*(?:;|\n|$)`)

func sedReadOnly(args []string) bool {
	var scripts []string
	explicit := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-n" || a == "-E" || a == "-r" || a == "-u" || a == "-s" || a == "-z" || a == "-nE" || a == "-En" || a == "-nr" ||
			a == "--quiet" || a == "--silent" || a == "--regexp-extended":
		case a == "-e" && i+1 < len(args):
			i++
			explicit = true
			scripts = append(scripts, args[i])
		case a == "-ne" && i+1 < len(args):
			i++
			explicit = true
			scripts = append(scripts, args[i])
		case strings.HasPrefix(a, "-") && a != "-":
			return false
		case !explicit && len(scripts) == 0:
			scripts = append(scripts, a)
		}
	}
	for _, s := range scripts {
		for s != "" {
			at := sedStep.FindStringIndex(s)
			if at == nil || at[1] == 0 {
				return false
			}
			s = s[at[1]:]
		}
	}
	return len(scripts) > 0
}

// quietConfig are the settings `git -c` may change for one reading command: most others can name a
// program to run (core.pager, core.fsmonitor, diff.external, alias.*).
func quietConfig(setting string) bool {
	s := strings.ToLower(setting)
	return strings.HasPrefix(s, "color.") || strings.HasPrefix(s, "core.quotepath=") || s == "core.pager=cat" || strings.HasPrefix(s, "log.")
}

func gitReadOnly(args []string) bool {
	// Global options before the subcommand.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch {
		case args[0] == "-C" && len(args) > 1:
			args = args[2:]
		case args[0] == "-c" && len(args) > 1 && quietConfig(args[1]):
			args = args[2:]
		case args[0] == "--no-pager" || args[0] == "-P" || args[0] == "--no-optional-locks" || args[0] == "--version":
			args = args[1:]
			if len(args) == 0 {
				return true
			}
		default:
			return false
		}
	}
	if len(args) == 0 {
		return false
	}
	sub, rest := args[0], args[1:]
	for _, a := range rest {
		// --output writes a file; --ext-diff, --textconv and grep's -O run a program.
		for _, p := range []string{"--ou", "--ext", "--textc", "--op", "--filters"} {
			if strings.HasPrefix(a, p) {
				return false
			}
		}
		if sub == "grep" && strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "O") {
			return false
		}
		if sub == "help" && strings.HasPrefix(a, "-") {
			return false // a browser, for one
		}
	}
	if gitReads[sub] {
		return true
	}
	onlyFlags := func(allowed ...string) bool {
		for _, a := range rest {
			ok := false
			for _, f := range allowed {
				if a == f {
					ok = true
				}
			}
			if !ok {
				return false
			}
		}
		return true
	}
	switch sub {
	case "branch":
		return onlyFlags("-a", "-r", "-v", "-vv", "--list", "--show-current", "--all", "--remotes", "--no-color")
	case "remote":
		return onlyFlags("-v", "--verbose")
	case "tag":
		return onlyFlags("-l", "--list")
	case "stash":
		return len(rest) > 0 && (rest[0] == "list" || rest[0] == "show")
	case "worktree":
		return len(rest) > 0 && rest[0] == "list"
	case "config":
		return len(rest) > 0 && (rest[0] == "--get" || rest[0] == "--list" || rest[0] == "-l" || rest[0] == "--get-all")
	case "reflog":
		return len(rest) == 0 || rest[0] == "show"
	}
	return false
}

func isAssignment(w string) bool {
	eq := strings.IndexByte(w, '=')
	if eq <= 0 {
		return false
	}
	for i, r := range w[:eq] {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func isDuration(w string) bool {
	return strings.TrimRight(strings.TrimLeft(w, "0123456789."), "smhd") == "" && w != ""
}

func isOperator(w string) bool {
	switch w {
	case "|", "||", "&&", ";", "&", ">", ">>", "<", "(", ")":
		return true
	}
	return false
}

// splitWords splits a command into words with operators as words of their own; false when the
// command uses a construct the tokenizer does not follow.
func splitWords(command string) ([]string, bool) {
	line, ok := tokenize(command)
	if !ok {
		return nil, false
	}
	out := make([]string, len(line.toks))
	for i, t := range line.toks {
		out[i] = t.text
	}
	return out, true
}
