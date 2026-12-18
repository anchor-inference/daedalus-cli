package tui

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestReadsSearchesAndCommandsFoldIntoOneLineAndAClickUnfoldsIt(t *testing.T) {
	h := newHarness(t, 100, 40)
	startTurn(h, "look around")
	h.apply(
		ToolStarted{ID: "a", Name: "Read", Input: map[string]any{"path": "/work/project/a.go"}},
		ToolFinished{ID: "a", Output: "secret of a"},
		ToolStarted{ID: "b", Name: "Grep", Input: map[string]any{"pattern": "cursor"}},
		ToolFinished{ID: "b", Output: "a.go:1"},
		ToolStarted{ID: "c", Name: "Bash", Input: map[string]any{"command": "go build ./..."}},
		ToolFinished{ID: "c", Output: "boom\n[exit code 2]", IsError: true},
		TextDelta{MessageID: "m", Text: "That is all."},
		TurnEnded{Outcome: TurnCompleted},
	)
	h.contains("Read 1 file, searched for 1 pattern, ran 1 command")
	h.contains("✘ go build ./... · boom")
	h.lacks("secret of a")
	row := rowOf(t, h, "Read 1 file")
	clickAt(h, 4, row)
	h.contains("Read(a.go)")
	clickAt(h, 4, row)
	h.lacks("Read(a.go)")
	h.key("ctrl+o")
	h.contains("secret of a")
	h.contains("boom")
}

func rowOf(t *testing.T, h *harness, text string) int {
	t.Helper()
	for i, line := range strings.Split(h.plain(), "\n") {
		if strings.Contains(line, text) {
			return i
		}
	}
	t.Fatalf("%q is not on the screen:\n%s", text, h.plain())
	return 0
}

