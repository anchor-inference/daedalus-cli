// Package syntax colours code: in the answers, in the diffs and in the previews, from one table per
// theme.
package syntax

import (
	"image/color"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"

	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

// Span is a run of text of one colour; a nil colour is the theme's text.
type Span struct {
	Text   string
	Color  color.Color
	Italic bool
}

// maxSource bounds what is coloured. A lexer reads the whole file to know where a comment began, and
// on a generated file of megabytes that would stop the screen for something nobody looks at.
const maxSource = 256 << 10

// Lines colours a file line by line, or returns nil when the language is not known, the file is too
// large or the theme has no colour: the caller then draws the plain text.
func Lines(t *theme.Theme, path, source string) [][]Span {
	if t.Plain || len(source) > maxSource {
		return nil
	}
	lexer := lexers.Match(path[strings.LastIndexAny(path, `/\\`)+1:])
	if lexer == nil {
		return nil
	}
	style := styles.Get(Style(t))
	tokens, err := chroma.Coalesce(lexer).Tokenise(nil, source)
	if err != nil {
		return nil
	}
	lines := [][]Span{nil}
	for token := tokens(); token != chroma.EOF; token = tokens() {
		entry := style.Get(token.Type)
		var shade color.Color
		if entry.Colour.IsSet() {
			shade = lipgloss.Color(entry.Colour.String())
		}
		for i, part := range strings.Split(token.Value, "\n") {
			if i > 0 {
				lines = append(lines, nil)
			}
			if part != "" {
				lines[len(lines)-1] = append(lines[len(lines)-1], Span{Text: part, Color: shade, Italic: entry.Italic == chroma.Yes})
			}
		}
	}
	return lines
}

var registering sync.Mutex

// Style registers, once, the code highlighting style for a theme and returns its name. The
// stock Chroma styles paint a background behind every token, which in a terminal is a box that ends
// raggedly at each line's last character; these carry foregrounds only.
func Style(t *theme.Theme) string {
	name := "daedalus-light"
	entries := chroma.StyleEntries{
		chroma.Text:              "#24292E",
		chroma.Comment:           "italic #6A737D",
		chroma.CommentPreproc:    "#D73A49",
		chroma.Keyword:           "#D73A49",
		chroma.KeywordType:       "#6F42C1",
		chroma.KeywordConstant:   "#005CC5",
		chroma.Operator:          "#D73A49",
		chroma.Punctuation:       "#24292E",
		chroma.NameBuiltin:       "#005CC5",
		chroma.NameFunction:      "#6F42C1",
		chroma.NameClass:         "#6F42C1",
		chroma.NameTag:           "#22863A",
		chroma.NameAttribute:     "#6F42C1",
		chroma.NameDecorator:     "#6F42C1",
		chroma.LiteralString:     "#032F62",
		chroma.LiteralNumber:     "#005CC5",
		chroma.GenericDeleted:    "#B31D28",
		chroma.GenericInserted:   "#22863A",
		chroma.GenericHeading:    "bold #005CC5",
		chroma.GenericSubheading: "#6F42C1",
	}
	if t.Dark {
		name = "daedalus-dark"
		entries = chroma.StyleEntries{
			chroma.Text:              "#E1E4E8",
			chroma.Comment:           "italic #8B949E",
			chroma.CommentPreproc:    "#FF7B72",
			chroma.Keyword:           "#FF7B72",
			chroma.KeywordType:       "#FFA657",
			chroma.KeywordConstant:   "#79C0FF",
			chroma.Operator:          "#FF7B72",
			chroma.Punctuation:       "#C9D1D9",
			chroma.NameBuiltin:       "#79C0FF",
			chroma.NameFunction:      "#D2A8FF",
			chroma.NameClass:         "#FFA657",
			chroma.NameTag:           "#7EE787",
			chroma.NameAttribute:     "#79C0FF",
			chroma.NameDecorator:     "#D2A8FF",
			chroma.LiteralString:     "#A5D6FF",
			chroma.LiteralNumber:     "#79C0FF",
			chroma.GenericDeleted:    "#FFA198",
			chroma.GenericInserted:   "#7EE787",
			chroma.GenericHeading:    "bold #79C0FF",
			chroma.GenericSubheading: "#D2A8FF",
		}
	}
	if t.Syntax == "ansi" {
		name = "daedalus-ansi"
		entries = chroma.StyleEntries{
			chroma.Comment:         "italic #808080",
			chroma.Keyword:         "#800080",
			chroma.KeywordType:     "#008080",
			chroma.NameFunction:    "#000080",
			chroma.LiteralString:   "#008000",
			chroma.LiteralNumber:   "#808000",
			chroma.GenericDeleted:  "#800000",
			chroma.GenericInserted: "#008000",
		}
	}
	registering.Lock()
	defer registering.Unlock()
	if _, ok := styles.Registry[name]; !ok {
		styles.Register(chroma.MustNewStyle(name, entries))
	}
	return name
}
