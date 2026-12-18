package foreign

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/ptyd/sidechan/sessions"
)

const (
	// How much of a call that is told as text is told, in characters.
	toldInput  = 400
	toldOutput = 1500
)

func object(raw json.RawMessage) map[string]any {
	var v any
	_ = json.Unmarshal(raw, &v)
	switch v := v.(type) {
	case map[string]any:
		return v
	case nil:
		return map[string]any{}
	default:
		return map[string]any{"input": v}
	}
}

// first is the argument under the first of these names that has one.
func first(input map[string]any, names ...string) any {
	for _, name := range names {
		switch v := input[name].(type) {
		case nil:
		case string:
			if v != "" {
				return v
			}
		default:
			return v
		}
	}
	return nil
}

// text is the argument under the first of these names that is one, an empty one too.
func text(input map[string]any, names ...string) (string, bool) {
	for _, name := range names {
		if s, ok := input[name].(string); ok {
			return s, true
		}
	}
	return "", false
}

func word(input map[string]any, names ...string) string {
	s, _ := first(input, names...).(string)
	return s
}

func isPlan(c *call) bool {
	return c.kind != sessions.ToolMCP && slices.Contains([]string{"todowrite", "todo_write", "update_plan"}, strings.ToLower(c.name))
}

func isAgent(c *call) bool {
	return c.kind != sessions.ToolMCP && slices.Contains([]string{"task", "agent", "spawn_agent", "spawn_subagent"}, strings.ToLower(c.name))
}

// native is the call as one of our own tools, where one does the same with nothing lost. A server's
// tool never is, whatever its name.
func native(c *call, cwd string) (name string, input map[string]any, ok bool) {
	if c.kind == sessions.ToolMCP {
		return "", nil, false
	}
	in := c.input
	path := word(in, "file_path", "filePath", "target_file", "absolute_path", "path", "file")
	switch strings.ToLower(c.name) {
	case "bash", "shell", "shell_command", "local_shell", "exec_command", "run_terminal_command", "run_shell_command":
		command := commandOf(first(in, "command", "cmd", "argv"))
		if strings.TrimSpace(command) == "" {
			return "", nil, false
		}
		if dir := word(in, "workdir", "cwd", "directory", "working_directory"); dir != "" && filepath.Clean(dir) != filepath.Clean(cwd) {
			command = "cd " + quoted(dir) + " && " + command
		}
		return "Bash", picked(in, map[string]any{"command": command}, "description", "run_in_background"), true
	case "read", "read_file", "view_image":
		return "Read", picked(in, map[string]any{"file_path": path}, "offset", "limit", "pages"), path != ""
	case "write", "write_file", "create_file":
		content, is := in["content"].(string)
		return "Write", map[string]any{"file_path": path, "content": content}, is && path != ""
	case "edit", "replace", "search_replace", "multiedit":
		return edit(in, path)
	case "glob", "find":
		pattern := word(in, "pattern")
		return "Glob", picked(in, map[string]any{"pattern": pattern}, "path"), pattern != ""
	case "grep", "search_file_content":
		pattern := word(in, "pattern")
		out := picked(in, map[string]any{"pattern": pattern}, "path", "glob", "output_mode", "-i", "-A", "-B", "-C", "multiline", "head_limit")
		if include := word(in, "include"); include != "" {
			out["glob"] = include
		}
		return "Grep", out, pattern != ""
	case "ls", "list_dir", "list_directory":
		dir, _ := first(in, "path", "target_directory", "dir_path", "directory").(string)
		if dir == "" {
			dir = "."
		}
		return "Bash", map[string]any{"command": "ls -la " + quoted(dir)}, true
	case "webfetch", "web_fetch":
		url := word(in, "url")
		return "WebFetch", picked(in, map[string]any{"url": url}, "prompt"), url != ""
	case "websearch", "web_search":
		query := word(in, "query", "q")
		if action, is := in["action"].(map[string]any); is && query == "" {
			query = word(action, "query")
		}
		return "WebSearch", map[string]any{"query": query}, query != ""
	case "apply_patch":
		patch := word(in, "input", "patch")
		return "ApplyPatch", map[string]any{"input": patch}, strings.Contains(patch, "*** Begin Patch")
	}
	return "", nil, false
}