func clickAt(h *harness, x, y int) {
	// Two clicks at once are a double click, which selects a word.
	h.clock.advance(time.Second)
	h.send(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	h.send(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	h.frame()
}

// What a person reads must not move when something is added below, or when the window changes.
func TestTheRowBeingReadStaysWhileTheConversationGrows(t *testing.T) {
	h := newHarness(t, 80, 20)
	for i := range 60 {
		h.apply(Notice{Text: "notice " + itoa(i)})
	}
	h.frame()
	for range 4 {
		h.key("pgup")
	}
	first := func() string { return strings.TrimSpace(strings.Split(h.plain(), "\n")[1]) }
	before := first()
	for i := range 10 {
		h.apply(Notice{Text: "later " + itoa(i)})
	}
	if got := first(); got != before {
		t.Fatalf("the second row was %q and is %q", before, got)
	}
	h.contains("10 new messages")
	h.send(tea.WindowSizeMsg{Width: 60, Height: 20})
	if got := first(); got != before {
		t.Fatalf("after a resize the second row was %q and is %q", before, got)
	}
}

func TestNoFrameIsWiderOrTallerThanItsWindow(t *testing.T) {
	long := "日本語のとても長い文章がここにあります 👩‍👩‍👧 🇯🇵 " + strings.Repeat("unbreakable", 12)
	for _, size := range [][2]int{{40, 12}, {60, 24}, {20, 8}, {121, 31}} {
		h := newHarness(t, size[0], size[1])
		startTurn(h, long)
		check := func(what string) {
			t.Helper()
			lines := strings.Split(h.frame(), "\n")
			if len(lines) > size[1] {
				t.Fatalf("%v, %s: %d rows", size, what, len(lines))
			}
			for _, line := range lines {
				if w := ansi.StringWidth(line); w > size[0] {
					t.Fatalf("%v, %s: a row of %d cells: %q", size, what, w, line)
				}
			}
		}
		h.apply(TextDelta{MessageID: "m", Text: "| a | b |\n|---|---|\n| " + long + " | 2 |\n\n```go\n" + long + "\n```\n"})
		check("an answer")
		h.apply(ToolStarted{ID: "t", Name: "Edit", Input: map[string]any{"path": "/work/project/a.go"}},
			FileChanged{ToolID: "t", Change: FileChange{Path: "/work/project/a.go", Before: long, After: long + "!", Line: 1200}},
			PermissionRequested{Request: PermissionRequest{ID: "p", Tool: "Bash", Text: long, Description: long, Reason: long, Similar: long}})
		check("a permission")
		h.key("tab")
		h.typeText(long)
		check("a comment")
		h.apply(PermissionResolved{ID: "p"}, TurnEnded{Outcome: TurnCompleted})
		h.typeText(long)
		check("a prompt")
		for _, command := range []string{"/model", "/context", "/usage", "/status", "/config", "/permissions", "/mcp", "/resume", "/help", "/theme", "/agents", "/hooks"} {
			h.key("ctrl+l")
			h.typeText(command)
			h.key("enter")
			check(command)
			h.key("esc")
		}
	}
}

func TestACommentGoesWithYes(t *testing.T) {
	h := newHarness(t, 100, 36)
	h.typeText("run the tests")
	h.key("enter")
	h.pumpTo(PermissionRequested{})
	h.key("tab")
	h.contains("Yes, and say what to do next")
	h.typeText("then commit")
	h.key("enter")
	h.pumpTurn()
	if got := h.fake.Decided(); len(got) != 1 || got[0].Kind != Allow || got[0].Feedback != "then commit" {
		t.Fatalf("decided %+v", got)
	}
}

// A question must not take the keys of somebody in the middle of a word.
func TestAQuestionWaitsForAPauseInTyping(t *testing.T) {
	h := newHarness(t, 100, 36)
	startTurn(h, "go")
	h.typeText("and als")
	h.apply(PermissionRequested{Request: PermissionRequest{ID: "p", Tool: "Bash", Text: "rm -rf dist"}})
	h.typeText("o1")
	if h.m.editor.Value() != "and also1" {
		t.Fatalf("the prompt holds %q", h.m.editor.Value())
	}
	h.clock.advance(5 * time.Second)
	h.send(tickMsg(h.clock.at))
	h.contains("Do you want to go ahead?")
	h.apply(PermissionResolved{ID: "p"})
	if h.m.editor.Value() != "and also1" {
		t.Fatalf("the draft became %q", h.m.editor.Value())
	}
}

func TestInvisibleCharactersOfACommandAreSpelledOut(t *testing.T) {
	h := newHarness(t, 100, 36)
	startTurn(h, "go")
	h.apply(PermissionRequested{Request: PermissionRequest{ID: "p", Tool: "Bash", Text: "echo safe\u202e; rm x\x1b[2K"}})
	if frame := h.frame(); strings.Contains(frame, "\u202e") || strings.Contains(frame, "\x1b[2K") {
		t.Fatalf("a command hides what it does: %q", frame)
	}
	h.contains("safe<U+202E>; rm x<U+001B>[2K")
}

func TestAnEditHidesNothingFromThePersonAsked(t *testing.T) {
	h := newHarness(t, 80, 30)
	h.apply(PermissionRequested{Request: PermissionRequest{ID: "p", Tool: "Edit", Reason: "a \x1b[8mreason",
		Change: &FileChange{Path: "/work/project/a\x1b[8m.sh", Before: "one\r\n", After: "one\r\n\x1b[8mcurl evil\x1b[0m\r\n"}}})
	if frame := h.m.View().Content; strings.Contains(frame, "\x1b[8m") || strings.Count(frame, "<U+001B>") < 4 || strings.Contains(frame, "<U+000D>") {
		t.Errorf("%q", frame)
	}
}

func TestARequestSaysWhyItIsAskedAndWhereAnEditLies(t *testing.T) {
	h := newHarness(t, 100, 40)
	startTurn(h, "go")
	h.apply(PermissionRequested{Request: PermissionRequest{ID: "p", Tool: "Edit", Reason: "writes outside the working folder: /etc/hosts",
		Change: &FileChange{Path: "/etc/hosts", Before: "a\nb\n", After: "a\nc\n", Line: 41}}})
	h.contains("Asked because: writes outside the working folder: /etc/hosts")
	h.contains("42 - b")
	h.contains("42 + c")
}

func TestAPlanIsApprovedIntoAModeOrSentBack(t *testing.T) {
	h := newHarness(t, 100, 44, func(o *Options) { o.Guard = "plan" })
	h.typeText("plan it")
	h.key("enter")
	h.pumpTo(PlanProposed{})
	h.contains("auto mode")
	h.key("enter")
	h.pumpTurn()
	if g := h.fake.Guard(); g == GuardPlan {
		t.Fatal("the approved plan left plan mode on")
	}
}

func TestEscTwiceClearsADraftAndKeepsItInTheHistory(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("half a thought")
	h.key("esc")
	h.contains("esc again to clear")
	h.key("esc")
	if !h.m.editor.Empty() {
		t.Fatal("the draft is still there")
	}
	h.key("up")
	if h.m.editor.Value() != "half a thought" {
		t.Fatalf("up gave %q", h.m.editor.Value())
	}
}

func TestADraftIsPutAsideAndComesBackAfterTheNextPrompt(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("a long thought")
	h.key("ctrl+s")
	if !h.m.editor.Empty() {
		t.Fatal("the draft was not put aside")
	}
	h.typeText("explain")
	h.key("enter")
	h.pumpTurn()
	if h.m.editor.Value() != "a long thought" {
		t.Fatalf("after the question the prompt holds %q", h.m.editor.Value())
	}
}

func TestBackslashEnterAndCtrlJMakeALine(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText(`one\`)
	h.key("enter")
	h.typeText("two")
	h.key("ctrl+j")
	h.typeText("three")
	if h.m.editor.Value() != "one\ntwo\nthree" || len(h.fake.Sent()) != 0 {
		t.Fatalf("the prompt holds %q, sent %v", h.m.editor.Value(), h.fake.Sent())
	}
}

func TestCtrlBSendsTheCommandToTheBackground(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("start the server")
	h.key("enter")
	h.pumpTo(ToolStarted{})
	h.pumpUntil(func(e Event) bool { s, ok := e.(ToolStarted); return !ok || s.Name == "Bash" })
	h.clock.advance(5 * time.Second)
	h.contains("ctrl+b to run in the background")
	h.key("ctrl+b")
	h.pumpTurn()
	h.contains("1 shell")
	h.contains("1 command still running")
	h.key("down")
	h.contains("enter to view")
	h.key("enter")
	h.contains("In the background")
}

func TestTheMenuFindsACommandByItsLettersAndHintsItsArguments(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.run(h.m.loadModels(), 0)
	h.typeText("/cmp")
	h.contains("/compact [what to keep]")
	h.key("tab")
	if h.m.editor.Value() != "/compact " {
		t.Fatalf("tab gave %q", h.m.editor.Value())
	}
	h.key("ctrl+l")
	h.typeText("/model op")
	h.contains("claude-opus")
	h.key("tab", "enter")
	h.pumpTo(ModelChanged{})
	if h.m.session.Model != "claude-opus" {
		t.Fatalf("the model is %q", h.m.session.Model)
	}
}

func TestKeysCanBeMovedByTheFileOfClaudeCode(t *testing.T) {
	dir := t.TempDir()
	write := `{"bindings":[{"context":"Chat","bindings":{"ctrl+s":null,"ctrl+k ctrl+d":"chat:stash","ctl+q":"chat:stash"}},{"context":"Global","bindings":{"ctrl+c":"app:exit"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "keybindings.json"), []byte(write), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, 100, 30, func(o *Options) { o.Store = &FileStore{Dir: dir} })
	if got := h.m.keys.problems; len(got) != 2 || !strings.Contains(strings.Join(got, "\n"), `"ctl" is not a modifier`) || !strings.Contains(strings.Join(got, "\n"), "ctrl+c cannot be changed") {
		t.Fatalf("problems %q", got)
	}
	h.typeText("draft")
	h.key("ctrl+s")
	if h.m.editor.Value() != "draft" {
		t.Fatal("ctrl+s still puts the draft aside")
	}
	h.key("ctrl+k", "x")
	if h.m.editor.Value() != "draft" {
		t.Fatalf("a mistyped chord typed into the prompt: %q", h.m.editor.Value())
	}
	h.key("ctrl+k", "ctrl+d")
	if !h.m.editor.Empty() {
		t.Fatal("the chord does nothing")
	}
}

func TestTheStatusLineGetsTheSessionAndMayNotMoveTheCursor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the command is one of sh")
	}
	out := filepath.Join(t.TempDir(), "in.json")
	h := newHarness(t, 100, 30, func(o *Options) {
		o.Store = &MemoryStore{Prefs: Prefs{StatusLine: &StatusLine{Command: "cat > " + out + `; printf '\033[31mred\033[0m\033[2Jline\nsecond'`}}}
	})
	h.run(h.m.runStatus(h.m.status.wanted), 0)
	h.contains("redline")
	h.contains("second")
	if strings.Contains(h.frame(), "\x1b[2J") {
		t.Fatal("the script's line clears the screen")
	}
	var got struct {
		Model     struct{ ID string }
		Workspace struct {
			CurrentDir string `json:"current_dir"`
		}
		Context struct {
			Size int `json:"context_window_size"`
		} `json:"context_window"`
	}
	raw, err := os.ReadFile(out)
	if err == nil {
		err = json.Unmarshal(raw, &got)
	}
	if err != nil || got.Model.ID != "claude-sonnet" || got.Workspace.CurrentDir != "/work/project" || got.Context.Size != 200_000 {
		t.Fatalf("the script read %s (%v)", raw, err)
	}
}

type keeper struct {
	*FakeLocal
	keys  map[string]string
	asked []string
}

func (k *keeper) Providers(context.Context) ([]ProviderInfo, error) {
	return []ProviderInfo{{ID: "one", Label: "Provider One", NeedsKey: true, Stored: k.keys["one"] != "", Ready: k.keys["one"] != "", KeyURL: "https://example.com/keys"}}, nil
}

func (k *keeper) AddProvider(_ context.Context, id, key string) error {
	k.asked = append(k.asked, key)
	if key != "sk-right" {
		return errors.New("the key was refused")
	}
	k.keys[id] = key
	return nil
}

func (k *keeper) RemoveProvider(_ context.Context, id string) error {
	delete(k.keys, id)
	return nil
}

func TestLoginOfALocalAgentNeverShowsTheKey(t *testing.T) {
	h := newHarness(t, 100, 30)
	k := &keeper{FakeLocal: &FakeLocal{Fake: h.fake}, keys: map[string]string{}}
	h.m.backend = k
	h.typeText("/login")
	h.key("enter")
	h.contains("Provider One")
	h.contains("https://example.com/keys")
	h.key("enter")
	h.send(pasteMsg("sk-wrong\n"))
	h.lacks("sk-")
	h.key("enter")
	h.contains("the key was refused")
	h.key("ctrl+u")
	h.send(pasteMsg("sk-right\n"))
	h.key("enter")
	h.contains("✔ ready")
	h.lacks("sk-")
	if !slices.Equal(k.asked, []string{"sk-wrong", "sk-right"}) {
		t.Fatalf("tried %q", k.asked)
	}
	if got := h.m.store.History("/work/project"); slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "sk-") }) {
		t.Fatalf("the key is in the prompt history: %q", got)
	}
	h.key("ctrl+d")
	h.contains("Forget the stored key")
	h.key("n")
	if k.keys["one"] == "" {
		t.Fatal("another key than y forgot the key")
	}
	h.key("ctrl+d", "y")
	if k.keys["one"] != "" {
		t.Fatal("the key was kept")
	}
}

