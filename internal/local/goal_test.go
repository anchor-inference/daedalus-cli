package local

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

func judged(verdict string) m { return m{"text": verdict} }

func inState(state tui.GoalState) func(tui.GoalChanged) bool {
	return func(c tui.GoalChanged) bool { return c.Goal != nil && c.Goal.State == state }
}

func TestAGoalWithTheRealEngine(t *testing.T) {
	o := home(t)
	p, s := start(t, o, m{"replies": m{
		"main": []m{
			says("", call("Bash", m{"command": "sleep 0.4; echo built > out.txt", "run_in_background": true})), says("It builds."),
			{"text": "It is built.", "expect": "ended"},
			says("", call("Read", m{"file_path": "out.txt"})), says("It says built."),
		},
		"goal": []m{
			judged(`{"verdict": "continue", "next_step": "Read out.txt.", "progress": "built, not looked at"}`),
			judged(`{"verdict": "ask", "question": "Shall it be shipped?"}`),
		},
	}}, tui.StartRequest{})
	if s.Goal != nil {
		t.Fatalf("%+v", s.Goal)
	}
	p.write("notes.txt", "mind the gap\n")
	if err := p.SetGoal(p.ctx(), tui.Prompt{Text: "Build it as @notes.txt says"}); err != nil {
		t.Fatal(err)
	}
	if u := until[tui.UserMessage](p, nil); u.Display != "/goal Build it as @notes.txt says" {
		t.Fatalf("%+v", u)
	}
	// The command in the background is waited for: its end is a turn of its own, and that is judged.
	until(p, func(c tui.GoalChanged) bool { return c.Goal.Phase == tui.GoalWaiting })
	n := until[tui.GoalNote](p, nil)
	if n.Verdict != tui.VerdictContinue || n.Next != "Read out.txt." || n.Turns != 2 {
		t.Fatalf("%+v", n)
	}
	g := until(p, inState(tui.GoalAsking)).Goal
	if g.Reason != "Shall it be shipped?" || g.Turns != 3 || g.Worked < 400*time.Millisecond || g.Limits != p.UsualGoalLimits() {
		t.Fatalf("%+v", g)
	}
	if sent := strings.Join(p.requests(), "\n"); !strings.Contains(sent, "mind the gap") {
		t.Fatal("the file the goal names did not come along")
	}
	if err := p.ClearGoal(p.ctx()); err != nil {
		t.Fatal(err)
	}
	until(p, func(c tui.GoalChanged) bool { return c.Goal == nil })
}

func TestTheLimitsOfAllNewGoals(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{}}, tui.StartRequest{})
	if got := p.UsualGoalLimits(); got != (tui.GoalLimits{Turns: 20, Time: 3 * time.Hour, CostUSD: 5, QuietTurns: 3}) {
		t.Fatalf("%+v", got)
	}
	want := tui.GoalLimits{Turns: 0, Time: 90 * time.Minute, CostUSD: 0.5, QuietTurns: 2}
	if err := p.SetUsualGoalLimits(p.ctx(), want); err != nil {
		t.Fatal(err)
	}
	// They count for this conversation, after a /clear, and for the next one.
	if _, err := p.Clear(p.ctx()); err != nil {
		t.Fatal(err)
	}
	if err := p.SetGoal(p.ctx(), tui.Prompt{Text: "g"}); err != nil {
		t.Fatal(err)
	}
	if g := until(p, inState(tui.GoalRunning)).Goal; g.Limits != want {
		t.Fatalf("%+v", g.Limits)
	}
	p, _ = start(t, o, m{"replies": m{}}, tui.StartRequest{})
	if got := p.UsualGoalLimits(); got != want {
		t.Fatalf("%+v", got)
	}
}

func TestAGoalWhoseEngineDiedIsPaused(t *testing.T) {
	o := home(t)
	p, _ := start(t, o, m{"replies": m{"main": []m{says("", call("Bash", m{"command": "sleep 30"}))}}}, tui.StartRequest{})
	if err := p.SetGoal(p.ctx(), tui.Prompt{Text: "g"}); err != nil {
		t.Fatal(err)
	}
	until[tui.ToolStarted](p, nil)
	p.mu.Lock()
	pid := p.proc.Pid()
	p.mu.Unlock()
	if engine, err := os.FindProcess(pid); err != nil || engine.Kill() != nil {
		t.Fatal("the engine could not be ended", err)
	}
	if g := until(p, inState(tui.GoalPaused)).Goal; g.Reason != "The agent engine stopped" {
		t.Fatalf("%+v", g)
	}
	// The engine that takes the conversation up again has the goal, and lets it wait.
	if err := p.LimitGoal(p.ctx(), tui.GoalLimits{Turns: 4}); err != nil {
		t.Fatal(err)
	}
	until(p, func(c tui.GoalChanged) bool {
		return c.Goal != nil && c.Goal.State == tui.GoalPaused && c.Goal.Limits.Turns == 4
	})
}
