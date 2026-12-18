package main

import (
	"io"
	"testing"
	"time"
)

func TestPipedInputThatNeverComesDoesNotHoldTheRun(t *testing.T) {
	silent, _ := io.Pipe()
	if text, heard := readPiped(silent, 20*time.Millisecond); heard || text != "" {
		t.Fatalf("a silent pipe gave %q, heard %v", text, heard)
	}

	slow, w := io.Pipe()
	go func() {
		_, _ = io.WriteString(w, "first ")
		time.Sleep(60 * time.Millisecond)
		_, _ = io.WriteString(w, "second")
		_ = w.Close()
	}()
	if text, heard := readPiped(slow, 5*time.Second); !heard || text != "first second" {
		t.Fatalf("input that had begun gave %q, heard %v", text, heard)
	}
}
