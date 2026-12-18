package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

func TestEnterSendsThePromptAndDrawsItOnce(t *testing.T) {
	h := newHarness(t, 100, 60)
	h.typeText("explain the store")
	h.key("enter")
	sent := h.fake.Sent()
	if len(sent) != 1 || sent[0].Text != "explain the store" || sent[0].ClientID == "" {
		t.Fatalf("sent %+v", sent)
	}
	h.pumpTurn()
	if n := strings.Count(h.plain(), "❯ explain the store"); n != 1 {
		t.Fatalf("the prompt is drawn %d times:\n%s", n, h.plain())
	}
	h.contains("one cursor per session")
	h.contains("read 1 file, searched for 1 pattern")
	if h.m.running {
		t.Fatal("the turn did not end")
	}
}

func TestEscInterruptsARunningTurn(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.fake.Delay = 20 * time.Millisecond
	h.typeText("explain")
	h.key("enter")
	h.pumpTo(ToolStarted{})
	h.key("esc")
	h.pumpTurn()
	h.contains("Interrupted · What should Daedalus do instead?")
}

func TestCtrlCClearsThenExitsOnSecondPress(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("draft")
	h.key("ctrl+c")
	if !h.m.editor.Empty() {
		t.Fatal("ctrl+c kept the draft")
	}
	h.key("up")
	if h.m.editor.Value() != "draft" {
		t.Fatalf("up after ctrl+c brought back %q", h.m.editor.Value())
	}
	h.key("ctrl+c", "ctrl+c")
	h.contains("Press ctrl+c again to exit")
	h.key("ctrl+c")
	if !h.m.quitting {
		t.Fatal("the second ctrl+c did not exit")
	}
}

func TestCtrlDTwiceExitsOnlyOnAnEmptyPrompt(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("ab")
	h.key("ctrl+d", "ctrl+d")
	if h.m.quitting {
		t.Fatal("ctrl+d on a non-empty prompt exited")
	}
	h.key("ctrl+a", "ctrl+k")
	h.key("ctrl+d")
	h.clock.advance(time.Second)
	h.key("ctrl+d")
	if h.m.quitting {
		t.Fatal("two ctrl+d a second apart exited")
	}
	h.key("ctrl+d")
	if !h.m.quitting {
		t.Fatal("a double ctrl+d did not exit")
	}
}

func TestAChosenGuardWinsOverTheRememberedOne(t *testing.T) {
	// The last Shift+Tab is remembered as plan; --guard ask is what this start asked for, and it is
	// what the executor gets when the session loads.
	h := newHarness(t, 100, 30, func(o *Options) {
		o.Store = &MemoryStore{Prefs: Prefs{Guard: "plan"}}
		o.Guard = "ask"
	})
	h.contains("⏸ manual mode on")
	if h.fake.Guard() != GuardAsk {
		t.Fatalf("the executor guard is %v", h.fake.Guard())
	}
	remembered := newHarness(t, 100, 30, func(o *Options) { o.Store = &MemoryStore{Prefs: Prefs{Guard: "plan"}} })
	remembered.contains("⏸ plan mode on")
}

func TestShiftTabCyclesTheLocalGuard(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.contains("⏵⏵ auto mode on")
	for _, want := range []struct {
		text  string
		guard Guard
		kept  string
	}{
		{"⏵⏵ bypass permissions on", GuardBypass, ""},
		{"⏸ manual mode on", GuardAsk, "ask"},
		{"⏵⏵ accept edits on", GuardEdits, "edits"},
		{"⏸ plan mode on", GuardPlan, "plan"},
		{"⏵⏵ auto mode on", GuardAuto, "auto"},
	} {
		h.key("shift+tab")
		h.contains(want.text)
		if h.fake.Guard() != want.guard {
			t.Fatalf("the executor guard is %v, not %v", h.fake.Guard(), want.guard)
		}
		// A start that checks nothing is asked for each time, never carried over.
		if kept := h.m.store.LoadPrefs().Guard; kept != want.kept {
			t.Fatalf("%q was remembered after %q", kept, want.text)
		}
	}
}

