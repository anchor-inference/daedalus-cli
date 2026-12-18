package hands

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// args are a call's arguments. A model trained on another program's tools names them as that program
// does; where the meaning is plain the call is done, since a refusal costs a whole request.
type args map[string]any

var aliases = map[string][]string{
	"file_path":         {"path", "file", "filename", "filepath", "filePath", "target_file", "notebook_path", "absolute_path"},
	"path":              {"dir", "directory", "folder", "dir_path", "file_path"},
	"command":           {"cmd", "script"},
	"old_string":        {"old_str", "oldString", "old_text", "old", "search"},
	"new_string":        {"new_str", "newString", "new_text", "new", "replace", "replacement"},
	"replace_all":       {"replaceAll", "all"},
	"content":           {"contents", "text", "file_text", "file_content"},
	"pattern":           {"query", "regex", "regexp", "search", "glob_pattern"},
	"input":             {"patch", "diff"},
	"timeout":           {"timeout_ms", "timeoutMs"},
	"run_in_background": {"background", "is_background"},
	"bash_id":           {"shell_id", "job_id", "task_id", "id"},
	"offset":            {"start_line", "line", "start"},
	"limit":             {"num_lines", "max_lines", "lines", "count"},
	"head_limit":        {"limit", "max_results", "max_count"},
	"glob":              {"include", "file_pattern", "includes"},
	"-i":                {"ignore_case", "case_insensitive"},
	"-A":                {"after", "after_context"},
	"-B":                {"before", "before_context"},
	"-C":                {"context"},
	"edits":             {"changes", "replacements"},
	"plan":              {"text", "content"},
	"claim":             {"criterion", "statement"},
	"log":               {"log_file", "log_path"},
	"timeout_seconds":   {"timeout", "timeout_s"},
}

func (a args) get(name string) (any, bool) {
	if v, ok := a[name]; ok && v != nil {
		return v, true
	}
	for _, other := range aliases[name] {
		if v, ok := a[other]; ok && v != nil {
			return v, true
		}
	}
	return nil, false
}

func (a args) has(name string) bool { _, ok := a.get(name); return ok }

func (a args) str(name string) string {
	v, _ := a.get(name)
	switch v := v.(type) {
	case string:
		return v
	case float64, int, bool, json.Number:
		raw, _ := json.Marshal(v)
		return string(raw)
	case []any:
		// A command as a list of words, the way Codex's shell takes it.
		words := make([]string, 0, len(v))
		for _, w := range v {
			if s, ok := w.(string); ok {
				words = append(words, s)
			}
		}
		if len(words) == 3 && (words[0] == "bash" || words[0] == "sh" || words[0] == "zsh") && strings.HasSuffix(words[1], "c") {
			return words[2]
		}
		for i, w := range words {
			if w == "" || strings.ContainsAny(w, " \t\n'\"`$&|;<>()*?[]{}#~\\!") {
				words[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
			}
		}
		return strings.Join(words, " ")
	}
	return ""
}

func (a args) num(name string, otherwise int) int {
	v, _ := a.get(name)
	switch v := v.(type) {
	case float64:
		if math.Abs(v) < 1<<31 {
			return int(v)
		}
	case int:
		return v
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return otherwise
}

func (a args) yes(name string) bool {
	v, _ := a.get(name)
	switch v := v.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true")
	}
	return false
}
