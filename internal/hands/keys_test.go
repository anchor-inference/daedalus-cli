package hands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeysDoNotLeaveWithWhatACommandPrints(t *testing.T) {
	posix(t)
	const key = "sk-0123456789abcdef0123"
	t.Setenv("SOME_API_KEY", key)
	t.Setenv("DB_PASSWORD", "postgres")
	t.Setenv("TOKEN_FILE", "/run/secrets/the-token-file")
	r := newRig(t)
	got := r.call("Bash", map[string]any{"command": `echo "$SOME_API_KEY"; env; test ${#SOME_API_KEY} = 23 && echo the command has it`})
	if strings.Contains(got.Text, key) {
		t.Error("the key was given away")
	}
	has(t, got, false, "[the value of SOME_API_KEY is not shown]", "DB_PASSWORD=postgres", "/run/secrets/the-token-file", "the command has it")

	// The output that was cut names a file with all of it.
	got = r.call("Bash", map[string]any{"command": `echo "$SOME_API_KEY"; seq 1 5000`})
	logs, _ := filepath.Glob(filepath.Join(r.opt.Outputs, "*.log"))
	found := false
	for _, log := range logs {
		raw, _ := os.ReadFile(log)
		found = found || strings.Contains(string(raw), key)
		if strings.Contains(r.call("Read", map[string]any{"file_path": log}).Text, key) {
			t.Error("the key was given away by the kept output")
		}
	}
	if !found || strings.Contains(got.Text, key) {
		t.Errorf("kept: %v", found)
	}
	// What the agent may write back is not changed.
	r.put("settings.txt", "key="+key+"\n")
	has(t, r.call("Read", map[string]any{"file_path": filepath.Join(r.dir, "settings.txt")}), false, key)
}
