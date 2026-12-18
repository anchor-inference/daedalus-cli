package tui

import (
	"slices"
	"testing"
)

func backgroundScreen(t *testing.T, width, height int, command string) (*harness, *FakeBackground) {
	t.Helper()
	f := NewFakeBackground()
	h := newHarness(t, width, height, func(o *Options) { o.Background = f })
	h.typeText(command)
	h.key("enter")
	return h, f
}

func TestBackgroundFrames(t *testing.T) {
	h, _ := backgroundScreen(t, 110, 24, "/services")
	h.golden("background-programs")
	h.key("tab")
	h.golden("background-schedules")
	h.key("enter")
	h.golden("background-runs")
	h.key("esc")
	h.contains("dependency-check")
	h, _ = backgroundScreen(t, 60, 24, "/services")
	h.golden("background-narrow")
	h, _ = backgroundScreen(t, 110, 24, "/services log")
	h.contains("running since 09:12")
}

// What ends something is done at once, what removes it only when asked for twice.
func TestBackgroundActions(t *testing.T) {
	h, f := backgroundScreen(t, 110, 24, "/services")
	h.key("r", "x")
	h.contains("stopped")
	h.key("x")
	h.contains("x again removes it")
	if len(f.Programs) != 2 {
		t.Fatal("one x has removed it")
	}
	h.key("down", "x") // another row was not asked about yet
	if len(f.Programs) != 2 {
		t.Fatal("the answer for one row counted for another")
	}
	h.key("x")
	if len(f.Programs) != 1 || f.Programs[0].Name != "dev-server" {
		t.Fatalf("%+v", f.Programs)
	}
	h.key("esc")
	h.typeText("/schedule")
	h.key("enter", "r", "space")
	if want := []string{"restart dev-server", "stop dev-server", "remove tests-watch", "run nightly-tests", "switch nightly-tests"}; !slices.Equal(f.Asked, want) {
		t.Errorf("%q", f.Asked)
	}
}

func TestScheduleAndLoopCommands(t *testing.T) {
	h, f := backgroundScreen(t, 110, 30, "/schedule daily 9:00 run the tests")
	h.contains("Scheduled run the tests: every daily")
	h.typeText("/schedule the tests in the morning")
	h.key("enter")
	if sent := h.fake.Sent(); len(sent) != 1 || sent[0].Text != "The person typed: /schedule the tests in the morning" || sent[0].Display != "/schedule the tests in the morning" {
		t.Errorf("%+v", sent)
	}
	h.typeText("/loop 5m look")
	h.key("enter")
	if f.Loops != "5m look" {
		t.Error(f.Loops)
	}
}

// An agent on a server has no service of this machine, and no commands that would speak of one.
func TestNoBackgroundElsewhere(t *testing.T) {
	h := newHarness(t, 110, 30)
	h.typeText("/serv")
	h.lacks("/services")
}
