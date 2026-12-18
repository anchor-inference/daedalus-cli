package schedules

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// conversation stands in for the open one: each turn takes the next outcome, after do.
type conversation struct {
	mu      sync.Mutex
	turns   []string
	how     []string
	do      func(pass int)
	notices chan string
}

func (c *conversation) session() feature.Session {
	return feature.Session{
		ID: func() string { return "s1" },
		Turn: func(_ context.Context, text, display string) (string, error) {
			c.mu.Lock()
			c.turns = append(c.turns, text)
			n := len(c.turns)
			how := "completed"
			if n <= len(c.how) {
				how = c.how[n-1]
			}
			c.mu.Unlock()
			if c.do != nil {
				c.do(n)
			}
			return how, nil
		},
		Notice: func(text string) { c.notices <- text },
	}
}

func loopWith(how ...string) (*conversation, *Loops) {
	c := &conversation{how: how, notices: make(chan string, 100)}
	return c, newLoops(c.session())
}

// end waits for the line a loop ends with.
func (c *conversation) end(t *testing.T) string {
	t.Helper()
	for {
		select {
		case n := <-c.notices:
			if strings.Contains(n, "has ended") {
				return n
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the loop does not end")
		}
	}
}

func TestALoopEnds(t *testing.T) {
	t.Run("after its limit", func(t *testing.T) {
		c, l := loopWith()
		if err := l.Start(Loop{Prompt: "look", Every: shortest, Max: 1}); err != nil {
			t.Fatal(err)
		}
		if got := c.end(t); got != "The loop has ended after 1 pass: that was the last one allowed" {
			t.Error(got)
		}
	})
	t.Run("when the agent has reached its condition", func(t *testing.T) {
		c, l := loopWith()
		c.do = func(int) { l.End("the tests pass") }
		if err := l.Start(Loop{Prompt: "look", Until: "the tests pass", Every: shortest}); err != nil {
			t.Fatal(err)
		}
		if got := c.end(t); !strings.HasSuffix(got, "1 pass: the tests pass") {
			t.Error(got)
		}
		if !strings.Contains(c.turns[0], "[Pass 1 of at most 100 of a loop, every 5s.") || !strings.Contains(c.turns[0], "It ends when this is so: the tests pass.") {
			t.Error(c.turns[0])
		}
	})
	t.Run("at its own pace, when no pass is planned", func(t *testing.T) {
		c, l := loopWith()
		if err := l.Start(Loop{Prompt: "look"}); err != nil {
			t.Fatal(err)
		}
		if got := c.end(t); !strings.Contains(got, "the agent planned no further pass") {
			t.Error(got)
		}
	})
	t.Run("when it is interrupted", func(t *testing.T) {
		c, l := loopWith("interrupted")
		if err := l.Start(Loop{Prompt: "look", Every: shortest}); err != nil {
			t.Fatal(err)
		}
		if got := c.end(t); !strings.Contains(got, "it was interrupted") {
			t.Error(got)
		}
	})
	t.Run("between two passes, when it is stopped", func(t *testing.T) {
		c, l := loopWith()
		if err := l.Start(Loop{Prompt: "look", Every: time.Hour}); err != nil {
			t.Fatal(err)
		}
		if got := <-c.notices; !strings.Contains(got, "Pass 1 of the loop is done, the next one is in") {
			t.Error(got)
		}
		if err := l.Start(Loop{Prompt: "another"}); err == nil {
			t.Error("a second loop began")
		}
		if !l.End("you stopped it") {
			t.Error("no loop to end")
		}
		if got := c.end(t); !strings.Contains(got, "you stopped it") {
			t.Error(got)
		}
		if l.End("again") {
			t.Error("it is there still")
		}
	})
}

// Two passes, the second at the time the agent named.
func TestALoopAtTheAgentsPace(t *testing.T) {
	c, l := loopWith()
	began := time.Now()
	c.do = func(pass int) {
		if pass == 1 {
			if err := l.Plan(time.Second); err != nil { // held to the shortest distance
				t.Error(err)
			}
		}
	}
	if err := l.Start(Loop{Prompt: "look"}); err != nil {
		t.Fatal(err)
	}
	if got := c.end(t); !strings.Contains(got, "after 2 passes") {
		t.Error(got)
	}
	if took := time.Since(began); took < shortest {
		t.Errorf("the second pass came after %s", took)
	}
}

func TestParseLoop(t *testing.T) {
	for text, want := range map[string]Loop{
		"5m look at the build": {Every: 5 * time.Minute, Prompt: "look at the build"},
		"look at 5m":           {Prompt: "look at 5m"},
		`--max 20 --until "the tests pass" fix it`: {Max: 20, Until: "the tests pass", Prompt: "fix it"},
		`30s --until green look`:                   {Every: 30 * time.Second, Until: "green", Prompt: "look"},
	} {
		if got, err := ParseLoop(text); err != nil || got != want {
			t.Errorf("%q: %+v, %v", text, got, err)
		}
	}
	for _, text := range []string{"--max many look", `--until "never closed`, "--every 5m look"} {
		if _, err := ParseLoop(text); err == nil {
			t.Errorf("%q passed", text)
		}
	}
}