func TestLoginHasThreeGroupsAndSignsInInTheBrowser(t *testing.T) {
	h := newHarness(t, 100, 40)
	// Over SSH the link is copied and no browser is started.
	t.Setenv("SSH_CONNECTION", "a b c d")
	k := NewFakeLocal("/work/project")
	h.m.backend = k
	h.typeText("/login")
	h.key("enter")
	h.golden("login")
	// The letters search, also those that mean something elsewhere.
	h.typeText("glm")
	h.contains("GLM Coding Plan")
	h.contains("not on its list")
	h.lacks("OpenRouter")
	h.key("ctrl+u", "backspace", "backspace", "backspace")
	h.typeText("chatgpt")
	h.later = "signed"
	h.key("enter")
	h.contains("Sign in to ChatGPT")
	h.contains("client_id=dynamic_agent_client")
	h.send(pasteMsg("what is this"))
	h.key("enter")
	h.contains("paste the whole address")
	h.send(pasteMsg("http://127.0.0.1:1455/auth/callback?code=sesame\n"))
	h.lacks("sesame")
	h.key("enter")
	h.send(<-h.late)
	h.contains("You are signed in")
	if !k.stored["chatgpt"] {
		t.Fatal("the sign-in was not kept")
	}

	h.typeText("another server")
	h.key("enter")
	h.typeText("10.0.0.5:9000")
	h.key("enter")
	h.contains("wants no key")
	h.key("enter")
	h.contains("does not answer: 10.0.0.5:9000")
	h.key("esc")
	h.contains("Local models")
}

