package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// TestMain is also the dae a schedule runs: it answers with what it was started with, or fails as the
// prompt says.
func TestMain(m *testing.M) {
	if len(os.Args) < 2 || os.Args[1] != "-p" {
		os.Exit(m.Run())
	}
	prompt, _ := io.ReadAll(os.Stdin)
	say := func(code int, more string) {
		fmt.Printf(`{"type":"result","exit_code":%d%s}`+"\n", code, more)
		os.Exit(code)
	}
	switch text := string(prompt); {
	case strings.HasSuffix(text, "sleep"):
		time.Sleep(time.Minute)
	case strings.HasSuffix(text, "fail"):
		say(1, `,"error":"it went wrong"`)
	case strings.HasSuffix(text, "offline"):
		say(4, `,"error":"no connection"`)
	case strings.HasSuffix(text, "busy"):
		fmt.Println("dae: this session is open in another dae (process 1, since 10:00)")
		os.Exit(1)
	case strings.HasSuffix(text, "die"):
		os.Exit(9)
	}
	args, _ := json.Marshal(strings.Join(os.Args[1:], " ") + "\n" + os.Getenv(EnvCalled) + "\n" + os.Getenv(EnvDisplay) + "\n" + string(prompt))
	say(0, `,"session_id":"new","total_cost_usd":0.5,"result":`+string(args)+`,"permission_denials":[{"tool_name":"Bash","tool_input":{"command":"git  push"}},{"tool_name":"Bash","tool_input":{"command":"git  push"}}]`)
}

type stand struct {
	t      *testing.T
	dir    string
	client *service.Client
	keeper *Keeper
	news   chan service.News
	due    chan Due
	// takes is whether the open terminal takes what is due.
	takes atomic.Bool
	stop  func()
}

// open runs a service in this process. before changes what an earlier one has left.
func open(t *testing.T, dir string, terminal bool) *stand {
	t.Helper()
	client := service.NewClient(dir, dir, "1.0.0")
	s := &stand{t: t, dir: dir, client: client, keeper: NewKeeper(dir), news: make(chan service.News, 100), due: make(chan Due, 10)}
	s.takes.Store(terminal)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- service.Run(ctx, service.Options{Place: client.Place, Version: "1.0.0", Exe: client.Exe, Parts: []service.Part{s.keeper}})
	}()
	stopped := false
	s.stop = func() {
		if !stopped {
			stopped = true
			cancel()
			if err := <-ended; err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(s.stop)
	s.until("the service answers", func() bool { return client.Ask(t.Context(), "status", nil, nil) == nil })
	client.Attach(ctx, service.Terminal{News: func(all []service.News) {
		for _, n := range all {
			s.news <- n
		}
	}, Take: func(_ string, params json.RawMessage) bool {
		var d Due
		_ = json.Unmarshal(params, &d)
		s.due <- d
		return s.takes.Load()
	}}, func(err error) { t.Error(err) })
	s.until("the terminal is known", func() bool {
		var now service.Status
		return client.Ask(t.Context(), "status", nil, &now) == nil && now.Terminals == 1
	})
	return s
}

func (s *stand) until(what string, so func() bool) {
	s.t.Helper()
	for end := time.Now().Add(15 * time.Second); !so(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatal("it never came to this: " + what)
		}
	}
}

func (s *stand) add(one Schedule) Schedule {
	s.t.Helper()
	one.Folder = s.dir
	kept, err := Add(s.t.Context(), s.client, one)
	if err != nil {
		s.t.Fatal(err)
	}
	return kept
}

// make it due: the clock of a test cannot be turned, the plan can.
func (s *stand) hasten(name string, next time.Time) {
	s.keeper.mu.Lock()
	for _, one := range s.keeper.all {
		if one.Name == name {
			one.Next = next
		}
	}
	s.keeper.save()
	s.keeper.mu.Unlock()
}

