//go:build unix

package detached

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAProgramOutOfReach(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Start(Spec{Argv: []string{"/bin/sh", "-c", "echo $X; exit 3"}, Env: []string{"X=one", "X=two"}, Out: out})
	_ = out.Close()
	if err != nil {
		t.Fatal(err)
	}
	exit, err := p.Wait(t.Context())
	if err != nil || !exit.Known || exit.Code != 3 || exit.OK() || exit.String() != "exit code 3" {
		t.Errorf("%+v, %v", exit, err)
	}
	if got, _ := os.ReadFile(path); string(got) != "two\n" {
		t.Errorf("%q", got)
	}
	if p.Alive() {
		t.Error("it is alive after its end")
	}
}

// Ending one takes what it started along, also what does not listen to the first word.
func TestEndTakesTheWholeGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child")
	p, err := Start(Spec{Argv: []string{"/bin/sh", "-c", `(trap '' TERM; echo > "$F"; while :; do sleep 0.1; done) & wait`}, Env: append(os.Environ(), "F="+path)})
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("it did not start")
		}
	}
	go func() { _, _ = p.Wait(context.Background()) }()
	began := time.Now()
	p.End(300 * time.Millisecond)
	if took := time.Since(began); took < 300*time.Millisecond {
		t.Errorf("no time to end by itself: %s", took)
	}
	for end := time.Now().Add(5 * time.Second); groupAlive(p.Pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("something of it goes on")
		}
	}
}

// A pid somebody else has by now is not the program that was started.
func TestAPidGivenAwayAgain(t *testing.T) {
	self := Self()
	if !self.Alive() {
		t.Fatal("this process is not alive")
	}
	other := Process{Pid: self.Pid, Mark: self.Mark + "0"}
	if other.Alive() {
		t.Error("another process is taken for it")
	}
	other.End(time.Second) // would end this test
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := self.Wait(ctx); err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Error(err)
	}
}
