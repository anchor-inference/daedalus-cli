package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/diff"
)

// toolKind is how a call is drawn. What only looks (reads, searches, commands) folds into one line
// with its neighbours; what changes something or speaks to the person keeps a row of its own.
type toolKind int

const (
	kindOther toolKind = iota
	kindRead
	kindSearch
	kindShell
	kindFetch
	kindWeb
	kindMCP
	kindSkill
	kindEdit
	kindAgent
	kindAsk
	kindLater
	kindPlan
	kindTodo
	kindJob
	// kindRecall reads the memory, kindMemory changes it.
	kindRecall
	kindMemory
	kindBrowser
	// kindCheck runs a command that proves something, kindWait waits for something.
	kindCheck
	kindWait
)

func kindOf(name string) toolKind {
	switch name {
	case "Read", "NotebookRead", "HistoryRead":
		return kindRead
	case "Find", "Glob", "Search", "Grep", "LS", "ToolSearch", "HistorySearch":
		return kindSearch
	case "Exec", "Bash", "Shell":
		return kindShell
	case "WebFetch":
		return kindFetch
	case "WebSearch":
		return kindWeb
	case "Skill":
		return kindSkill
	case "Edit", "MultiEdit", "Write", "ApplyPatch", "NotebookEdit":
		return kindEdit
	case "SubAgent", "Task", "Agent":
		return kindAgent
	case "AskUser", "AskUserQuestion":
		return kindAsk
	case "SideQuestion", "DropSideQuestion":
		return kindLater
	case "ExitPlanMode", "ProposePlan":
		return kindPlan
	case "TodoWrite", "Todo", "TodoUpdate":
		return kindTodo
	case "BashOutput", "JobOutput", "KillJob", "KillShell":
		return kindJob
	case "Recall":
		return kindRecall
	case "Remember", "Forget":
		return kindMemory
	case "BrowserOpen", "BrowserRead", "BrowserAct", "BrowserEval":
		return kindBrowser
	case "Verify":
		return kindCheck
	case "WaitFor", "JobWait":
		return kindWait
	}
	if strings.HasPrefix(name, "mcp__") {
		return kindMCP
	}
	return kindOther
}

// folds reports a kind whose calls collapse into one line with their neighbours.
func (k toolKind) folds() bool {
	switch k {
	case kindRead, kindSearch, kindShell, kindFetch, kindWeb, kindMCP, kindSkill, kindJob, kindRecall, kindWait, kindBrowser:
		return true
	}
	return false
}

// pathArg is the file a call is about, under either of the names tools give it.
func pathArg(input map[string]any) string {
	for _, key := range []string{"path", "file_path", "file", "notebook_path"} {
		if v := stringArg(input, key); v != "" {
			return v
		}
	}
	// Several edits in one call name their files one by one; those of one file are named by it.
	path := ""
	edits, _ := input["edits"].([]any)
	for _, e := range edits {
		edit, _ := e.(map[string]any)
		switch p := pathArg(edit); {
		case p == "" || p == path:
		case path != "":
			return ""
		default:
			path = p
		}
	}
	return path
}

// mcpParts splits an MCP tool's name into its server and the tool.
func mcpParts(name string) (server, tool string) {
	server, tool, _ = strings.Cut(strings.TrimPrefix(name, "mcp__"), "__")
	return server, tool
}

