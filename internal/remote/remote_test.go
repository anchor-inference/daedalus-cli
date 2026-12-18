package remote

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// rig is the scripted agent under a bridge, a screen that keeps the events, and the app.
type rig struct {
	t    *testing.T
	app  *app
	fake *tui.Fake
	b    Controller

	mu     sync.Mutex
	events []tui.Event
}

func newRig(t *testing.T, start tui.StartRequest) *rig {
	r := &rig{t: t, app: newApp(t), fake: tui.NewFake("/work/project")}
	r.fake.Delay = time.Millisecond
	r.wrap()
	r.start(start)
	return r
}

func (r *rig) wrap() {
	r.b = Wrap(r.fake, Options{Server: r.app.URL, Token: func(string) string { return "dcl_test" }, MinBackoff: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	b := r.b
	go func() {
		for e := range b.Events() {
			r.mu.Lock()
			r.events = append(r.events, e)
			r.mu.Unlock()
		}
	}()
	r.t.Cleanup(b.Close)
}

func (r *rig) start(request tui.StartRequest) tui.Session {
	r.t.Helper()
	s, err := r.b.Start(r.t.Context(), request)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *rig) connect() {
	r.t.Helper()
	if err := r.b.ConnectRemote(r.t.Context(), r.app.URL, ""); err != nil {
		r.t.Fatal(err)
	}
	r.status(tui.RemoteOnline)
}

func (r *rig) status(want tui.RemoteState) tui.RemoteStatus {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if s := r.b.Remote(); s.State == want {
			return s
		}
		time.Sleep(2 * time.Millisecond)
	}
	r.t.Fatalf("remote control is %+v, not %d", r.b.Remote(), want)
	return tui.RemoteStatus{}
}

func (r *rig) send(text string) {
	r.t.Helper()
	if err := r.b.Send(r.t.Context(), tui.Prompt{Text: text}); err != nil {
		r.t.Fatal(err)
	}
}

// saw waits for an event the screen got.
func saw[T tui.Event](r *rig, ok func(T) bool) T {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		for _, e := range r.events {
			if one, is := e.(T); is && ok(one) {
				r.mu.Unlock()
				return one
			}
		}
		r.mu.Unlock()
		time.Sleep(2 * time.Millisecond)
	}
	var none T
	r.t.Fatalf("the screen never got the %T", none)
	return none
}

func (r *rig) turns(n int) func() bool {
	return func() bool {
		count := 0
		for _, line := range r.app.lines {
			if strings.HasPrefix(line, "turn: ended") {
				count++
			}
		}
		return count >= n && strings.HasPrefix(r.app.last(), "turn: ended")
	}
}

func TestTheWholeConversationArrivesAndGoesOn(t *testing.T) {
	r := newRig(t, tui.StartRequest{Resume: "s-old"})
	r.send("before anybody looked")
	saw(r, func(tui.TurnEnded) bool { return true })
	r.connect()
	r.app.until("the past", r.turns(1))
	r.app.mu.Lock()
	if r.app.lines[0] != "terminal: Read the session store and tell me what it does" || !slices.Contains(r.app.lines, "app: Split the cursor logic out of the store") || r.app.past == 0 {
		t.Errorf("past %d of\n%s", r.app.past, strings.Join(r.app.lines, "\n"))
	}
	past := r.app.past
	r.app.mu.Unlock()
	if s := r.b.Remote(); s.URL != "https://app.example/app/agents/app-1" {
		t.Errorf("the link is %q", s.URL)
	}
	r.send("edit the file")
	r.app.until("a live turn", r.turns(2))
	r.app.mu.Lock()
	defer r.app.mu.Unlock()
	if r.app.past != past || !slices.Contains(r.app.lines, "result: false true") {
		t.Errorf("the edit's diff is missing, or a live turn came as past:\n%s", strings.Join(r.app.lines, "\n"))
	}
}

