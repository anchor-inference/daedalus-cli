package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func webSearchScreen(t *testing.T, line string) *harness {
	t.Helper()
	h := newHarness(t, 100, 34)
	h.m.backend = &FakeLocal{Fake: h.fake}
	h.typeText(line)
	h.key("enter")
	return h
}

func TestTheSearchServicesAreShownInTheirOrder(t *testing.T) {
	h := webSearchScreen(t, "/websearch")
	h.key("down", "down")
	h.golden("websearch")
	h.key("shift+up")
	h.contains("❯ Exa")
	if got := h.m.backend.(*FakeLocal).searches.services[0].ID; got != "exa" {
		t.Fatalf("%s is first", got)
	}
	h.key("space")
	h.contains("space to switch on")
}

func TestAKeyIsCheckedAndNeverDrawn(t *testing.T) {
	h := webSearchScreen(t, "/websearch")
	for range 5 {
		h.key("down")
	}
	h.key("enter")
	h.contains("Key for Serper")
	h.send(tea.PasteMsg{Content: "wrong"})
	h.contains("a key, not shown")
	h.lacks("wrong")
	h.key("enter")
	h.contains("The key was refused (401)")
	h.key("ctrl+u")
	h.send(tea.PasteMsg{Content: "right"})
	h.key("enter")
	h.contains("The key works and is stored.")
	h.key("ctrl+d")
	h.contains("Forget the stored key of Serper?")
	h.key("n")
	h.key("enter")
	h.contains("It answered in 0.6 s with 2 results.")
}

func TestASearchIsTriedWithItsServiceAndTime(t *testing.T) {
	h := webSearchScreen(t, "/websearch sqlite wal")
	h.golden("websearch-try")
	h.key("tab")
	h.contains("Pages from the last day")
	h.key("esc")
	h.contains("Asked in this order")
	h.key("end", "enter")
	h.contains("Who reads the pages")
	h.key("down", "enter")
	h.contains("Read by                 Exa")
}

// A server's own conversation searches there.
func TestThereIsNoWebSearchScreenForAServer(t *testing.T) {
	h := newHarness(t, 100, 30)
	if h.m.offered("websearch") {
		t.Fatal("it is offered where nobody answers for it")
	}
}
