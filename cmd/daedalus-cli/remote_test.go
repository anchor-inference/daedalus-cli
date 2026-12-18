package main

import (
	"flag"
	"testing"
)

func TestRemoteControlFlagTakesANameOrNone(t *testing.T) {
	for _, c := range []struct {
		args       []string
		set        bool
		name, rest string
	}{
		{args: []string{"fix it"}, rest: "fix it"},
		{args: []string{"--rc"}, set: true},
		{args: []string{"--rc", "-c"}, set: true},
		{args: []string{"--remote-control", "Nightly", "fix it"}, set: true, name: "Nightly", rest: "fix it"},
		{args: []string{"fix it", "--rc"}, set: true, rest: "fix it"},
	} {
		fs := flag.NewFlagSet("", flag.ContinueOnError)
		var remote optional
		fs.Var(&remote, "rc", "")
		fs.Var(&remote, "remote-control", "")
		fs.Bool("c", false, "")
		if err := fs.Parse(permute(fs, c.args)); err != nil {
			t.Fatal(err)
		}
		if (remote.value != nil) != c.set || c.set && *remote.value != c.name || fs.Arg(0) != c.rest {
			t.Errorf("%q: %v, rest %q", c.args, remote.value, fs.Args())
		}
	}
}
