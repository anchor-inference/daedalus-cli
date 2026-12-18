package app

import (
	"io"
	"strings"
)

// Safe is a terminal that gets text and no control characters. What the agent says may quote a file
// or a page, and an escape sequence in it could retitle the window, fill the clipboard or draw over
// what is on the screen. What follows the escape stays, to be seen.
func Safe(w io.Writer) io.Writer { return safe{w} }

type safe struct{ w io.Writer }

func (s safe) Write(p []byte) (int, error) {
	text := strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 {
			return -1
		}
		return r
	}, string(p))
	if _, err := io.WriteString(s.w, text); err != nil {
		return 0, err
	}
	return len(p), nil
}