func TestTheAppTypesAndEachSideSaysWhere(t *testing.T) {
	r := newRig(t, tui.StartRequest{})
	r.connect()
	r.app.mu.Lock()
	r.app.files["picture-1"] = []byte("png")
	r.app.mu.Unlock()
	say := map[string]any{"text": "look at this", "id": "app-message", "files": []map[string]any{{"id": "picture-1", "name": "a.png", "mime": "image/png", "size": 3}}}
	for range 2 {
		if got := r.app.ask("mirror.send", say); got.Error != nil {
			t.Fatalf("%+v", got.Error)
		}
	}
	m := saw(r, func(m tui.UserMessage) bool { return m.ID == "app-message" })
	if m.Origin != "app" {
		t.Errorf("the terminal says it came from %q", m.Origin)
	}
	r.app.until("the turn", r.turns(1))
	if sent := r.fake.Sent(); len(sent) != 1 || string(sent[0].Images[0].Data) != "png" {
		t.Fatalf("sent %+v", sent)
	}
	if err := r.b.Send(t.Context(), tui.Prompt{Text: "and this", ClientID: "here", Images: []tui.Image{{Name: "b.png", Data: []byte("other")}}}); err != nil {
		t.Fatal(err)
	}
	r.app.until("the second turn", r.turns(2))
	r.app.mu.Lock()
	defer r.app.mu.Unlock()
	if r.app.lines[0] != "app: look at this [picture-1]" || !slices.Contains(r.app.lines, "terminal: and this [terminal-here-0]") || string(r.app.files["terminal-here-0"]) != "other" {
		t.Errorf("%s", strings.Join(r.app.lines, "\n"))
	}
}

func TestAnswersFromTheApp(t *testing.T) {
	r := newRig(t, tui.StartRequest{})
	r.connect()
	asked := map[string]bool{}
	ask := func(text string) (id string) {
		r.send(text)
		r.app.until("a request", func() bool {
			if p := r.app.state.Pending; len(p) == 1 && !asked[p[0].ID] {
				id = p[0].ID
			}
			return id != ""
		})
		asked[id] = true
		return id
	}
	id := ask("run the test")
	if got := r.app.ask("mirror.decide", map[string]any{"id": id, "decision": "deny", "feedback": "use the other suite"}); got.Error != nil {
		t.Fatalf("%+v", got.Error)
	}
	if e := saw(r, func(e tui.PermissionResolved) bool { return e.ID == id }); e.Via != "app" {
		t.Errorf("via %q", e.Via)
	}
	if err := r.b.Decide(t.Context(), id, tui.Decision{}); err == nil {
		t.Error("the second answer, from the terminal, was taken")
	}
	r.app.until("the agent going on with the word", func() bool {
		return strings.Contains(r.app.last(), "ended") && slices.Contains(r.app.lines, "text: Understood: use the other suite")
	})
	r.app.until("who denied it", func() bool { return slices.Equal(r.app.state.Answered, []answered{{id, "deny", "app"}}) })

	id = ask("run the test")
	if err := r.b.Decide(t.Context(), id, tui.Decision{Kind: tui.AllowSimilar}); err != nil {
		t.Fatal(err)
	}
	r.app.until("the card closing", func() bool { return len(r.app.state.Pending) == 0 })
	if got := r.app.ask("mirror.decide", map[string]any{"id": id, "decision": "allow"}); got.Error == nil || got.Error.Code != 1001 {
		t.Errorf("a late answer got %+v", got)
	}
	r.app.until("both turns", r.turns(2))
	r.app.until("who allowed it", func() bool { return r.app.state.Answered[1] == answered{id, "similar", "terminal"} })

	id = ask("ask me a question")
	if got := r.app.ask("mirror.answer", map[string]any{"id": id, "answers": []map[string]any{{"custom": "on paper"}}}); got.Error == nil {
		t.Error("one answer to two questions was taken")
	}
	if got := r.app.ask("mirror.answer", map[string]any{"id": id, "answers": []map[string]any{{"custom": "on paper"}, {"selected": []string{"Unit"}}}}); got.Error != nil {
		t.Fatalf("%+v", got.Error)
	}
	r.app.until("the answer used", func() bool { return slices.Contains(r.app.lines, "text: Going with: on paper, Unit.") })
}