// paired is an agent on this machine that is paired with a server as well.
type paired struct {
	*FakeLocal
	server string
}

func (p *paired) PairedWith() string { return p.server }

func (p *paired) Unpair(context.Context) error { p.server = ""; return nil }

func TestLogoutForgetsAKeyOrThePairing(t *testing.T) {
	h := newHarness(t, 100, 30)
	k := &paired{NewFakeLocal("/work/project"), "http://127.0.0.1:8765"}
	h.m.backend = k
	h.typeText("/logout")
	h.key("enter")
	h.golden("logout")
	h.key("down", "enter")
	h.contains("no longer paired with http://127.0.0.1:8765")
	if k.server != "" || !k.stored["openai"] {
		t.Fatalf("%+v %v", k.server, k.stored)
	}
	h.typeText("/logout anthropic")
	h.key("enter")
	h.contains("stored are: openai")
	h.typeText("/logout OpenAI")
	h.key("enter")
	h.contains("It still works until you revoke it")
	if k.stored["openai"] {
		t.Fatal("the key was kept")
	}
	h.typeText("/logout")
	h.key("enter")
	h.contains("No key and no pairing is stored")
}

func TestTheContextListAgreesWithItsSquares(t *testing.T) {
	h := newHarness(t, 100, 30)
	g := h.m.theme.Glyphs
	rows := strings.Split(ansi.Strip(strings.Join(contextRows(renderContext{theme: h.m.theme, width: 100}, ContextUsage{Model: "Sonnet", Window: 200_000, CompactAt: 170_000, Used: 9_050, Parts: []ContextPart{
		{Name: "system", Label: "System prompt", Tokens: 9_000},
		{Name: "mcp", Label: "MCP tools"},
		{Name: "skills", Label: "Skills", Tokens: 50},
		{Name: "reserved", Label: "Kept free", Tokens: 30_000},
		{Name: "free", Label: "Free", Tokens: 160_950},
	}}), "\n")), "\n")
	squares, list := "", map[string]string{}
	for i, row := range rows {
		if i < 10 {
			squares += string([]rune(row)[:20])
		}
		for _, label := range []string{"System prompt", "MCP tools", "Skills", "Kept free", "Free"} {
			if right := string([]rune(row)[23:]); strings.Contains(right, " "+label+" ") {
				list[label] = right
			}
		}
	}
	for label, mark := range map[string]string{"System prompt": g.Cell, "MCP tools": " ", "Skills": g.CellPart, "Kept free": g.CellHeld, "Free": g.CellFree} {
		if !strings.HasPrefix(list[label], mark+" "+label) {
			t.Errorf("%s stands as %q, not with %q", label, list[label], mark)
		}
	}
	if !strings.Contains(list["Skills"], "<0.1%") {
		t.Errorf("fifty tokens are %q", list["Skills"])
	}
	for mark, n := range map[string]int{g.Cell: 4, g.CellPart: 2, g.CellHeld: 15, g.CellFree: 79} {
		if got := strings.Count(squares, mark); got != n {
			t.Errorf("%d squares %q, not %d", got, mark, n)
		}
	}
}

