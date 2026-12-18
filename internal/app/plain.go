package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// Plain is the line-mode screen: one line in, the answer streamed out, approvals asked as a y/n
// line. It is what `--plain` runs, and what a terminal without cursor control (a pipe, a dumb
// terminal, an editor's shell) gets, since the full interface needs both.
type Plain struct {
	Backend tui.Backend
	// Cwd is shown when the session does not say where it works.
	Cwd string
	In  io.Reader
	Out io.Writer
}

// printed spells out the control characters of what passes: here nothing stands between the terminal
// and somebody else's text, and an escape sequence in a command would draw over the question about it.
type printed struct{ io.Writer }

func (w printed) Write(b []byte) (int, error) {
	if _, err := io.WriteString(w.Writer, tui.Visible(string(b))); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Run shows the session until /exit, end of input or a second Ctrl+C.
func (p *Plain) Run(ctx context.Context, req tui.StartRequest) error {
	p.Out = printed{p.Out}
	b := p.Backend
	snap, err := b.Start(ctx, req)
	if err != nil {
		return err
	}
	where := snap.Info.Cwd
	if where == "" {
		where = p.Cwd
	}
	fmt.Fprintf(p.Out, "✻ Daedalus · %s · %s\n  session %s · guard %s · /help for commands\n\n", orNew(snap.Info.Title), where, snap.Info.ID, guardName(b))
	for _, e := range lastTurns(snap.History, 6) {
		p.draw(e)
	}

	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(p.In)
		scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)

	running := snap.Running
	var asking string
	var plan string
	ended := false
	var question *tui.Question
	waiting := func() bool { return asking != "" || question != nil || plan != "" }
	for _, e := range snap.Pending {
		p.draw(e)
		if pr, ok := e.(tui.PermissionRequested); ok {
			asking = pr.Request.ID
		}
		if q, ok := e.(tui.QuestionAsked); ok {
			question = &q.Question
		}
	}
	p.prompt(running, waiting())
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-interrupts:
			if running {
				_ = b.Interrupt(ctx)
				fmt.Fprintln(p.Out, "\n  ⎿ interrupted")
				continue
			}
			return nil
		case ev, ok := <-b.Events():
			if !ok {
				return nil
			}
			switch e := ev.(type) {
			case tui.TurnStarted:
				running = true
			case tui.TurnEnded:
				running = false
				p.draw(e)
				if ended {
					return nil
				}
				p.prompt(running, false)
				continue
			case tui.PermissionRequested:
				asking = e.Request.ID
			case tui.PermissionResolved:
				if e.ID == asking {
					asking = ""
				}
			case tui.QuestionAsked:
				q := e.Question
				question = &q
			case tui.PlanProposed:
				plan = e.Plan.ID
			case tui.PlanResolved:
				plan = ""
			case tui.QuestionResolved:
				if question != nil && question.ID == e.ID {
					question = nil
				}
			}
			p.draw(ev)
			if waiting() {
				if ended {
					return nil
				}
				p.prompt(running, true)
			}
		case line, ok := <-lines:
			if !ok {
				// The end of the input does not stop the turn it asked for.
				if !running || waiting() {
					return nil
				}
				ended, lines = true, nil
				continue
			}
			line = strings.TrimSpace(line)
			switch {
			case asking != "":
				d := tui.Decision{Kind: tui.Deny}
				switch strings.ToLower(line) {
				case "y", "yes", "1":
					d.Kind = tui.Allow
				case "a", "always", "2":
					d.Kind = tui.AllowSimilar
				default:
					if l := strings.ToLower(line); l != "n" && l != "no" && l != "3" {
						d.Feedback = line
					}
				}
				id := asking
				asking = ""
				if err := b.Decide(ctx, id, d); err != nil {
					fmt.Fprintln(p.Out, "  ⎿ "+err.Error())
				}
			case plan != "":
				d := tui.PlanDecision{}
				switch l := strings.ToLower(line); l {
				case "y", "yes", "1":
					d.Approved, d.Guard = true, tui.GuardAuto
				case "n", "no", "":
				default:
					d.Feedback = line
				}
				id := plan
				plan = ""
				if err := b.(tui.PlanReviewer).DecidePlan(ctx, id, d); err != nil {
					fmt.Fprintln(p.Out, "  ⎿ "+err.Error())
				}
			case question != nil:
				answers := make([]tui.Answer, len(question.Items))
				for i, item := range question.Items {
					answers[i] = pickAnswer(item, line)
				}
				q := question
				question = nil
				if err := b.Answer(ctx, q.ID, answers); err != nil {
					fmt.Fprintln(p.Out, "  ⎿ "+err.Error())
				}
			case line == "":
			case strings.HasPrefix(line, "/"):
				if done := p.command(ctx, line); done {
					return nil
				}
			case strings.HasPrefix(line, "!"):
				res, err := b.Shell(ctx, strings.TrimPrefix(line, "!"))
				if err != nil {
					fmt.Fprintln(p.Out, "  ⎿ "+err.Error())
				} else {
					fmt.Fprint(p.Out, res.Output)
				}
			default:
				if err := b.Send(ctx, tui.Prompt{Text: line}); err != nil {
					fmt.Fprintln(p.Out, "  ⎿ "+err.Error())
				}
				running = true
			}
			p.prompt(running, waiting())
		}
	}
}