func TestTheAppQueuesTakesBackStopsAndSwitches(t *testing.T) {
	r := newRig(t, tui.StartRequest{})
	r.fake.Delay = 20 * time.Millisecond
	r.connect()
	r.send("a long story")
	r.app.until("the preview", func() bool { return r.app.live != "" })
	r.app.ask("mirror.send", map[string]any{"text": "later", "id": "q1", "queue": true})
	r.app.until("the queue", func() bool { return len(r.app.state.Queue) == 1 })
	if got := r.app.ask("mirror.withdraw", map[string]any{"id": "q1"}); got.Result["text"] != "later" {
		t.Fatalf("%+v", got)
	}
	if got := r.app.ask("mirror.withdraw", map[string]any{"id": "q1"}); got.Error == nil || got.Error.Code != 1001 {
		t.Fatalf("%+v", got)
	}
	r.app.ask("mirror.interrupt", map[string]any{})
	r.app.until("the stop", func() bool { return r.app.last() == "turn: endedinterrupted" })
	if got := r.app.ask("mirror.interrupt", map[string]any{}); got.Error != nil {
		t.Errorf("stopping nothing is an error: %+v", got.Error)
	}
	if got := r.app.ask("mirror.models", map[string]any{}); len(got.Result["models"].([]any)) != 4 || got.Result["model"] != "claude-sonnet" {
		t.Errorf("%+v", got.Result)
	}
	r.app.ask("mirror.model", map[string]any{"model": "", "effort": "high"})
	r.app.ask("mirror.rename", map[string]any{"title": " Cursor  work "})
	r.app.until("the new state", func() bool {
		s := r.app.state
		return s.Effort == "high" && s.ModelLabel == "Sonnet" && s.Title == "Cursor work"
	})
	if e := saw(r, func(e tui.SessionUpdated) bool { return true }); e.Info.Title != "Cursor work" {
		t.Errorf("the terminal's title is %q", e.Info.Title)
	}
	if got := r.app.ask("mirror.send", map[string]any{"text": "/review all", "id": "c1"}); got.Result["command"] != true {
		t.Errorf("a command was sent as words: %+v", got)
	}
	saw(r, func(e tui.Notice) bool { return e.Text == "ran /review all" })
	if got := r.app.ask("mirror.send", map[string]any{"text": "/theme dark", "id": "c2"}); got.Error == nil {
		t.Error("the app changed the terminal's theme")
	}
	if got := r.app.ask("mirror.send", map[string]any{"text": "/etc/hosts is wrong", "id": "c3"}); got.Error != nil || got.Result["command"] == true {
		t.Errorf("a path was taken for a command: %+v", got)
	}
	saw(r, func(e tui.UserMessage) bool { return e.Text == "/etc/hosts is wrong" })
	if got := r.app.ask("mirror.shell", map[string]any{"command": "id"}); got.Error == nil || got.Error.Code != -32601 {
		t.Errorf("%+v", got)
	}
}

func TestNothingIsLostOrTwiceAcrossDrops(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "the link drops", true: "the server restarts"}[restart], func(t *testing.T) {
			r := newRig(t, tui.StartRequest{})
			r.fake.Delay = 3 * time.Millisecond
			r.connect()
			r.send("first")
			r.app.until("the first turn", r.turns(1))
			r.send("todo, with the link dropping")
			for i := range 4 {
				r.app.until("the turn going on", func() bool { return r.app.conn != nil && len(r.app.lines) > 8+i })
				r.app.drop(restart)
			}
			r.app.until("the end of the turn", r.turns(2))
			r.status(tui.RemoteOnline)
			r.app.mu.Lock()
			defer r.app.mu.Unlock()
			got := strings.Join(r.app.lines, "\n")
			if strings.Count(got, "terminal: ") != 2 || strings.Count(got, "tool: Read") != 5 || strings.Count(got, "turn: started") != 2 {
				t.Errorf("the app has\n%s", got)
			}
			if r.app.made != 1 || r.app.opens[len(r.app.opens)-1]["session_id"] != "app-1" {
				t.Errorf("%d conversations, opened with %v", r.app.made, r.app.opens[len(r.app.opens)-1])
			}
		})
	}
}

func TestAnotherProcessContinuesTheSameConversation(t *testing.T) {
	r := newRig(t, tui.StartRequest{Resume: "s-old"})
	r.connect()
	r.app.until("the past", func() bool { return len(r.app.segments) == 2 })
	r.b.Close()
	if r.status(tui.RemoteOff); len(r.app.closed) != 1 {
		t.Fatal("the app was not told goodbye")
	}
	r.fake = tui.NewFake("/work/project")
	r.wrap()
	r.start(tui.StartRequest{Resume: "s-old"})
	r.connect()
	r.send("again")
	r.app.until("the new turn", r.turns(1))
	if r.app.made != 1 || strings.Count(strings.Join(r.app.lines, "\n"), "terminal: Read the session store") != 1 {
		t.Errorf("%d conversations:\n%s", r.app.made, strings.Join(r.app.lines, "\n"))
	}
}

