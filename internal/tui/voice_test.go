package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/voice"
)

// fakeVoice is somebody who speaks as the test says.
type fakeVoice struct {
	ready     voice.Ready
	now       voice.Heard
	listens   int
	finished  bool
	cancelled bool
}

func (f *fakeVoice) Ready(context.Context) voice.Ready { return f.ready }
func (f *fakeVoice) Listen(context.Context) voice.Dictation {
	f.listens++
	f.finished, f.cancelled, f.now = false, false, voice.Heard{Silent: true}
	return f
}
func (f *fakeVoice) Now() voice.Heard { return f.now }
func (f *fakeVoice) Finish()          { f.finished = true }
func (f *fakeVoice) Cancel()          { f.cancelled = true }

func (f *fakeVoice) says(text string) {
	f.now = voice.Heard{Stage: voice.Hearing, Text: text, Levels: []float64{0, 0.1, 0.2, 0.5, 0.9, 1, 0.7, 0.4, 0.3, 0.6, 0.8, 0.5, 0.2, 0.1}}
}

func (f *fakeVoice) done(text string, err error) {
	f.now.Stage, f.now.Text, f.now.Err, f.now.Took = voice.Done, text, err, 1200*time.Millisecond
}

func speaking(t *testing.T, width, height int) (*harness, *fakeVoice) {
	t.Helper()
	f := &fakeVoice{ready: voice.Ready{Condition: feature.Ready, Key: "ctrl+space", With: "Parakeet Redux"}}
	h := newHarness(t, width, height, func(o *Options) { o.Voice = f })
	h.run(h.m.lookAtVoice(nil), 0)
	return h, f
}

func (h *harness) tick(d time.Duration) {
	h.clock.advance(d)
	h.send(tickMsg(h.clock.now()))
}

func TestVoiceFrames(t *testing.T) {
	h, f := speaking(t, 100, 20)
	h.typeText("Please ")
	h.key("ctrl+space")
	h.golden("voice-opening")
	f.says("add a test for the login page")
	h.tick(7 * time.Second)
	h.golden("voice-hearing")
	f.says(strings.Repeat("and then look at the function that reads the configuration ", 8))
	h.golden("voice-long")
	h.key("ctrl+space")
	h.tick(100 * time.Millisecond)
	h.golden("voice-finishing")
	f.done("add a test for the login page.", nil)
	h.tick(100 * time.Millisecond)
	h.golden("voice-done")

	h, f = speaking(t, 60, 16)
	h.key("ctrl+space")
	f.says("")
	f.now.Silent, f.now.Levels = true, make([]float64, 30)
	h.tick(4 * time.Second)
	h.golden("voice-silent-narrow")
}

func TestTheVoiceTestFrames(t *testing.T) {
	h, f := speaking(t, 100, 20)
	h.typeText("/voice test")
	h.key("enter")
	f.says("one two")
	h.tick(3 * time.Second)
	h.golden("voice-test")
	h.key("enter")
	f.done("one two three", nil)
	h.golden("voice-test-done")
	h.key("r")
	f.done("", errors.New("no program to record with was found. Install pulseaudio-utils (parec), pipewire-bin (pw-record) or alsa-utils (arecord)"))
	h.golden("voice-test-failed")
	h.key("esc")
	if h.m.dialog != nil || !f.cancelled || h.m.editor.Value() != "" {
		t.Error("the test is not closed, or has left something")
	}
}

func TestSpokenWordsGoToTheCursor(t *testing.T) {
	for before, want := range map[string]string{"": "hello", "say": "say hello", "say ": "say hello", "say (": "say (hello"} {
		h, f := speaking(t, 80, 20)
		h.typeText(before)
		h.key("ctrl+space")
		f.says("hel")
		h.key("enter")
		if !f.finished {
			t.Fatal("enter does not end it")
		}
		f.done("hello", nil)
		h.tick(time.Second)
		if got := h.m.editor.Value(); got != want || h.m.voice.spoken != nil || len(h.fake.Sent()) > 0 {
			t.Errorf("%q became %q", before, got)
		}
	}
	h, f := speaking(t, 80, 20)
	h.typeText("one three")
	h.m.editor.SetCursor(4)
	h.key("ctrl+space")
	f.done("two", nil)
	h.tick(time.Second)
	if got := h.m.editor.Value(); got != "one two three" {
		t.Errorf("in the middle: %q", got)
	}
}

