package ptytest

import (
	"fmt"
	"html"
	"image/color"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
)

// HTML is the emulated screen as a page that looks like it: one absolutely placed run per cell, with
// the cell's colours and attributes. A browser turns it into a picture, which is how a screen is
// judged by eye and not only by its text.
func (t *Term) HTML(background, foreground string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	const cellWidth, cellHeight = 9, 19
	e := t.emulator
	var b strings.Builder
	fmt.Fprintf(&b, `<!DOCTYPE html><meta charset="utf-8"><style>
html,body{margin:0;background:%s}
body{width:%dpx;height:%dpx;position:relative;color:%s;margin:12px;font:15px/19px "DejaVu Sans Mono","Noto Sans Mono CJK SC",monospace;font-variant-ligatures:none}
i{position:absolute;height:%dpx;white-space:pre;font-style:normal;overflow:visible}
</style>`, background, e.Width()*cellWidth, e.Height()*cellHeight, foreground, cellHeight)
	for y := range e.Height() {
		for x := 0; x < e.Width(); x++ {
			cell := e.CellAt(x, y)
			if cell == nil || (strings.TrimSpace(cell.Content) == "" && cell.Style.Bg == nil && cell.Style.Attrs&uv.AttrReverse == 0) {
				continue
			}
			width := max(cell.Width, 1)
			fg, bg := foreground, ""
			if cell.Style.Fg != nil {
				fg = cssColor(cell.Style.Fg)
			}
			if cell.Style.Bg != nil {
				bg = cssColor(cell.Style.Bg)
			}
			if cell.Style.Attrs&uv.AttrReverse != 0 {
				if bg == "" {
					bg = background
				}
				fg, bg = bg, fg
			}
			style := fmt.Sprintf("left:%dpx;top:%dpx;width:%dpx;color:%s", x*cellWidth, y*cellHeight, width*cellWidth, fg)
			if bg != "" {
				style += ";background:" + bg
			}
			if cell.Style.Attrs&uv.AttrBold != 0 {
				style += ";font-weight:bold"
			}
			if cell.Style.Attrs&uv.AttrFaint != 0 {
				style += ";opacity:.6"
			}
			if cell.Style.Attrs&uv.AttrItalic != 0 {
				style += ";font-style:italic"
			}
			if cell.Style.Attrs&uv.AttrStrikethrough != 0 {
				style += ";text-decoration:line-through"
			} else if cell.Style.Underline != 0 || cell.Link.URL != "" {
				style += ";text-decoration:underline"
			}
			fmt.Fprintf(&b, `<i style="%s">%s</i>`, style, html.EscapeString(cell.Content))
		}
	}
	if !e.CursorHidden() {
		p := e.CursorPosition()
		fmt.Fprintf(&b, `<i style="left:%dpx;top:%dpx;width:%dpx;background:%s;opacity:.75"></i>`, p.X*cellWidth, p.Y*cellHeight, cellWidth, foreground)
	}
	return b.String()
}

func cssColor(c color.Color) string {
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}
