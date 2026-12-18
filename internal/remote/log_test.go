package remote

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

func kinds(l *chatLog) string {
	var out []string
	for _, r := range l.records {
		out = append(out, r.Kind)
	}
	return strings.Join(out, " ")
}

func feed(l *chatLog, events ...tui.Event) *chatLog {
	for _, e := range events {
		l.apply(e)
	}
	return l
}

func TestALiveTurnAndItsHistoryHaveTheSameKeys(t *testing.T) {
	live := feed(newLog(),
		tui.Notice{Text: "a hook was left out"},
		tui.UserMessage{ID: "u1", Text: "fix it"}, tui.TurnStarted{},
		tui.ThinkingDelta{MessageID: "m1", Text: "hm"}, tui.TextDelta{MessageID: "m1", Text: "Read"}, tui.TextDelta{MessageID: "m1", Text: "ing."}, tui.MessageDone{MessageID: "m1"},
		tui.ToolStarted{ID: "t1", Name: "Read"}, tui.ToolStarted{ID: "t2", Name: "Exec"},
		tui.ToolFinished{ID: "t2", Output: "no", IsError: true}, tui.ToolFinished{ID: "t1", Output: "text"},
		tui.UserMessage{ID: "u2", Text: "and the test", Origin: "app"},
		tui.TextDelta{MessageID: "m2", Text: "Done."}, tui.MessageDone{MessageID: "m2"},
		tui.TurnEnded{At: time.Now()},
	)
	// Read back from disk: no reasoning, no turns, other ids and outputs, the notice at the end.
	read := load([]tui.Event{
		tui.UserMessage{ID: "x", Text: "fix it"}, tui.TextDelta{MessageID: "a", Text: "Reading."}, tui.MessageDone{MessageID: "a"},
		tui.ToolStarted{ID: "1", Name: "Read"}, tui.ToolStarted{ID: "2", Name: "Exec"}, tui.ToolFinished{ID: "1"}, tui.ToolFinished{ID: "2", IsError: true},
		tui.UserMessage{ID: "y", Text: "and the test"}, tui.TextDelta{MessageID: "b", Text: "Done."}, tui.MessageDone{MessageID: "b"},
		tui.Notice{Text: "a hook was left out"},
	}, false)
	if len(live.keys()) != 2 || !slices.Equal(live.keys(), read.keys()) {
		t.Fatalf("keys differ: %v and %v", live.keys(), read.keys())
	}
	if got, want := kinds(live), "notice user turn text text tool tool result result mark user text turn mark"; got != want {
		t.Fatalf("records\n got %s\nwant %s", got, want)
	}
	if live.from(0) != 0 || live.records[live.from(1)].ID != "u2" || live.from(2) != len(live.records) {
		t.Fatalf("segments start at %d and %d of %d", live.from(0), live.from(1), len(live.records))
	}
}

func TestATurnThatRunsIsNotWholeAndNotPast(t *testing.T) {
	l := feed(newLog(), tui.UserMessage{ID: "u1", Text: "one"}, tui.TurnStarted{}, tui.TurnEnded{}, tui.UserMessage{ID: "u2", Text: "two"}, tui.TurnStarted{}, tui.TextDelta{MessageID: "m", Text: "half"})
	if len(l.keys()) != 1 {
		t.Fatalf("whole segments: %v", l.keys())
	}
	if got := l.records[l.past()]; got.ID != "u2" {
		t.Fatalf("the running turn begins at %+v", got)
	}
	resumed := load([]tui.Event{tui.UserMessage{ID: "u1", Text: "one"}, tui.UserMessage{ID: "u2", Text: "two"}}, true)
	if resumed.records[resumed.past()].ID != "u2" {
		t.Fatal("a history opened while its turn runs must leave that turn live")
	}
}

func TestADiscardedReplyIsTakenBackOnlyWhereItWasSeen(t *testing.T) {
	l := feed(newLog(), tui.UserMessage{ID: "u"}, tui.TurnStarted{}, tui.TextDelta{MessageID: "m", Text: "cut"})
	feed(l, tui.MessageDiscarded{MessageID: "m"})
	if got := kinds(l); got != "user turn" {
		t.Fatal(got)
	}
	feed(l, tui.TextDelta{MessageID: "m", Text: "cut"})
	l.open[0].shown = true
	feed(l, tui.MessageDiscarded{MessageID: "m"})
	if last := l.records[len(l.records)-1]; last.Kind != "text" || last.Text != "" || last.ID != "m#2" {
		t.Fatalf("%+v", last)
	}
}

func TestLongThingsAreCut(t *testing.T) {
	l := feed(newLog(), tui.ToolStarted{ID: "t", Name: "Write", Input: map[string]any{"path": "a", "content": strings.Repeat("я", maxInput)}},
		tui.ToolFinished{ID: "t", Output: strings.Repeat("я", maxOutput)})
	if n := len(l.records[0].Input["content"].(string)); n > maxInput || l.records[0].Input["path"] != "a" {
		t.Fatalf("the input is %d bytes", n)
	}
	if r := l.records[1]; len(r.Output) > maxOutput+100 || r.Length != maxOutput || !strings.Contains(r.Output, "left out") {
		t.Fatalf("the output is %d bytes of %d characters", len(r.Output), r.Length)
	}
}

func TestUnified(t *testing.T) {
	before := strings.Repeat("same\n", 20) + "old\n" + strings.Repeat("same\n", 20) + "x\n"
	after := strings.Repeat("same\n", 20) + "new\nmore\n" + strings.Repeat("same\n", 20) + "y\n"
	want := "--- a/w/f.go\n+++ b/w/f.go\n@@ -18,7 +18,8 @@\n same\n same\n same\n-old\n+new\n+more\n same\n same\n same\n@@ -39,4 +40,4 @@\n same\n same\n same\n-x\n+y\n"
	if got := unified(tui.FileChange{Path: "/w/f.go", Before: before, After: after}, maxDiff); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if got := unified(tui.FileChange{Path: "n", After: "a\nb\n"}, maxDiff); got != "--- /dev/null\n+++ b/n\n@@ -0,0 +1,2 @@\n+a\n+b\n" {
		t.Fatal(got)
	}
	if got := unified(tui.FileChange{Path: "n", After: strings.Repeat("line\n", 1000)}, 400); len(got) > 400 || !strings.Contains(got, "@@ -0,0 +1,") {
		t.Fatal(len(got), got)
	}
}
func TestTheAppIsShownTheCharactersThatHide(t *testing.T) {
	v := permissionView(tui.PermissionRequest{ID: "p", Tool: "Bash", Text: "echo safe\u202e; touch x", Similar: "a\u200bb"}).view
	if v.Text != "echo safe<U+202E>; touch x" || v.Similar != "a<U+200B>b" {
		t.Errorf("%+v", v)
	}
}
