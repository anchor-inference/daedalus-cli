package browser

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

func TestEveryBuildIsWhole(t *testing.T) {
	for _, system := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64"} {
		b := builds[system]
		if b.version != version || !strings.Contains(b.file.URL, "/"+version+"/") || len(b.file.SHA256) != 64 || b.file.Size < 100_000_000 || b.program == "" {
			t.Errorf("%s: %+v", system, b)
		}
	}
}

func TestWhatTheComponentSaysOfItself(t *testing.T) {
	if unusable() != "" {
		t.Skip(unusable())
	}
	dir := t.TempDir()
	f := Feature{Config: feature.Config{Dir: filepath.Join(dir, "config")}, DataDir: filepath.Join(dir, "data")}
	if s := f.State(t.Context()); s.Condition != feature.Missing && s.Condition != feature.Unavailable {
		t.Errorf("before it is installed: %+v", s)
	}
	if err := f.Set(t.Context(), "browser", own); err != nil {
		t.Fatal(err)
	}
	b, err := ownBuild()
	if err != nil {
		t.Skip(err)
	}
	if s := f.State(t.Context()); s.Condition != feature.Broken || !strings.Contains(s.Text, "not downloaded") {
		t.Errorf("chosen and not there: %+v", s)
	}
	if f.Info().Size != b.file.Size {
		t.Error("the size of the download is not told")
	}
	// After an update of dae the Chromium of the one before goes on working.
	program := filepath.Join(f.builds(), "1.2.3.4", filepath.FromSlash(b.program))
	_ = os.MkdirAll(filepath.Dir(program), 0o700)
	if err := os.WriteFile(program, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, v := f.ownProgram(); got != program || v != "1.2.3.4" {
		t.Errorf("an older one: %q %q", got, v)
	}
	if err := f.Set(t.Context(), "window", "yes"); err == nil {
		t.Error("a switch took a text")
	}
	if err := f.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s := f.State(t.Context()); s.Condition == feature.Broken || f.which() != "" {
		t.Errorf("after it was removed: %+v", s)
	}
	if _, err := os.Stat(f.dir()); !os.IsNotExist(err) {
		t.Error("files were left")
	}
}

func TestTheSandboxIsAllowedForThisProgramAlone(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has it")
	}
	f := Feature{DataDir: t.TempDir()}
	_ = os.MkdirAll(f.builds(), 0o700)
	if f.sandboxAllowed() {
		t.Skip("this system does not ask for it")
	}
	script, err := os.ReadFile(f.allowScript())
	if err != nil || !strings.Contains(string(script), `"`+f.builds()+`/*/chrome-linux*/chrome"`) || strings.Contains(string(script), "sysctl") {
		t.Errorf("%v\n%s", err, script)
	}
}

func TestInstallingTakesTheBrowserThatIsHere(t *testing.T) {
	found := chromium.Find()
	if len(found) == 0 {
		t.Skip("no Chromium here")
	}
	dir := t.TempDir()
	f := Feature{Config: feature.Config{Dir: filepath.Join(dir, "config")}, DataDir: filepath.Join(dir, "data")}
	if err := f.Install(t.Context(), func(p feature.Progress) { t.Log(p.Step) }); err != nil {
		t.Fatal(err)
	}
	if s := f.State(t.Context()); s.Condition != feature.Ready || f.which() != found[0].ID {
		t.Errorf("%+v %s", s, f.which())
	}
	if left, _ := os.ReadDir(f.temps()); len(left) > 0 {
		t.Errorf("the trial left %v", left)
	}
}

func TestAddresses(t *testing.T) {
	for in, want := range map[string]string{
		"localhost:3000": "http://localhost:3000", ":8080/a": "http://localhost:8080/a", "127.0.0.1": "http://127.0.0.1", "[::1]:5000": "http://[::1]:5000",
		"app.localhost/x": "http://app.localhost/x", "example.com": "https://example.com", "example.com:8443/a": "https://example.com:8443/a", "HTTP://Example.com": "http://Example.com",
		"file:///etc/passwd": "", "/etc/passwd": "", "javascript:alert(1)": "", "data://x": "", "": "",
	} {
		if got, err := address(in); got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
}

func TestStepsAreReadWithPatience(t *testing.T) {
	box := newToolbox(Feature{}, feature.Session{Cwd: t.TempDir()})
	one := func(m map[string]any) step {
		t.Helper()
		s, err := box.steps(m)
		if err != nil || len(s) != 1 {
			t.Fatalf("%v: %v", m, err)
		}
		return s[0]
	}
	if s := one(map[string]any{"action": "fill", "ref": "[ref=e4]", "value": "x"}); s.Action != "type" || s.Ref != "e4" || s.Text != "x" {
		t.Errorf("%+v", s)
	}
	if s := one(steps(map[string]any{"action": "press", "key": "Enter"})); s.Keys != "Enter" {
		t.Errorf("%+v", s)
	}
	if s := one(steps(map[string]any{"action": "wait", "text": "Done", "seconds": 1000.0})); s.waitFor != "text" || s.wait != maxWait {
		t.Errorf("%+v", s)
	}
	for _, bad := range []map[string]any{{}, steps(), steps(map[string]any{"action": "dance"}), steps(map[string]any{"action": "dialog"}), steps(map[string]any{"action": "wait", "for": "url"}), {"steps": []any{"click"}}} {
		if _, err := box.steps(bad); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
}
