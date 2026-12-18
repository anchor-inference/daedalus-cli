package theme

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestSpinnerGoesRound(t *testing.T) {
	var got []string
	for i := -1; i < 6; i++ {
		got = append(got, UnicodeGlyphs.SpinnerFrame(i))
	}
	if want := "◥ ◢ ◣ ◤ ◥ ◢ ◣"; strings.Join(got, " ") != want {
		t.Fatalf("frames %q, want %q", strings.Join(got, " "), want)
	}
}

func TestCustomThemeReplacesTheColoursItNames(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("sea.json", `{"base":"light","overrides":{"accent":"rgb(1, 2, 3)","text":"nonsense","permission":"#0A0B0C"}}`)
	write("broken.json", `{`)
	custom := LoadCustom(dir)
	if len(custom) != 1 {
		t.Fatalf("read %v", custom)
	}
	th := New(Options{Name: "sea", Dark: true, Custom: custom})
	if r, g, b, _ := th.Palette.Accent.RGBA(); r>>8 != 1 || g>>8 != 2 || b>>8 != 3 {
		t.Fatalf("the accent is %v", th.Palette.Accent)
	}
	if th.Dark || th.Syntax != "light" || th.Palette.Text != lightPalette.Text {
		t.Fatalf("the base was not kept: %+v", th)
	}
}

// Every marker is one cell in both sets, except where a set spells a word: the layout is measured
// once and must not move when a terminal falls back to ASCII.
func TestMarkersAreOneCell(t *testing.T) {
	for name, g := range map[string]Glyphs{"unicode": UnicodeGlyphs, "ascii": ASCIIGlyphs} {
		for _, mark := range []string{g.Bullet, g.Result, g.Prompt, g.Pointer, g.Star, g.Separator, g.Rule, g.Dashed, g.Edge, g.Notice, g.Thought, g.Bar, g.Cell, g.CellPart, g.CellFree, g.CellHeld} {
			if w := ansi.StringWidth(mark); w != 1 {
				t.Errorf("%s marker %q is %d cells", name, mark, w)
			}
		}
	}
}

func TestUnknownThemeFallsBackToTheBackground(t *testing.T) {
	if th := New(Options{Name: "from-the-future", Dark: false}); th.Name != "light" || th.Dark {
		t.Fatalf("got %s", th.Name)
	}
	if th := New(Options{Name: "", Dark: true}); th.Name != "dark" {
		t.Fatalf("got %s", th.Name)
	}
}

func TestPlainThemeDrawsNoColour(t *testing.T) {
	th := New(Options{Name: "dark", Plain: true})
	out := th.Fg(th.Palette.Accent).Render("x") + th.Bg(th.Palette.DiffAdd).Render("y") + th.Dim().Render("z")
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("plain output carries escapes: %q", out)
	}
}

func TestSixteenColourThemeUsesTheTerminalForeground(t *testing.T) {
	th := New(Options{Name: "ansi", Dark: false})
	if th.Palette.Text != nil {
		t.Fatal("the ansi theme fixes a text colour, which vanishes on one of the two backgrounds")
	}
	if strings.Contains(th.Bold().Render("x"), "38;") {
		t.Fatal("bold text in the ansi theme carries a foreground colour")
	}
}
