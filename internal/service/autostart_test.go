//go:build !windows

package service

import (
	"os"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// The entry of the login follows the switch, and is never touched by a dae with folders of its own.
func TestAutostart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home+"/.config")
	t.Setenv(config.EnvConfigDir, "")
	t.Setenv(config.EnvDataDir, "")
	if err := supported(); err != nil {
		t.Skip(err)
	}
	c := NewClient(home, home, "1.0.0")
	c.Exe = `/opt/a "dir" of 100%/$x/dae`
	if err := c.KeepAutostart(); err != nil {
		t.Fatal(err)
	}
	on, where := c.Autostart()
	if !on || !strings.HasPrefix(where, home) {
		t.Fatalf("%v, %q", on, where)
	}
	text, err := os.ReadFile(where)
	if err != nil || strings.Contains(string(text), `"dir" of`) {
		t.Errorf("the path is not quoted: %s, %v", text, err)
	}

	t.Setenv(config.EnvDataDir, home)
	if err := c.config.Set(ID, feature.Enabled, false); err != nil {
		t.Fatal(err)
	}
	if err := c.KeepAutostart(); err != nil {
		t.Fatal(err)
	}
	if on, _ := c.Autostart(); !on {
		t.Error("a dae that is being tried out took the person's entry away")
	}
	t.Setenv(config.EnvDataDir, "")
	for range 2 { // also when nothing is there any more
		if err := c.KeepAutostart(); err != nil {
			t.Fatal(err)
		}
	}
	if on, text := c.Autostart(); on || text != "switched off" {
		t.Errorf("%v, %q", on, text)
	}
	if _, err := os.Lstat(where); !os.IsNotExist(err) {
		t.Error("the entry is there still:", err)
	}

	if NewClient(t.TempDir(), home, "dev").autostarts() {
		t.Error("a program built by hand would start at login")
	}
}
