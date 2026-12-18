package tui

import (
	"errors"
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/voice"
)

// agentsHarness is a conversation with the screen of the agents open.
func agentsHarness(t *testing.T, width, height int) (*harness, *FakeAgents) {
	f := NewFakeAgents(testEpoch)
	h := newHarness(t, width, height, func(o *Options) { o.Agents = f })
	h.slash("/agents")
	h.rows(f)
	return h, f
}

// rows hands the screen what there is now.
func (h *harness) rows(f *FakeAgents) {
	h.send(agentsMsg(func(m *Model, s *agentsScreen) tea.Cmd { return s.take(m, AgentRows{Rows: slices.Clone(f.Rows)}) }))
}

func TestAgentsScreen(t *testing.T) {
	h, f := agentsHarness(t, 130, 34)
	h.golden("agents_wide")
	if len(f.Opened) != 1 || f.Opened[0].Whole {
		t.Fatalf("the chosen one is looked at by %+v", f.Opened)
	}
	h.key("f")
	h.golden("agents_by_folder")
	h.key("f", "end")
	h.shows("the conversation you came from")
	if !f.Opened[0].Closed {
		t.Error("the one that was looked at before is held on to")
	}
	h.key("up")
	h.golden("agents_facts")

	narrow, _ := agentsHarness(t, 78, 24)
	narrow.golden("agents_narrow")
}

// An agent is answered beside the list, opened over the window and left again.
func TestAnAgentIsAnsweredFromTheList(t *testing.T) {
	h, f := agentsHarness(t, 130, 34)
	ask := PermissionRequested{Request: PermissionRequest{ID: "p", Tool: "Bash", Text: "git push origin v1.2.0"}}
	h.send(nestedMsg{h.m.agents.nested, eventMsg{ask}})
	h.shows("git push origin v1.2.0", "Do you want")
	h.key("tab")
	h.golden("agents_answer")
	h.key("1")
	if got := f.Opened[0].Decided(); len(got) != 1 {
		t.Errorf("it was told %v", got)
	}
	h.slash("/exit")
	if len(f.Opened) != 2 || h.m.agents.nested.quitting || h.m.agents.inside {
		t.Error("one that was left beside the list is not shown again")
	}
	f.Opened = f.Opened[1:]
	h.key("tab", "ctrl+z", "enter")
	if len(f.Opened) != 2 || !f.Opened[1].Whole || !f.Opened[0].Closed {
		t.Fatalf("there were opened %+v", f.Opened)
	}
	h.typeText("and the tag")
	h.golden("agents_open")
	h.key("left", "left")
	if !h.m.agents.full {
		t.Error("an arrow in a text leaves the conversation")
	}
	h.key("enter")
	if sent := f.Opened[1].Sent(); len(sent) != 1 || sent[0].Text != "and the tag" {
		t.Errorf("there was sent %+v", sent)
	}
	h.key("left")
	h.shows("Waits for you")
	h.key("enter")
	h.slash("/exit")
	h.shows("Waits for you")
	if h.m.quitting {
		t.Error("leaving an agent leaves the program")
	}
	h.key("esc")
	if h.m.agents != nil || slices.ContainsFunc(f.Opened, func(v *FakeAgentView) bool { return !v.Closed }) {
		t.Error("the screen leaves something open")
	}
}

// One speaks to an agent of the list as to any other, and the key that is held reaches it.
func TestSpeakingToAnAgent(t *testing.T) {
	f, v := NewFakeAgents(testEpoch), &fakeVoice{ready: voice.Ready{Condition: feature.Ready, Key: "ctrl+space"}}
	h := newHarness(t, 130, 34, func(o *Options) { o.Agents, o.Voice = f, v })
	h.slash("/agents")
	h.rows(f)
	h.key("enter")
	h.run(h.m.agents.nested.Init(), 0)
	h.run(nest(h.m.agents.nested, h.m.agents.nested.lookAtVoice(nil)), 0)
	if !h.m.View().KeyboardEnhancements.ReportEventTypes {
		t.Error("the terminal is not asked to tell when a key is let go")
	}
	h.key("ctrl+space")
	if v.listens != 1 {
		t.Fatalf("it listens %d times", v.listens)
	}
	h.clock.advance(2 * time.Second)
	h.send(tea.KeyReleaseMsg{Code: tea.KeySpace, Mod: tea.ModCtrl})
	if !v.finished {
		t.Error("letting the key go does not end it")
	}
}