func pickAnswer(item tui.QuestionItem, line string) tui.Answer {
	for i, o := range item.Options {
		if line == fmt.Sprint(i+1) || strings.EqualFold(line, o.Label) {
			return tui.Answer{Selected: []string{o.Label}}
		}
	}
	return tui.Answer{Custom: line}
}

func (p *Plain) prompt(running, asking bool) {
	switch {
	case asking:
		fmt.Fprint(p.Out, "? ")
	case running:
	default:
		fmt.Fprint(p.Out, "\n> ")
	}
}

// command runs a line-mode command; true ends the session.
func (p *Plain) command(ctx context.Context, line string) bool {
	b := p.Backend
	name, arg, _ := strings.Cut(strings.TrimPrefix(line, "/"), " ")
	switch name {
	case "exit", "quit":
		return true
	case "help":
		fmt.Fprintln(p.Out, "  /guard [ask|auto|plan]  what runs without asking (here also: accept-edits)\n  /status                 what this terminal works with\n  /stop                   interrupt the turn\n  /compact [focus]        summarise the history\n  /model <preset>         switch the model\n  /exit                   leave (the session is kept)\n  !<command>              run a command here and show its output\n  any other /command is a custom command or a skill")
	case "guard":
		if arg == "" {
			fmt.Fprintln(p.Out, "  guard: "+guardName(b))
			return false
		}
		level, ok := guards[strings.ToLower(arg)]
		if !ok {
			fmt.Fprintf(p.Out, "  there is no guard %q\n", arg)
			return false
		}
		if err := b.SetGuard(ctx, level); err != nil {
			fmt.Fprintln(p.Out, "  "+err.Error())
			return false
		}
		fmt.Fprintln(p.Out, "  guard: "+guardName(b))
	case "status":
		st, _ := b.Status(ctx)
		for _, item := range st.Items {
			fmt.Fprintf(p.Out, "  %-18s %s\n", item.Label, item.Value)
		}
	case "stop":
		_ = b.Interrupt(ctx)
	case "compact":
		if err := b.Compact(ctx, arg); err != nil {
			fmt.Fprintln(p.Out, "  "+err.Error())
		}
	case "model":
		if err := b.SetModel(ctx, arg, ""); err != nil {
			fmt.Fprintln(p.Out, "  "+err.Error())
		}
	default:
		if err := b.RunCommand(ctx, line); err != nil {
			fmt.Fprintln(p.Out, "  "+err.Error())
		}
	}
	return false
}

var guards = map[string]tui.Guard{"ask": tui.GuardAsk, "auto": tui.GuardAuto, "plan": tui.GuardPlan, "accept-edits": tui.GuardEdits, "edits": tui.GuardEdits}

// guardName is the guard in force, from a backend that can say.
func guardName(b tui.Backend) string {
	if g, ok := b.(interface{ GuardName() string }); ok {
		return g.GuardName()
	}
	return "auto"
}

func orNew(title string) string {
	if title == "" {
		return "new session"
	}
	return title
}