func TestSpokenWordsAreSentOnlyWhenWanted(t *testing.T) {
	h, f := speaking(t, 80, 20)
	f.ready.Send = true
	h.run(h.m.lookAtVoice(nil), 0)
	h.key("ctrl+space", "ctrl+space")
	f.done("go on", errors.New("the microphone was unplugged"))
	h.tick(time.Second)
	if h.m.editor.Value() != "go on" || !strings.Contains(h.plain(), "unplugged") {
		t.Error("half of what was said was sent, or the failure is not told")
	}
	h.key("ctrl+space", "ctrl+space")
	f.done("please", nil)
	h.tick(time.Second)
	if h.m.editor.Value() != "" || !h.m.running {
		t.Errorf("it was not sent: %q", h.m.editor.Value())
	}
}

func TestEscThrowsAwayWhatIsSaid(t *testing.T) {
	for _, key := range []string{"esc", "ctrl+c"} {
		h, f := speaking(t, 80, 20)
		h.typeText("kept")
		h.key("ctrl+space")
		f.says("lost")
		h.key(key)
		h.tick(time.Second)
		if !f.cancelled || h.m.voice.spoken != nil || h.m.editor.Value() != "kept" || h.m.quitting {
			t.Errorf("%s: %q", key, h.m.editor.Value())
		}
	}
}

func TestAHeldKeyEndsWithItsRelease(t *testing.T) {
	space := tea.KeyPressMsg{Code: tea.KeySpace, Mod: tea.ModCtrl}
	again := space
	again.IsRepeat = true

	// Where the terminal tells of it. The key counts, without the ctrl that was let go before it.
	h, f := speaking(t, 80, 20)
	h.m.voice.releases = true
	h.send(space)
	h.tick(100 * time.Millisecond)
	h.send(tea.KeyReleaseMsg{Code: tea.KeySpace})
	if f.finished {
		t.Error("a short press has ended it")
	}
	h.send(again)
	h.tick(2 * time.Second)
	h.send(tea.KeyReleaseMsg{Code: 'a'})
	if f.finished {
		t.Error("another key has ended it")
	}
	h.send(tea.KeyReleaseMsg{Code: tea.KeySpace})
	if !f.finished {
		t.Error("it goes on after the key was let go")
	}

	// Where it does not, a held key is one that repeats.
	h, f = speaking(t, 80, 20)
	h.send(space)
	h.clock.advance(500 * time.Millisecond)
	for range 20 {
		h.send(space)
		h.tick(50 * time.Millisecond)
	}
	if f.finished {
		t.Error("it has ended while the key was down")
	}
	h.tick(500 * time.Millisecond)
	if !f.finished || f.listens != 1 {
		t.Error("it goes on after the repeats have stopped")
	}

	h, f = speaking(t, 80, 20)
	h.send(space)
	h.tick(2 * time.Second)
	h.send(space)
	if !f.finished {
		t.Error("a second press does not end it")
	}
}

func TestQuestionsWaitForTheVoice(t *testing.T) {
	h, f := speaking(t, 80, 24)
	h.key("ctrl+space")
	h.m.asks = append(h.m.asks, &asideDialog{question: "may I?"})
	h.tick(time.Second)
	if h.m.dialog != nil {
		t.Fatal("a question has come between")
	}
	f.done("yes", nil)
	h.tick(time.Second)
	h.tick(10 * time.Second)
	if h.m.dialog == nil {
		t.Error("the question was forgotten")
	}
}

func TestTheKeyOfTheVoice(t *testing.T) {
	h, f := speaking(t, 80, 24)
	if !h.m.View().KeyboardEnhancements.ReportEventTypes {
		t.Error("the terminal is not asked for releases")
	}
	f.ready.Key = "f9"
	h.run(h.m.lookAtVoice(nil), 0)
	if h.key("ctrl+space"); f.listens != 0 {
		t.Error("the old key is still one")
	}
	if h.m.keyFor("Chat", voiceAction) != "f9" {
		t.Error("the new one is not")
	}
	f.ready.Condition = feature.Off
	h.run(h.m.lookAtVoice(nil), 0)
	if h.m.keyFor("Chat", voiceAction) != "" || h.m.View().KeyboardEnhancements.ReportEventTypes {
		t.Error("it has a key while it is off")
	}
	f.ready = voice.Ready{Condition: feature.Missing, Text: "not installed", Key: "f9"}
	h.typeText("/voice")
	h.key("enter")
	if f.listens != 0 || !strings.Contains(h.plain(), "not installed on this machine") {
		t.Error("what is missing is not said")
	}

	without := newHarness(t, 80, 24)
	without.typeText("/voice")
	without.key("enter")
	if !strings.Contains(without.plain(), "There is no command /voice") {
		t.Error("it is offered where there is none")
	}
}
