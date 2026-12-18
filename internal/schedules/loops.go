package schedules

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// Loop repeats a prompt in the open conversation. It lives in the terminal and ends with it: what is
// to go on without one is a schedule.
type Loop struct {
	Prompt string
	// Until is the condition the agent ends it on, in words.
	Until string
	// Every is the distance between the beginnings of two passes; 0 leaves it to the agent, which says
	// at the end of each pass when the next one is.
	Every time.Duration
	// Max is how many passes there are at most.
	Max int

	// Pass is the one that runs or ran last, Next when the one after it begins, zero while one runs.
	Pass int
	Next time.Time
}

const (
	// mostPasses is the limit nobody named another for: a loop that is forgotten costs money.
	mostPasses = 100
	// shortest and longestPause hold the distance between passes.
	shortest     = 5 * time.Second
	longestPause = 24 * time.Hour
	// failedPasses in a row end a loop.
	failedPasses = 3
)

// Loops is the loop of one conversation, of which there is one at a time.
type Loops struct {
	session feature.Session

	mu   sync.Mutex
	loop *Loop
	stop context.CancelFunc
	// why is the reason it was ended for, asked what the agent said about the next pass.
	why   string
	asked time.Duration
	// changed wakes the waiting between passes.
	changed chan struct{}
}

func newLoops(s feature.Session) *Loops {
	return &Loops{session: s, changed: make(chan struct{}, 1)}
}

// Current is the loop that runs, nil without one.
func (l *Loops) Current() *Loop {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.loop == nil {
		return nil
	}
	one := *l.loop
	return &one
}

// Start begins a loop with its first pass, as soon as nothing else runs.
func (l *Loops) Start(loop Loop) error {
	loop.Prompt = strings.TrimSpace(loop.Prompt)
	switch {
	case loop.Prompt == "":
		return errors.New("the prompt of the loop is missing")
	case len(loop.Prompt) > maxPrompt:
		return errLong
	case loop.Every != 0 && (loop.Every < shortest || loop.Every > longestPause):
		return fmt.Errorf("the time between two passes is between %s and %s", span(shortest), span(longestPause))
	case loop.Max < 0:
		return errors.New("a loop has at least one pass")
	case loop.Max == 0:
		loop.Max = mostPasses
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.loop != nil {
		return fmt.Errorf("a loop runs already (%s): end it first", l.loop.Prompt)
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.loop, l.stop, l.why, l.asked = &loop, cancel, "", 0
	go l.run(ctx, &loop, l.session.ID())
	return nil
}

// End ends the loop for a reason; a pass that runs goes on to its own end. It reports whether there
// was one.
func (l *Loops) End(why string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.loop == nil {
		return false
	}
	if l.why == "" {
		l.why = why
	}
	select {
	case l.changed <- struct{}{}:
	default:
	}
	return true
}

// Plan says when the next pass is, for a loop at the agent's own pace.
func (l *Loops) Plan(in time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.loop == nil:
		return errors.New("no loop runs")
	case l.loop.Every > 0:
		return fmt.Errorf("this loop runs every %s by itself", span(l.loop.Every))
	}
	l.asked = min(max(in, shortest), longestPause)
	return nil
}

// close ends it without a word: the conversation is over.
func (l *Loops) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stop != nil {
		l.stop()
	}
}

func (l *Loops) run(ctx context.Context, loop *Loop, session string) {
	say := func(text string) { l.session.Notice(text) }
	why := l.passes(ctx, loop, session)
	l.mu.Lock()
	l.loop, l.stop = nil, nil
	passes := loop.Pass
	l.mu.Unlock()
	if why != "" && ctx.Err() == nil {
		say(fmt.Sprintf("The loop has ended after %d %s: %s", passes, plural(passes, "pass", "passes"), why))
	}
}