// toolTitle is the call line of a tool: its display name and the one argument that says what it does,
// as in `Bash(npm test)` or `Update(src/app.go)`.
//
// A tool is shown under the name a person reads at a glance and not always under its own. Paths are
// relative to the working folder, because the absolute path of a file in the folder the person is
// sitting in is noise.
func toolTitle(name string, input map[string]any, cwd string) (display, arg string) {
	path := relPath(pathArg(input), cwd)
	switch name {
	case "Exec", "Bash", "Shell":
		return "Bash", oneLine(stringArg(input, "command"))
	case "Read":
		return "Read", path
	case "Write":
		return "Write", path
	case "Edit", "MultiEdit":
		return "Update", path
	case "ApplyPatch":
		return "Update", path
	case "Find", "Glob":
		arg := stringArg(input, "pattern")
		if arg == "" {
			arg = stringArg(input, "query")
		}
		if path != "" && path != "." {
			arg = fmt.Sprintf("pattern: %q, path: %q", arg, path)
		}
		return "Find", arg
	case "Search", "Grep":
		arg := fmt.Sprintf("pattern: %q", stringArg(input, "pattern"))
		if path != "" && path != "." {
			arg += fmt.Sprintf(", path: %q", path)
		}
		return "Search", arg
	case "WebFetch":
		return "Fetch", stringArg(input, "url")
	case "WebSearch":
		return "Web Search", fmt.Sprintf("%q", stringArg(input, "query"))
	case "SubAgent", "Task", "Agent":
		kind := stringArg(input, "subagent_type")
		if kind == "" {
			kind = stringArg(input, "agent")
		}
		if kind == "" {
			kind = "Agent"
		}
		for _, key := range []string{"description", "title", "prompt"} {
			if v := stringArg(input, key); v != "" {
				return kind, oneLine(v)
			}
		}
		return kind, ""
	case "Skill":
		return "Skill", firstArg(input, cwd)
	case "InstallSkill":
		return "Install skill", firstOf(stringArg(input, "source"), "written in this conversation")
	case "Recall":
		var names []string
		list, _ := input["names"].([]any)
		for _, n := range list {
			names = append(names, fmt.Sprint(n))
		}
		return "Recall", oneLine(strings.Join(append(names, stringArg(input, "query")), " "))
	case "BrowserOpen", "BrowserRead", "BrowserAct", "BrowserEval":
		return "Browser", browserTitle(name, input)
	case "AskUser", "AskUserQuestion":
		return "Question", ""
	case "Verify":
		return "Check", oneLine(firstOf(stringArg(input, "claim"), stringArg(input, "criterion"), stringArg(input, "command")))
	case "WaitFor", "JobWait":
		return "Wait for", awaitedThing(input, cwd)
	case "ExitPlanMode", "ProposePlan":
		return "Plan", ""
	case "SideQuestion":
		return "Question for later", oneLine(stringArg(input, "question"))
	case "DropSideQuestion":
		return "Took a question back", oneLine(stringArg(input, "reason"))
	case "HistorySearch":
		return "Search conversations", oneLine(stringArg(input, "query"))
	case "HistoryRead":
		return "Read a conversation", firstArg(input, cwd)
	}
	if kindOf(name) == kindMCP {
		server, tool := mcpParts(name)
		return server + " · " + tool, firstArg(input, cwd)
	}
	return name, firstArg(input, cwd)
}

// doing is what a running call is doing, in a few words: the agent's own description of it with its
// verb in the -ing form, else a phrase made from the arguments.
func doing(name string, input map[string]any, cwd string) string {
	if d := oneLine(stringArg(input, "description")); d != "" && kindOf(name) != kindMemory {
		return gerund(d)
	}
	switch kindOf(name) {
	case kindRead:
		return "Reading " + baseName(pathArg(input))
	case kindSearch:
		for _, key := range []string{"pattern", "query"} {
			if v := stringArg(input, key); v != "" {
				return "Searching for " + oneLine(v)
			}
		}
		return "Searching"
	case kindShell:
		return "Running a command"
	case kindFetch:
		return "Fetching " + stringArg(input, "url")
	case kindWeb:
		return "Searching the web for " + stringArg(input, "query")
	case kindEdit:
		return "Editing " + baseName(pathArg(input))
	case kindSkill:
		return "Reading the skill " + firstArg(input, cwd)
	case kindMCP:
		server, tool := mcpParts(name)
		return "Asking " + server + " for " + strings.ReplaceAll(tool, "_", " ")
	case kindJob:
		return "Looking at a background job"
	case kindWait:
		return "Waiting for " + awaitedThing(input, cwd)
	case kindCheck:
		_, claim := toolTitle(name, input, cwd)
		return "Checking: " + claim
	case kindRecall:
		return "Looking into its memory"
	case kindBrowser:
		return browsing(name, input)
	}
	display, arg := toolTitle(name, input, cwd)
	return strings.TrimSpace(display + " " + arg)
}

// Doing is the same for who lists conversations without drawing them.
func Doing(name string, input map[string]any, cwd string) string {
	return oneLine(doing(name, input, cwd))
}

// gerund puts the first word of an instruction into its -ing form: "List the files" is what was asked
// for, "Listing the files" is what is going on. A word that does not look like an English verb is
// left as it is.
func gerund(text string) string {
	first, rest, spaced := strings.Cut(text, " ")
	word := strings.ToLower(first)
	if len(word) < 2 || strings.HasSuffix(word, "ing") || strings.Trim(word, "abcdefghijklmnopqrstuvwxyz") != "" {
		return text
	}
	vowel := func(c byte) bool { return strings.IndexByte("aeiou", c) >= 0 }
	n := len(word)
	ing := first
	switch {
	case strings.HasSuffix(word, "ie"):
		ing = first[:n-2] + "ying"
	case word[n-1] == 'e' && !strings.HasSuffix(word, "ee") && !strings.HasSuffix(word, "ye") && n > 2:
		ing = first[:n-1] + "ing"
	case n >= 3 && n <= 4 && !vowel(word[n-1]) && vowel(word[n-2]) && !vowel(word[n-3]) && strings.IndexByte("wxy", word[n-1]) < 0 && word != "open":
		// Run, get, stop, grep: one short syllable doubles its last consonant.
		ing = first + first[n-1:] + "ing"
	default:
		ing = first + "ing"
	}
	if spaced {
		return ing + " " + rest
	}
	return ing
}

