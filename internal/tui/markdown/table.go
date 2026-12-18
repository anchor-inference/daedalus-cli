package markdown

import (
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Tables are drawn here and not by Glamour, which stretches every table over the whole width and cuts
// what does not fit. A table here is as wide as its content, wraps inside its cells when the window is
// narrower, and turns into a list of records when the columns would be too thin to read.

type align int

const (
	alignLeft align = iota
	alignCenter
	alignRight
)

type table struct {
	head  []string
	align []align
	rows  [][]string
}

// part is a piece of a document: a table, a list, or the Markdown between two.
type part struct {
	text  string
	table *table
	list  []listItem
}

var delimiterCell = regexp.MustCompile(`^\s*:?-+:?\s*$`)

// split cuts a document at its tables and lists, leaving code fences alone.
func split(text string) []part {
	lines := strings.Split(text, "\n")
	var parts []part
	var plain []string
	flush := func() {
		if strings.TrimSpace(strings.Join(plain, "")) != "" {
			parts = append(parts, part{text: strings.Join(plain, "\n")})
		}
		plain = nil
	}
	fence := ""
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimLeft(lines[i], " ")
		switch {
		case fence != "":
			if closesFence(trimmed, fence) {
				fence = ""
			}
		case isFence(trimmed):
			fence = fenceMarker(trimmed)
		case i+1 < len(lines) && strings.Contains(lines[i], "|") && !strings.HasPrefix(lines[i], "    "):
			head := cells(lines[i])
			aligns, ok := delimiter(lines[i+1])
			if !ok || len(aligns) != len(head) {
				break
			}
			t := &table{head: head, align: aligns}
			i += 2
			for ; i < len(lines) && strings.Contains(lines[i], "|") && strings.TrimSpace(lines[i]) != ""; i++ {
				row := cells(lines[i])
				for len(row) < len(head) {
					row = append(row, "")
				}
				t.rows = append(t.rows, row[:len(head)])
			}
			i--
			flush()
			parts = append(parts, part{table: t})
			continue
		case listMarker.MatchString(lines[i]):
			// Only a list that begins at one may follow a line of text: "in\n1986. A great year" is none.
			number := strings.TrimRight(listMarker.FindStringSubmatch(lines[i])[2], ".)-*+")
			if n := len(plain); n > 0 && strings.TrimSpace(plain[n-1]) != "" && number != "" && number != "1" {
				break
			}
			items, taken := takeList(lines[i:])
			if taken == 0 {
				// The rest goes with it: half of this list drawn one way and half another would not match.
				for i+1 < len(lines) && strings.TrimSpace(lines[i]) != "" && !isFence(strings.TrimLeft(lines[i+1], " ")) {
					plain = append(plain, lines[i])
					i++
				}
				break
			}
			i += taken - 1
			flush()
			parts = append(parts, part{list: items})
			continue
		}
		plain = append(plain, lines[i])
	}
	flush()
	return parts
}

// cells splits a row at the bars that are neither escaped nor inside a code span.
func cells(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	var out []string
	var cell strings.Builder
	code := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\' && i+1 < len(line) && line[i+1] == '|':
			cell.WriteByte('|')
			i++
		case c == '`':
			code = !code
			cell.WriteByte(c)
		case c == '|' && !code:
			out = append(out, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteByte(c)
		}
	}
	if rest := strings.TrimSpace(cell.String()); rest != "" {
		out = append(out, rest)
	}
	return out
}

func delimiter(line string) ([]align, bool) {
	if !strings.Contains(line, "-") {
		return nil, false
	}
	var out []align
	for _, c := range cells(line) {
		if !delimiterCell.MatchString(c) {
			return nil, false
		}
		left, right := strings.HasPrefix(c, ":"), strings.HasSuffix(c, ":")
		switch {
		case left && right:
			out = append(out, alignCenter)
		case right:
			out = append(out, alignRight)
		default:
			out = append(out, alignLeft)
		}
	}
	return out, len(out) > 0
}

// thinnest is the narrowest a column may get before the table is drawn as records instead.
const thinnest = 8

