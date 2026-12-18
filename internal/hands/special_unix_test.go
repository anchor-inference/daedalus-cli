//go:build unix

package hands

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestDevicesAndPipesAreRefused(t *testing.T) {
	r := newRig(t)
	fifo := filepath.Join(r.dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	has(t, r.call("Read", map[string]any{"file_path": "fifo"}), true, "a pipe")
	has(t, r.call("Read", map[string]any{"file_path": "/dev/zero"}), true, "a device")
	has(t, r.call("Write", map[string]any{"file_path": "fifo", "content": "x"}), true, "a pipe")
	has(t, r.call("Edit", map[string]any{"file_path": "fifo", "old_string": "x", "new_string": "y"}), true, "a pipe")
	has(t, r.call("Grep", map[string]any{"pattern": "x"}), false, "No files")
}