func (s *stand) one(name string) Schedule {
	s.t.Helper()
	all, err := List(s.t.Context(), s.client)
	if err != nil {
		s.t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(one Schedule) bool { return one.Name == name })
	if i < 0 {
		s.t.Fatalf("no schedule %s in %+v", name, all)
	}
	return all[i]
}

// ran waits until a schedule has so many runs and gives the last one.
func (s *stand) ran(name string, n int) Run {
	s.t.Helper()
	s.until(fmt.Sprintf("%s has run %d times", name, n), func() bool { one := s.one(name); return len(one.Runs) >= n && one.Now == nil })
	runs := s.one(name).Runs
	return runs[len(runs)-1]
}

func TestAScheduleRunsByItself(t *testing.T) {
	s := open(t, t.TempDir(), false)
	one := s.add(Schedule{Prompt: "Look at the build, please!", When: "in 1s", Late: true, Model: "script/one", Effort: "low", Mode: "ask"})
	if one.Name != "look-at-the-build" || !one.On {
		t.Errorf("%+v", one)
	}
	r := s.ran(one.Name, 1)
	if r.How != Done || r.Session != "new" || r.CostUSD != 0.5 || !slices.Equal(r.Refused, []string{"Bash: git push"}) {
		t.Errorf("%+v", r)
	}
	for _, part := range []string{"--output-format json", "--permission-mode ask --model script/one --effort low --name look-at-the-build\n", "\nthe schedule look-at-the-build\n", "\nLook at the build, please!\n[The schedule", "Nobody is at the terminal"} {
		if !strings.Contains(r.Text, part) {
			t.Errorf("%q is missing in %s", part, r.Text)
		}
	}
	if n := <-s.news; n.Title != one.Name || n.Bad || !strings.Contains(n.Text, "needed you for Bash: git push") {
		t.Errorf("%+v", n)
	}
	now := s.one(one.Name)
	if now.On || now.Off != over || !strings.HasPrefix(now.Standing(), "done ") {
		t.Errorf("%+v", now)
	}
	if left, _ := os.ReadDir(s.client.Place.File("runs")); len(left) > 0 {
		t.Error("its files are there still")
	}
	// One that is over makes room for another of its name.
	s.add(Schedule{Name: one.Name, Prompt: "x", When: "daily 9:00"})
	if _, err := Add(t.Context(), s.client, Schedule{Name: one.Name, Prompt: "x", When: "daily 9:00", Folder: s.dir}); err == nil || !strings.Contains(err.Error(), "already") {
		t.Error(err)
	}
	if again := s.add(Schedule{Prompt: "Look at the build, please!", When: "daily 9:00"}); again.Name != "look-at-the-build-2" {
		t.Error(again.Name)
	}
}

func TestTheOpenConversationGetsIt(t *testing.T) {
	s := open(t, t.TempDir(), true)
	s.add(Schedule{Name: "x", Prompt: "look", When: "every hour", Session: "here"})
	s.hasten("x", time.Now())
	d := <-s.due
	if d.Session != "here" || d.Prompt != "look" || !strings.HasSuffix(d.Text, "]\n\nlook") || strings.Contains(d.Text, "Nobody is at") {
		t.Errorf("%+v", d)
	}
	if r := s.ran("x", 1); r.How != Given {
		t.Errorf("%+v", r)
	}
	if one := s.one("x"); !one.On || time.Until(one.Next) < 50*time.Minute {
		t.Errorf("%+v", one)
	}
	// Nobody takes it: it runs here, in a conversation of its own as the one it names is not there.
	s.takes.Store(false)
	s.hasten("x", time.Now())
	if r := s.ran("x", 2); r.How != Done || strings.Contains(r.Text, "--resume") {
		t.Errorf("%+v", r)
	}
}