func (r *Renderer) drawTable(t *table, width int) string {
	n := len(t.head)
	inline := func(s string, bold bool) string { return r.inline(s, bold) }
	head := make([]string, n)
	natural := make([]int, n)
	for i, h := range t.head {
		head[i] = inline(h, true)
		natural[i] = max(lipgloss.Width(head[i]), 1)
	}
	rows := make([][]string, len(t.rows))
	for y, row := range t.rows {
		rows[y] = make([]string, n)
		for x, c := range row {
			rows[y][x] = inline(c, false)
			natural[x] = max(natural[x], lipgloss.Width(rows[y][x]))
		}
	}
	widths, ok := fit(natural, width-3*n-1)
	if !ok {
		return r.records(head, rows, width)
	}

	th := r.theme
	bar, dash := th.Glyphs.Bar, th.Glyphs.Rule
	marks := [3][3]string{{"┌", "┬", "┐"}, {"├", "┼", "┤"}, {"└", "┴", "┘"}}
	if dash != "─" {
		marks = [3][3]string{{"+", "+", "+"}, {"+", "+", "+"}, {"+", "+", "+"}}
	}
	line := th.Faint()
	var out []string
	rule := func(m [3]string) {
		var b strings.Builder
		for i, w := range widths {
			mark := m[1]
			if i == 0 {
				mark = m[0]
			}
			b.WriteString(mark + strings.Repeat(dash, w+2))
		}
		out = append(out, line.Render(b.String()+m[2]))
	}
	draw := func(row []string) {
		wrapped := make([][]string, n)
		height := 1
		for i, c := range row {
			wrapped[i] = strings.Split(lipgloss.Wrap(c, widths[i], ""), "\n")
			height = max(height, len(wrapped[i]))
		}
		for y := range height {
			var b strings.Builder
			for i, w := range widths {
				c := ""
				if y < len(wrapped[i]) {
					c = strings.TrimRight(wrapped[i][y], " ")
				}
				gap := max(w-lipgloss.Width(c), 0)
				left := 0
				switch t.align[i] {
				case alignRight:
					left = gap
				case alignCenter:
					left = gap / 2
				}
				b.WriteString(line.Render(bar) + " " + strings.Repeat(" ", left) + c + strings.Repeat(" ", gap-left) + " ")
			}
			out = append(out, b.String()+line.Render(bar))
		}
	}
	tall := false
	for _, row := range rows {
		for i, c := range row {
			tall = tall || lipgloss.Width(c) > widths[i]
		}
	}
	rule(marks[0])
	draw(head)
	rule(marks[1])
	for i, row := range rows {
		if i > 0 && tall {
			// Rows of several lines run into each other without a rule between them.
			rule(marks[1])
		}
		draw(row)
	}
	rule(marks[2])
	return strings.Join(out, "\n")
}

// fit shares room among the columns: a column that needs less than an equal share gets what it needs,
// and the others divide the rest. It says no when a column would be too thin to read.
func fit(natural []int, room int) ([]int, bool) {
	total := 0
	for _, w := range natural {
		total += w
	}
	widths := append([]int(nil), natural...)
	if total <= room {
		return widths, true
	}
	open := make([]bool, len(natural))
	left, count := room, len(natural)
	for i := range open {
		open[i] = true
	}
	for settled := true; settled && count > 0; {
		settled = false
		share := left / count
		for i, w := range natural {
			if open[i] && w <= share {
				open[i], settled = false, true
				left -= w
				count--
			}
		}
	}
	for i := range widths {
		if !open[i] {
			continue
		}
		widths[i] = left / count
		left -= widths[i]
		count--
		if widths[i] < thinnest {
			return nil, false
		}
	}
	return widths, true
}

// records is a table as a list, one "name: value" per cell, for a window too narrow for columns.
func (r *Renderer) records(head []string, rows [][]string, width int) string {
	var out []string
	for i, row := range rows {
		if i > 0 {
			out = append(out, r.theme.Faint().Render(strings.Repeat(r.theme.Glyphs.Rule, min(width, 24))))
		}
		for x, c := range row {
			out = append(out, strings.Split(lipgloss.Wrap(head[x]+": "+c, width, ""), "\n")...)
		}
	}
	return strings.Join(out, "\n")
}

var inlineSpan = regexp.MustCompile("(`+)(.+?)`+|\\*\\*(.+?)\\*\\*|__(.+?)__|~~(.+?)~~|\\*([^*\\s][^*]*?)\\*|\\[([^\\]]+)\\]\\((https?://[^)\\s]+)\\)|(https?://[^\\s<>)]+[^\\s<>).,;:!?])|\\b_([^_\\s][^_]*)_\\b")

// inline draws what may stand in a cell: code, bold, italic, struck out text and links.
func (r *Renderer) inline(s string, bold bool) string {
	t := r.theme
	base := t.Fg(t.Palette.Text).Bold(bold)
	if t.Palette.Text == nil || t.Plain {
		base = t.Style().Bold(bold)
	}
	var b strings.Builder
	at := 0
	s = strings.NewReplacer("<br>", "\n", "<br/>", "\n", "<br />", "\n").Replace(s)
	plain := func(text string) {
		if text != "" {
			b.WriteString(base.Render(text))
		}
	}
	for _, m := range inlineSpan.FindAllStringSubmatchIndex(s, -1) {
		plain(s[at:m[0]])
		at = m[1]
		group := func(n int) string {
			if m[2*n] < 0 {
				return ""
			}
			return s[m[2*n]:m[2*n+1]]
		}
		switch {
		case m[4] >= 0:
			b.WriteString(t.Fg(t.Palette.Code).Bold(bold).Render(group(2)))
		case m[6] >= 0, m[8] >= 0:
			b.WriteString(r.inline(group(3)+group(4), true))
		case m[10] >= 0:
			b.WriteString(base.Strikethrough(true).Render(group(5)))
		case m[12] >= 0:
			b.WriteString(base.Italic(true).Render(group(6)))
		case m[18] >= 0:
			b.WriteString(ansi.SetHyperlink(group(9)) + base.Underline(true).Render(group(9)) + ansi.ResetHyperlink())
		case m[20] >= 0:
			b.WriteString(base.Italic(true).Render(group(10)))
		default:
			b.WriteString(ansi.SetHyperlink(group(8)) + base.Underline(true).Render(group(7)) + ansi.ResetHyperlink())
		}
	}
	plain(s[at:])
	return b.String()
}