// draw prints one event as a line or a piece of one.
func (p *Plain) draw(ev tui.Event) {
	w := p.Out
	switch e := ev.(type) {
	case tui.UserMessage:
		fmt.Fprintf(w, "> %s\n", e.Text)
	case tui.TextDelta:
		fmt.Fprint(w, e.Text)
	case tui.MessageDone:
		fmt.Fprintln(w)
	case tui.ToolStarted:
		fmt.Fprintf(w, "● %s(%s)\n", e.Name, describeInput(e.Input))
	case tui.ToolFinished:
		mark := "⎿"
		if e.IsError {
			mark = "⎿ ✗"
		}
		fmt.Fprintf(w, "  %s %s\n", mark, firstLine(e.Output))
	case tui.PermissionRequested:
		r := e.Request
		who := "The server's policy asks"
		if r.Source == tui.SourceLocal {
			who = "May it"
		}
		fmt.Fprintf(w, "\n%s: %s %s\n", who, r.Tool, r.Text)
		if r.Reason != "" {
			fmt.Fprintf(w, "  it %s\n", r.Reason)
		}
		if r.Change != nil {
			fmt.Fprint(w, changed(*r.Change))
		}
		fmt.Fprint(w, "  y = yes")
		if r.Similar != "" {
			fmt.Fprintf(w, " · a = yes, and don't ask again for %s", r.Similar)
		}
		fmt.Fprintln(w, " · n = no · or type what to do instead")
	case tui.QuestionAsked:
		for _, item := range e.Question.Items {
			fmt.Fprintf(w, "\n%s\n", item.Text)
			for i, o := range item.Options {
				fmt.Fprintf(w, "  %d. %s\n", i+1, o.Label)
			}
		}
	case tui.PlanProposed:
		fmt.Fprintf(w, "\nThe plan:\n\n%s\n\n  y = approve and go on in auto mode · n = close it · or type what to change\n", e.Plan.Text)
	case tui.FileChanged:
		fmt.Fprint(w, changed(e.Change))
	case tui.MessageDiscarded:
		fmt.Fprintln(w, "  ⎿ (the reply was cut off and is asked for again)")
	case tui.RetryScheduled:
		fmt.Fprintf(w, "  ⎿ %s; trying again in %s (%d of %d)\n", e.Message, e.In.Round(1e8), e.Attempt, e.Max)
	case tui.Notice:
		fmt.Fprintf(w, "  ⎿ %s\n", e.Text)
	case tui.ConnectionChanged:
		switch e.State {
		case tui.Reconnecting:
			fmt.Fprintf(w, "  ⎿ connection lost, reconnecting in %s\n", e.RetryIn.Round(1e9))
		case tui.Online:
		case tui.Unauthorized:
			fmt.Fprintln(w, "  ⎿ the server refused this device: run daedalus-cli login")
		default:
			if e.Err != "" {
				fmt.Fprintf(w, "  ⎿ %s\n", e.Err)
			}
		}
	case tui.TurnEnded:
		switch e.Outcome {
		case tui.TurnFailed:
			fmt.Fprintf(w, "  ⎿ the turn failed: %s\n", e.Err)
		case tui.TurnLimited:
			fmt.Fprintln(w, "  ⎿ the turn reached its limit")
		case tui.TurnInterrupted:
			fmt.Fprintln(w, "  ⎿ interrupted")
		}
	case tui.HistoryReset:
		fmt.Fprintln(w, "  ⎿ (the conversation was read again)")
	}
}

// changed is a change to a file as the lines that went and came, the middle of a long one left out.
func changed(c tui.FileChange) string {
	before, after := strings.Split(strings.TrimSuffix(c.Before, "\n"), "\n"), strings.Split(strings.TrimSuffix(c.After, "\n"), "\n")
	for len(before) > 0 && len(after) > 0 && before[0] == after[0] {
		before, after = before[1:], after[1:]
	}
	for len(before) > 0 && len(after) > 0 && before[len(before)-1] == after[len(after)-1] {
		before, after = before[:len(before)-1], after[:len(after)-1]
	}
	var out strings.Builder
	fmt.Fprintf(&out, "  %s\n", c.Path)
	side := func(mark string, lines []string) {
		const most = 20
		if len(lines) == 1 && lines[0] == "" {
			return
		}
		for i, line := range lines {
			if i == most {
				fmt.Fprintf(&out, "  %s … %d more lines\n", mark, len(lines)-most)
				break
			}
			fmt.Fprintf(&out, "  %s %s\n", mark, line)
		}
	}
	side("-", before)
	side("+", after)
	return out.String()
}

// lastTurns is the tail of a history from its last few prompts, enough to see where things stand.
func lastTurns(history []tui.Event, prompts int) []tui.Event {
	seen := 0
	for i := len(history) - 1; i >= 0; i-- {
		if _, ok := history[i].(tui.UserMessage); ok {
			seen++
			if seen == prompts {
				return history[i:]
			}
		}
	}
	return history
}
