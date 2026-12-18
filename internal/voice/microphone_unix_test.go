//go:build unix && !darwin

package voice

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// recorderIs puts a program in the place of those that record.
func recorderIs(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, name := range []string{"SSH_CONNECTION", "SSH_TTY", "PULSE_SERVER"} {
		t.Setenv(name, "")
	}
}

func TestFromTheRecorderToTheWords(t *testing.T) {
	f := installed(t)
	sound := filepath.Join(t.TempDir(), "sound")
	if err := os.WriteFile(sound, wav(append(tone(time.Second), quiet(time.Second)...))[44:], 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"parec", "pw-record", "arecord"} {
		recorderIs(t, name, `[ "$1" = --help ] && echo --raw && exit
trap 'exit 1' TERM
/bin/cat "`+sound+`"
while :; do /bin/sleep 0.02; done`)
		t.Setenv(engineSays, "from the recorder")
		l := f.Listen(t.Context()).(*listening)
		until(t, l, "understood", func(h Heard) bool { return h.Text != "" })
		l.Finish()
		if h := until(t, l, "done", done); h.Err != nil || h.Text != "from the recorder" {
			t.Errorf("%s: %+v", name, h)
		}
	}
}

func TestARecorderThatDoesNotListenIsEnded(t *testing.T) {
	recorderIs(t, "parec", "trap '' TERM\nwhile :; do /bin/sleep 0.05; echo aaaaaaaa; done")
	l := New(t.TempDir(), t.TempDir()).Listen(t.Context()).(*listening)
	until(t, l, "open", func(h Heard) bool { return h.Stage == Hearing })
	l.Cancel()
	until(t, l, "done", done)
}

func TestARecorderThatFailsSaysWhy(t *testing.T) {
	recorderIs(t, "parec", "echo 'Connection refused' >&2; exit 1")
	f := New(t.TempDir(), t.TempDir())
	if h := until(t, f.Listen(t.Context()).(*listening), "done", done); h.Err == nil || !strings.Contains(h.Err.Error(), "Connection refused") {
		t.Errorf("%+v", h)
	}
	t.Setenv("PATH", t.TempDir())
	if h := until(t, f.Listen(t.Context()).(*listening), "done", done); h.Err == nil || !strings.Contains(h.Err.Error(), "pipewire-bin") {
		t.Errorf("%+v", h)
	}
}