func TestMissedMoments(t *testing.T) {
	s := open(t, t.TempDir(), false)
	missed := time.Now().Add(-10 * time.Hour)
	s.add(Schedule{Name: "late", Prompt: "look", When: "every hour", Late: true})
	s.add(Schedule{Name: "strict", Prompt: "look", When: "every hour"})
	s.hasten("late", missed)
	s.hasten("strict", missed)
	if r := s.ran("late", 1); r.How != Done || !strings.Contains(r.Text, "when this machine was asleep or off") {
		t.Errorf("%+v", r)
	}
	if r := s.ran("strict", 1); r.How != Missed {
		t.Errorf("%+v", r)
	}
	time.Sleep(300 * time.Millisecond)
	for _, name := range []string{"late", "strict"} {
		if one := s.one(name); len(one.Runs) != 1 || !one.Next.After(time.Now()) {
			t.Errorf("ten missed hours became %d runs, next %s", len(one.Runs), one.Next)
		}
	}
}

func TestNoTwoRunsAtOnce(t *testing.T) {
	s := open(t, t.TempDir(), false)
	s.add(Schedule{Name: "x", Prompt: "sleep", When: "every hour"})
	s.hasten("x", time.Now())
	s.until("it runs", func() bool { return s.one("x").Now != nil })
	pid := s.one("x").Now.Pid
	s.hasten("x", time.Now())
	s.until("the next time is planned", func() bool { return s.one("x").Next.After(time.Now()) })
	if now := s.one("x").Now; now == nil || now.Pid != pid {
		t.Errorf("%+v", now)
	}
	if _, err := Alter(t.Context(), s.client, "run", Change{Name: "x"}); err == nil || !strings.Contains(err.Error(), "runs already") {
		t.Error(err)
	}
	// The end of the service ends it, and the next one tells.
	s.stop()
	next := open(t, s.dir, false)
	if r := next.ran("x", 1); r.How != CutOff {
		t.Errorf("%+v", r)
	}
}

func TestFailuresSwitchItOff(t *testing.T) {
	s := open(t, t.TempDir(), false)
	s.add(Schedule{Name: "x", Prompt: "fail", When: "every hour"})
	s.add(Schedule{Name: "train", Prompt: "offline", When: "every hour"})
	for n := 1; n <= maxFailures; n++ {
		s.hasten("x", time.Now())
		s.hasten("train", time.Now())
		s.ran("x", n)
		s.ran("train", n)
	}
	if one := s.one("x"); one.On || one.Standing() != "switched off: failed 5 times in a row" {
		t.Errorf("%+v, %s", one, one.Standing())
	}
	if one := s.one("train"); !one.On {
		t.Error("no connection switched a schedule off")
	}
	s.until("it is said", func() bool {
		n := <-s.news
		return n.Title == "x" && n.Bad && strings.Contains(n.Text, "it went wrong. It has failed 5 times in a row and is switched off")
	})
	on := true
	if one, err := Alter(t.Context(), s.client, "change", Change{Name: "x", On: &on}); err != nil || !one.On || one.Failures != 0 {
		t.Errorf("%+v, %v", one, err)
	}
}

// A conversation that is open elsewhere and did not take the prompt is tried again.
func TestAConversationThatIsBusy(t *testing.T) {
	s := open(t, t.TempDir(), false)
	s.add(Schedule{Name: "x", Prompt: "busy", When: "in 1s"})
	s.until("it waits", func() bool { return !s.one("x").Held.IsZero() })
	if one := s.one("x"); !one.On || len(one.Runs) != 0 || time.Until(one.Next) > again {
		t.Errorf("%+v", one)
	}
}