func TestAgentsAreStoppedAndDeleted(t *testing.T) {
	h, f := agentsHarness(t, 130, 34)
	h.key("x")
	f.at("push").State, f.at("push").Address = AgentInterrupted, ""
	h.rows(f)
	h.key("g", "x")
	h.shows("x again deletes it")
	h.key("down", "up")
	h.lacks("x again deletes it")
	h.key("x", "x")
	if want := []string{"stop push", "go on push", "remove push"}; !slices.Equal(f.Asked, want) {
		t.Errorf("there was asked %v", f.Asked)
	}
	h.shows("The worktree has 1 changed file", "worktree-api")
	h.key("/")
	h.typeText("router")
	h.key("enter", "i")
	h.lacks("Write the guide")
	if got := f.Asked[len(f.Asked)-1]; got != "interrupt api" {
		t.Errorf("the last thing asked is %q", got)
	}
}

func TestANewAgent(t *testing.T) {
	h, f := agentsHarness(t, 130, 34)
	f.Refuse = errors.New("a worktree needs a git repository")
	h.key("n", "enter")
	h.shows("Say what it shall do")
	h.typeText("Find the slow query")
	h.key("tab", "tab")
	h.typeText("gpt")
	h.key("tab", "right", "right", "tab", "space")
	h.golden("agents_new")
	h.key("enter")
	h.shows("a worktree needs a git repository")
	f.Refuse = nil
	h.key("enter")
	want := NewAgent{Prompt: "Find the slow query", Folder: "/work/project", Model: "openai/gpt-6", Mode: "ask", Worktree: true}
	if len(f.Begun) != 1 || f.Begun[0] != want {
		t.Errorf("there was begun %+v", f.Begun)
	}
	h.shows("Begins when another one is done")
}

// Without the service's agents the command shows what it always did, and news call a person who is away.
func TestAgentsElsewhere(t *testing.T) {
	h := newHarness(t, 100, 24)
	h.slash("/agents")
	h.shows("reviewer")

	h = newHarness(t, 100, 24)
	news := Notice{Text: "The agent “x” waits for you", Call: true}
	if cmd := h.m.applyEvent(news, false); cmd != nil {
		t.Error("a person who looks is called")
	}
	h.send(tea.BlurMsg{})
	if cmd := h.m.applyEvent(news, false); cmd == nil {
		t.Error("a person who looks elsewhere is not called")
	}
}

func TestLeavingBehind(t *testing.T) {
	var left []string
	h := newHarness(t, 100, 24, func(o *Options) { o.Leave = func(prompt string) { left = append(left, prompt) } })
	h.slash("/background")
	h.shows("There is nothing to go on with yet")
	h.slash("/background run all the tests")
	if !slices.Equal(left, []string{"run all the tests"}) || !h.m.quitting {
		t.Errorf("it was left with %q", left)
	}
}

func TestTheMouseInTheAgents(t *testing.T) {
	h, f := agentsHarness(t, 130, 34)
	click := func(x, y int) {
		h.frame() // the mouse goes by what was drawn
		h.send(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	}
	click(6, 9)
	if h.m.agents.chosen != "api" || len(f.Opened) != 2 {
		t.Errorf("a click chose %q", h.m.agents.chosen)
	}
	click(80, 30)
	if !h.m.agents.inside {
		t.Error("a click into the conversation does not go there")
	}
	click(6, 9)
	if h.m.agents.inside || h.m.agents.full {
		t.Error("a click on the list does not lead back")
	}
	click(6, 9)
	if !h.m.agents.full {
		t.Error("a second click does not open it")
	}
}
