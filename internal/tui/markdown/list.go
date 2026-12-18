package markdown

import (
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Lists are drawn here for one reason: Glamour brings the second row of a long item back under its
// number, so in a narrow window the numbers drown in the text. Here an item hangs under its own
// beginning. A list that holds more than lines of text (a code block, a second paragraph) is left to
// Glamour, which knows the whole grammar.

type listItem struct {
	depth  int
	marker string
	text   string
}

var listMarker = regexp.MustCompile(`^( *)([-*+]|\d{1,9}[.)])(?: +(.*))?$`)

// takeList reads a list that begins at lines[0] and says how many lines it takes; zero when there is
// none, or one this file does not draw.
func takeList(lines []string) (items []listItem, taken int) {
	first := listMarker.FindStringSubmatch(lines[0])
	if first == nil || first[3] == "" || len(first[1]) > 3 || isRule(strings.TrimSpace(lines[0])) {
		return nil, 0
	}
	var indents []int
	i := 0
	for ; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			next := i + 1
			for next < len(lines) && strings.TrimSpace(lines[next]) == "" {
				next++
			}
			if next < len(lines) && listMarker.MatchString(lines[next]) {
				continue
			}
			if next < len(lines) && strings.HasPrefix(lines[next], "  ") {
				return nil, 0
			}
			break
		}
		trimmed := strings.TrimLeft(line, " ")
		m := listMarker.FindStringSubmatch(line)
		if isRule(trimmed) || (m == nil && strings.HasPrefix(trimmed, "#")) {
			break
		}
		if m == nil {
			if isFence(trimmed) || strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "|") {
				return nil, 0
			}
			last := &items[len(items)-1]
			last.text += " " + strings.TrimSpace(line)
			continue
		}
		if isFence(m[3]) {
			return nil, 0
		}
		indent := len(m[1])
		for len(indents) > 0 && indents[len(indents)-1] > indent {
			indents = indents[:len(indents)-1]
		}
		if len(indents) == 0 || indents[len(indents)-1] < indent {
			indents = append(indents, indent)
		}
		items = append(items, listItem{depth: len(indents) - 1, marker: m[2], text: strings.TrimRight(m[3], " ")})
	}
	return items, i
}

func isRule(trimmed string) bool {
	bare := strings.ReplaceAll(trimmed, " ", "")
	return len(bare) >= 3 && (strings.Trim(bare, "-") == "" || strings.Trim(bare, "*") == "" || strings.Trim(bare, "_") == "")
}

func (r *Renderer) drawList(items []listItem, width int) string {
	t := r.theme
	// Numbers of one list are aligned at their dots.
	widest := map[int]int{}
	for _, item := range items {
		if item.marker[0] >= '0' && item.marker[0] <= '9' {
			widest[item.depth] = max(widest[item.depth], len(item.marker))
		}
	}
	var out []string
	for _, item := range items {
		marker := item.marker
		if strings.ContainsAny(marker, "-*+") {
			marker = "-"
		} else {
			marker = strings.Repeat(" ", widest[item.depth]-len(marker)) + marker
		}
		marker = strings.TrimRight(marker, " ") + " "
		text := item.text
		for mark, box := range map[string]string{"[ ] ": t.Glyphs.Box, "[x] ": t.Glyphs.BoxChecked, "[X] ": t.Glyphs.BoxChecked} {
			if rest, ok := strings.CutPrefix(text, mark); ok {
				marker, text = box+" ", rest
			}
		}
		indent := strings.Repeat(" ", min(2*item.depth, width/2))
		pad := indent + strings.Repeat(" ", ansi.StringWidth(marker))
		sign := t.Fg(t.Palette.Accent)
		if t.Plain {
			sign = t.Style()
		}
		for i, row := range strings.Split(lipgloss.Wrap(r.inline(text, false), max(width-ansi.StringWidth(pad), 8), ""), "\n") {
			if i == 0 {
				out = append(out, indent+sign.Render(marker)+row)
			} else {
				out = append(out, pad+row)
			}
		}
	}
	return strings.Join(out, "\n")
}