func TestPermissionChoicesMapToDecisions(t *testing.T) {
	for _, tc := range []struct {
		keys []string
		want string
	}{
		{[]string{"1"}, "All 19 tests pass."},
		{[]string{"2"}, "All 19 tests pass."},
		{[]string{"down", "down", "tab"}, "Understood: use make test"},
	} {
		h := newHarness(t, 100, 36)
		h.typeText("run the tests")
		h.key("enter")
		h.pumpTo(PermissionRequested{})
		h.contains("Do you want to go ahead?")
		h.contains("2. Yes, and don't ask again for: npm test *")
		h.key(tc.keys...)
		if tc.keys[0] == "down" {
			h.contains("3. No, and say what to do instead")
			h.typeText("use make test")
			h.key("enter")
		}
		h.pumpTurn()
		h.contains(tc.want)
	}
}

func TestEscOnAPermissionRefuses(t *testing.T) {
	h := newHarness(t, 100, 36)
	h.typeText("run the tests")
	h.key("enter")
	h.pumpTo(PermissionRequested{})
	h.key("esc")
	h.pumpTurn()
	h.contains("Interrupted")
}

func TestQuestionAnswersReachTheBackend(t *testing.T) {
	h := newHarness(t, 100, 40)
	h.typeText("ask me")
	h.key("enter")
	h.pumpTo(QuestionAsked{})
	h.key("2")                               // In memory, then on to the second question
	h.key("space", "down", "space", "enter") // both tests
	h.contains("Send the answers")
	h.key("enter")
	h.pumpTurn()
	h.contains("Going with: In memory, Unit, Integration.")
}

func TestQuestionTypedAnswer(t *testing.T) {
	h := newHarness(t, 100, 40)
	h.typeText("ask me")
	h.key("enter")
	h.pumpTo(QuestionAsked{})
	h.key("4")
	h.typeText("in redis")
	h.key("enter")
	h.key("enter", "enter")
	h.pumpTurn()
	h.contains("in redis")
}

func TestPromptsTypedWhileWorkingAreQueuedAndTakenBack(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.fake.Delay = 30 * time.Millisecond
	h.typeText("explain")
	h.key("enter")
	h.pumpTo(ToolStarted{})
	h.typeText("also check retry.go")
	h.key("enter")
	h.pumpTo(QueueChanged{})
	h.contains("❯ also check retry.go")
	h.contains("read at the next step")
	h.key("up")
	if h.m.editor.Value() != "also check retry.go" {
		t.Fatalf("up took back %q", h.m.editor.Value())
	}
	h.pumpTurn()
}

func TestTabQueuesAFollowUpWhileWorking(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.fake.Delay = 30 * time.Millisecond
	h.typeText("explain")
	h.key("enter")
	h.pumpTo(ToolStarted{})
	h.typeText("then summarise")
	h.key("tab")
	sent := h.fake.Sent()
	if last := sent[len(sent)-1]; last.Mode != SendQueue || last.Text != "then summarise" {
		t.Fatalf("tab sent %+v", last)
	}
	h.pumpTurn()
}

func TestShellModeRunsLocallyAndFeedsTheNextPrompt(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("!")
	h.contains("! for shell mode")
	h.typeText("ls")
	h.key("enter")
	h.contains("! ls")
	h.contains("README.md")
	// The agent hears of it at once, and the command is drawn once.
	sent := h.fake.Sent()
	want := []ContextNote{{Title: "bash-input", Text: "ls"}, {Title: "bash-stdout", Text: "README.md\ncli\ndaedalus\ndocs\nminiapp\n"}}
	if len(sent) != 1 || !slices.Equal(sent[0].Context, want) {
		t.Fatalf("the shell output did not reach the agent: %+v", sent)
	}
	h.pumpTurn()
	if n := strings.Count(h.plain(), "! ls"); n > 1 {
		t.Fatalf("the command is drawn %d times", n)
	}
}