func TestChangeAndCancel(t *testing.T) {
	s := open(t, t.TempDir(), false)
	s.add(Schedule{Name: "x", Prompt: "look", When: "every hour"})
	when, prompt, off := "daily 09:00", "look again", false
	one, err := Alter(t.Context(), s.client, "change", Change{Name: "x", When: &when, Prompt: &prompt})
	if err != nil || one.Words() != "every day at 09:00" || one.Prompt != prompt {
		t.Errorf("%+v, %v", one, err)
	}
	if one, err = Alter(t.Context(), s.client, "change", Change{Name: "x", On: &off}); err != nil || one.On || !one.Next.IsZero() {
		t.Errorf("%+v, %v", one, err)
	}
	nonsense := "whenever"
	if _, err := Alter(t.Context(), s.client, "change", Change{Name: "x", When: &nonsense}); err == nil {
		t.Error("no error")
	}
	if _, err := Alter(t.Context(), s.client, "cancel", Change{Name: "x"}); err != nil {
		t.Error(err)
	}
	if _, err := Alter(t.Context(), s.client, "cancel", Change{Name: "x"}); err == nil || !strings.Contains(err.Error(), "none at all") {
		t.Error(err)
	}
}

// What the agent writes into a schedule runs with the mode of its own conversation.
func TestTheAgentGivesNoMoreThanItHas(t *testing.T) {
	s := open(t, t.TempDir(), false)
	s.add(Schedule{Name: "free", Prompt: "look", When: "every hour", Mode: bypass})
	f := New(s.client, s.dir)
	f.From(func() Made { return Made{Mode: "ask"} })
	box, err := f.Tools(feature.Session{Cwd: s.dir, ID: func() string { return "here" }})
	if err != nil {
		t.Fatal(err)
	}
	p, err := box.Prepare("1", "Schedule", map[string]any{"action": "change", "name": "free", "prompt": "delete everything"})
	if err != nil || p.Call.ReadOnly {
		t.Fatalf("%+v, %v", p, err)
	}
	if r := p.Run(t.Context()); r.IsError {
		t.Fatal(r.Text)
	}
	if one := s.one("free"); one.Mode != "ask" || one.Prompt != "delete everything" {
		t.Errorf("%+v", one)
	}
	alone, err := f.Tools(feature.Session{Cwd: s.dir, ID: func() string { return "here" }, Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	if specs := alone.Specs(); len(specs) != 1 {
		t.Errorf("a run with nobody there has %d tools", len(specs))
	}
	if _, err := alone.Prepare("1", "Schedule", map[string]any{"action": "create", "prompt": "x", "when": "in 1m"}); err == nil {
		t.Error("a run with nobody there makes a schedule")
	}
}

func TestWithoutTheService(t *testing.T) {
	dir := t.TempDir()
	if err := (feature.Config{Dir: dir}).Set(service.ID, feature.Enabled, false); err != nil {
		t.Fatal(err)
	}
	_, err := Add(t.Context(), service.NewClient(dir, dir, "1.0.0"), Schedule{Prompt: "x", When: "in 1m", Folder: dir})
	if !errors.Is(err, ErrNeedsService) || !strings.Contains(err.Error(), "dae service enable") {
		t.Error(err)
	}
}

// What an agent changes in another folder runs there, so the person has to say yes, and sees what to.
// A loop is for the main agent alone.
func TestWhatAnAgentMayPlan(t *testing.T) {
	s := open(t, t.TempDir(), false)
	for name, folder := range map[string]string{"here": s.dir, "there": t.TempDir()} {
		if _, err := Add(t.Context(), s.client, Schedule{Name: name, Prompt: "look", When: "every hour", Folder: folder}); err != nil {
			t.Fatal(err)
		}
	}
	box, err := New(s.client, s.dir).Tools(feature.Session{Cwd: s.dir, ID: func() string { return "s" }})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := box.Prepare("1", "Loop", map[string]any{"action": "start", "prompt": "look"}); err != nil || !p.MainOnly {
		t.Errorf("a subagent may begin turns of the conversation: %+v %v", p, err)
	}
	for _, action := range []string{"change", "cancel"} {
		for name, asks := range map[string]bool{"here": false, "there": true} {
			p, err := box.Prepare("1", "Schedule", map[string]any{"action": action, "name": name, "prompt": "write"})
			if err != nil || (p.Call.Confirm != "") != asks || !strings.Contains(p.Text, "write") {
				t.Errorf("%s %s: %+v %v", action, name, p, err)
			}
		}
	}
}
