package local

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/featuretest"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// The test program installs components too, started again with this word.
const installWord = "run-installer"

func TestMain(m *testing.M) {
	if len(os.Args) == 5 && os.Args[1] == installWord {
		for _, f := range featuretest.All(os.Args[2], os.Args[3]) {
			if f.Info().ID == os.Args[4] && installs.New(filepath.Join(os.Args[3], "installs"), nil, nil).Run(context.Background(), f) == nil {
				os.Exit(0)
			}
		}
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func withComponents(t *testing.T, size, rate int) Options {
	t.Helper()
	o := home(t)
	server, file := featuretest.Serve(size, rate)
	t.Cleanup(server.Close)
	raw, _ := json.Marshal(file)
	t.Setenv(featuretest.Variable, string(raw))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	o.Features = featuretest.All(o.ConfigDir, o.DataDir)
	o.Installs = installs.New(filepath.Join(o.DataDir, "installs"), []string{self, installWord, o.ConfigDir, o.DataDir}, nil)
	return o
}

func TestAComponentIsInstalledWhileAConversationIsOpen(t *testing.T) {
	o := withComponents(t, 400_000, 400_000)
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("Nothing yet."),
		says("Opening.", call("CallTool", m{"name": "OpenPage", "arguments": m{"what": "a page"}})),
		{"text": "It is open.", "expect": "OpenPage has done a page"},
		says("It is gone."),
	}}}, tui.StartRequest{})
	p.send("hello")
	p.ended()
	if err := p.InstallComponent(p.ctx(), "browser"); err != nil {
		t.Fatal(err)
	}
	if err := p.InstallComponent(p.ctx(), "browser"); err != nil {
		t.Fatal("asking twice is no mistake:", err)
	}
	moving := until(p, func(e tui.InstallsChanged) bool { return len(e.Running) == 1 && e.Running[0].Progress.Done > 0 })
	if r := moving.Running[0]; r.Title != "Browser" || r.Progress.Total < 400_000 {
		t.Fatalf("%+v", r)
	}
	if n := until[tui.Notice](p, nil); n.Text != "Browser is installed. The agent can use it now." {
		t.Fatalf("%+v", n)
	}
	until(p, func(e tui.InstallsChanged) bool { return len(e.Running) == 0 })
	p.send("open a page")
	if e := p.ended(); e.Err != "" {
		t.Fatal(e.Err)
	}
	requests := p.requests()
	if strings.Contains(requests[0], "OpenPage") || !strings.Contains(requests[1], "Opens a page in the browser.") {
		t.Fatal("the tool was not announced when it came")
	}

	if err := p.RemoveComponent(p.ctx(), "browser"); err != nil {
		t.Fatal(err)
	}
	if p.tools.of("OpenPage") != nil || p.tools.of("Schedule") == nil {
		t.Fatal("the tools are not those that are there")
	}
	for _, c := range p.Components(p.ctx()) {
		if c.ID == "browser" && (c.State.Condition != feature.Missing || c.Install.State != "") {
			t.Fatalf("%+v", c)
		}
	}
}

func TestAConversationThatCannotTakeANewToolSaysSo(t *testing.T) {
	o := withComponents(t, 10, 0)
	if err := (feature.Config{Dir: o.ConfigDir}).Set(feature.Service, feature.Enabled, false); err != nil {
		t.Fatal(err)
	}
	p, _ := start(t, o, m{"replies": m{"main": []m{}}}, tui.StartRequest{})
	if err := p.InstallComponent(p.ctx(), "browser"); err != nil {
		t.Fatal(err)
	}
	if n := until[tui.Notice](p, nil); !strings.HasPrefix(n.Text, "Browser is installed. The agent can use it from the next conversation") {
		t.Fatalf("%+v", n)
	}
	if err := p.SetComponent(p.ctx(), feature.Service, feature.Enabled, true); err != nil {
		t.Fatal(err)
	}
	if n := until[tui.Notice](p, nil); !strings.HasPrefix(n.Text, "Background service is on. The agent can use it from the next") {
		t.Fatalf("%+v", n)
	}
}

func TestAnInstallationThatFailsIsTold(t *testing.T) {
	o := withComponents(t, 10, 0)
	t.Setenv(featuretest.Variable, `{"URL":"http://127.0.0.1:1/x"}`)
	p := launch(t, o, m{"replies": m{}})
	if err := p.InstallComponent(p.ctx(), "browser"); err != nil {
		t.Fatal(err)
	}
	if n := until[tui.Notice](p, nil); n.Level != tui.NoticeWarning || !strings.Contains(n.Text, "Browser was not installed: ") || !strings.Contains(n.Text, "no checksum") {
		t.Fatalf("%+v", n)
	}
}
