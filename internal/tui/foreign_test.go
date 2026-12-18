package tui

import "testing"

func importHarness(t *testing.T) (*harness, *FakeLocal) {
	h := newHarness(t, 110, 30)
	k := &FakeLocal{Fake: h.fake, stored: map[string]bool{}}
	h.m.backend = k
	h.typeText("/resume")
	h.key("enter", "tab")
	return h, k
}

func TestConversationsOfOtherAgentsStandBesideTheSessions(t *testing.T) {
	h, _ := importHarness(t)
	h.golden("resume-foreign")
	h.lacks("Rename the helper")
	h.key("ctrl+a")
	h.contains("Rename the helper")
	h.typeText("codex")
	h.contains("Show dates in the reader's zone")
	h.lacks("invoice")
	// The sessions of our own are a page further, with a search of their own.
	h.key("tab")
	h.contains("Refactor the session store")
	h.contains("type to search")
}

func TestASearchInTheSessionsLeavesTheOtherPageAlone(t *testing.T) {
	h, _ := importHarness(t)
	h.key("tab")
	h.typeText("store")
	h.key("tab")
	h.contains("Wrong totals on the invoice page")
}

func TestChoosingAForeignConversationOpensItsCopy(t *testing.T) {
	h, _ := importHarness(t)
	h.typeText("invoice")
	h.key("enter")
	h.contains("Split the cursor logic out of the store")
	if h.m.session.ID != "s-c-1" || h.m.dialog != nil {
		t.Fatalf("%s is open, with %T", h.m.session.ID, h.m.dialog)
	}
}

func TestAConversationThatWentOnInBothPlacesIsAskedAbout(t *testing.T) {
	h, _ := importHarness(t)
	h.typeText("dates")
	h.key("enter")
	h.golden("resume-ahead")
	h.key("2")
	if h.m.session.ID != "s-x-1" {
		t.Fatalf("%s is open", h.m.session.ID)
	}
}

func TestAConversationOfAnotherFolderSaysWhereItGoesOn(t *testing.T) {
	h, _ := importHarness(t)
	h.key("ctrl+a")
	h.typeText("helper")
	before := h.m.session.ID
	h.key("enter")
	h.contains("cd /work/other && dae --resume s-g-1")
	if h.m.session.ID != before {
		t.Fatal("it was opened here")
	}
}
