package tui

import (
	"strings"
	"testing"
)

func TestMemoryIsSearchedForgottenAndBroughtBack(t *testing.T) {
	h := newHarness(t, 100, 34)
	h.typeText("/memory")
	h.key("enter")
	h.golden("memory")
	h.typeText("meetings") // it stands in the text alone
	h.contains("short-answers")
	h.lacks("knows-go-not-rust")
	h.key("ctrl+d")
	h.contains("Nothing matches")
	h.contains("ctrl+z to bring back short-answers")
	h.key("ctrl+z")
	h.contains("Wants the result first")
	h.key("tab")
	h.contains("release-freeze")
	h.key("tab")
	h.contains("AGENTS.md")
	h.key("tab")
	h.key("down", "enter")
	h.key("tab")
	h.contains("switched off for this conversation")
}

func TestWhatIsRememberedIsOneQuietLine(t *testing.T) {
	h := newHarness(t, 100, 34)
	h.apply(TurnStarted{RunID: "r"},
		ToolStarted{ID: "1", Name: "Remember", Input: map[string]any{"name": "short-answers", "description": "Wants the result first"}},
		ToolFinished{ID: "1", Output: "Remembered everywhere: short-answers"},
		ToolStarted{ID: "2", Name: "Forget", Input: map[string]any{"name": "old-plan"}},
		ToolFinished{ID: "2", Output: "Forgotten: old-plan"},
		ToolStarted{ID: "3", Name: "Remember", Input: map[string]any{"name": "x", "description": "y"}},
		ToolFinished{ID: "3", Output: "Not written: there is one already\n\nmore", IsError: true},
		ToolStarted{ID: "4", Name: "Recall", Input: map[string]any{"names": []any{"a", "b"}}},
		ToolFinished{ID: "4", Output: "a and b"})
	h.contains("Remembered: Wants the result first")
	h.contains("Forgot: old-plan")
	h.contains("Memory: Not written")
	h.contains("Looking into its memory")
	h.lacks("Remembered everywhere")
}

func TestASecretIsAddedWithoutBeingShown(t *testing.T) {
	h := newHarness(t, 100, 34)
	h.typeText("/secrets")
	h.key("enter")
	h.golden("secrets")
	h.key("down", "down", "enter")
	h.typeText("npm_token")
	h.key("enter")
	h.typeText("publishes the packages")
	h.key("enter")
	h.typeText("sesame")
	h.send(pasteMsg("-open\nsecond line"))
	h.key("enter", "right")
	if f := h.frame(); strings.Contains(f, "sesame") || strings.Contains(f, "second line") {
		t.Fatal("the value is on the screen")
	}
	h.golden("secret-form")
	h.key("enter")
	h.contains("publishes the packages")
	h.key("up", "ctrl+d")
	h.contains("y to delete it")
	h.key("n")
	h.contains("npm_token")
}

func TestTheQuestionNamesTheSecretACommandGets(t *testing.T) {
	h := newHarness(t, 100, 34)
	h.apply(PermissionRequested{Request: PermissionRequest{ID: "p", Tool: "Bash", Text: `curl -u "admin:$DAE_SECRET_ROUTER_ADMIN" http://192.0.2.1/`, Secrets: []string{"router_admin"}}})
	h.contains("It gets your secret router_admin.")
}
