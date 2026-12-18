package tui

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func aGoal(change func(*Goal)) GoalChanged {
	g := &Goal{Text: "Make every read of the store take under 2 ms", State: GoalRunning, Phase: GoalWorking, Turns: 2, Worked: 4 * time.Minute, At: testEpoch, CostUSD: 0.42, Limits: fakeLimits()}
	if change != nil {
		change(g)
	}
	return GoalChanged{Goal: g}
}

// pumpGoal takes the fake's events until the goal is in this state.
func (h *harness) pumpGoal(state GoalState) {
	h.t.Helper()
	h.pumpUntil(func(e Event) bool {
		c, ok := e.(GoalChanged)
		return ok && c.Goal != nil && c.Goal.State == state
	})
}

func TestFrameGoalAtWork(t *testing.T) {
	h := newHarness(t, 100, 34)
	h.apply(aGoal(nil), UserMessage{ID: "u1", Display: "/goal Make every read of the store take under 2 ms", At: testEpoch},
		TurnStarted{RunID: "r1", At: testEpoch},
		TextDelta{MessageID: "m1", Text: "The index is there now."}, MessageDone{MessageID: "m1"},
		TurnEnded{RunID: "r1"},
		GoalNote{Verdict: VerdictContinue, Text: "Reads are fast; two cases of the cursor are not", Turns: 1,
			Next: "Profile the two cases of the cursor, mend the cause, and measure the whole package again, not only the two."},
		TurnStarted{RunID: "r2", At: testEpoch},
		ToolStarted{ID: "t1", Name: "Bash", Input: map[string]any{"command": "go test -bench . ./store"}, At: testEpoch})
	h.clock.advance(75 * time.Second)
	h.golden("goal-working")
}

func TestFrameGoalReached(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.apply(aGoal(nil), TurnStarted{RunID: "r1", At: testEpoch}, TextDelta{MessageID: "m1", Text: "All under 2 ms."}, TurnEnded{RunID: "r1"},
		GoalNote{Verdict: VerdictReached, Text: "Every read takes under 2 ms, as the last measurement shows.", Turns: 3, Worked: 6 * time.Minute, CostUSD: 0.61},
		aGoal(func(g *Goal) { g.State = GoalReached }))
	h.golden("goal-reached")
}

func TestFrameGoalPanel(t *testing.T) {
	h := newHarness(t, 80, 30)
	h.apply(aGoal(func(g *Goal) { g.State, g.Reason = GoalPaused, "The limit of 20 turns is reached" }))
	h.typeText("/goal")
	h.key("enter")
	h.golden("goal-panel")
}

func TestAGoalGoesOnByItself(t *testing.T) {
	h := newHarness(t, 100, 40)
	h.typeText("/goal make the reads of the store fast")
	h.key("enter")
	h.pumpGoal(GoalReached)
	h.pumpTo(GoalNote{})
	h.contains("Goal reached")
	if n := strings.Count(h.plain(), "❯ /goal make the reads"); n > 1 || len(h.fake.Sent()) != 1 {
		t.Fatalf("shown %d times, sent %d", n, len(h.fake.Sent()))
	}
	if h.m.showsGoal() {
		t.Fatal("a reached goal still stands above the prompt")
	}
}

func TestWhatIsTypedWhileAGoalRunsIsAMessage(t *testing.T) {
	h := newHarness(t, 100, 40)
	h.apply(aGoal(nil), TurnStarted{RunID: "r1", At: testEpoch})
	h.typeText("use the old index")
	h.key("enter")
	if sent := h.fake.Sent(); len(sent) != 1 || sent[0].Text != "use the old index" || !h.m.goalRuns() {
		t.Fatalf("%+v", sent)
	}
}

// Between two turns nothing runs but the judge, and esc has to reach it all the same.
func TestEscPausesAGoalBetweenItsTurns(t *testing.T) {
	h := newHarness(t, 100, 40)
	h.fake.goal.goal = aGoal(nil).Goal
	h.apply(aGoal(func(g *Goal) { g.Phase = GoalJudging }))
	h.contains("checking whether it is reached")
	h.key("esc")
	h.pumpGoal(GoalPaused)
	h.pumpTo(GoalNote{})
	h.contains("Goal paused · Interrupted")
}

func TestAPauseInTheTurnIsToldAfterIt(t *testing.T) {
	h := newHarness(t, 100, 40)
	h.apply(aGoal(nil), TurnStarted{RunID: "r1", At: testEpoch}, GoalNote{Verdict: VerdictPaused, Text: "Interrupted"},
		aGoal(func(g *Goal) { g.State = GoalPaused }))
	if len(h.m.blocks) != 1 {
		t.Fatalf("%d blocks", len(h.m.blocks))
	}
	h.apply(TurnEnded{RunID: "r1", Outcome: TurnInterrupted})
	var kinds []blockKind
	for _, b := range h.m.blocks[1:] {
		kinds = append(kinds, b.kind)
	}
	if !reflect.DeepEqual(kinds, []blockKind{blockInterrupted, blockGoal}) {
		t.Fatalf("%v", kinds)
	}
}

func TestTheLimitsOfAGoal(t *testing.T) {
	h := newHarness(t, 100, 40)
	h.typeText("/goal limits")
	h.key("enter", "right", "down", "left", "left", "enter")
	want := GoalLimits{Turns: 30, Time: time.Hour, CostUSD: 5, QuietTurns: 3}
	if got := h.fake.UsualGoalLimits(); got != want {
		t.Fatalf("%+v", got)
	}
	h.contains("A new goal pauses after 30 turns · 1 h · $5.00")

	turns := goalLimitRows[0]
	for _, c := range []struct {
		at    float64
		delta int
		want  float64
	}{{20, 1, 30}, {100, 1, 0}, {0, 1, 0}, {0, -1, 100}, {7, 1, 10}, {7, -1, 5}, {3, -1, 3}} {
		if got := turns.next(c.at, c.delta); got != c.want {
			t.Errorf("%v by %d: %v, not %v", c.at, c.delta, got, c.want)
		}
	}
}

func TestAGoalWithoutOne(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.typeText("/goal pause")
	h.key("enter")
	h.contains("There is no goal")
	if len(h.fake.Sent()) != 0 {
		t.Fatal("the word was set as a goal")
	}
}
