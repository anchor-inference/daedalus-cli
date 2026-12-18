package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestWhatCanBeUnfoldedLooksLikeALinkUnderTheMouse(t *testing.T) {
	h := newHarness(t, 100, 40)
	startTurn(h, "build")
	h.apply(
		ToolStarted{ID: "a", Name: "Dump", Input: map[string]any{"what": "all"}},
		ToolFinished{ID: "a", Output: strings.Repeat("a line\n", 20)},
		TextDelta{MessageID: "m", Text: "Plain words."},
		ToolStarted{ID: "b", Name: "Ping", Input: map[string]any{}},
		ToolFinished{ID: "b", Output: "pong"},
		TurnEnded{Outcome: TurnCompleted},
	)
	underlined := func(row int) bool {
		h.m.View()
		return strings.Contains(h.m.drawn.screen[row], "\x1b[4")
	}
	move := func(row int) { h.send(tea.MouseMotionMsg{X: 8, Y: row, Button: tea.MouseNone}) }
	more := rowOf(t, h, "ctrl+o to expand")
	before := h.plain()
	if underlined(more) {
		t.Fatal("it is drawn as a link with no mouse near")
	}
	move(more)
	if !h.m.hover.hand || !underlined(more) {
		t.Fatalf("hand %v, row %q", h.m.hover.hand, h.m.drawn.screen[more])
	}
	if got := h.plain(); got != before {
		t.Fatalf("the mouse changed the text:\n%s", got)
	}
	for _, text := range []string{"Plain words.", "pong"} {
		row := rowOf(t, h, text)
		move(row)
		if h.m.hover.hand || underlined(row) {
			t.Fatalf("%q has nothing to unfold", text)
		}
	}
	clickAt(h, 8, more)
	h.lacks("ctrl+o to expand")
	if !h.m.hover.hand {
		t.Fatal("what was unfolded can be folded again")
	}
}

func TestAMoveOfTheMouseDoesNotUnfoldAnew(t *testing.T) {
	h := newHarness(t, 100, 40)
	startTurn(h, "build")
	h.apply(ToolStarted{ID: "a", Name: "Dump"}, ToolFinished{ID: "a", Output: strings.Repeat("a line\n", 20)}, TurnEnded{Outcome: TurnCompleted})
	row := rowOf(t, h, "ctrl+o to expand")
	h.send(tea.MouseMotionMsg{X: 8, Y: row, Button: tea.MouseNone})
	asked := h.m.hover.asked
	h.m.hover.folds = false
	h.send(tea.MouseMotionMsg{X: 9, Y: row, Button: tea.MouseNone})
	if h.m.hover.asked != asked || h.m.hover.folds {
		t.Fatal("the entry was drawn in full for a move within it")
	}
}

func TestALongListOfModelsIsSearched(t *testing.T) {
	h := newHarness(t, 100, 40)
	for i := range 300 {
		h.fake.Offers = append(h.fake.Offers, ModelOption{ID: fmt.Sprintf("openrouter/maker/model-%d", i), Label: fmt.Sprintf("Maker: Model %d", i), Provider: "openrouter", ProviderLabel: "OpenRouter",
			Efforts: []string{"low", "high"}, Effort: "high", ContextWindow: 200_000, Price: &Price{Input: 1, Output: 2}})
	}
	h.fake.Offers[250] = ModelOption{ID: "openrouter/z/glm:free", Label: "Z: GLM (free)", Provider: "openrouter", ProviderLabel: "OpenRouter", ContextWindow: 1_000_000, Price: &Price{}}
	h.fake.Offers = append(h.fake.Offers, ModelOption{ID: "go/kimi", Label: "Kimi", Provider: "go", ProviderLabel: "OpenCode Go", Price: &Price{}, Plan: true})
	h.typeText("/model")
	h.key("enter")
	h.contains("type to search")
	h.contains("OpenRouter · free")
	if free, paid := rowOf(t, h, "Z: GLM (free)"), rowOf(t, h, "Maker: Model 0 "); free > paid {
		t.Fatal("what costs nothing comes first")
	}
	h.typeText("model 27")
	h.contains("Maker: Model 279")
	h.lacks("Maker: Model 28 ")
	for range len("model 27") {
		h.key("backspace")
	}
	h.typeText("opencode")
	h.contains("in the plan")
	for range len("opencode") {
		h.key("backspace")
	}
	// The arrows choose while the search has the letters.
	h.typeText("maker/model-29")
	h.key("down", "left", "enter")
	h.pumpTo(ModelChanged{})
	if h.m.session.Model != "openrouter/maker/model-290" || h.m.session.Effort != "low" {
		t.Fatalf("chose %s %s", h.m.session.Model, h.m.session.Effort)
	}
	h.typeText("/model openrouter/z/glm:free high")
	h.key("enter")
	h.contains("no levels of effort")
}

func TestCompactionThreshold(t *testing.T) {
	for args, want := range map[string]Compaction{"70%": {At: 0.7}, "0.5": {At: 0.5}, "200k": {At: 200_000}, "1M": {At: 1e6}, "150000": {At: 150_000}, "off": {Off: true}} {
		got, always, ok := parseCompaction(args)
		if !ok || always || got == nil || got.Off != want.Off || got.At-want.At > 1e-9 || want.At-got.At > 1e-9 {
			t.Errorf("%s: %v %v %v", args, got, always, ok)
		}
	}
	if got, always, ok := parseCompaction("default always"); got != nil || !always || !ok {
		t.Error(got, always, ok)
	}
	for _, args := range []string{"5%", "200", "soon", "70% 80%", "-1", "nan", "always", "120%"} {
		if got, _, ok := parseCompaction(args); ok {
			t.Errorf("%s was taken for %v", args, got)
		}
	}
	h := newHarness(t, 100, 40)
	h.typeText("/autocompact 50% always")
	h.key("enter")
	h.contains("in this session and in new")
	h.typeText("/autocompact")
	h.key("enter")
	h.contains("a for every session")
	h.key("down", "enter")
	h.contains("in this session.")
	if text := ansi.Strip(h.frame()); !strings.Contains(text, "by itself at") {
		t.Fatal(text)
	}
}
