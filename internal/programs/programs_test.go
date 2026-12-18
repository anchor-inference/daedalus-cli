//go:build unix

package programs

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// TestMain is also a small server, for the programs of the tests: serve PORT [PATH that is unwell].
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		fmt.Println("listening")
		fmt.Println(http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.NotFoundHandler()))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// agent is the tool of one conversation, with a service in this process.
type agent struct {
	t    *testing.T
	box  feature.Toolbox
	told chan Told
	news chan []service.News
	// end stops the service as a person does.
	end func()
}

func begin(t *testing.T, dir string) *agent {
	t.Helper()
	t.Setenv(auth.EnvStore, "file")
	client := service.NewClient(dir, dir, "1.0.0")
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	store, err := auth.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	keeper := NewKeeper(secrets.New(dir, store, nil))
	keeper.pause = 10 * time.Millisecond
	go func() {
		ended <- service.Run(ctx, service.Options{Place: client.Place, Version: "1.0.0", Exe: client.Exe, Parts: []service.Part{keeper}})
	}()
	stopped := false
	a := &agent{t: t, told: make(chan Told, 10), news: make(chan []service.News, 10)}
	a.end = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(a.end)
	a.until("the service answers", func() bool { return client.Ask(t.Context(), "status", nil, nil) == nil })
	client.Attach(ctx, service.Terminal{News: func(n []service.News) { a.news <- n }, Take: func(method string, params json.RawMessage) bool {
		var told Told
		_ = json.Unmarshal(params, &told)
		a.told <- told
		return told.Session == "here"
	}}, func(err error) { t.Error(err) })
	a.until("the terminal is known", func() bool {
		var s service.Status
		return client.Ask(t.Context(), "status", nil, &s) == nil && s.Terminals == 1
	})
	box, err := New(client, dir).Tools(feature.Session{Cwd: dir, ID: func() string { return "here" }, Env: map[string]string{"TOKEN": "hush-hush-hush-hush"}})
	if err != nil {
		t.Fatal(err)
	}
	a.box = box
	return a
}

func (a *agent) until(what string, so func() bool) {
	a.t.Helper()
	for end := time.Now().Add(15 * time.Second); !so(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			a.t.Fatal("it never came to this: " + what)
		}
	}
}

// call uses the tool; input is given as it comes from a model.
func (a *agent) call(input string) (string, bool) {
	a.t.Helper()
	var in map[string]any
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		a.t.Fatal(err)
	}
	p, err := a.box.Prepare("1", Tool, in)
	if err != nil {
		return err.Error(), true
	}
	r := p.Run(a.t.Context())
	return r.Text, r.IsError
}

