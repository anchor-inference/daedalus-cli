package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/service"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// TestMain is also the process of an agent, with a puppet in the place of a model.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		if id, ok := strings.CutPrefix(os.Args[1], "--agent-host="); ok {
			if err := host(id, os.Args[2:]); err != nil {
				fmt.Println("dae:", err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func host(id string, flags []string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	if slices.Contains(flags, "--refuse") {
		return errors.New("no model is set up")
	}
	var errand Errand
	if err := json.NewDecoder(os.Stdin).Decode(&errand); err != nil {
		return err
	}
	p := newPuppet()
	p.info.ID = "s-" + id
	for _, f := range flags {
		if session, ok := strings.CutPrefix(f, "--resume="); ok {
			p.info.ID = session
		}
	}
	h := NewHub(p, func() tui.AgentGrants { return tui.AgentGrants{Mode: "auto"} }, false)
	s, err := h.Start(ctx, tui.StartRequest{})
	if err != nil {
		return err
	}
	if err := errand.Task.Begin(ctx, p, s); err != nil {
		return err
	}
	client := service.NewClient(os.Getenv("AGENTS_TEST_DIR"), os.Getenv("AGENTS_TEST_DIR"), "1.0.0")
	station, err := Open(StationOptions{Place: client.Place, Hub: h, ID: id, Kind: Background})
	if err != nil {
		return err
	}
	defer station.Close()
	client.Attach(ctx, service.Terminal{Hosted: true, News: func([]service.News) {}, Take: func(string, json.RawMessage) bool { return false }, Joined: station.Report}, func(error) {})
	select {
	case <-ctx.Done():
	case <-station.Dismissed:
	}
	return nil
}

// puppet is a backend that does what it is told: "work" goes on and on, "ask" wants a permission first,
// anything else is answered at once.
type puppet struct {
	tui.Backend
	events chan tui.Event
	info   tui.SessionInfo

	mu      sync.Mutex
	decided []string
}

func newPuppet() *puppet {
	cwd, _ := os.Getwd()
	return &puppet{events: make(chan tui.Event, 1000), info: tui.SessionInfo{ID: "s", Cwd: cwd, Model: "a/b"}}
}

func (p *puppet) Events() <-chan tui.Event { return p.events }
func (p *puppet) Start(context.Context, tui.StartRequest) (tui.Session, error) {
	return tui.Session{Info: p.info}, nil
}

func (p *puppet) Send(_ context.Context, prompt tui.Prompt) error {
	p.events <- tui.UserMessage{ID: prompt.ClientID, Text: prompt.Text, Display: prompt.Display}
	p.events <- tui.TurnStarted{At: time.Now()}
	switch prompt.Text {
	case "work":
		p.events <- tui.ToolStarted{ID: "t", Name: "Bash", Input: map[string]any{"command": "sleep 9", "description": "Wait"}}
	case "ask":
		p.events <- tui.PermissionRequested{Request: tui.PermissionRequest{ID: "p1", Tool: "Bash", Text: "git push"}}
	default:
		p.say("m1", "You said "+prompt.Text)
	}
	return nil
}

func (p *puppet) say(id, text string) {
	for _, word := range strings.SplitAfter(text, " ") {
		p.events <- tui.TextDelta{MessageID: id, Text: word}
	}
	p.events <- tui.MessageDone{MessageID: id}
	p.events <- tui.TurnEnded{Outcome: tui.TurnCompleted}
}

func (p *puppet) Decide(_ context.Context, id string, d tui.Decision) error {
	p.mu.Lock()
	p.decided = append(p.decided, id)
	p.mu.Unlock()
	p.events <- tui.PermissionResolved{ID: id, Decision: "allow"}
	p.say("m2", "It is pushed")
	return nil
}

func (p *puppet) Interrupt(context.Context) error {
	p.events <- tui.TurnEnded{Outcome: tui.TurnInterrupted}
	return nil
}

func (p *puppet) Checkup(context.Context) ([]tui.Check, error) { return nil, errors.New("not today") }

func until(t *testing.T, what string, true_ func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !true_(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("it never came to it that %s", what)
		}
	}
}

// next gives the next event of a kind.
func next[T tui.Event](t *testing.T, f interface{ Events() <-chan tui.Event }) T {
	t.Helper()
	after := time.After(10 * time.Second)
	for {
		select {
		case e, ok := <-f.Events():
			if !ok {
				t.Fatalf("the events ended before a %T came", *new(T))
			}
			if want, ok := e.(T); ok {
				return want
			}
		case <-after:
			t.Fatalf("no %T came", *new(T))
		}
	}
}

// Two terminals follow one conversation: whoever comes later gets it as it is, both get the rest, and an
// answer counts once.
func TestSeveralTerminalsInOneConversation(t *testing.T) {
	p := newPuppet()
	h := NewHub(p, func() tui.AgentGrants { return tui.AgentGrants{Mode: "ask"} }, true)
	if _, err := h.Start(t.Context(), tui.StartRequest{}); err != nil {
		t.Fatal(err)
	}
	station, err := Open(StationOptions{Place: service.Place{Dir: t.TempDir()}, Hub: h, Kind: Terminal})
	if err != nil {
		t.Fatal(err)
	}
	defer station.Close()
	_ = p.Send(t.Context(), tui.Prompt{Text: "hello"})
	next[tui.TurnEnded](t, h)
	_ = p.Send(t.Context(), tui.Prompt{Text: "ask"})
	next[tui.PermissionRequested](t, h)
	if r := station.Row(); r.State != Permission || r.Doing != "Bash git push" || r.Title != "hello" || r.Prompt != "ask" || r.Said != "You said hello" || r.Model != "a/b" || r.Mode != "ask" {
		t.Errorf("the row is %+v", r)
	}

	f, err := Reach(t.Context(), station.Row().Address, true)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := f.Start(t.Context(), tui.StartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, e := range s.History {
		if d, ok := e.(tui.TextDelta); ok {
			said = append(said, d.Text)
		}
	}
	if !s.Running || len(s.Pending) != 1 || !slices.Equal(said, []string{"You said hello"}) {
		t.Errorf("who comes later gets running %v, %d requests, the answers %q", s.Running, len(s.Pending), said)
	}
	if n := station.Row().Viewers; n != 1 {
		t.Errorf("%d have it open", n)
	}

	if err := f.Decide(t.Context(), "p1", tui.Decision{}); err != nil {
		t.Fatal(err)
	}
	if err := h.Decide(t.Context(), "p1", tui.Decision{}); err == nil {
		t.Error("a second answer was taken")
	}
	if got := next[tui.PermissionResolved](t, h); got.Via != "terminal" {
		t.Errorf("here it says it was answered in %q", got.Via)
	}
	if got := next[tui.MessageDone](t, f); got.MessageID != "m2" {
		t.Errorf("there came %+v", got)
	}
	if len(p.decided) != 1 {
		t.Errorf("it was told %v", p.decided)
	}

	// What goes wrong there is said here, and what is no method of a conversation is none.
	if _, err := f.Checkup(t.Context()); err == nil || !strings.Contains(err.Error(), "not today") {
		t.Errorf("an error came over as %v", err)
	}
	for _, method := range []string{"Events", "Load", "SignIn.Nothing", "WebSearch.Search", "MCPServers"} {
		if err := f.tell(t.Context(), method); err == nil {
			t.Errorf("%s was answered", method)
		}
	}

	// A conversation that is opened anew is opened for everybody.
	p.info.ID = "other"
	if _, err := h.Start(t.Context(), tui.StartRequest{Resume: "other"}); err != nil {
		t.Fatal(err)
	}
	if got := next[tui.HistoryReset](t, f); len(got.History) != 0 {
		t.Errorf("it begins with %v", got.History)
	}
	station.Close()
	f.hang()
	if got := next[tui.ConnectionChanged](t, f); got.State != tui.Offline {
		t.Errorf("the end of the process is %+v", got)
	}
}

type stand struct {
	client *service.Client
	stop   func()
	news   chan service.News
}

func open(t *testing.T, dir string) *stand {
	t.Helper()
	t.Setenv("AGENTS_TEST_DIR", dir)
	s := &stand{client: service.NewClient(dir, dir, "1.0.0"), news: make(chan service.News, 100)}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- service.Run(ctx, service.Options{Place: s.client.Place, Version: "1.0.0", Exe: s.client.Exe, Parts: []service.Part{NewKeeper(dir, nil)}})
	}()
	s.stop = sync.OnceFunc(func() {
		cancel()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(s.stop)
	until(t, "the service answers", func() bool { return s.client.Ask(t.Context(), "status", nil, nil) == nil })
	s.client.Attach(ctx, service.Terminal{Take: func(string, json.RawMessage) bool { return false }, News: func(all []service.News) {
		for _, n := range all {
			s.news <- n
		}
	}}, func(error) {})
	return s
}

func (s *stand) row(t *testing.T, id string) Row {
	t.Helper()
	rows, err := List(t.Context(), s.client)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	return Row{}
}

func (s *stand) becomes(t *testing.T, id string, want State) Row {
	t.Helper()
	until(t, fmt.Sprintf("%s is %q and not %+v", id, want, s.row(t, id)), func() bool { return s.row(t, id).State == want })
	return s.row(t, id)
}

func (s *stand) begin(t *testing.T, prompt string, args ...string) Row {
	t.Helper()
	r, err := Begin(t.Context(), s.client, New{Folder: t.TempDir(), Args: args, Task: Task{Prompt: prompt}, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The whole life of agents: as many as may work at once, one that waits makes room, the end of the
// service interrupts them, and nothing goes on before the person says so.
func TestTheLifeOfAgents(t *testing.T) {
	dir := t.TempDir()
	if err := (feature.Config{Dir: dir}).Set(ID, togetherKey, 1); err != nil {
		t.Fatal(err)
	}
	s := open(t, dir)
	works := s.begin(t, "work")
	s.becomes(t, works.ID, Works)
	// What it does is known a moment later.
	until(t, "it does something", func() bool { return strings.HasPrefix(s.row(t, works.ID).Doing, "Wait") })
	asks := s.begin(t, "ask")
	if asks.State != Queued {
		t.Errorf("a second one is %s where one may work", asks.State)
	}
	if err := Stop(t.Context(), s.client, works.ID); err != nil {
		t.Fatal(err)
	}
	if got := s.becomes(t, works.ID, Interrupted); got.Doing != "You stopped it" || got.Address != "" {
		t.Errorf("one that was stopped is %+v", got)
	}
	s.becomes(t, asks.ID, Permission)
	if n := <-s.news; n.See != "/agents" || !strings.Contains(n.Text, "git push") {
		t.Errorf("the news are %+v", n)
	}

	// One that waits makes room for the next.
	done := s.begin(t, "hello")
	if got := s.becomes(t, done.ID, Done); got.Said != "You said hello" {
		t.Errorf("it said %q", got.Said)
	}
	if n := <-s.news; !strings.Contains(n.Text, "is done: You said hello") {
		t.Errorf("the news are %+v", n)
	}
	again := s.begin(t, "work")
	s.becomes(t, again.ID, Works)

	if got, ok := Holder(t.Context(), s.client, "s-"+done.ID); !ok || got.ID != done.ID {
		t.Errorf("the one who has the conversation is %+v", got)
	}
	s.stop()
	rows, err := List(t.Context(), s.client)
	if err != nil || len(rows) != 4 {
		t.Fatalf("without the service there are %v, %v", rows, err)
	}

	s = open(t, dir)
	for id, want := range map[string]State{works.ID: Interrupted, asks.ID: Interrupted, done.ID: Done, again.ID: Interrupted} {
		if got := s.row(t, id); got.State != want || got.Address != "" {
			t.Errorf("after a new start %s is %+v", id, got)
		}
	}
	if _, err := Wake(t.Context(), s.client, Which{ID: again.ID, Task: Task{GoOn: true}, Env: os.Environ()}); err != nil {
		t.Fatal(err)
	}
	if got := s.becomes(t, again.ID, Done); got.Session != "s-"+again.ID || got.Title != "work" || !strings.Contains(got.Said, "cut off") {
		t.Errorf("one that goes on is %+v", got)
	}

	// Looking at one starts it, and changes nothing about it.
	if got, err := Wake(t.Context(), s.client, Which{ID: works.ID, Env: os.Environ()}); err != nil || got.Address == "" || got.State != Interrupted {
		t.Errorf("one that is looked at is %+v, %v", got, err)
	}
	f, err := Reach(t.Context(), s.row(t, works.ID).Address, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(t.Context(), s.client, works.ID); err != nil {
		t.Fatal(err)
	}
	if got := s.row(t, works.ID); got.ID != "" {
		t.Errorf("a deleted one is %+v", got)
	}
	select {
	case <-f.Gone():
	case <-time.After(10 * time.Second):
		t.Error("the process of a deleted one lives")
	}
}

// One that cannot start says why, and stays in the list with it.
func TestAnAgentThatDoesNotStart(t *testing.T) {
	s := open(t, t.TempDir())
	_, err := Begin(t.Context(), s.client, New{Folder: t.TempDir(), Args: []string{"--refuse"}, Task: Task{Prompt: "x"}, Env: os.Environ()})
	if err == nil || !strings.Contains(err.Error(), "no model is set up") {
		t.Errorf("the error is %v", err)
	}
	rows, _ := List(t.Context(), s.client)
	if len(rows) != 1 || rows[0].State != Failed || !strings.Contains(rows[0].Said, "no model is set up") {
		t.Errorf("the list has %+v", rows)
	}
	if _, err := Begin(t.Context(), s.client, New{Folder: t.TempDir() + "/none", Task: Task{Prompt: "x"}}); err == nil {
		t.Error("one was started in a folder that is not there")
	}
}

// A list that is open hears of each change, and of the conversations in terminals while they are open.
func TestAListThatIsOpen(t *testing.T) {
	s := open(t, t.TempDir())
	got := make(chan []Row, 100)
	go Watch(t.Context(), s.client, func(rows []Row, _ error) { got <- rows })
	sees := func(want func([]Row) bool) {
		t.Helper()
		for after := time.After(10 * time.Second); ; {
			select {
			case rows := <-got:
				if want(rows) {
					return
				}
			case <-after:
				t.Fatal("the list never came to it")
			}
		}
	}
	sees(func(rows []Row) bool { return len(rows) == 0 })

	p := newPuppet()
	h := NewHub(p, func() tui.AgentGrants { return tui.AgentGrants{Mode: "auto"} }, true)
	_, _ = h.Start(t.Context(), tui.StartRequest{})
	station, err := Open(StationOptions{Place: s.client.Place, Hub: h, Kind: Terminal})
	if err != nil {
		t.Fatal(err)
	}
	defer station.Close()
	ctx, leave := context.WithCancel(t.Context())
	s.client.Attach(ctx, service.Terminal{News: func([]service.News) {}, Take: func(string, json.RawMessage) bool { return false }, Joined: station.Report}, func(error) {})
	sees(func(rows []Row) bool { return len(rows) == 1 && rows[0].State == Idle && rows[0].Kind == Terminal })
	_ = p.Send(t.Context(), tui.Prompt{Text: "work"})
	sees(func(rows []Row) bool { return len(rows) == 1 && rows[0].State == Works })
	leave()
	sees(func(rows []Row) bool { return len(rows) == 0 })

	// One that goes on in a terminal is shown once, and is afterwards as it was left there.
	a := s.begin(t, "hello")
	s.becomes(t, a.ID, Done)
	if err := Stop(t.Context(), s.client, a.ID); err != nil {
		t.Fatal(err)
	}
	until(t, "its process is gone", func() bool { return s.row(t, a.ID).Address == "" })
	p.info.ID = "s-" + a.ID
	_, _ = h.Start(t.Context(), tui.StartRequest{})
	ctx, leave = context.WithCancel(t.Context())
	defer leave()
	s.client.Attach(ctx, service.Terminal{News: func([]service.News) {}, Take: func(string, json.RawMessage) bool { return false }, Joined: station.Report}, func(error) {})
	sees(func(rows []Row) bool { return len(rows) == 1 && rows[0].Kind == Terminal })
	_ = p.Send(t.Context(), tui.Prompt{Text: "more"})
	sees(func(rows []Row) bool { return len(rows) == 1 && rows[0].Said == "You said more" })
	leave()
	sees(func(rows []Row) bool {
		return len(rows) == 1 && rows[0].ID == a.ID && rows[0].Kind == Background && rows[0].State == Done && rows[0].Said == "You said more" && rows[0].Address == ""
	})
}
