package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/featuretest"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
	"github.com/anchor-inference/daedalus-cli/internal/features"
)

func fakeComponents() {
	makeFeatures = func(p features.Places) []feature.Feature { return featuretest.All(p.ConfigDir, p.DataDir) }
}

// withComponents is a machine alone whose components are made up, one of them size bytes long and
// coming at rate bytes a second.
func withComponents(t *testing.T, size, rate int, replies ...m) string {
	t.Helper()
	root := alone(t, replies...)
	server, file := featuretest.Serve(size, rate)
	t.Cleanup(server.Close)
	raw, _ := json.Marshal(file)
	t.Setenv(featuretest.Variable, string(raw))
	before := makeFeatures
	fakeComponents()
	t.Cleanup(func() { makeFeatures = before })
	return root
}

// component is what `status --json` says of one.
func component(t *testing.T, id string) componentRow {
	t.Helper()
	_, out, errOut := dae(t, "", "components", "status", id, "--json")
	var r componentRow
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err, out, errOut)
	}
	return r
}

func installedIn(t *testing.T, id string, within time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		r := component(t, id)
		if r.State == "ready" {
			return
		}
		if time.Now().After(deadline) || r.State != "installing" {
			t.Fatalf("%+v %+v", r, r.Install)
		}
	}
}

func TestComponentsFromTheCommandLine(t *testing.T) {
	withComponents(t, 600_000, 600_000)
	code, out, errOut := dae(t, "", "components")
	if code != 0 || !strings.Contains(out, "browser  missing") || !strings.Contains(out, "service  ready") {
		t.Fatal(code, out, errOut)
	}
	var rows []componentRow
	if _, out, _ = dae(t, "", "components", "list", "--json"); json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 4 || rows[1].Size == 0 {
		t.Fatal(out)
	}
	if code, out, _ = dae(t, "", "components", "status", "browser"); code != 1 || out != "Browser: missing\n" {
		t.Fatal(code, out)
	}

	if code, out, errOut = dae(t, "", "components", "install", "browser", "--background"); code != 0 || !strings.Contains(out, "is being installed") {
		t.Fatal(code, out, errOut)
	}
	if r := component(t, "browser"); r.State != "installing" || r.Install.PID == os.Getpid() {
		t.Fatalf("%+v", r)
	}
	// Another one looks on until it is done.
	if code, out, errOut = dae(t, "", "components", "install", "browser"); code != 0 || !strings.Contains(out, "already") || !strings.HasSuffix(out, "Browser is installed.\n") {
		t.Fatal(code, out, errOut)
	}
	if code, out, _ = dae(t, "", "components", "status", "browser"); code != 0 || !strings.Contains(out, "enabled  on   Enabled") {
		t.Fatal(code, out)
	}

	if code, _, errOut = dae(t, "", "components", "remove", "browser"); code != app.ExitUsage || !strings.Contains(errOut, "--yes") {
		t.Fatal(code, errOut)
	}
	if code, out, errOut = dae(t, "", "components", "remove", "browser", "--yes"); code != 0 || component(t, "browser").State != "missing" {
		t.Fatal(code, out, errOut)
	}
	// And here, step by step.
	if code, out, errOut = dae(t, "", "components", "install", "browser"); code != 0 || out != "Downloading Chromium…\nUnpacking…\nBrowser is installed.\n" {
		t.Fatalf("%d %q %s", code, out, errOut)
	}
}

func TestAnInstallationIsCancelledFromTheCommandLine(t *testing.T) {
	withComponents(t, 3_000_000, 500_000)
	if code, _, errOut := dae(t, "", "components", "install", "--background", "browser"); code != 0 {
		t.Fatal(errOut)
	}
	if code, _, errOut := dae(t, "", "components", "cancel", "browser"); code != 0 {
		t.Fatal(errOut)
	}
	deadline := time.Now().Add(10 * time.Second)
	for component(t, "browser").Install.State != installs.Cancelled {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", component(t, "browser").Install)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code, _, _ := dae(t, "", "components", "cancel", "browser"); code != app.ExitFailed {
		t.Fatal("nothing was there to cancel")
	}
}