func (a *agent) says(input string, failed bool, parts ...string) {
	a.t.Helper()
	text, bad := a.call(input)
	if bad != failed {
		a.t.Errorf("%s: failed is %v: %s", input, bad, text)
	}
	for _, part := range parts {
		if !strings.Contains(text, part) {
			a.t.Errorf("%s: %q is missing in: %s", input, part, text)
		}
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestADevelopmentServer(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, port := t.TempDir(), freePort(t)
	a := begin(t, dir)
	start := fmt.Sprintf(`{"action":"start","name":"dev","command":"'%s' serve","port":%d,"health":"/health"}`, exe, port)
	url := fmt.Sprintf("http://localhost:%d", port)
	a.says(start, false, "dev: running", url)
	if text, _ := a.call(`{"action":"status"}`); strings.Contains(text, "answer") {
		t.Error("it answers, and this is said:", text)
	}
	a.says(start, true, "listens on port")
	a.says(`{"action":"start","name":"dev","command":"sleep 100"}`, true, "runs already")
	a.says(`{"action":"log","name":"dev"}`, false, "listening")
	a.says(`{"action":"restart","name":"dev"}`, false, "running", url)

	// A service that ends takes it along, and the next one starts it again.
	a.end()
	if taken(port) {
		t.Fatal("it runs after the service was stopped")
	}
	b := begin(t, dir)
	b.until("it answers again", func() bool { return taken(port) })
	b.says(`{"action":"stop","name":"dev"}`, false, "dev is stopped")
	if taken(port) {
		t.Error("it answers after its end")
	}
	b.says(`{"action":"status","name":"dev"}`, false, "dev: stopped")
	b.says(`{"action":"remove","name":"dev"}`, false, "forgotten")
	b.says(`{"action":"status"}`, false, "No program")
	b.says(`{"action":"log","name":"dev"}`, true, "there is no program")
}

func TestWhatFails(t *testing.T) {
	dir := t.TempDir()
	a := begin(t, dir)
	t.Run("at once, and what it printed is the answer", func(t *testing.T) {
		a.says(`{"action":"start","name":"wrong","command":"echo no such thing, $TOKEN; exit 4"}`, true, "ended at once (exit code 4)", "no such thing")
		if text, _ := a.call(`{"action":"log","name":"wrong"}`); strings.Contains(text, "hush-hush") {
			t.Error("a secret is in the output:", text)
		}
	})
	t.Run("once, and it is started again", func(t *testing.T) {
		a.says(`{"action":"start","name":"shaky","command":"test -f been && sleep 100; touch been; sleep 2; exit 1"}`, false, "running")
		a.until("it runs again", func() bool {
			text, _ := a.call(`{"action":"status","name":"shaky"}`)
			return strings.Contains(text, "running") && strings.Contains(text, "started again 1×")
		})
	})
	t.Run("again and again, and is given up", func(t *testing.T) {
		a.says(`{"action":"start","name":"hopeless","command":"test -f tried || { touch tried; sleep 2; }; echo oh no; exit 1"}`, false, "running")
		select {
		case told := <-a.told:
			if told.Program != "hopeless" || !strings.Contains(told.Text, "is not started again: exit code 1; it was started again 5 times in a row") || !strings.Contains(told.Last, "oh no") {
				t.Errorf("%+v", told)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("nobody is told")
		}
		a.says(`{"action":"status","name":"hopeless"}`, false, "failed: exit code 1")
	})
	t.Run("without a restart that was not wanted", func(t *testing.T) {
		a.says(`{"action":"start","name":"once","command":"sleep 2; exit 2","restart":false}`, false, "running")
		if told := <-a.told; told.Program != "once" {
			t.Errorf("%+v", told)
		}
	})
}

// A command gets the secret it names each time it starts, and what is kept of it names only the variable.
func TestAProgramWithASecret(t *testing.T) {
	const value = "a-value-nobody-sees"
	dir := t.TempDir()
	a := begin(t, dir)
	store, err := auth.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.New(dir, store, nil).Set(secrets.Secret{Name: "db"}, value); err != nil {
		t.Fatal(err)
	}
	a.says(`{"action":"start","name":"x","command":"test ${#DAE_SECRET_DB} = 19 && echo it has it && sleep 100"}`, false, "running")
	a.says(`{"action":"log","name":"x"}`, false, "it has it")
	a.says(`{"action":"restart","name":"x"}`, false, "running")
	if kept, err := os.ReadFile(service.At(dir).File(file)); err != nil || strings.Contains(string(kept), value) {
		t.Errorf("%s, %v", kept, err)
	}
	a.says(`{"action":"start","name":"y","command":"echo $DAE_SECRET_OTHER"}`, true, "no secret other")
}

func TestWhatCannotBeStarted(t *testing.T) {
	a := begin(t, t.TempDir())
	for input, says := range map[string]string{
		`{"action":"start","name":"a b","command":"true"}`:                  "the name is",
		`{"action":"start","name":"../x","command":"true"}`:                 "the name is",
		`{"action":"start","name":"x"}`:                                     "command is missing",
		`{"action":"start","command":"true"}`:                               "which program",
		`{"action":"start","name":"x","command":"true","folder":"nowhere"}`: "there is no folder",
		`{"action":"start","name":"x","command":"true","health":"/up"}`:     "needs the port",
		`{"action":"kill","name":"x"}`:                                      "no action",
	} {
		a.says(input, true, says)
	}
}

// The rules see the command, and the folder it runs in when that is another than the conversation's.
func TestWhatTheRulesJudge(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := begin(t, dir)
	for input, want := range map[string]string{
		`{"action":"start","name":"x","command":"npm run dev"}`:                "npm run dev",
		`{"action":"start","name":"x","command":"npm run dev","folder":"web"}`: "web",
	} {
		var in map[string]any
		_ = json.Unmarshal([]byte(input), &in)
		p, err := a.box.Prepare("1", Tool, in)
		if err != nil || p.Call.ReadOnly || !strings.Contains(p.Call.Command, "npm run dev") || !strings.Contains(p.Call.Command, want) {
			t.Errorf("%s: %+v, %v", input, p, err)
		}
	}
	a.says(`{"action":"start","name":"x","command":"sleep 100"}`, false, "running")
	p, err := a.box.Prepare("1", Tool, map[string]any{"action": "restart", "name": "x"})
	if err != nil || p.Call.Command != "sleep 100" {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestALogIsCut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("0123456789\n", maxLog/11+10)), 0o600); err != nil {
		t.Fatal(err)
	}
	cut(path)
	b, err := os.ReadFile(path)
	if err != nil || len(b) > maxLog/2 || len(b) < maxLog/3 || !strings.HasPrefix(string(b), "0123456789\n") {
		t.Errorf("%d bytes, %v", len(b), err)
	}
}

// The shell of a program is killed and the server below it lives on: it has to make room for the next.
func TestWhatACrashedProgramLeavesIsEnded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a program's shell is asked for by its number in a Unix way")
	}
	dir := t.TempDir()
	a := begin(t, dir)
	a.says(`{"action":"start","name":"dev","command":"echo $$ > shell; sleep 300 & echo $! > child; wait"}`, false, "dev: running")
	number := func(name string) int {
		n := 0
		a.until(name, func() bool {
			raw, _ := os.ReadFile(filepath.Join(dir, name))
			n, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			return n > 0
		})
		return n
	}
	shell, child := number("shell"), number("child")
	if p, err := os.FindProcess(shell); err != nil || p.Kill() != nil {
		t.Fatal("no shell", err)
	}
	a.until("its child has ended", func() bool { return exec.Command("kill", "-0", strconv.Itoa(child)).Run() != nil })
}
