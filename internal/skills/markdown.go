package skills

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Head is what the front matter of a skill, a command or an agent says that a person has to know
// before it is installed. The engine reads the whole of it later; this is only for the question.
type Head struct {
	Name, Description string
	// Tools are those it may use without asking, Hooks whether it brings commands that run by
	// themselves.
	Tools string
	Hooks bool
}

var headKey = regexp.MustCompile(`^["']?([A-Za-z][A-Za-z_-]*)["']?\s*:(?:\s+(.*)|)$`)

// ReadHead reads the front matter line by line. It is no YAML parser: a value it does not understand
// is shown as it stands, which errs on the side of showing.
func ReadHead(text string) Head {
	var h Head
	lines := strings.Split(text, "\n")
	if strings.TrimRightFunc(lines[0], unicode.IsSpace) != "---" {
		return h
	}
	end := slices.IndexFunc(lines[1:], func(line string) bool { return strings.TrimRightFunc(line, unicode.IsSpace) == "---" })
	if end < 0 {
		return h
	}
	fields, odd, key := map[string]string{}, false, ""
	for _, line := range lines[1 : end+1] {
		line = strings.TrimRightFunc(line, unicode.IsSpace)
		text := strings.TrimSpace(line)
		if m := headKey.FindStringSubmatch(line); m != nil {
			key = strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(m[1]))
			if fields[key] = strings.TrimSpace(m[2]); strings.Trim(fields[key], "|>+-0123456789") == "" {
				fields[key] = "" // the text stands in the lines below
			}
			continue
		}
		if text == "" || text[0] == '#' {
			continue
		}
		// A key spelled in a way that is not read here may be any key.
		odd = odd || key == "" || text == line && !strings.HasPrefix(text, "- ")
		fields[key] = strings.TrimSpace(fields[key] + " " + text)
	}
	h.Name, h.Description, h.Tools = plain(fields["name"]), plain(fields["description"]), tools(fields["allowedtools"])
	_, hooks := fields["hooks"]
	h.Hooks = hooks || odd
	return h
}

// tools writes a list of tools as one line, whichever way it was written.
func tools(s string) string {
	var list []string
	if json.Unmarshal([]byte(s), &list) == nil {
		return strings.Join(list, ", ")
	}
	if rest, ok := strings.CutPrefix(s, "- "); ok {
		return strings.ReplaceAll(rest, " - ", ", ")
	}
	return plain(s)
}

func plain(s string) string {
	if len(s) > 1 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return strings.ReplaceAll(s[1:len(s)-1], `\"`, `"`)
	}
	return s
}
