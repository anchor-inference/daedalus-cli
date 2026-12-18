package guard

import (
	"path"
	"regexp"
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
	"shift": true, "cd": true, "pwd": true, "echo": true, "printf": true, "test": true, "[": true, "[[": true, "]]": true,
	"set": true, "read": true, "wait": true, "unset": true,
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

func programReadOnly(words []string, depth int) bool {
	prog := path.Base(words[0])
	if prog != words[0] && !systemProgram(words[0]) {
		// ./ls is whatever somebody called ls.
		return false
	}
	args := words[1:]
	if optionSensitive[prog] {
		// These programs have an option that writes or runs something. One spelt by an expansion
		// (`$x`, `-{o,u}`) is not there to be read.
		for _, a := range args {
			if strings.HasPrefix(a, "$") || strings.HasPrefix(a, "{") || strings.HasPrefix(a, "-") && strings.ContainsAny(a, "${*?[") {
				return false
			}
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
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				n++
			}
		}
		return n
	}
	switch prog {
	case "env", "timeout", "nice", "time":
		// They run the rest as a command of its own.
		if prog == "env" && (short("S") || has("--s")) {
			return false // `env -S 'rm x'` hides a whole command in one option
		}
		rest := args
		for len(rest) > 0 && (strings.HasPrefix(rest[0], "-") || isAssignment(rest[0]) || (prog == "timeout" && isDuration(rest[0]))) {
			if isAssignment(rest[0]) && steers(rest[0]) {
				return false
			}
			rest = rest[1:]
		}
		if len(rest) == 0 {
			return prog == "env"
		}
		return programReadOnly(rest, depth)
	case "command":
		if len(args) > 0 && (args[0] == "-v" || args[0] == "-V") {
			return true
		}
		return len(args) > 0 && !strings.HasPrefix(args[0], "-") && programReadOnly(args, depth)
	case "export", "local":
		for _, a := range args {
			if isAssignment(a) && steers(a) {
				return false
			}
		}
		return true
	case "rg":
		return !has("--pre", "--hostname-bin")
	case "tree":
		return !short("o")
	case "date":
		return !short("s") && !has("--s")
	case "hostname":
		return operands() == 0 && !has("-F", "--file", "-b")
	case "file":
		return !short("C") && !has("--compile")
	case "xxd":
		return !short("r") && operands() <= 1
	case "base64":
		return !has("-o", "--output") // macOS writes to a file with -o
	case "bash", "sh", "zsh", "dash":
		for i, a := range args {
			if a == "-c" && i+1 < len(args) {
				return readOnly(args[i+1], depth+1)
			}
		}
		return false
	case "exec":
		// `exec 2>&1` only moves descriptors; with a program it would become that program.
		return len(args) == 0
	case "git":
		return gitReadOnly(args)
	case "sed":
		return sedReadOnly(args)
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
		switch args[0] {
		case "version", "list", "doc":
			return true
		case "env":
			for _, a := range args[1:] {
				if a == "-w" || a == "-u" {
					return false
				}
			}
			return true
		}
		return false
	}
	return harmless[prog]
}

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
	case "PATH", "IFS", "ENV", "HOME", "PAGER", "EDITOR", "VISUAL", "SHELLOPTS", "PROMPT_COMMAND",
		"RIPGREP_CONFIG_PATH", "GREP_OPTIONS", "FPATH", "CDPATH", "GOFLAGS", "GOENV", "TMPDIR":
		return true
	}
	for _, p := range []string{"LD_", "DYLD_", "GIT_", "BASH_", "LESS", "XDG_"} {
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
		if sub == "grep" && strings.HasPrefix(a, "-O") {
			return false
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
	toks, _, ok := tokenize(command)
	if !ok {
		return nil, false
	}
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = t.text
	}
	return out, true
}
