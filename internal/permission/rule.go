// Package permission decides whether the agent may do what it asks: by the person's rules, written
// in Claude Code's syntax, by the mode they chose, and by where a call reaches.
//
// For files the answer is exact. For shell commands it is a reading of the text: a variable, a
// script or a program's own configuration can reach anywhere without saying so. It keeps an honest
// agent inside the folder and asks at the right moments; it is no sandbox, and the documentation must
// not call it one.
package permission

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/glob"
	"github.com/anchor-inference/daedalus-cli/internal/guard"
)

// Kind is what a rule does with the calls it names. Deny wins over ask, ask over allow, whichever
// file they come from.
type Kind string

const (
	KindAllow Kind = "allow"
	KindAsk   Kind = "ask"
	KindDeny  Kind = "deny"
)

// Scopes a rule is kept in.
const (
	ScopeUser    = "user"
	ScopeProject = "project"
	ScopeLocal   = "local"
	ScopeSession = "session"
	ScopeFlag    = "command line"
	ScopeSkill   = "skill"
)

// Rule is one rule, `Bash(npm test *)` or a bare `WebSearch`.
type Rule struct {
	Kind  Kind
	Text  string
	Scope string
	// File is the settings file it was read from, if any.
	File string

	tool string
	spec string
	// base is the folder a path that begins with one slash counts from: the settings file's project.
	base string
	re   *regexp.Regexp
}

// Parse reads a rule. base is the project it belongs to.
func Parse(kind Kind, text, scope, base string) (Rule, bool) {
	text = strings.TrimSpace(text)
	r := Rule{Kind: kind, Text: text, Scope: scope, base: base, tool: text}
	if open := strings.IndexByte(text, '('); open > 0 && strings.HasSuffix(text, ")") {
		r.tool, r.spec = text[:open], strings.TrimSpace(text[open+1:len(text)-1])
	}
	if r.tool == "" || strings.ContainsAny(r.tool, "() \t") {
		return Rule{}, false
	}
	if r.spec == "*" {
		r.spec = ""
	}
	if strings.Contains(r.tool, "*") {
		r.re = wildcard(r.tool)
	}
	return r, true
}