// tally sums up calls that have ended: "Read 3 files, ran 1 command".
func tally(calls []*toolCall) string {
	var parts []string
	count := func(kind toolKind) int {
		n := 0
		for _, c := range calls {
			if kindOf(c.name) == kind {
				n++
			}
		}
		return n
	}
	add := func(kind toolKind, verb, one, many string) {
		if n := count(kind); n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d %s", verb, n, plural(n, one, many)))
		}
	}
	files := map[string]bool{}
	for _, c := range calls {
		if kindOf(c.name) == kindRead {
			files[pathArg(c.input)] = true
		}
	}
	if n := len(files); n > 0 {
		parts = append(parts, fmt.Sprintf("read %d %s", n, plural(n, "file", "files")))
	}
	add(kindSearch, "searched for", "pattern", "patterns")
	add(kindShell, "ran", "command", "commands")
	add(kindFetch, "fetched", "page", "pages")
	add(kindWeb, "searched the web for", "thing", "things")
	add(kindSkill, "read", "skill", "skills")
	add(kindRecall, "recalled", "thing", "things")
	add(kindJob, "checked", "background job", "background jobs")
	add(kindWait, "waited for", "thing", "things")
	var servers []string
	asked := map[string]int{}
	for _, c := range calls {
		if kindOf(c.name) == kindMCP {
			server, _ := mcpParts(c.name)
			if asked[server] == 0 {
				servers = append(servers, server)
			}
			asked[server]++
		}
	}
	for _, server := range servers {
		often := fmt.Sprintf("%d times", asked[server])
		if asked[server] == 1 {
			often = "once"
		}
		parts = append(parts, "asked "+server+" "+often)
	}
	return capital(strings.Join(parts, ", "))
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// firstArg is the argument worth showing for a tool this file does not know: a path, a command, a
// query or a url if there is one, else the first string argument in name order.
func firstArg(input map[string]any, cwd string) string {
	for _, key := range []string{"path", "file_path", "file", "skill", "command", "query", "url", "name", "title", "id"} {
		if v, ok := input[key].(string); ok && v != "" {
			if strings.Contains(key, "path") || key == "file" {
				return relPath(v, cwd)
			}
			return oneLine(v)
		}
	}
	keys := make([]string, 0, len(input))
	for k := range input {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v, ok := input[k].(string); ok && v != "" {
			return oneLine(v)
		}
	}
	return ""
}

// A path that sits under the folder in slash form is cut textually first. The server writes POSIX
// paths, and filepath on Windows does not call "/work/project/x" absolute, so the call lines kept
// the whole path there and every frame with a tool in it differed on the Windows runner. A native
// Windows path still goes through filepath.Rel.
func relPath(p, cwd string) string {
	if p == "" || cwd == "" {
		return p
	}
	slashCwd := strings.TrimSuffix(filepath.ToSlash(cwd), "/")
	if slashP := filepath.ToSlash(p); strings.HasPrefix(slashP, slashCwd+"/") {
		return slashP[len(slashCwd)+1:]
	}
	if !filepath.IsAbs(p) {
		return p
	}
	if rel, err := filepath.Rel(cwd, p); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return p
}

// oneLine is the first line of text, marked with an ellipsis when there was more.
func oneLine(s string) string {
	if strings.ContainsRune(s, '\x1b') {
		s = ansi.Strip(s)
	}
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i]) + " …"
	}
	return s
}

// toolSummary is the one-line result Claude Code shows instead of the output for tools whose output
// is the file itself, or "" when the output should be shown (collapsed).
func toolSummary(name string, input map[string]any, output string) string {
	lines := countLines(output)
	switch name {
	case "Read":
		if lines == 0 {
			return "Read 0 lines"
		}
		return fmt.Sprintf("Read %d %s", lines, plural(lines, "line", "lines"))
	case "Write":
		n := lines
		if content, ok := input["content"].(string); ok {
			n = countLines(content)
		}
		return fmt.Sprintf("Wrote %d %s to %s", n, plural(n, "line", "lines"), baseName(pathArg(input)))
	case "Find", "Glob":
		n := countLines(strings.TrimSpace(output))
		return fmt.Sprintf("Found %d %s", n, plural(n, "file", "files"))
	case "Search", "Grep":
		n := countLines(strings.TrimSpace(output))
		return fmt.Sprintf("Found %d %s", n, plural(n, "line", "lines"))
	case "WebFetch":
		return fmt.Sprintf("Received %s", formatBytes(len(output)))
	}
	return ""
}

func stringArg(input map[string]any, key string) string {
	if v, ok := input[key].(string); ok {
		return v
	}
	return ""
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

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func formatBytes(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
	}
}

func baseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// changeCount is how many lines a change adds and removes.
func changeCount(c FileChange) (added, removed int) {
	if c.Before == "" {
		return countLines(c.After), 0
	}
	return diff.Count(diff.Lines(c.Before, c.After))
}