func TestShellOutputWaitsForTheNextPromptWhenAnswersAreOff(t *testing.T) {
	off := false
	h := newHarness(t, 100, 30, func(o *Options) { o.Store = &MemoryStore{Prefs: Prefs{AnswerShell: &off}} })
	h.typeText("!ls")
	h.key("enter")
	if len(h.fake.Sent()) != 0 {
		t.Fatal("the command was sent by itself")
	}
	h.contains("the output of ls goes with the next message")
	h.typeText("what is in here?")
	h.key("enter")
	if sent := h.fake.Sent(); len(sent) != 1 || len(sent[0].Context) != 2 || sent[0].Text != "what is in here?" {
		t.Fatalf("sent %+v", sent)
	}
	h.pumpTurn()
}

func TestLongPasteCollapsesAndExpandsOnSend(t *testing.T) {
	h := newHarness(t, 100, 30)
	long := strings.Repeat("a line of a log\n", 40)
	h.send(pasteMsg(long))
	h.contains("[Pasted text #1 +40 lines]")
	h.key("enter")
	if sent := h.fake.Sent(); len(sent) != 1 || !strings.Contains(sent[0].Text, "a line of a log") || strings.Contains(sent[0].Text, "Pasted text") {
		t.Fatalf("sent %+v", sent)
	}
	h.pumpTurn()
}

func TestPastedImageGoesWithThePrompt(t *testing.T) {
	h := newHarness(t, 100, 30, func(o *Options) {
		o.Clipboard = func(ctx context.Context) (Image, error) {
			return Image{Name: "shot.png", MIME: "image/png", Data: []byte("png")}, nil
		}
	})
	h.key("ctrl+v")
	h.contains("[Image #1]")
	h.typeText(" what is this")
	h.key("enter")
	sent := h.fake.Sent()
	if len(sent) != 1 || len(sent[0].Images) != 1 || sent[0].Images[0].Name != "shot.png" {
		t.Fatalf("sent %+v", sent)
	}
	h.contains("❯ [Image #1] what is this")
	h.pumpTurn()
}

func TestSlashPaletteRunsABuiltinOnEnter(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("/sta")
	h.contains("/status")
	h.key("enter")
	h.contains("Status")
	h.contains("http://127.0.0.1:8765")
	h.key("esc")
	h.lacks("esc to close")
}

func TestSlashPaletteListsServerCommandsAndSkills(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.run(h.m.loadCommands(), 0)
	h.typeText("/re")
	h.contains("/review")
	h.contains("(skill)")
	h.contains("/resume")
	h.key("esc")
	h.key("ctrl+u")
	h.typeText("/nosuch")
	h.contains("No command matches")
}

func TestReverseSearchFindsAnEarlierPrompt(t *testing.T) {
	h := newHarness(t, 100, 30, func(o *Options) {
		o.Store = &MemoryStore{Entries: map[string][]string{"/work/project": {"fix the cursor", "run the tests", "explain"}}}
	})
	h.key("ctrl+r")
	h.typeText("cur")
	h.contains("Earlier prompts")
	h.contains("❯ fix the cursor")
	h.lacks("run the tests")
	h.key("tab")
	if h.m.editor.Value() != "fix the cursor" {
		t.Fatalf("search took %q", h.m.editor.Value())
	}
}

func TestHistoryWalksPromptsOfThisFolder(t *testing.T) {
	h := newHarness(t, 100, 30, func(o *Options) {
		o.Store = &MemoryStore{Entries: map[string][]string{"/work/project": {"first", "second"}}}
	})
	h.typeText("draft")
	h.key("up")
	if h.m.editor.Value() != "second" {
		t.Fatalf("up gave %q", h.m.editor.Value())
	}
	h.key("up")
	if h.m.editor.Value() != "first" {
		t.Fatalf("up gave %q", h.m.editor.Value())
	}
	h.key("down", "down")
	if h.m.editor.Value() != "draft" {
		t.Fatalf("down did not return to the draft: %q", h.m.editor.Value())
	}
}

func TestMentionCompletesAPathFromTheFolder(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"main.go", "internal/store/cursor.go", "README.md"} {
		writeFile(t, dir, f)
	}
	h := newHarness(t, 100, 30, func(o *Options) { o.Cwd = dir })
	h.m.session.Cwd = dir
	h.typeText("look at @curs")
	h.contains("internal/store/cursor.go")
	h.key("tab")
	if got := h.m.editor.Value(); got != "look at @internal/store/cursor.go " {
		t.Fatalf("completion gave %q", got)
	}
}