// wildcard is a pattern in which only `*` is special, and stands for anything.
func wildcard(pattern string) *regexp.Regexp {
	parts := strings.Split(pattern, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile(`(?s)\A` + strings.Join(parts, ".*") + `\z`)
}

// class puts the tools that do the same under one name, so that `Edit(src/**)` covers every way to
// change a file and a deny on it cannot be walked around with another tool.
func class(tool string) string {
	switch tool {
	case "Edit", "Write", "MultiEdit", "NotebookEdit", "ApplyPatch":
		return "Edit"
	case "Read", "Grep", "Glob", "LS":
		return "Read"
	case "Agent", "Task", "SubAgent":
		return "Agent"
	case "Bash", "PowerShell", "Shell":
		return "Bash"
	}
	return tool
}

// names reports that the rule is about this tool, whatever its specifier says.
func (r Rule) names(tool string) bool {
	if r.re != nil {
		return r.re.MatchString(tool)
	}
	if class(r.tool) == class(tool) {
		return true
	}
	// `mcp__github` is every tool of that server.
	return strings.HasPrefix(r.tool, "mcp__") && strings.Count(r.tool, "__") == 1 && strings.HasPrefix(tool, r.tool+"__")
}

// matchesPath holds a path rule against an absolute path: `//x` is absolute, `~/x` in the home
// folder, `/x` counts from the project of the settings file, anything else from the working folder.
// It matches as a line of a .gitignore does: a name without a slash at any depth, a folder with all
// it contains.
func (r Rule) matchesPath(path, cwd, home string) bool {
	if r.spec == "" {
		return true
	}
	spec, root := glob.Slash(r.spec), cwd
	switch {
	case strings.HasPrefix(spec, "//"):
		spec, root = spec[1:], "/"
		if runtime.GOOS == "windows" {
			// `//c/Users/x` is how Claude Code writes C:\Users\x.
			if len(spec) > 2 && spec[2] == '/' {
				root, spec = spec[1:2]+`:\`, spec[2:]
			}
		}
	case spec == "~" || strings.HasPrefix(spec, "~/"):
		spec, root = strings.TrimPrefix(spec, "~"), home
	case strings.HasPrefix(spec, "/"):
		if r.base != "" {
			root = r.base
		}
	case strings.HasPrefix(spec, "./"):
		spec = spec[1:]
	case strings.HasPrefix(spec, "../"):
		for strings.HasPrefix(spec, "../") {
			spec, root = spec[3:], filepath.Dir(root)
		}
		spec = "/" + spec
	}
	rel, ok := below(path, root)
	if !ok {
		return false
	}
	if spec == "" || spec == "/" || spec == "/." || spec == "/**" {
		return true
	}
	line, ok := glob.ParseRule(spec)
	if !ok {
		return false
	}
	for folder := false; rel != "." && rel != ""; folder = true {
		if line.Match(rel, folder) {
			return true
		}
		cut := strings.LastIndexByte(rel, '/')
		if cut < 0 {
			break
		}
		rel = rel[:cut]
	}
	return false
}

// below is path relative to root with forward slashes, when it lies in root.
func below(path, root string) (string, bool) {
	if root == "" {
		return "", false
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		// Their file systems do not tell case apart by default, and `.GIT/hooks` is `.git/hooks`.
		if len(path) >= len(root) && strings.EqualFold(path[:len(root)], root) {
			path = root + path[len(root):]
		}
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return glob.Slash(rel), true
}

// matchesText holds a Bash rule against one command: `npm test` is that command and no other,
// `npm run *` and `npm run:*` are it and everything after it, `ls*` is also `lsof`.
func (r Rule) matchesText(text string) bool {
	spec := r.spec
	if spec == "" {
		return true
	}
	if strings.HasSuffix(spec, ":*") {
		spec = spec[:len(spec)-2] + " *"
	}
	if !strings.Contains(spec, "*") {
		return text == spec
	}
	if bare, ok := strings.CutSuffix(spec, " *"); ok && wildcard(bare).MatchString(text) {
		return true
	}
	return wildcard(spec).MatchString(text)
}

// matchesInput holds the remaining forms: `WebFetch(domain:x)`, `Agent(name)`, `Skill(name)`, and
// `Tool(parameter:value)`.
func (r Rule) matchesInput(tool string, input map[string]any) bool {
	if r.spec == "" {
		return true
	}
	text := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := input[k].(string); ok {
				return s
			}
		}
		return ""
	}
	if domain, ok := strings.CutPrefix(r.spec, "domain:"); ok && class(tool) == "WebFetch" {
		return wildcard(strings.ToLower(domain)).MatchString(hostOf(text("url")))
	}
	if name, value, ok := strings.Cut(r.spec, ":"); ok {
		if s, has := input[name].(string); has {
			return wildcard(value).MatchString(s)
		}
	}
	var subject string
	switch class(tool) {
	case "Agent":
		subject = text("subagent_type", "agent", "name", "type")
	case "Skill":
		subject = text("skill", "name", "command")
	case "WebSearch":
		subject = text("query")
	default:
		return false
	}
	spec := strings.TrimSuffix(r.spec, ":*")
	return wildcard(spec).MatchString(subject)
}

// quietVariables change how a program prints or builds, not what it runs: an allow rule sees past
// them. Any other assignment may be what makes a harmless name do something else.
var quietVariables = map[string]bool{
	"NODE_ENV": true, "CI": true, "FORCE_COLOR": true, "NO_COLOR": true, "CLICOLOR": true, "RUST_BACKTRACE": true,
	"RUST_LOG": true, "GOOS": true, "GOARCH": true, "CGO_ENABLED": true, "GO111MODULE": true, "LANG": true, "LC_ALL": true,
	"TZ": true, "DEBUG": true, "PYTHONUNBUFFERED": true, "PYTHONDONTWRITEBYTECODE": true, "TERM": true, "COLUMNS": true,
}

// forms are the texts an allow rule may name a command by: as written, and without the wrappers that
// run the rest as it is. `npx` and `docker exec` are programs of their own and stay.
func forms(c guard.Command) []string {
	for _, a := range c.Assignments {
		name, _, _ := strings.Cut(a, "=")
		if !quietVariables[name] {
			return []string{strings.Join(append(append([]string{}, c.Assignments...), c.Text), " ")}
		}
	}
	out := []string{c.Text}
	words, raw := c.Words, c.Raw
	for len(words) > 1 {
		n := 0
		switch words[0] {
		case "time", "nohup", "command", "builtin", "noglob", "stdbuf", "nice", "timeout":
			n = 1
			for n < len(words) && strings.HasPrefix(words[n], "-") {
				if words[0] == "command" {
					return out // `command -v x` asks about x and does not run it
				}
				if words[0] != "time" && (words[n] == "-n" || words[n] == "-k" || words[n] == "-s") {
					n++
				}
				n++
			}
			if words[0] == "timeout" {
				n++
			}
		}
		if n == 0 || n >= len(words) {
			break
		}
		words, raw = words[n:], raw[n:]
		out = append(out, strings.Join(raw, " "))
	}
	return out
}

// allows reports that an allow rule covers a command.
func (r Rule) allows(c guard.Command) bool {
	return r.spec == "" || slices.ContainsFunc(forms(c), r.matchesText)
}

// secret is a text that looks as if it held one: such a command is not written into a settings file.
var secret = regexp.MustCompile(`(?i)(token|secret|passw|api[_-]?key|bearer|authorization)[^\s]*[=:\s]\s*\S{6,}|\b(sk|ghp|gho|xox[bp]|glpat)[-_][A-Za-z0-9_-]{8,}|AKIA[0-9A-Z]{12,}`)

// wide are programs that run whatever they are given: a rule for one of them with any arguments is a
// rule for everything, so only the exact command is offered.
var wide = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "dash": true, "fish": true, "python": true, "python3": true, "node": true, "deno": true,
	"bun": true, "ruby": true, "perl": true, "php": true, "eval": true, "exec": true, "source": true, ".": true, "env": true,
	"xargs": true, "ssh": true, "npx": true, "bunx": true, "uvx": true, "pipx": true, "sudo": true, "su": true, "doas": true,
	"docker": true, "podman": true, "kubectl": true, "awk": true, "gawk": true, "osascript": true, "powershell": true, "pwsh": true,
	"rm": true, "dd": true, "curl": true, "wget": true, "find": true,
	// sed has a command that runs the line, and the others start what they are given as these do.
	"sed": true, "gsed": true, "mawk": true, "nawk": true, "lua": true, "tclsh": true, "expect": true, "tsx": true, "ts-node": true,
	"parallel": true, "watch": true, "busybox": true, "setsid": true, "ionice": true, "flock": true, "script": true, "strace": true,
}

// runsAnything looks past a version at the end: python3.12 is python3.
func runsAnything(program string) bool {
	name := guard.ProgramName(program)
	return wide[name] || wide[strings.TrimRight(name, "0123456789.-")]
}

// runners take a script's name as their second or third word: `npm run test` is the command, and
// `npm run` would be all of them.
var runners = map[string]int{"npm exec": 3, "pnpm exec": 3, "pnpm dlx": 3, "yarn dlx": 3, "yarn exec": 3, "bundle exec": 3, "npm run": 3, "pnpm run": 3, "yarn run": 3, "uv run": 3, "poetry run": 3, "go run": 3, "cargo run": 2, "git stash": 2}

// suggestion is the rule "don't ask again" would keep for one command, or empty.
func suggestion(c guard.Command) string {
	if len(c.Words) == 0 || secret.MatchString(c.Text) || len(c.Text) > 300 || strings.ContainsAny(c.Text, "\n*") {
		return ""
	}
	for _, a := range c.Assignments {
		if name, _, _ := strings.Cut(a, "="); !quietVariables[name] {
			return ""
		}
	}
	all := forms(c)
	words := strings.Fields(all[len(all)-1])
	if len(words) == 0 || words[0] == "sudo" || words[0] == "su" || words[0] == "doas" || words[0] == "eval" {
		return ""
	}
	exact := "Bash(" + strings.Join(words, " ") + ")"
	if runsAnything(words[0]) {
		return exact
	}
	n := 1
	if len(words) > 1 && plainWord(words[1]) {
		n = 2
		if m := runners[words[0]+" "+words[1]]; m > 0 {
			if n = m; m == 3 && (len(words) < 3 || !plainWord(words[2]) || runsAnything(words[2])) {
				return exact
			}
		}
	}
	return "Bash(" + strings.Join(words[:n], " ") + " *)"
}

// plainWord is a subcommand's name, as opposed to an option, a path or a value.
func plainWord(w string) bool {
	for i, r := range w {
		if !(r >= 'a' && r <= 'z' || i > 0 && (r == '-' || r == ':' || r >= '0' && r <= '9')) {
			return false
		}
	}
	return w != ""
}

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	// With a dot at its end it is the same host.
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}
