package tui

import (
	"runtime"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// A conversation of 5,000 entries: what a frame costs while an answer streams into its end, while a
// person scrolls through it, and when the window changes its width and every row moves.

func longConversation(b *testing.B) *harness {
	b.Helper()
	h := newHarness(b, 120, 40)
	h.apply(LongHistory(5000)...)
	h.frame()
	return h
}

func BenchmarkLongOpen(b *testing.B) {
	for b.Loop() {
		longConversation(b)
	}
}

func BenchmarkLongStreamedFrame(b *testing.B) {
	h := longConversation(b)
	h.apply(TurnStarted{RunID: "r", At: h.clock.at})
	for b.Loop() {
		h.apply(TextDelta{MessageID: "m", Text: "word "})
		h.clock.advance(16 * time.Millisecond)
		h.frame()
	}
}

func BenchmarkLongScroll(b *testing.B) {
	h := longConversation(b)
	for b.Loop() {
		h.m.scrollBy(-3)
		h.frame()
		if h.m.drawn.firstRow == 0 && h.m.drawn.first == 0 {
			h.key("ctrl+end")
		}
	}
}

func BenchmarkLongTyping(b *testing.B) {
	h := longConversation(b)
	for b.Loop() {
		h.key("a")
		h.frame()
	}
}

func BenchmarkLongResize(b *testing.B) {
	h := longConversation(b)
	for i := 0; b.Loop(); i++ {
		h.send(tea.WindowSizeMsg{Width: 100 + i%20, Height: 40})
		h.frame()
	}
}

func BenchmarkLongMemory(b *testing.B) {
	for b.Loop() {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		h := longConversation(b)
		runtime.GC()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/(1<<20), "MiB")
		runtime.KeepAlive(h)
	}
}