// passes runs them one after another and gives the reason for the end, empty when nobody is there to
// read it.
func (l *Loops) passes(ctx context.Context, loop *Loop, session string) string {
	failed := 0
	for {
		l.mu.Lock()
		loop.Pass++
		loop.Next = time.Time{}
		l.asked = 0
		l.mu.Unlock()
		began := time.Now()
		how, err := l.session.Turn(ctx, loop.text(), loop.Prompt)
		switch {
		case ctx.Err() != nil || l.session.ID() != session:
			return ""
		case err != nil:
			return err.Error()
		case how == "interrupted":
			return "it was interrupted"
		case how == "completed":
			failed = 0
		default:
			if failed++; failed >= failedPasses {
				return fmt.Sprintf("%d passes in a row failed", failed)
			}
		}
		l.mu.Lock()
		next := began.Add(loop.Every)
		switch {
		case l.why != "":
		case loop.Pass >= loop.Max:
			l.why = "that was the last one allowed"
		case loop.Every == 0 && l.asked > 0:
			next = time.Now().Add(l.asked)
		case loop.Every == 0 && how != "completed":
			next = time.Now().Add(time.Minute)
		case loop.Every == 0:
			l.why = "the agent planned no further pass"
		}
		why := l.why
		if why == "" {
			loop.Next = next
		}
		l.mu.Unlock()
		if why != "" {
			return why
		}
		if left := time.Until(next).Round(time.Second); left > 0 {
			l.session.Notice(fmt.Sprintf("Pass %d of the loop is done, the next one is in %s. /loop stop ends it.", loop.Pass, left))
		}
		// The clock on the wall counts, also after the machine has slept.
		for next = next.Round(0); time.Now().Before(next); {
			select {
			case <-ctx.Done():
				return ""
			case <-l.changed:
			case <-time.After(min(time.Until(next), glance)):
			}
			l.mu.Lock()
			why := l.why
			l.mu.Unlock()
			if why != "" {
				return why
			}
			if l.session.ID() != session {
				return ""
			}
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// text is what the agent reads at the beginning of a pass.
func (l *Loop) text() string {
	pace := "at your own pace"
	if l.Every > 0 {
		pace = "every " + span(l.Every)
	}
	text := fmt.Sprintf("[Pass %d of at most %d of a loop, %s. Do now all that this pass calls for; do not sleep or wait for the next one.", l.Pass, l.Max, pace)
	if l.Until != "" {
		text += fmt.Sprintf(" It ends when this is so: %s. Check it, and then call Loop with the action stop and the reason.", strings.TrimRight(l.Until, ". "))
	} else {
		text += " When its purpose is reached, or it can get no further, call Loop with the action stop and the reason."
	}
	if l.Every == 0 {
		text += " Otherwise call Loop with the action next and the time until the next pass, short for what changes quickly and long for what is quiet. Without either the loop ends."
	}
	return text + "]\n\n" + l.Prompt
}

// ParseLoop reads what is typed after /loop: "[5m] [--max 20] [--until "the tests pass"] prompt".
func ParseLoop(text string) (Loop, error) {
	var l Loop
	rest := strings.TrimSpace(text)
	if first, after, _ := strings.Cut(rest, " "); first != "" {
		if d, _, ok := distanceAt([]string{strings.ToLower(first)}); ok {
			l.Every, rest = d, strings.TrimSpace(after)
		}
	}
	for strings.HasPrefix(rest, "--") {
		name, after, _ := strings.Cut(rest, " ")
		after = strings.TrimSpace(after)
		var value string
		if strings.HasPrefix(after, `"`) {
			end := strings.Index(after[1:], `"`)
			if end < 0 {
				return l, fmt.Errorf("the quotation after %s does not end", name)
			}
			value, rest = after[1:1+end], strings.TrimSpace(after[2+end:])
		} else {
			value, rest, _ = strings.Cut(after, " ")
			rest = strings.TrimSpace(rest)
		}
		switch name {
		case "--max":
			if _, err := fmt.Sscan(value, &l.Max); err != nil || l.Max < 1 {
				return l, fmt.Errorf("--max wants the number of passes, such as --max 20")
			}
		case "--until":
			if value == "" {
				return l, errors.New(`--until wants a condition, such as --until "the tests pass"`)
			}
			l.Until = value
		default:
			return l, fmt.Errorf("/loop has no %s; it has --max and --until", name)
		}
	}
	l.Prompt = rest
	return l, nil
}

// Line says how the loop stands.
func (l *Loop) Line() string {
	state := "pass " + fmt.Sprint(l.Pass) + " runs now"
	if !l.Next.IsZero() {
		state = fmt.Sprintf("pass %d is done, the next is in %s", l.Pass, max(time.Until(l.Next).Round(time.Second), 0))
	}
	pace := "at the agent's own pace"
	if l.Every > 0 {
		pace = "every " + span(l.Every)
	}
	text := fmt.Sprintf("%s, %s, at most %d passes: %s", pace, state, l.Max, l.Prompt)
	if l.Until != "" {
		text += "\nuntil " + l.Until
	}
	return text
}