func TestComponentSettingsFromTheCommandLine(t *testing.T) {
	withComponents(t, 10, 0)
	for _, c := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"speech", "enabled", "on"}, 0, ""},
		{[]string{"speech", "language", "de"}, 0, ""},
		{[]string{"speech", "language", "xx"}, app.ExitUsage, "auto, en, de, ru"},
		{[]string{"speech", "seconds", "-5"}, app.ExitUsage, "from 5 to 300"},
		{[]string{"speech", "seconds"}, app.ExitUsage, "a value"},
		{[]string{"speech", "key", "sk-secret"}, app.ExitUsage, "is a secret"},
		{[]string{"speech", "test"}, app.ExitFailed, "no microphone"},
		{[]string{"speech", "volume", "3"}, app.ExitUsage, "no setting"},
		{[]string{"browser", "enabled", "off"}, app.ExitFailed, "not installed"},
		{[]string{"nothing", "enabled", "off"}, app.ExitUsage, "there are service, browser"},
		{[]string{"service", "enabled", "off"}, app.ExitUsage, "dictation while another window is in front"},
		{[]string{"service", "enabled", "off", "--yes"}, 0, "dictation while another window is in front"},
	} {
		code, out, errOut := dae(t, "", append([]string{"components", "set"}, c.args...)...)
		if code != c.code || !strings.Contains(errOut, c.says) || strings.Contains(out+errOut, "sk-secret") {
			t.Errorf("%v: exit %d, %q, %q", c.args, code, out, errOut)
		}
	}
	if r := component(t, "service"); r.State != "off" {
		t.Errorf("%+v", r)
	}
	if r := component(t, "speech"); r.Settings[1].Value != "de" || r.State != "ready" {
		t.Errorf("%+v", r)
	}
	if code, _, errOut := dae(t, "sk-secret\n", "components", "set", "speech", "key"); code != 0 {
		t.Error(code, errOut)
	}
	for _, args := range [][]string{{"install"}, {"install", "nothing"}, {"install", "a", "b"}, {"fly"}, {"list", "x"}, {"status", "--what"}} {
		if code, _, _ := dae(t, "", append([]string{"components"}, args...)...); code != app.ExitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestSetupWithStandardSettings(t *testing.T) {
	withComponents(t, 10, 0, says("hello"))
	dae(t, "", "components", "set", "service", "enabled", "off", "--yes")
	code, out, errOut := dae(t, "1\n1\n", "setup")
	if code != 0 || !strings.Contains(out, "Keep ") || !strings.Contains(out, "Standard settings") || !strings.Contains(out, "Left out until you want it: Browser, Dictation.") {
		t.Fatal(code, out, errOut)
	}
	if component(t, "service").State != "ready" || component(t, "browser").State != "missing" {
		t.Fatal("the settings are not the standard ones")
	}
}

func TestSetupComponentByComponent(t *testing.T) {
	withComponents(t, 10, 0, says("hello"))
	// Yourself; the service off; the browser and the dictation.
	code, out, errOut := dae(t, "1\n2\n2\n1 2\n\n", "setup")
	if code != 0 || !strings.Contains(out, "Without it you lose\n  · dictation while another window is in front") || !strings.Contains(out, "Browser is being installed in the background") {
		t.Fatal(code, out, errOut)
	}
	installedIn(t, "browser", 20*time.Second)
	if component(t, "service").State != "off" || component(t, "speech").State != "ready" {
		t.Fatal("the answers were not kept")
	}
	// Left in the middle, nothing is changed.
	if code, _, _ = dae(t, "1\n2\n1\n2\n", "setup"); code != app.ExitFailed || component(t, "service").State != "off" || component(t, "speech").State != "ready" {
		t.Fatal(code, component(t, "service"), component(t, "speech"))
	}
}

func TestWithoutAServiceItsQuestionIsLeftOut(t *testing.T) {
	withComponents(t, 10, 0, says("hello"))
	all := makeFeatures
	makeFeatures = func(p features.Places) []feature.Feature { return all(p)[1:] }
	if code, out, errOut := dae(t, "1\n2\n\n", "setup"); code != 0 || strings.Contains(out, "in the background?") {
		t.Fatal(code, out, errOut)
	}
	makeFeatures = func(features.Places) []feature.Feature { return nil }
	if code, out, errOut := dae(t, "1\n", "setup"); code != 0 || strings.Contains(out, "Standard settings") {
		t.Fatal(code, out, errOut)
	}
}

func TestNobodyIsAskedHeadless(t *testing.T) {
	withComponents(t, 10, 0, says("hello"))
	if code, out, errOut := dae(t, "", "-p", "hi"); code != 0 || out != "hello\n" || errOut != "" {
		t.Fatal(code, out, errOut)
	}
}

// program is dae as it is built, with made-up components and with nobody's answers in its way.
func program(t *testing.T, root string) string {
	t.Helper()
	binary := filepath.Join(filepath.Dir(root), "dae")
	_, file, _, _ := runtime.Caller(0)
	build := exec.Command("go", "build", "-tags", "fakecomponents", "-o", binary, ".")
	build.Dir = filepath.Dir(file)
	build.Env = append(os.Environ(), "HOME="+realHome, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return binary
}

func onATerminal(t *testing.T, env []string, command ...string) (*screen, *exec.Cmd) {
	t.Helper()
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env = append(append(os.Environ(), "TERM=xterm-256color"), env...)
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = f.Close() })
	s := &screen{t: t, f: f}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := f.Read(buf)
			s.mu.Lock()
			s.seen.Write(buf[:n])
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return s, cmd
}

