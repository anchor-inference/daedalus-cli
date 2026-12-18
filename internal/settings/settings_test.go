package settings

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func places(t *testing.T) (Places, string) {
	t.Helper()
	root := permission.Real(t.TempDir())
	repo := filepath.Join(root, "home", "repo")
	for _, d := range []string{filepath.Join(repo, ".git", "info"), filepath.Join(repo, "pkg", "a")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return Places{Cwd: filepath.Join(repo, "pkg", "a"), ConfigDir: filepath.Join(root, "conf"), Home: filepath.Join(root, "home"), Trusted: true}, repo
}

func texts(s Settings) string {
	var out []string
	for _, r := range s.Rules {
		out = append(out, string(r.Kind)+" "+r.Text+" "+r.Scope)
	}
	return strings.Join(out, "; ")
}

func TestLayers(t *testing.T) {
	p, repo := places(t)
	put(t, filepath.Join(p.Home, ".claude", "settings.json"), `{"permissions": {"deny": ["Read(~/.x)"], "defaultMode": "bypassPermissions"}}`)
	put(t, filepath.Join(p.ConfigDir, "config.json"), `{"model": "m", "permissions": {"allow": ["Bash(make *)"], "default_mode": "ask"}}`)
	put(t, filepath.Join(repo, ".claude", "settings.json"), `{"permissions": {"allow": ["Bash(npm *)"], "ask": ["Bash(git push *)"]}, "env": {"A": "1", "N": 2}}`)
	put(t, filepath.Join(repo, ".daedalus", "settings.local.json"), `{"permissions": {"allow": ["WebSearch", "no rule ("], "additionalDirectories": ["../lib"]}}`)
	s := Load(p)
	want := "deny Read(~/.x) user; allow Bash(make *) user; ask Bash(git push *) project; allow Bash(npm *) project; allow WebSearch local"
	if got := texts(s); got != want {
		t.Errorf("rules\n %s\nwant\n %s", got, want)
	}
	if s.Mode != "ask" || s.Env["A"] != "1" || s.Env["N"] != "2" || len(s.Folders) != 1 || s.Folders[0] != filepath.Join(p.Home, "lib") {
		t.Errorf("%+v", s)
	}
	if len(s.Notices) != 1 || !strings.Contains(s.Notices[0], "no rule") {
		t.Errorf("notices %q", s.Notices)
	}
	put(t, filepath.Join(p.ConfigDir, "config.json"), `{"read_claude_settings": false}`)
	if got := texts(Load(p)); got != "allow WebSearch local" {
		t.Errorf("without Claude Code's files: %s", got)
	}
	_ = os.Remove(filepath.Join(p.ConfigDir, "config.json"))
	// A folder nobody vouched for may narrow what is allowed and never widen it.
	p.Trusted = false
	s = Load(p)
	if got := texts(s); strings.Contains(got, "npm") || strings.Contains(got, "WebSearch") || !strings.Contains(got, "git push") || len(s.Env) != 0 || len(s.Folders) != 0 {
		t.Errorf("untrusted: %s %v", got, s.Env)
	}
}

func TestRulesAreWrittenWithoutDisturbingTheFile(t *testing.T) {
	p, repo := places(t)
	file := filepath.Join(p.ConfigDir, "config.json")
	put(t, file, `{"zeta": {"b": 1, "a": [1,2]}, "permissions": {"note": "x && y", "allow": ["A"]}, "alpha": true}`)
	if err := p.AddRule(permission.ScopeUser, permission.KindAllow, "Bash(a && b)"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(file)
	text := strings.Join(strings.Fields(string(raw)), "")
	if text != `{"zeta":{"b":1,"a":[1,2]},"permissions":{"note":"x&&y","allow":["A","Bash(a&&b)"]},"alpha":true}` {
		t.Errorf("written %s", text)
	}
	if err := p.RemoveRule(permission.ScopeUser, permission.KindAllow, "A"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := p.AddRule(permission.ScopeLocal, permission.KindAllow, "WebSearch"); err != nil {
			t.Fatal(err)
		}
	}
	if got := texts(Load(p)); got != "allow Bash(a && b) user; allow WebSearch local" {
		t.Errorf("rules %s", got)
	}
	exclude, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if strings.Count(string(exclude), "settings.local.json") != 1 {
		t.Errorf("exclude %q", exclude)
	}
	put(t, file, `{"broken`)
	if err := p.AddRule(permission.ScopeUser, permission.KindAllow, "X"); err == nil {
		t.Error("a broken file was overwritten")
	}
}

func TestTrust(t *testing.T) {
	dir := t.TempDir()
	s := LoadState(dir)
	project := filepath.Join(permission.Real(t.TempDir()), "p")
	if s.Trusts(project) {
		t.Error("trusted from the start")
	}
	if err := s.Trust(project); err != nil {
		t.Fatal(err)
	}
	s = LoadState(dir)
	if !s.Trusts(filepath.Join(project, "sub")) || s.Trusts(project+"-other") {
		t.Errorf("state %v", s.Trusted)
	}
	home, _ := os.UserHomeDir()
	_ = s.Trust(home)
	if s.Trusts(filepath.Join(home, "some-download")) {
		t.Error("the home folder was remembered")
	}
}

// Several terminals and agents in the background write the same files.
func TestNoChangeIsLost(t *testing.T) {
	p, _ := places(t)
	const programs, each = 6, 8
	var wg sync.WaitGroup
	for i := range programs {
		wg.Go(func() {
			s := LoadState(p.ConfigDir)
			for j := range each {
				if err := p.AddRule(permission.ScopeUser, permission.KindAllow, fmt.Sprintf("Bash(x%d-%d)", i, j)); err != nil {
					t.Error(err)
				}
				if err := s.HasProvider(fmt.Sprintf("p%d-%d", i, j), true); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	o, err := config.ReadObject(filepath.Join(p.ConfigDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := o.MarshalJSON(); strings.Count(string(raw), "Bash(x") != programs*each {
		t.Errorf("rules were lost: %s", raw)
	}
	if n := len(LoadState(p.ConfigDir).Providers); n != programs*each {
		t.Errorf("%d providers", n)
	}
}

// A terminal that is open for long knows an old state, and must not bring it back.
func TestAnOldStateDoesNotComeBack(t *testing.T) {
	dir := t.TempDir()
	a, b := LoadState(dir), LoadState(dir)
	if err := b.HasProvider("new", true); err != nil {
		t.Fatal(err)
	}
	if err := a.Trust(filepath.Join(t.TempDir(), "p")); err != nil {
		t.Fatal(err)
	}
	if now := LoadState(dir); !slices.Equal(now.Providers, []string{"new"}) || len(now.Trusted) != 1 {
		t.Errorf("%+v", now)
	}
}
