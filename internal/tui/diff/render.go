package diff

import (
	"image/color"
	"strconv"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/syntax"
	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

// Source is the file a diff is of, for the colours of its code. With no path, or a language nobody
// knows, the rows are drawn in the text colour.
type Source struct {
	Path          string
	Before, After string
	// Line is the number of their first line in the file, when they are only a part of it.
	Line int
}

// Render draws lines at width, at most max rows (max <= 0 draws them all).
//
// Each row is the line number right-aligned in a gutter, the sign, and the code in its syntax colours.
// Changed rows are tinted across the whole width, so a change reads as a band even when its text is
// short; the changed words of a line replaced by a similar one are tinted more strongly. A long line
// goes on in the next row under an empty gutter: what is cut off cannot be reviewed.
func Render(t *theme.Theme, source Source, lines []Line, width int, max int) []string {
	if len(lines) == 0 || width <= 0 {
		return nil
	}
	above := maxInt(source.Line-1, 0)
	gutter := 1
	for _, line := range lines {
		gutter = maxInt(gutter, len(strconv.Itoa(above+maxInt(line.Old, line.New))))
	}
	words := pairWords(lines)
	before := syntax.Lines(t, source.Path, source.Before)
	after := syntax.Lines(t, source.Path, source.After)

	var out []string
	for i, line := range lines {
		if line.Op == Elision && (i == 0 || i == len(lines)-1) {
			// The numbers say where the change is; a mark for what is above and below says no more.
			continue
		}
		spans := lineOf(after, line.New)
		if line.Op == Remove {
			spans = lineOf(before, line.Old)
		}
		rows := renderLine(t, line, above, spans, words[i], gutter, width)
		if max > 0 && len(out)+len(rows) > max && i > 0 {
			hidden := 0
			for _, rest := range lines[i:] {
				if rest.Op != Elision {
					hidden++
				}
			}
			if hidden > 0 {
				note := strings.Repeat(" ", gutter+1) + t.Glyphs.Ellipsis + " +" + strconv.Itoa(hidden) + " lines"
				if hidden == 1 {
					note = strings.TrimSuffix(note, "s")
				}
				out = append(out, t.Dim().Render(ansi.Truncate(note, width, "")))
			}
			break
		}
		out = append(out, rows...)
	}
	return out
}

func lineOf(lines [][]syntax.Span, number int) []syntax.Span {
	if number < 1 || number > len(lines) {
		return nil
	}
	return lines[number-1]
}

func renderLine(t *theme.Theme, line Line, above int, spans []syntax.Span, changed []bool, gutter, width int) []string {
	if line.Op == Elision {
		return []string{t.Faint().Render(ansi.Truncate(strings.Repeat(" ", gutter+1)+t.Glyphs.Ellipsis, width, ""))}
	}
	number, sign := line.New, " "
	var row, word color.Color
	signStyle := t.Dim()
	switch line.Op {
	case Add:
		sign = "+"
		row, word, signStyle = t.Palette.DiffAdd, t.Palette.DiffAddWord, t.Fg(t.Palette.DiffAddDim)
	case Remove:
		number, sign = line.Old, "-"
		row, word, signStyle = t.Palette.DiffRemove, t.Palette.DiffRemoveWord, t.Fg(t.Palette.DiffRemoveDim)
	}
	// Without a tint the whole row takes the colour of its sign, and changed words are reversed.
	bare := t.Plain || row == nil
	tint := func(style lipgloss.Style, shade color.Color) lipgloss.Style {
		if t.Plain || shade == nil {
			return style
		}
		return style.Background(shade)
	}
	number += above
	head := tint(t.Dim(), row).Render(strings.Repeat(" ", gutter-len(strconv.Itoa(number)))+strconv.Itoa(number)+" ") +
		tint(signStyle, row).Render(sign+" ")
	room := width - gutter - 3
	if room <= 0 {
		return []string{ansi.Truncate(head, width, "")}
	}

	text := strings.TrimRight(expandTabs(line.Text), " ")
	if line.Op != Context {
		// A trailing space is part of a change and worth seeing in one.
		text = expandTabs(line.Text)
	}
	cells := paint(text, spans, changed)
	var rows []string
	var b strings.Builder
	b.WriteString(head)
	used := 0
	finish := func() {
		if pad := room - used; pad > 0 && line.Op != Context {
			b.WriteString(tint(t.Style(), row).Render(strings.Repeat(" ", pad)))
		}
		rows = append(rows, b.String())
		b.Reset()
		used = 0
	}
	for i := 0; i < len(cells); {
		j, run := i, 0
		for j < len(cells) && cells[j].look == cells[i].look && used+run+cells[j].width <= room {
			run += cells[j].width
			j++
		}
		if j == i {
			if used == 0 {
				// A character wider than the whole row: nothing can show it.
				break
			}
			finish()
			b.WriteString(tint(t.Style(), row).Render(strings.Repeat(" ", gutter+3)))
			continue
		}
		look := cells[i].look
		style := t.Fg(t.Palette.Text)
		if look.color != nil {
			style = t.Fg(look.color).Italic(look.italic)
		}
		shade := row
		if line.Op != Context {
			if bare {
				style = signStyle.Reverse(look.changed)
			}
			if look.changed {
				shade = word
			}
		}
		var piece strings.Builder
		for _, c := range cells[i:j] {
			piece.WriteString(c.text)
		}
		b.WriteString(tint(style, shade).Render(piece.String()))
		used += run
		i = j
	}
	finish()
	return rows
}

type look struct {
	color   color.Color
	italic  bool
	changed bool
}

type cell struct {
	text  string
	width int
	look  look
}

// paint lays the syntax colours and the word marks over a line, one character at a time: the two cut
// the line at different places. The colours are dropped when their text is not the line's, as after an
// edit of the file that the diff was not made from.
func paint(text string, spans []syntax.Span, changed []bool) []cell {
	var cells []cell
	for _, segment := range split(text, changed) {
		graphemes := segment.text
		for len(graphemes) > 0 {
			cluster, width := ansi.FirstGraphemeCluster(graphemes, ansi.GraphemeWidth)
			if cluster == "" {
				break
			}
			cells = append(cells, cell{text: cluster, width: width, look: look{changed: segment.changed}})
			graphemes = graphemes[len(cluster):]
		}
	}
	i := 0
	for _, span := range spans {
		piece := expandTabs(span.Text)
		for len(piece) > 0 && i < len(cells) {
			if !strings.HasPrefix(piece, cells[i].text) {
				return cells
			}
			piece = piece[len(cells[i].text):]
			cells[i].look.color, cells[i].look.italic = span.Color, span.Italic
			i++
		}
	}
	return cells
}

type segment struct {
	text    string
	changed bool
}

// split cuts a line's text into runs of changed and unchanged tokens; nil marks means one plain run.
func split(text string, marks []bool) []segment {
	if marks == nil {
		return []segment{{text: text}}
	}
	tokens := tokenize(text)
	var out []segment
	for i, token := range tokens {
		changed := i < len(marks) && marks[i]
		if n := len(out); n > 0 && out[n-1].changed == changed {
			out[n-1].text += token
			continue
		}
		out = append(out, segment{text: token, changed: changed})
	}
	return out
}

// pairWords marks, for each removed line followed by an added line in the same changed stretch, the
// tokens that differ. Lines are paired in order; a pair whose lines share too little is left unmarked,
// because highlighting every word of an unrelated replacement says nothing the row tint does not.
func pairWords(lines []Line) [][]bool {
	marks := make([][]bool, len(lines))
	for i := 0; i < len(lines); {
		if lines[i].Op != Remove {
			i++
			continue
		}
		start := i
		for i < len(lines) && lines[i].Op == Remove {
			i++
		}
		addStart := i
		for i < len(lines) && lines[i].Op == Add {
			i++
		}
		removed, added := addStart-start, i-addStart
		for k := 0; k < removed && k < added; k++ {
			a := tokenize(expandTabs(lines[start+k].Text))
			b := tokenize(expandTabs(lines[addStart+k].Text))
			oldMarks, newMarks, similar := tokenDiff(a, b)
			if similar {
				marks[start+k] = oldMarks
				marks[addStart+k] = newMarks
			}
		}
	}
	return marks
}

// tokenDiff marks the tokens of a and b outside their longest common subsequence, and says whether
// the two lines are similar enough for word marks to help: at least half of the longer line's
// non-space characters must be shared.
func tokenDiff(a, b []string) (aMarks, bMarks []bool, similar bool) {
	if len(a)*len(b) > 40_000 {
		return nil, nil, false
	}
	cols := len(b) + 1
	table := make([]int, (len(a)+1)*cols)
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				table[i*cols+j] = table[(i+1)*cols+j+1] + 1
			} else {
				table[i*cols+j] = maxInt(table[(i+1)*cols+j], table[i*cols+j+1])
			}
		}
	}
	aMarks = make([]bool, len(a))
	bMarks = make([]bool, len(b))
	for k := range aMarks {
		aMarks[k] = true
	}
	for k := range bMarks {
		bMarks[k] = true
	}
	shared := 0
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			aMarks[i], bMarks[j] = false, false
			shared += solid(a[i])
			i, j = i+1, j+1
		case table[(i+1)*cols+j] >= table[i*cols+j+1]:
			i++
		default:
			j++
		}
	}
	total := maxInt(solidAll(a), solidAll(b))
	return aMarks, bMarks, total > 0 && shared*2 >= total
}

func solid(token string) int {
	n := 0
	for _, r := range token {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

func solidAll(tokens []string) int {
	n := 0
	for _, token := range tokens {
		n += solid(token)
	}
	return n
}

// tokenize cuts text into words, runs of space, and single punctuation characters: the units a
// person sees change when a line is edited.
func tokenize(text string) []string {
	var out []string
	runes := []rune(text)
	for i := 0; i < len(runes); {
		j := i + 1
		switch {
		case isWord(runes[i]):
			for j < len(runes) && isWord(runes[j]) {
				j++
			}
		case unicode.IsSpace(runes[i]):
			for j < len(runes) && unicode.IsSpace(runes[j]) {
				j++
			}
		}
		out = append(out, string(runes[i:j]))
		i = j
	}
	return out
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func expandTabs(s string) string { return strings.ReplaceAll(s, "\t", "    ") }

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
