package feature

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestASettingIsKeptBesideTheRestOfTheFile(t *testing.T) {
	c := Config{Dir: t.TempDir()}
	path := filepath.Join(c.Dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"model": "a/b", "components": {"voice": {"language": "en"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Set("browser", "headless", true); err != nil {
		t.Fatal(err)
	}
	var headless bool
	if !c.Get("browser", "headless", &headless) || !headless {
		t.Fatal("what was set is not there")
	}
	if err := c.Set("browser", "headless", nil); err != nil {
		t.Fatal(err)
	}
	if c.Get("browser", "headless", &headless) {
		t.Fatal("what was taken out is still there")
	}
	body, _ := os.ReadFile(path)
	for _, want := range []string{`"a/b"`, `"language"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("%s is gone: %s", want, body)
		}
	}
}
