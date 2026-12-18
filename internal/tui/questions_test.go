package tui

import (
	"strings"
	"testing"
)

func waiting(h *harness) {
	h.apply(SideQuestionsChanged{Items: []SideQuestion{
		{ID: "q1", Question: "Which name reads better for the new flag?", Why: "It goes into the help. I use --here until you say otherwise.", Options: []string{"--here", "--cwd"}},
		{ID: "q2", Question: "May scripts/old-release.sh go?", Why: "Nothing calls it since 0.2."},
	}})
	h.fake.asides = h.m.asides.items
}

func TestQuestionsForLaterAreAnsweredTogether(t *testing.T) {
	h := newHarness(t, 90, 30)
	waiting(h)
	h.contains("2 questions in /questions")
	h.typeText("/questions")
	h.key("enter")
	h.golden("questions")
	h.key("2")
	h.contains("Send 1 answer")
	h.typeText("1")
	h.typeText("leave it")
	// Looking something up in between loses nothing.
	h.key("esc", "esc")
	h.lacks("esc to answer later")
	h.typeText("/questions")
	h.key("enter")
	h.contains("1. leave it")
	h.key("enter")
	h.contains("Send 2 answers")
	h.key("enter")
	h.pumpUntil(func(e Event) bool { _, changed := e.(SideQuestionsChanged); return changed })
	h.contains("You answered")
	h.contains("Which name reads better for the new flag? → --cwd")
	h.contains("May scripts/old-release.sh go? → leave it")
	h.lacks("in /questions")
}

func TestAQuestionTakenBackLeavesTheDialogOnTheNext(t *testing.T) {
	h := newHarness(t, 90, 30)
	waiting(h)
	h.typeText("/questions")
	h.key("enter")
	h.apply(SideQuestionsChanged{Items: h.m.asides.items[1:]})
	h.contains("Nothing calls it since 0.2.")
	h.lacks("--here")
	// The only one left is sent with its answer.
	h.key("2")
	h.lacks("esc to answer later")
	h.apply(SideQuestionsChanged{})
	h.typeText("/questions")
	h.key("enter")
	h.contains("No question is waiting.")
}

func TestQuestionsFitASmallWindow(t *testing.T) {
	h := newHarness(t, 40, 14)
	waiting(h)
	h.typeText("/questions")
	h.key("enter", "down", "down", "down", "down")
	h.contains("❯ 5. Put it aside")
	for _, row := range strings.Split(h.plain(), "\n") {
		if len([]rune(row)) > 40 {
			t.Errorf("%q is too wide", row)
		}
	}
}

func TestResumeSearchesWhatWasSaid(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("/resume")
	h.key("enter")
	h.typeText("429 waits")
	h.contains("In the conversation")
	h.contains("the retry after a 429 waits for the header")
	// A title that fits is not shown a second time.
	for range len("429 waits") {
		h.key("backspace")
	}
	h.lacks("In the conversation")
	h.contains("Port the diff renderer")
	h.typeText("no such words")
	h.contains("Nothing matches")
}

func TestAnAgentThatGoesOnIsShownByItsName(t *testing.T) {
	h := newHarness(t, 100, 30)
	startTurn(h, "go")
	h.apply(ToolStarted{ID: "t2", Name: "Task", Input: map[string]any{"description": "Find its tests", "agent_id": "a1b2c3"}, At: h.clock.now()},
		SubagentChanged{ID: "t2", Name: "explore", State: "done", Again: true, ToolCalls: 2}, ToolFinished{ID: "t2", Output: "tests/", At: h.clock.now()},
		TextDelta{MessageID: "m1", Text: "Yes."})
	h.contains("explore(Find its tests)")
	h.contains("Done (continued · 2 tool uses)")
	h.apply(ToolStarted{ID: "t3", Name: "Task", Input: map[string]any{"description": "Skip the tests", "agent_id": "a1b2c3"}, At: h.clock.now()},
		ToolFinished{ID: "t3", Output: "Agent a1b2c3 is still working", At: h.clock.now()}, TextDelta{MessageID: "m2", Text: "Told."})
	h.contains("Told it while it works")
}
