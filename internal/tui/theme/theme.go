// Package theme is the one table every colour and marker of the terminal interface comes from.
//
// Nothing else in the interface names a colour. A component asks for a role ("the accent", "the
// border of the prompt in shell mode", "a removed line's background") and the theme answers, so a
// new palette is one table and a component can never drift from the rest by hard-coding a shade.
// The shades are the product's: the mint of the crest is the accent of work in progress, the violet of
// the app is what asks and what is chosen.
package theme

import (
	"image/color"
	"os"
	"runtime"
	"strings"

	"charm.land/lipgloss/v2"
)

// Palette is the set of colour roles. Every field is a role, never a hue: the light palette gives
// "Text" a near-black and the dark palette a near-white, and both are right.
type Palette struct {
	// Accent is the mint of the spinner, the crest and whatever works.
	Accent color.Color
	// AccentShimmer is the lighter shade the spinner's verb shimmers through.
	AccentShimmer color.Color
	Text          color.Color
	// Secondary is dimmed text: results, hints, the status line.
	Secondary color.Color
	// Subtle is the faintest text: placeholders, rules, queued messages.
	Subtle color.Color
	// Border is the prompt box's border in the ordinary state.
	Border color.Color
	// ShellBorder is the prompt box's border in `!` mode.
	ShellBorder color.Color
	// Permission is the accent of permission prompts and selections.
	Permission color.Color
	// Plan, Edits, Auto and Bypass are the guards' accents.
	Plan   color.Color
	Edits  color.Color
	Auto   color.Color
	Bypass color.Color
	// Code is inline code and paths.
	Code color.Color
	// Suggestion is the highlighted row of a palette or picker.
	Suggestion color.Color
	Success    color.Color
	Error      color.Color
	Warning    color.Color
	// DiffAdd and DiffRemove tint whole changed rows, and are nil where no colour is quiet enough; the
	// Word variants mark the changed words in them; the Dim variants tint the line-number gutter beside them.
	DiffAdd        color.Color
	DiffRemove     color.Color
	DiffAddWord    color.Color
	DiffRemoveWord color.Color
	DiffAddDim     color.Color
	DiffRemoveDim  color.Color
	// UserBackground is the faint band a past prompt sits on in the transcript.
	UserBackground color.Color
	// Selection is the background of text selected with the mouse.
	Selection color.Color
	// Agents are the colours subagents are told apart by, in order of appearance.
	Agents [8]color.Color
}

// Theme is a palette plus the facts about the terminal that decide how it is drawn.
type Theme struct {
	Name    string
	Dark    bool
	Palette Palette
	Glyphs  Glyphs
	// Syntax is the built-in theme whose code colours are used: the theme itself, or a custom
	// theme's base.
	Syntax string
	// Plain is a terminal that asked for no colour (NO_COLOR, TERM=dumb): every style renders bare.
	Plain bool
}

func hex(s string) color.Color { return lipgloss.Color(s) }