func TestARewindAndAnotherSessionAreFollowed(t *testing.T) {
	r := newRig(t, tui.StartRequest{})
	r.connect()
	r.send("one")
	r.app.until("the turn", r.turns(1))
	if err := r.b.Rewind(t.Context(), "cp1", tui.RewindConversation); err != nil {
		t.Fatal(err)
	}
	r.app.until("the history cut", func() bool {
		// For a moment the app has thrown the old history away and not yet got the new one.
		return len(r.app.lines) > 0 && strings.HasPrefix(r.app.lines[0], "terminal: Read the session store") && !slices.Contains(r.app.lines, "terminal: one")
	})
	if _, err := r.b.Clear(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.app.until("the next session", func() bool { return r.app.made == 2 && len(r.app.closed) == 1 && r.app.closed[0] == "s-7f3a" })
	r.send("in the new one")
	r.app.until("its turn", r.turns(1))
	r.app.mu.Lock()
	defer r.app.mu.Unlock()
	if r.app.lines[0] != "terminal: in the new one" {
		t.Errorf("%s", strings.Join(r.app.lines, "\n"))
	}
}

func TestWhatEndsIt(t *testing.T) {
	r := newRig(t, tui.StartRequest{})
	r.connect()
	r.app.tell("mirror.closed", map[string]any{"reason": "replaced"})
	if s := r.status(tui.RemoteStopped); !strings.Contains(s.Err, "another terminal") {
		t.Errorf("%+v", s)
	}
	r.connect()
	r.app.mu.Lock()
	r.app.session = ""
	r.app.mu.Unlock()
	r.app.drop(true)
	if s := r.status(tui.RemoteStopped); !strings.Contains(s.Err, "deleted") {
		t.Errorf("%+v", s)
	}
	r.connect()
	if r.app.made != 2 {
		t.Error("connecting again makes the conversation again")
	}
	r.app.mu.Lock()
	r.app.tokens = map[string]bool{}
	r.app.mu.Unlock()
	r.app.drop(false)
	if s := r.status(tui.RemoteStopped); !strings.Contains(s.Err, "removed") {
		t.Errorf("%+v", s)
	}
	r.app.mu.Lock()
	r.app.tokens, r.app.contract = map[string]bool{"dcl_test": true}, 1
	r.app.mu.Unlock()
	if err := r.b.ConnectRemote(t.Context(), r.app.URL, ""); err != nil {
		t.Fatal(err)
	}
	if s := r.status(tui.RemoteStopped); !strings.Contains(s.Err, "too old") {
		t.Errorf("%+v", s)
	}
}

func TestPairingInPlace(t *testing.T) {
	r := &rig{t: t, app: newApp(t), fake: tui.NewFake("/work/project")}
	var saved auth.Approved
	// An old token, refused: the same as none.
	b := Wrap(r.fake, Options{Token: func(string) string { return "dcl_old" }, Save: func(_ string, a auth.Approved) error { saved = a; return nil }})
	r.b = b
	t.Cleanup(b.Close)
	var states []tui.RemoteStatus
	done := make(chan struct{})
	go func() {
		for e := range b.Events() {
			if c, ok := e.(tui.RemoteChanged); ok {
				states = append(states, c.Status)
				if c.Status.State == tui.RemoteOnline {
					close(done)
					return
				}
			}
		}
	}()
	r.start(tui.StartRequest{})
	if err := b.ConnectRemote(t.Context(), strings.TrimPrefix(r.app.URL, "http://"), "From the phone"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("%+v", b.Remote())
	}
	if len(states) < 3 || states[1].State != tui.RemotePairing || states[1].Challenge.Code != "ABCD-EFGH" || saved.Token != "dcl_test" {
		t.Errorf("%+v, saved %+v", states, saved)
	}
	r.app.until("the name", func() bool { return r.app.state.Title == "From the phone" })
}

// everything is the fake with every optional interface, which only have to be found.
type everything struct {
	*tui.Fake
	decided chan tui.PlanDecision
}

func (e everything) DecidePlan(_ context.Context, _ string, d tui.PlanDecision) error {
	e.decided <- d
	return nil
}

func TestNothingOfTheBackendIsHidden(t *testing.T) {
	inner := everything{Fake: tui.NewFake("/work"), decided: make(chan tui.PlanDecision, 1)}
	b := Wrap(inner, Options{})
	t.Cleanup(b.Close)
	if _, ok := b.(tui.Everything); !ok {
		t.Fatal("a backend with everything lost some of it under the bridge")
	}
	if _, ok := b.(tui.ProviderKeeper); ok {
		t.Fatal("a backend without keys of its own got them under the bridge")
	}
	if _, ok := Wrap(tui.NewFakeLocal("/work"), Options{}).(tui.ProviderKeeper); !ok {
		t.Fatal("the keys of an agent on this machine are hidden under the bridge")
	}
	if _, ok := b.(tui.Doctor); !ok {
		t.Fatal("/doctor is gone")
	}
	if _, ok := Wrap(struct{ tui.Backend }{tui.NewFake("/work")}, Options{}).(tui.JobKeeper); ok {
		t.Fatal("a backend without jobs got them under the bridge")
	}
	if err := b.(tui.PlanReviewer).DecidePlan(t.Context(), "p", tui.PlanDecision{Approved: true}); err != nil || !(<-inner.decided).Approved {
		t.Fatal("the decision about a plan did not arrive")
	}
}
