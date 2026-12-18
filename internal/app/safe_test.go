package app

import (
	"bytes"
	"testing"
)

func TestNoControlCharacterReachesTheTerminal(t *testing.T) {
	var out bytes.Buffer
	n, err := Safe(&out).Write([]byte("дa\x1b]52;c;eA==\x07\r\n\tок\u009b2J\n"))
	if want := "дa]52;c;eA==\n\tок2J\n"; out.String() != want || err != nil || n != 27 {
		t.Errorf("%d %v %q", n, err, out.String())
	}
}