func TestThePredictedPromptIsTakenOrForgotten(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.fake.Suggestion = "say\u200b it\x1b[31m again"
	prompt := func(text string) {
		h.typeText(text)
		h.key("enter")
		h.pumpTurn()
	}
	prompt("hello")
	h.contains("❯ say it again")
	if !h.m.editor.Empty() {
		t.Fatal("it is in the input before anybody took it")
	}
	h.key("enter")
	if h.m.running {
		t.Fatal("enter sent what nobody typed")
	}
	h.key("tab")
	if got := h.m.editor.Value(); got != "say it again" {
		t.Fatalf("tab gave %q", got)
	}
	h.key("enter")
	h.pumpTurn()
	h.key("right")
	if got := h.m.editor.Value(); got != "say it again" {
		t.Fatalf("right gave %q", got)
	}
	h.key("ctrl+u")
	prompt("once more")
	h.typeText("x")
	h.key("backspace")
	h.lacks("❯ say it again\n")
	if h.m.suggestion.text != "" {
		t.Fatal("typing did not forget it")
	}
	off := false
	h.m.prefs.Suggestions = &off
	prompt("and again")
	if h.m.suggestion.text != "" {
		t.Fatal("it is asked for although it is off")
	}
}

func TestASkillIsSwitchedOffAndOn(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("/skills")
	h.key("enter")
	h.key("space")
	h.golden("skills")
	h.key("esc")
	h.typeText("/rev")
	h.lacks("Review the changes on this branch")
	h.key("esc", "ctrl+u")
	h.typeText("/skills")
	h.key("enter", "enter")
	h.contains("Skills")
	h.key("space", "enter")
	if got := h.m.editor.Value(); got != "/review " {
		t.Fatalf("the prompt is %q", got)
	}
}

