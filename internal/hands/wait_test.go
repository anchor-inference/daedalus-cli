package hands

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWaitForAFileAPortAndAProcess(t *testing.T) {
	r := newRig(t)
	later := func(f func()) { go func() { time.Sleep(400 * time.Millisecond); f() }() }

	later(func() { _ = os.WriteFile(filepath.Join(r.dir, "made.txt"), nil, 0o600) })
	has(t, r.call("WaitFor", map[string]any{"path": "made.txt"}), false, "made.txt is there.")

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	has(t, r.call("WaitFor", map[string]any{"port": port, "host": "127.0.0.1"}), false, "accepts connections")

	sleep := exec.Command("sleep", "0.5")
	if runtime.GOOS == "windows" {
		sleep = exec.Command("powershell", "-NoProfile", "-Command", "Start-Sleep 1")
	}
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = sleep.Wait() }()
	has(t, r.call("WaitFor", map[string]any{"pid": sleep.Process.Pid}), false, "is not running any more")

	has(t, r.call("WaitFor", map[string]any{"path": "never.txt", "timeout_seconds": 1}), true, "never.txt did not appear within 1 s")
	if len(r.Jobs()) != 0 {
		t.Errorf("%+v", r.Jobs())
	}
}

func TestWaitForALineOfALog(t *testing.T) {
	r := newRig(t)
	go func() {
		time.Sleep(200 * time.Millisecond)
		path := r.put("server.log", "starting\nlisten")
		time.Sleep(300 * time.Millisecond)
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		_, _ = f.WriteString("ing on 3000\nready\n")
		_ = f.Close()
	}()
	has(t, r.call("WaitFor", map[string]any{"log": "server.log", "pattern": "^listening on (\\d+)"}), false, "server.log: listening on 3000")
	// What was written before counts too.
	has(t, r.call("WaitFor", map[string]any{"log": "server.log", "pattern": "starting"}), false, "server.log: starting")
	has(t, r.call("WaitFor", map[string]any{"log": "server.log"}), true, "pattern is missing")
	has(t, r.call("WaitFor", map[string]any{"log": ".", "pattern": "x"}), true, "folder")
}

func TestWaitForABackgroundCommand(t *testing.T) {
	r := newRig(t)
	bash := func(command string) string {
		return r.call("Bash", map[string]any{"command": command, "run_in_background": true}).Job
	}
	id := bash("echo begun; sleep 1; echo port 80; sleep 30")
	has(t, r.call("WaitFor", map[string]any{"bash_id": id, "pattern": "port"}), false, id+": port 80")
	has(t, r.call("WaitFor", map[string]any{"bash_id": id, "background": true}), true, "you are told of the end")
	has(t, r.call("WaitFor", map[string]any{"bash_id": "bash_99"}), true, "there is no job")

	id = bash("echo last words; exit 3")
	has(t, r.call("WaitFor", map[string]any{"bash_id": id, "pattern": "never"}), true, "printed no line that matches")
	has(t, r.call("WaitFor", map[string]any{"bash_id": id}), true, "last words", "[exit code 3]")
}

func TestALongWaitGoesToTheBackgroundAndTellsOfItsEnd(t *testing.T) {
	r := newRig(t)
	got := r.call("WaitFor", map[string]any{"path": "late.txt", "timeout_seconds": 7200})
	has(t, got, false, "in the background as wait_1, for 120 min")
	if e := <-r.jobs; e.ID != "wait_1" || e.State != JobRunning || e.Command != "wait for late.txt" {
		t.Fatalf("%+v", e)
	}
	r.put("late.txt", "")
	if e := <-r.jobs; e.State != JobExited || e.Known || !strings.Contains(e.Tail, "late.txt is there.") {
		t.Fatalf("%+v", e)
	}

	got = r.call("WaitFor", map[string]any{"path": "later.txt", "timeout_seconds": 1, "background": true})
	<-r.jobs
	if e := <-r.jobs; e.State != JobFailed || *e.ExitCode != 1 || !strings.Contains(e.Tail, "did not appear") {
		t.Fatalf("%+v", e)
	}
	has(t, got, false, "wait_2")

	r.call("WaitFor", map[string]any{"path": "never.txt", "background": true})
	<-r.jobs
	has(t, r.call("KillShell", map[string]any{"shell_id": "wait_3"}), false, "Ended wait_3.")
	if e := <-r.jobs; e.State != JobKilled || !e.Known {
		t.Fatalf("%+v", e)
	}
}

func TestAWaitCanBeSentAwayAndInterrupted(t *testing.T) {
	r := newRig(t)
	done := make(chan Result)
	go func() { done <- r.call("WaitFor", map[string]any{"path": "x"}) }()
	for r.Background() != nil {
		time.Sleep(20 * time.Millisecond)
	}
	has(t, <-done, false, "goes on in the background as wait_1")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	p, err := r.Prepare("c1", "WaitFor", map[string]any{"path": "y"})
	if err != nil {
		t.Fatal(err)
	}
	has(t, p.Run(ctx), true, "interrupted")
}

func TestWaitForNamesOneThingAndWhatItTouches(t *testing.T) {
	r := newRig(t)
	for _, input := range []map[string]any{{}, {"pattern": "x"}, {"port": 1, "path": "x"}, {"port": 70000}, {"pid": -1}, {"log": "x", "pattern": "("}} {
		if _, err := r.Prepare("c1", "WaitFor", input); err == nil {
			t.Errorf("%v was taken", input)
		}
	}
	for _, c := range []struct {
		input    map[string]any
		readOnly bool
		reads    int
	}{
		{map[string]any{"port": 3000}, true, 0},
		{map[string]any{"port": 3000, "host": "127.0.0.2"}, true, 0},
		{map[string]any{"port": 443, "host": "example.com"}, false, 0},
		{map[string]any{"path": "/etc/x"}, false, 1},
		{map[string]any{"log": "/var/log/x", "pattern": "x"}, false, 1},
	} {
		p, err := r.Prepare("c1", "WaitFor", c.input)
		if err != nil || p.Call.ReadOnly != c.readOnly || len(p.Call.Reads) != c.reads {
			t.Errorf("%v: %+v %v", c.input, p, err)
		}
	}
}