var (
	darkPalette = Palette{
		Accent:         hex("#5FDDBB"),
		AccentShimmer:  hex("#C4F7E8"),
		Text:           hex("#ECECEC"),
		Secondary:      hex("#9A9AA3"),
		Subtle:         hex("#63636D"),
		Border:         hex("#6E6E78"),
		ShellBorder:    hex("#F59E4C"),
		Permission:     hex("#A998FF"),
		Plan:           hex("#62B6E8"),
		Edits:          hex("#A998FF"),
		Auto:           hex("#E9C46A"),
		Bypass:         hex("#F2777A"),
		Code:           hex("#B8ADFF"),
		Suggestion:     hex("#A998FF"),
		Success:        hex("#58C98B"),
		Error:          hex("#F2777A"),
		Warning:        hex("#E9B44C"),
		DiffAdd:        hex("#10301F"),
		DiffRemove:     hex("#3B1820"),
		DiffAddWord:    hex("#1F6B43"),
		DiffRemoveWord: hex("#7E2C3B"),
		DiffAddDim:     hex("#58C98B"),
		DiffRemoveDim:  hex("#F2777A"),
		UserBackground: hex("#2A2B31"),
		Selection:      hex("#3D3A66"),
		Agents: [8]color.Color{
			hex("#5FDDBB"), hex("#A998FF"), hex("#62B6E8"), hex("#E9C46A"),
			hex("#F59E4C"), hex("#E58FD0"), hex("#8FCB6B"), hex("#F2777A"),
		},
	}
	lightPalette = Palette{
		Accent:         hex("#0B8468"),
		AccentShimmer:  hex("#4FC2A5"),
		Text:           hex("#1B1B1B"),
		Secondary:      hex("#62626B"),
		Subtle:         hex("#9C9CA6"),
		Border:         hex("#A3A3AD"),
		ShellBorder:    hex("#AE530A"),
		Permission:     hex("#5A41D8"),
		Plan:           hex("#1B6FA8"),
		Edits:          hex("#5A41D8"),
		Auto:           hex("#8A6100"),
		Bypass:         hex("#C02B3C"),
		Code:           hex("#5A41D8"),
		Suggestion:     hex("#5A41D8"),
		Success:        hex("#1F7A46"),
		Error:          hex("#C02B3C"),
		Warning:        hex("#8A6100"),
		DiffAdd:        hex("#DDF5E5"),
		DiffRemove:     hex("#FCE3E6"),
		DiffAddWord:    hex("#A6E3BC"),
		DiffRemoveWord: hex("#F6B3BC"),
		DiffAddDim:     hex("#1F7A46"),
		DiffRemoveDim:  hex("#C02B3C"),
		UserBackground: hex("#EEEEF1"),
		Selection:      hex("#D5CFFA"),
		Agents: [8]color.Color{
			hex("#0B8468"), hex("#5A41D8"), hex("#1B6FA8"), hex("#8A6100"),
			hex("#AE530A"), hex("#A3378C"), hex("#4A7A1E"), hex("#C02B3C"),
		},
	}
	// ansiPalette is for terminals with sixteen colours, or for people who want the terminal's own
	// scheme: every role is one of the basic ANSI colours, so it follows whatever the terminal maps
	// them to, light or dark.
	ansiPalette = Palette{
		Accent:        lipgloss.Cyan,
		AccentShimmer: lipgloss.BrightCyan,
		// The terminal's own foreground: a fixed white would vanish on a light background.
		Text:        nil,
		Secondary:   lipgloss.BrightBlack,
		Subtle:      lipgloss.BrightBlack,
		Border:      lipgloss.White,
		ShellBorder: lipgloss.Yellow,
		Permission:  lipgloss.Magenta,
		Plan:        lipgloss.Blue,
		Edits:       lipgloss.Magenta,
		Auto:        lipgloss.Yellow,
		Bypass:      lipgloss.Red,
		Code:        lipgloss.Magenta,
		Suggestion:  lipgloss.Magenta,
		Success:     lipgloss.Green,
		Error:       lipgloss.Red,
		Warning:     lipgloss.Yellow,
		// No tints: the sixteen colours have no quiet green or red, and code on a loud one cannot be read.
		// A diff without them is drawn in the colour of its sign.
		DiffAddDim:     lipgloss.Green,
		DiffRemoveDim:  lipgloss.Red,
		UserBackground: nil,
		Selection:      lipgloss.Blue,
		Agents: [8]color.Color{
			lipgloss.Red, lipgloss.Blue, lipgloss.Green, lipgloss.Yellow,
			lipgloss.Magenta, lipgloss.BrightRed, lipgloss.BrightMagenta, lipgloss.Cyan,
		},
	}
)

// safe replaces green and red, which the commonest colour blindness cannot tell apart, with blue and
// orange wherever the pair carries a meaning.
func safe(p Palette, dark bool) Palette {
	if dark {
		p.Success, p.Error, p.Bypass = hex("#5AA9F5"), hex("#F59E4C"), hex("#F59E4C")
		p.DiffAdd, p.DiffAddWord, p.DiffAddDim = hex("#0F2A47"), hex("#22588F"), hex("#5AA9F5")
		p.DiffRemove, p.DiffRemoveWord, p.DiffRemoveDim = hex("#3D260D"), hex("#85521A"), hex("#F59E4C")
		return p
	}
	p.Success, p.Error, p.Bypass = hex("#1B62B5"), hex("#A85200"), hex("#A85200")
	p.DiffAdd, p.DiffAddWord, p.DiffAddDim = hex("#DDECFC"), hex("#A9CFF7"), hex("#1B62B5")
	p.DiffRemove, p.DiffRemoveWord, p.DiffRemoveDim = hex("#FDEBD6"), hex("#F7C793"), hex("#A85200")
	return p
}

// Names lists the themes /config offers, in the order it cycles them.
var Names = []string{"dark", "light", "dark-safe", "light-safe", "ansi"}

// Labels describe the themes to a person choosing one.
var Labels = map[string]string{
	"": "Auto (follows the terminal)", "dark": "Dark", "light": "Light",
	"dark-safe": "Dark, colour-blind safe", "light-safe": "Light, colour-blind safe", "ansi": "The terminal's sixteen colours",
}