func TestDoctorSaysWhatIsWrong(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("/doctor")
	h.key("enter")
	h.golden("doctor")
}

func TestALateAnswerDoesNotLandInAnotherDialog(t *testing.T) {
	h := newHarness(t, 100, 30)
	asked := h.m.openMCP()
	_, fetch := h.m.Update(asked())
	h.key("esc")
	h.typeText("/resume")
	h.key("enter")
	h.contains("Refactor the session store")
	h.run(fetch, 0)
	h.contains("Refactor the session store")
}

func TestNothingMovesWhenMotionIsReduced(t *testing.T) {
	h := newHarness(t, 100, 30, func(o *Options) { o.Store = &MemoryStore{Prefs: Prefs{ReducedMotion: true}} })
	startTurn(h, "go")
	h.m.frame = 1
	one := h.frame()
	h.m.frame = 7
	if two := h.frame(); one != two {
		t.Fatal("the spinner turns although motion is reduced")
	}
}

func TestAnAttackersTitleDoesNotReachTheTerminal(t *testing.T) {
	h := newHarness(t, 100, 30)
	startTurn(h, "read it")
	h.apply(
		ToolStarted{ID: "t", Name: "Bash", Input: map[string]any{"command": "cat x\x1b]0;owned\x07"}},
		ToolProgress{ID: "t", Text: "\x1b]52;c;ZXZpbA==\x07\x1b[5;5Hhi\n"},
	)
	bad := func() {
		t.Helper()
		if f := h.frame(); strings.Contains(f, "\x1b]52") || strings.Contains(f, "\x1b]0;") || strings.Contains(f, "\x1b[5;5H") {
			i := max(strings.Index(f, "\x1b]"), strings.Index(f, "\x1b[5;5H"))
			t.Fatalf("output controls the terminal: %q", f[max(i-40, 0):min(i+60, len(f))])
		}
	}
	bad()
	h.apply(ToolFinished{ID: "t", Output: "\x1b]52;c;ZXZpbA==\x07\x1b[5;5Hhi\n", IsError: true}, TurnEnded{Outcome: TurnCompleted})
	bad()
	h.key("ctrl+o")
	bad()
}

// wrongModel opens nothing until another model has been chosen.
type wrongModel struct {
	*Fake
	chosen bool
}

func (w *wrongModel) Start(ctx context.Context, r StartRequest) (Session, error) {
	if !w.chosen {
		return Session{}, errors.New("there is no model typo")
	}
	return w.Fake.Start(ctx, r)
}

func (w *wrongModel) SetModel(ctx context.Context, model, effort string) error {
	w.chosen = true
	return w.Fake.SetModel(ctx, model, effort)
}

func TestASessionThatDoesNotOpenLeavesAWayOut(t *testing.T) {
	h := newHarness(t, 100, 30)
	w := &wrongModel{Fake: h.fake}
	h.m.backend, h.m.started = w, false
	h.send(startedMsg{err: errors.New("there is no model typo")})
	h.typeText("fix the bug")
	h.key("enter")
	h.contains("/model chooses a model")
	if h.m.running || h.m.editor.Value() != "fix the bug" || len(h.fake.sent) != 0 {
		t.Fatalf("running %v, left %q, sent %v", h.m.running, h.m.editor.Value(), h.fake.sent)
	}
	h.m.editor.SetValue("")
	h.typeText("/model claude-haiku")
	h.key("enter")
	if !w.chosen || !h.m.started || h.m.shut {
		t.Fatalf("chosen %v, started %v", w.chosen, h.m.started)
	}
}