// edit brings the ways to name a replacement to ours: one in the call itself, or several in a list.
func edit(in map[string]any, path string) (string, map[string]any, bool) {
	change := func(in map[string]any) (map[string]any, bool) {
		was, _ := text(in, "old_string", "oldString", "oldText")
		is, said := text(in, "new_string", "newString", "newText")
		out := map[string]any{"old_string": was, "new_string": is}
		if all, _ := first(in, "replace_all", "replaceAll").(bool); all {
			out["replace_all"] = true
		}
		return out, was != "" && said
	}
	if list, is := in["edits"].([]any); is && len(list) > 0 {
		var edits []any
		for _, e := range list {
			one, _ := e.(map[string]any)
			made, ok := change(one)
			if !ok {
				return "", nil, false
			}
			edits = append(edits, made)
		}
		return "Edit", map[string]any{"file_path": path, "edits": edits}, path != ""
	}
	made, ok := change(in)
	made["file_path"] = path
	return "Edit", made, ok && path != ""
}

// picked adds to out those of names that in has.
func picked(in, out map[string]any, names ...string) map[string]any {
	for _, name := range names {
		if v := first(in, name); v != nil {
			out[name] = v
		}
	}
	return out
}

// commandOf is a command as one line: a list of words joined, the shell around it taken off.
func commandOf(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []any:
		words := make([]string, 0, len(v))
		for _, w := range v {
			s, _ := w.(string)
			words = append(words, s)
		}
		if len(words) == 3 {
			shell := strings.TrimSuffix(strings.ToLower(words[0][strings.LastIndexAny(words[0], `/\`)+1:]), ".exe")
			if slices.Contains([]string{"bash", "sh", "zsh", "pwsh", "powershell"}, shell) && slices.Contains([]string{"-c", "-lc", "-ic", "-command"}, strings.ToLower(words[1])) {
				return words[2]
			}
		}
		for i, w := range words {
			words[i] = quoted(w)
		}
		return strings.Join(words, " ")
	}
	return ""
}

// quoted is a word as a shell reads it back; a plain one stays as it is.
func quoted(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"`$&|;<>()*?[]{}#~\\!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// planText is a to-do list as the last plan is told: what is done, what is being done, what is left.
func planText(in map[string]any) string {
	marks := map[string]string{"completed": "x", "done": "x", "in_progress": ">", "in-progress": ">"}
	lines := []string{"My plan:"}
	items, _ := first(in, "todos", "plan").([]any)
	for _, item := range items {
		one, _ := item.(map[string]any)
		what := word(one, "content", "step", "title")
		if what == "" {
			continue
		}
		mark, known := marks[word(one, "status")]
		if !known {
			mark = " "
		}
		lines = append(lines, fmt.Sprintf("[%s] %s", mark, what))
	}
	if len(lines) == 1 {
		return strings.TrimSpace(lines[0] + " " + word(in, "text", "explanation"))
	}
	return strings.Join(lines, "\n")
}

func compactJSON(in map[string]any) string {
	raw, _ := json.Marshal(in)
	return string(raw)
}

// short is text on one line, its end cut off.
func short(text string, limit int) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) <= limit {
		return string(r)
	}
	return string(r[:limit-1]) + "…"
}

// clip keeps the beginning of text and some of its end, where a command says how it went.
func clip(text string, limit int) string {
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	tail := limit / 4
	return string(r[:limit-tail]) + fmt.Sprintf("\n[… %d characters …]\n", len(r)-limit) + string(r[len(r)-tail:])
}
