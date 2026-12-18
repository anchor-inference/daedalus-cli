package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// fakeGoal is the scripted goal: two turns are not enough, the third reaches it. A goal with the word
// "impossible" is given up after the first, one with "question" asks, one with "limit" pauses, and one
// with "shell" waits for a command in the background first.
type fakeGoal struct {
	goal  *Goal
	usual GoalLimits
	// call counts what was done to the goal: a judge that finds another number is out of date.
	call int
}

func fakeLimits() GoalLimits {
	return GoalLimits{Turns: 20, Time: 3 * time.Hour, CostUSD: 5, QuietTurns: 3}
}

func (f *Fake) SetGoal(ctx context.Context, goal Prompt) error {
	f.changeGoal(func(*Goal) *Goal {
		return &Goal{Text: goal.Text, State: GoalRunning, Phase: GoalWorking, At: f.now(), Limits: f.goal.usual}
	})
	goal.Text = "/goal " + goal.Text
	return f.Send(ctx, goal)
}

func (f *Fake) PauseGoal(ctx context.Context) error { return f.pauseGoal("Paused by you") }

func (f *Fake) pauseGoal(reason string) error {
	f.mu.Lock()
	goal := f.goal.goal
	f.mu.Unlock()
	if goal == nil || goal.State != GoalRunning {
		return errors.New("no goal is running")
	}
	f.finishGoal(VerdictPaused, GoalPaused, reason)
	return nil
}

func (f *Fake) ResumeGoal(ctx context.Context) error {
	f.changeGoal(func(g *Goal) *Goal {
		g.State, g.Phase, g.Reason = GoalRunning, GoalWorking, ""
		return g
	})
	f.goalStep("Go on working toward the goal.")
	return nil
}

func (f *Fake) ClearGoal(ctx context.Context) error {
	f.changeGoal(func(*Goal) *Goal { return nil })
	return nil
}

func (f *Fake) LimitGoal(ctx context.Context, limits GoalLimits) error {
	f.changeGoal(func(g *Goal) *Goal {
		g.Limits = limits
		return g
	})
	return nil
}

func (f *Fake) UsualGoalLimits() GoalLimits {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.goal.usual
}

func (f *Fake) SetUsualGoalLimits(ctx context.Context, limits GoalLimits) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.goal.usual = limits
	return nil
}

// changeGoal puts the clock right, changes a copy and shows it. It gives back the number of the change.
func (f *Fake) changeGoal(change func(*Goal) *Goal) (Goal, int) {
	f.mu.Lock()
	next := Goal{}
	if f.goal.goal != nil {
		next = *f.goal.goal
		if next.State == GoalRunning {
			next.Worked += f.now().Sub(next.At)
		}
		next.At = f.now()
	}
	f.goal.goal = change(&next)
	f.goal.call++
	call, goal := f.goal.call, f.goal.goal
	shown := GoalChanged{}
	if goal != nil {
		own := *goal
		shown.Goal, next = &own, own
	}
	f.mu.Unlock()
	f.emit(shown)
	return next, call
}

func (f *Fake) finishGoal(verdict GoalVerdict, state GoalState, reason string) {
	g, _ := f.changeGoal(func(g *Goal) *Goal {
		g.State, g.Reason = state, reason
		return g
	})
	f.emit(GoalNote{Verdict: verdict, Text: reason, Turns: g.Turns, Worked: g.Worked, CostUSD: g.CostUSD})
}

func (f *Fake) goalRuns() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.goal.goal != nil && f.goal.goal.State == GoalRunning
}

func (f *Fake) goalTurn() {
	if f.goalRuns() {
		f.changeGoal(func(g *Goal) *Goal {
			g.Turns++
			g.Phase = GoalWorking
			return g
		})
	}
}

// goalStep begins a turn nobody typed a message for.
func (f *Fake) goalStep(step string) {
	f.mu.Lock()
	f.running = true
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	f.mu.Unlock()
	go f.turn(ctx, step)
}

// judgeGoal is what follows a turn.
func (f *Fake) judgeGoal(outcome TurnOutcome) {
	if !f.goalRuns() {
		return
	}
	if outcome != TurnCompleted {
		_ = f.pauseGoal(map[TurnOutcome]string{TurnInterrupted: "Interrupted", TurnLimited: "A limit of this run is reached"}[outcome])
		return
	}
	goal, _ := f.changeGoal(func(g *Goal) *Goal {
		g.Phase = GoalJudging
		g.CostUSD += 0.14
		return g
	})
	text := strings.ToLower(goal.Text)
	if strings.Contains(text, "shell") && goal.Turns == 1 {
		f.changeGoal(func(g *Goal) *Goal {
			g.Phase = GoalWaiting
			return g
		})
		f.sleep(context.Background(), 60)
	}
	f.mu.Lock()
	call := f.goal.call
	f.mu.Unlock()
	f.sleep(context.Background(), 30)
	f.mu.Lock()
	late := f.goal.call != call || f.running
	f.mu.Unlock()
	if late {
		return
	}
	switch {
	case strings.Contains(text, "impossible"):
		f.finishGoal(VerdictImpossible, GoalImpossible, "The staging server refuses every key in this folder, and only its owner can make a new one.")
	case strings.Contains(text, "question"):
		f.finishGoal(VerdictAsking, GoalAsking, "The old cursors cannot be kept beside the new ones. May the table be emptied?")
	case strings.Contains(text, "limit") && goal.Turns > 1:
		f.finishGoal(VerdictPaused, GoalPaused, fmt.Sprintf("The limit of %d turns is reached", goal.Turns))
	case goal.Turns > 2:
		f.finishGoal(VerdictReached, GoalReached, "Every read of the store now takes under 2 ms, the cursor's two cases among them; the last measurement shows it.")
	default:
		step := "Two cases of the cursor are still slow. Profile them, mend the cause, and measure the whole package again."
		f.emit(GoalNote{Verdict: VerdictContinue, Text: "Reads are fast now; two cases of the cursor are not", Next: step, Turns: goal.Turns, Worked: goal.Worked, CostUSD: goal.CostUSD})
		f.goalStep(step)
	}
}
