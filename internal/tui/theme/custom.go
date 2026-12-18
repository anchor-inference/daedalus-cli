package theme

import (
	"encoding/json"
	"image/color"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"
)

// Custom is a person's own theme: one of the built-in ones with some colours replaced.
//
// The file has the shape of a Claude Code theme, `{"name", "base", "overrides": {token: colour}}`,
// and the tokens both programs have keep the names they have there, so a theme file can be shared.
type Custom struct {
	Name      string            `json:"name"`
	Base      string            `json:"base"`
	Overrides map[string]string `json:"overrides"`
}

// tokens are the names of a theme file for the roles of a palette.
var tokens = map[string]func(*Palette) *color.Color{
	"accent":                func(p *Palette) *color.Color { return &p.Accent },
	"accentShimmer":         func(p *Palette) *color.Color { return &p.AccentShimmer },
	"text":                  func(p *Palette) *color.Color { return &p.Text },
	"secondaryText":         func(p *Palette) *color.Color { return &p.Secondary },
	"subtle":                func(p *Palette) *color.Color { return &p.Subtle },
	"promptBorder":          func(p *Palette) *color.Color { return &p.Border },
	"bashBorder":            func(p *Palette) *color.Color { return &p.ShellBorder },
	"permission":            func(p *Palette) *color.Color { return &p.Permission },
	"planMode":              func(p *Palette) *color.Color { return &p.Plan },
	"autoAccept":            func(p *Palette) *color.Color { return &p.Edits },
	"autoMode":              func(p *Palette) *color.Color { return &p.Auto },
	"code":                  func(p *Palette) *color.Color { return &p.Code },
	"suggestion":            func(p *Palette) *color.Color { return &p.Suggestion },
	"success":               func(p *Palette) *color.Color { return &p.Success },
	"error":                 func(p *Palette) *color.Color { return &p.Error },
	"warning":               func(p *Palette) *color.Color { return &p.Warning },
	"diffAdded":             func(p *Palette) *color.Color { return &p.DiffAdd },
	"diffRemoved":           func(p *Palette) *color.Color { return &p.DiffRemove },
	"diffAddedWord":         func(p *Palette) *color.Color { return &p.DiffAddWord },
	"diffRemovedWord":       func(p *Palette) *color.Color { return &p.DiffRemoveWord },
	"userMessageBackground": func(p *Palette) *color.Color { return &p.UserBackground },
	"selectionBg":           func(p *Palette) *color.Color { return &p.Selection },
}

var (
	hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	rgbColor = regexp.MustCompile(`^rgb\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})\s*\)$`)
)

func (c Custom) apply(p Palette) Palette {
	for name, value := range c.Overrides {
		role, ok := tokens[name]
		if !ok {
			continue
		}
		if shade := parseColor(value); shade != nil {
			*role(&p) = shade
		}
	}
	return p
}

// parseColor reads "#rrggbb" and "rgb(r,g,b)"; anything else is nil and leaves the base's colour.
func parseColor(s string) color.Color {
	s = strings.TrimSpace(s)
	if hexColor.MatchString(s) {
		return lipgloss.Color(s)
	}
	if m := rgbColor.FindStringSubmatch(s); m != nil {
		var v [3]uint8
		for i := range v {
			n := 0
			for _, d := range m[i+1] {
				n = n*10 + int(d-'0')
			}
			v[i] = uint8(min(n, 255))
		}
		return color.RGBA{R: v[0], G: v[1], B: v[2], A: 255}
	}
	return nil
}

// LoadCustom reads the themes of a folder, named by their files. A file that does not parse is left
// out: a typing error in a theme must not keep the program from starting.
func LoadCustom(dir string) map[string]Custom {
	out := map[string]Custom{}
	if dir == "" {
		return out
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var c Custom
		if json.Unmarshal(data, &c) != nil {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(file), ".json")
		if c.Name == "" {
			c.Name = name
		}
		c.Base = strings.NewReplacer("daltonized", "safe", "dark-ansi", "ansi", "light-ansi", "ansi").Replace(c.Base)
		out[name] = c
	}
	return out
}