// Options are the facts about the terminal a theme is built for.
type Options struct {
	// Name is one of Names; empty or "auto" picks dark or light from Dark.
	Name string
	// Dark is the terminal's background as detected; it matters only for "auto" and "ansi".
	Dark bool
	// Plain draws no colour at all.
	Plain bool
	// ASCII draws the fallback markers.
	ASCII bool
	// Custom are the person's own themes, by name.
	Custom map[string]Custom
	// Platform is the GOOS whose markers are drawn; empty is the running system. Tests pin it so a
	// frame is the same on every runner.
	Platform string
}

// New builds the theme an Options names. An unknown name falls back to auto rather than failing:
// a settings file from a newer version must not stop the program from starting.
func New(o Options) *Theme {
	t := &Theme{Plain: o.Plain, Glyphs: UnicodeGlyphs}
	platform := o.Platform
	if platform == "" {
		platform = runtime.GOOS
	}
	if platform == "darwin" {
		t.Glyphs.Bullet = macBullet
	}
	if o.ASCII {
		t.Glyphs = ASCIIGlyphs
	}
	name := strings.ToLower(o.Name)
	if custom, ok := o.Custom[o.Name]; ok {
		base := New(Options{Name: custom.Base, Dark: o.Dark})
		t.Name, t.Dark, t.Palette, t.Syntax = o.Name, base.Dark, custom.apply(base.Palette), base.Name
		return t
	}
	defer func() { t.Syntax = t.Name }()
	switch name {
	case "dark-safe":
		t.Name, t.Dark, t.Palette = name, true, safe(darkPalette, true)
	case "light-safe":
		t.Name, t.Dark, t.Palette = name, false, safe(lightPalette, false)
	case "dark":
		t.Name, t.Dark, t.Palette = "dark", true, darkPalette
	case "light":
		t.Name, t.Dark, t.Palette = "light", false, lightPalette
	case "ansi":
		t.Name, t.Dark, t.Palette = "ansi", o.Dark, ansiPalette
	default:
		if o.Dark {
			t.Name, t.Dark, t.Palette = "dark", true, darkPalette
		} else {
			t.Name, t.Dark, t.Palette = "light", false, lightPalette
		}
	}
	return t
}

// Environment reads the variables that ask for no colour or no drawn characters.
//
// NO_COLOR counts on presence, not on value: an empty string is how a shell most often exports it.
// A locale that is not UTF-8 gets the ASCII markers, since every drawn marker is multi-byte and a
// terminal decoding bytes one at a time turns each into mojibake that also breaks the layout.
func Environment() (plain, ascii bool) {
	_, noColor := os.LookupEnv("NO_COLOR")
	plain = noColor || strings.EqualFold(os.Getenv("TERM"), "dumb")
	locale := os.Getenv("LC_ALL")
	if locale == "" {
		locale = os.Getenv("LC_CTYPE")
	}
	if locale == "" {
		locale = os.Getenv("LANG")
	}
	lowered := strings.ToLower(locale)
	ascii = locale != "" && locale != "C.UTF-8" && !strings.Contains(lowered, "utf-8") && !strings.Contains(lowered, "utf8")
	if os.Getenv("DAEDALUS_ASCII") == "1" {
		ascii = true
	}
	return plain, ascii
}

// Style starts a style that is bare on a plain terminal. Every component builds its styles through
// this, so NO_COLOR is honoured in one place and cannot be forgotten by one component.
func (t *Theme) Style() lipgloss.Style { return lipgloss.NewStyle() }

// Fg is a style with a foreground role, or a bare style on a plain terminal.
func (t *Theme) Fg(c color.Color) lipgloss.Style {
	if t.Plain || c == nil {
		return lipgloss.NewStyle()
	}
	return lipgloss.NewStyle().Foreground(c)
}

// Bg is a style with a background role, or a bare style on a plain terminal.
func (t *Theme) Bg(c color.Color) lipgloss.Style {
	if t.Plain || c == nil {
		return lipgloss.NewStyle()
	}
	return lipgloss.NewStyle().Background(c)
}

// Dim is secondary text.
func (t *Theme) Dim() lipgloss.Style { return t.Fg(t.Palette.Secondary) }

// Faint is the faintest text.
func (t *Theme) Faint() lipgloss.Style { return t.Fg(t.Palette.Subtle) }

// Bold is the text colour, bold. Bold survives a plain terminal: it is emphasis, not colour.
func (t *Theme) Bold() lipgloss.Style { return t.Fg(t.Palette.Text).Bold(true) }

// Agent is the colour of the n-th subagent, cycling through the eight.
func (t *Theme) Agent(n int) color.Color {
	if n < 0 {
		n = -n
	}
	return t.Palette.Agents[n%len(t.Palette.Agents)]
}