// The whole way of a person: a first start, the setup with a download, the conversation where it goes on,
// the terminal closed in the middle, and the component there afterwards.
func TestAnInstallationOutlivesItsTerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the terminal of this test is a Unix one")
	}
	root := withComponents(t, 3_000_000, 1_000_000, says("hello"))
	served(t) // which the second terminal starts
	binary := program(t, root)
	s, cmd := onATerminal(t, nil, binary, "setup")
	s.wait("Keep ")
	s.send("1")
	s.wait("recommended")
	s.send("2")
	s.wait("background?")
	s.send("1")
	s.wait("MB;")
	s.send(" \r")
	s.wait("That is all")
	_ = cmd.Wait()

	s, cmd = onATerminal(t, []string{"CI="}, binary)
	s.wait("trust?")
	s.send("1\r")
	s.wait("Installing")
	s.send("/components browser\r")
	s.wait("MB of")
	_ = s.f.Close() // the terminal is closed
	_ = cmd.Wait()
	if r := component(t, "browser"); r.State != "installing" {
		t.Fatalf("it ended with the terminal: %+v %+v", r, r.Install)
	}
	installedIn(t, "browser", 30*time.Second)
}

// The questions of a first start are for a person; a build server has none, whatever it looks like.
func TestAFirstStartOnABuildServerAsksNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the terminal of this test is a Unix one")
	}
	root := withComponents(t, 10, 0)
	binary := program(t, root)
	if err := os.MkdirAll(os.Getenv(config.EnvConfigDir), 0o700); err != nil {
		t.Fatal(err)
	}
	s, _ := onATerminal(t, []string{"CI="}, binary)
	s.wait("trust?")
	s.send("1\r")
	s.wait("Where do the models come from?")
	s, cmd := onATerminal(t, []string{"CI=true"}, binary)
	s.wait("no model provider")
	if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != app.ExitAuth || slices.Contains(strings.Fields(s.text()), "come") {
		t.Fatal(err, s.text())
	}
}
