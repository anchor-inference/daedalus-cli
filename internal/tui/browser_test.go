package tui

import "testing"

func TestEachCallOfTheBrowserIsOneQuietLine(t *testing.T) {
	h := newHarness(t, 100, 34)
	shop := "My shop · http://localhost:3000/"
	h.apply(TurnStarted{RunID: "r"},
		ToolStarted{ID: "1", Name: "BrowserOpen", Input: map[string]any{"url": "localhost:3000"}},
		ToolFinished{ID: "1", Output: shop + "\n<page outline>\n- button \"Save\" [ref=e1]\n</page>"},
		ToolStarted{ID: "2", Name: "BrowserAct", Input: map[string]any{"steps": []any{map[string]any{"action": "click", "ref": "e1"}, map[string]any{"action": "wait", "text": "Saved"}}}},
		ToolFinished{ID: "2", Output: shop + "\nClicked button “Save”.\nWaited for “Saved”."},
		ToolStarted{ID: "3", Name: "BrowserRead", Input: map[string]any{"what": "picture"}},
		ToolFinished{ID: "3", Output: shop + "\nA picture of it, 1280x800."},
		ToolStarted{ID: "4", Name: "BrowserAct", Input: map[string]any{"steps": []any{map[string]any{"action": "click", "ref": "e9"}}}},
		ToolFinished{ID: "4", Output: "Step 1 (click e9) failed: take a new outline and use its refs.\n" + shop, IsError: true},
		ToolStarted{ID: "5", Name: "BrowserOpen", Input: map[string]any{"url": "localhost:3000/next"}})
	h.contains("Opening localhost:3000/next")
	h.apply(ToolFinished{ID: "5", Output: shop}, TextDelta{Text: "Done."}, TurnEnded{RunID: "r"})
	h.contains("Opened My shop · http://localhost:3000/")
	h.contains("Clicked button “Save” and 1 more on My shop · http://localhost:3000/")
	h.contains("Took a picture of My shop")
	h.contains("Browser click")
	h.contains("take a new outline")
	h.lacks("ref=e1")
	t.Log("\n" + h.frame())
}
