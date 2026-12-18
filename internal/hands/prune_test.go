package hands

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTheFolderOfAConversationThatJustBeganIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * keepOutputs)
	for _, name := range []string{"new", "old", "full"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, at := range map[string]time.Time{"gone": old, "kept": time.Now()} {
		path := filepath.Join(dir, "full", name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(dir, "old"), old, old); err != nil {
		t.Fatal(err)
	}
	Prune(dir)
	for path, there := range map[string]bool{"new": true, "old": false, "full/gone": false, "full/kept": true} {
		if _, err := os.Stat(filepath.Join(dir, path)); (err == nil) != there {
			t.Errorf("%s: %v", path, err)
		}
	}
}
