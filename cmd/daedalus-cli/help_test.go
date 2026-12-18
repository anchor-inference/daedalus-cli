package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestEveryCommandAnswersHelp(t *testing.T) {
	for _, command := range commandNames {
		var out, errs bytes.Buffer
		if code := run([]string{command, "--help"}, strings.NewReader(""), &out, &errs); code != 0 || out.Len() == 0 || errs.Len() > 0 {
			t.Errorf("%s --help: exit %d, %d bytes, and on stderr %q", command, code, out.Len(), errs.String())
		}
	}
}