func TestModelPickerChangesModelAndEffort(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("/model")
	h.key("enter")
	h.contains("For the hardest work")
	h.key("up", "right", "enter")
	h.pumpTo(ModelChanged{})
	if h.m.session.Model != "claude-opus" {
		t.Fatalf("model is %q", h.m.session.Model)
	}
	h.contains("The model is Opus, with high effort")
}

func TestRewindRestoresAndPutsThePromptBack(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.key("esc", "esc")
	h.contains("Go back")
	h.key("up", "enter") // the prompt before the newest, which has a code snapshot
	h.contains("cursor.go +72 -0")
	h.key("enter") // the files and the conversation
	h.pumpTo(HistoryReset{})
	h.contains("The files and the conversation are back")
	if h.m.editor.Value() != "Split the cursor logic out of the store" {
		t.Fatalf("the prompt did not come back: %q", h.m.editor.Value())
	}
}

func TestConfigTogglesAreSaved(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("/config")
	h.key("enter")
	h.key("down", "enter") // editor mode
	h.run(h.m.savePrefs(), 0)
	if !h.m.store.LoadPrefs().Vim || !h.m.editor.Vim() {
		t.Fatal("vim mode was not switched on and saved")
	}
	h.key("down", "down", "down", "enter") // show thinking
	if !h.m.prefs.ShowThinking {
		t.Fatal("show thinking did not switch")
	}
}

func TestResumeLoadsTheChosenSession(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("/resume")
	h.key("enter")
	h.typeText("refactor")
	h.key("enter")
	h.contains("Split the cursor logic out of the store")
	h.contains("from app")
}

func TestScrollingShowsJumpToBottomAndCountsNewMessages(t *testing.T) {
	h := newHarness(t, 80, 16)
	for i := 0; i < 12; i++ {
		h.apply(Notice{Text: "notice " + itoa(i)})
	}
	h.key("pgup")
	h.contains("Jump to the end")
	h.apply(Notice{Text: "late notice"})
	h.contains("1 new message")
	h.key("ctrl+end")
	h.lacks("ctrl+end")
	h.contains("late notice")
}

func TestReconnectAfterADropResumesTheTurn(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("what if it drops")
	h.key("enter")
	h.pumpUntil(func(e Event) bool {
		c, ok := e.(ConnectionChanged)
		return ok && c.State == Reconnecting
	})
	h.contains("Reconnecting… turn paused")
	h.contains("reconnecting")
	h.pumpTurn()
	h.contains("Back after the drop")
	h.lacks("turn paused")
}

func TestHistoryResetReplacesTheTranscript(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.apply(UserMessage{ID: "x", Text: "old prompt"})
	h.apply(HistoryReset{History: []Event{UserMessage{ID: "y", Text: "new prompt"}}})
	h.lacks("old prompt")
	h.contains("new prompt")
}

func TestPromptFromTheAppIsLabelled(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.apply(UserMessage{ID: "a1", Text: "typed on the phone", Origin: "app"})
	h.contains("typed on the phone")
	h.contains("from app")
}

func TestDragSelectsAndCopiesTranscriptText(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.apply(Notice{Text: "copy this line please"})
	lines := strings.Split(h.plain(), "\n")
	row := -1
	for i, line := range lines {
		if strings.Contains(line, "copy this line please") {
			row = i
		}
	}
	if row < 0 {
		t.Fatal("the notice is not on screen")
	}
	col := strings.Index(lines[row], "copy")
	col = len([]rune(lines[row][:col]))
	h.send(tea.MouseClickMsg{X: col, Y: row, Button: tea.MouseLeft})
	h.send(tea.MouseMotionMsg{X: col + 13, Y: row, Button: tea.MouseLeft})
	if !strings.Contains(h.frame(), "copy this line") {
		t.Fatal("the selection hid the text")
	}
	text := selectedText(h.m.drawn.screen, h.m.sel, 100)
	if text != "copy this line" {
		t.Fatalf("selected %q", text)
	}
	h.send(tea.MouseReleaseMsg{X: col + 13, Y: row, Button: tea.MouseLeft})
	h.contains("Copied 14 characters")
}
