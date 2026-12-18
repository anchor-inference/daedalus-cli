package local

import (
	"context"
	"fmt"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// SetGoal sends the goal as the message it is; the engine goes on from there.
func (b *Backend) SetGoal(ctx context.Context, goal tui.Prompt) error {
	return b.deliver(ctx, goal, func(send engine.SendTurn) (string, any) {
		// The configuration may have changed since the engine read it.
		limits := engineLimits(b.UsualGoalLimits())
		return "goal.set", engine.SetGoal{SendTurn: send, Limits: &limits}
	})
}

func (b *Backend) PauseGoal(ctx context.Context) error  { return b.call(ctx, "goal.pause", nil, nil) }
func (b *Backend) ResumeGoal(ctx context.Context) error { return b.call(ctx, "goal.resume", nil, nil) }
func (b *Backend) ClearGoal(ctx context.Context) error  { return b.call(ctx, "goal.clear", nil, nil) }

func (b *Backend) LimitGoal(ctx context.Context, limits tui.GoalLimits) error {
	return b.call(ctx, "goal.set", map[string]any{"limits": engineLimits(limits)}, nil)
}

// UsualGoalLimits are those of a goal set from now on.
func (b *Backend) UsualGoalLimits() tui.GoalLimits {
	b.mu.Lock()
	defer b.mu.Unlock()
	return limitsOf(b.usual)
}

// SetUsualGoalLimits keeps them in the person's configuration.
func (b *Backend) SetUsualGoalLimits(ctx context.Context, limits tui.GoalLimits) error {
	kept := engineLimits(limits)
	err := b.places.Edit(permission.ScopeUser, func(o *config.Object) error { return o.Set("goal", kept) })
	if err != nil {
		return fmt.Errorf("the limits could not be kept: %w", err)
	}
	b.mu.Lock()
	b.usual = kept
	b.mu.Unlock()
	return nil
}

func engineLimits(l tui.GoalLimits) engine.GoalLimits {
	return engine.GoalLimits{Turns: l.Turns, Minutes: l.Time.Minutes(), CostUSD: l.CostUSD, QuietTurns: l.QuietTurns}
}

func limitsOf(l engine.GoalLimits) tui.GoalLimits {
	return tui.GoalLimits{Turns: l.Turns, Time: time.Duration(l.Minutes * float64(time.Minute)), CostUSD: l.CostUSD, QuietTurns: l.QuietTurns}
}

func goalOf(g *engine.Goal) *tui.Goal {
	if g == nil {
		return nil
	}
	return &tui.Goal{Text: g.Text, State: tui.GoalState(g.State), Phase: tui.GoalPhase(g.Phase), Turns: g.Turns, Worked: time.Duration(g.Ms) * time.Millisecond, At: at(g.At),
		CostUSD: g.CostUSD, CostUnknown: !g.CostKnown, Limits: limitsOf(g.Limits), Reason: g.Reason}
}

func goalNote(n engine.GoalNote) tui.GoalNote {
	return tui.GoalNote{Verdict: tui.GoalVerdict(n.State), Text: n.Text, Next: n.NextStep, Turns: n.Turns, Worked: time.Duration(n.Ms) * time.Millisecond, CostUSD: n.CostUSD, CostUnknown: !n.CostKnown}
}

// orphaned says of a goal whose engine is gone what the next engine will say of it.
func (b *Backend) orphaned() {
	b.mu.Lock()
	goal := goalOf(b.goal)
	b.mu.Unlock()
	if goal == nil || goal.State != tui.GoalRunning {
		return
	}
	goal.State, goal.Reason = tui.GoalPaused, "The agent engine stopped"
	b.emit(tui.GoalChanged{Goal: goal})
}
