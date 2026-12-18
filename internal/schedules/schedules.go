// Package schedules is what runs by itself at a time: prompts that come due while a conversation is
// open or not (schedules, which live in the background service), and prompts repeated inside an open
// conversation (loops, which live in the terminal).
package schedules

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/detached"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// Schedule is a prompt and when it is due.
type Schedule struct {
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
	// When is a time as Parse reads it, on the clock of Zone.
	When string `json:"when"`
	Zone string `json:"zone,omitempty"`
	// Late runs a moment that was missed, with the machine asleep or off, once as soon as it can be.
	Late bool `json:"late"`
	// Folder, Model, Effort and Mode are those of the conversation it was made in, Path the PATH there.
	Folder string `json:"folder"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Mode   string `json:"mode"`
	Path   string `json:"path,omitempty"`
	// Session is the conversation it goes on with. Without one, every run is a conversation of its own.
	Session string    `json:"session,omitempty"`
	Created time.Time `json:"created"`

	On bool `json:"on"`
	// Off says why it is not.
	Off  string    `json:"off,omitempty"`
	Next time.Time `json:"next"`
	// Held is since when a run waits for its conversation, which is open elsewhere.
	Held time.Time `json:"held,omitzero"`
	// Failures counts those in a row.
	Failures int `json:"failures,omitempty"`
	// Runs are the latest, the last one at the end.
	Runs []Run `json:"runs,omitempty"`
	// Now is the run that goes on.
	Now *current `json:"now,omitempty"`
}

// current is a run in a process of its own. It writes its outcome to a file, so it can be picked up
// by another service than the one that started it.
type current struct {
	detached.Process
	Due   time.Time `json:"due"`
	Began time.Time `json:"began"`
	// File is the name its files begin with.
	File string `json:"file"`
}

// Run is one time it was due.
type Run struct {
	Due   time.Time `json:"due"`
	Began time.Time `json:"began"`
	Ended time.Time `json:"ended"`
	// How is one of the outcomes below.
	How string `json:"how"`
	// Text is the answer, or what went wrong.
	Text string `json:"text,omitempty"`
	// Session is the conversation it is kept in.
	Session string  `json:"session,omitempty"`
	CostUSD float64 `json:"cost_usd,omitempty"`
	// Refused are the calls that would have needed the person.
	Refused []string `json:"refused,omitempty"`
}

const (
	Done   = "done"
	Failed = "failed"
	// Given went to the terminal that has the conversation open.
	Given = "given"
	// Missed came while nothing ran here, and was not to be made up for.
	Missed = "missed"
	// CutOff ended with the service.
	CutOff = "cut off"
)

const (
	// lateness is how much later than planned counts as a missed moment.
	lateness = 10 * time.Minute
	// maxFailures in a row switch a schedule off.
	maxFailures = 5
	// longest is what one run may take.
	longest = 4 * time.Hour
	// together is how many runs go on at once. More wait: after a night asleep everything is due.
	together = 2
	// maxRuns are kept of each schedule, with keptText of each answer.
	maxRuns  = 20
	keptText = 4000
	// glance is how often the clock is looked at: a sleep of the machine stops every timer, so none
	// may be set for hours.
	glance = 20 * time.Second
	// again is when a run is tried anew whose conversation is open elsewhere, and patience for how long.
	again    = time.Minute
	patience = time.Hour
)

// Keeper is the part of the service that has them.
type Keeper struct {
	// sessions is the folder of the conversations.
	sessions string
	d        *service.Daemon
	changed  chan struct{}

	mu       sync.Mutex
	all      []*Schedule
	stopping bool
}

// NewKeeper makes the part for the conversations of one data folder.
func NewKeeper(dataDir string) *Keeper {
	return &Keeper{sessions: filepath.Join(dataDir, "sessions"), changed: make(chan struct{}, 1)}
}

const file = "schedules.json"

func (*Keeper) Name() string { return "schedules" }

func (k *Keeper) Summary() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	on, running := 0, 0
	for _, s := range k.all {
		if s.On {
			on++
		}
		if s.Now != nil {
			running++
		}
	}
	var out []string
	switch on {
	case 0:
	case 1:
		out = append(out, "1 schedule")
	default:
		out = append(out, fmt.Sprintf("%d schedules", on))
	}
	if running > 0 {
		out = append(out, fmt.Sprintf("%d running now", running))
	}
	return strings.Join(out, ", ")
}

func (k *Keeper) Start(d *service.Daemon) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.d = d
	if err := d.Place().Load(file, &k.all); err != nil {
		return err
	}
	for _, s := range k.all {
		if s.Now != nil {
			d.Log.Info("a run is picked up", "schedule", s.Name, "pid", s.Now.Pid, "alive", s.Now.Alive())
			k.follow(s)
		}
	}
	go k.keepTime()
	return nil
}

// Stop ends the runs. They are told of as cut off, and not made up for.
func (k *Keeper) Stop() {
	k.mu.Lock()
	k.stopping = true
	var running []detached.Process
	for _, s := range k.all {
		if s.Now != nil {
			running = append(running, s.Now.Process)
		}
	}
	k.mu.Unlock()
	var ending sync.WaitGroup
	for _, p := range running {
		ending.Go(func() { p.End(5 * time.Second) })
	}
	ending.Wait()
}

// save is called with the lock held.
func (k *Keeper) save() {
	if err := k.d.Place().Save(file, k.all); err != nil {
		k.d.Log.Error("the schedules cannot be kept", "err", err)
	}
	select {
	case k.changed <- struct{}{}:
	default:
	}
}

// keepTime begins what is due. While nothing is scheduled it only waits.
func (k *Keeper) keepTime() {
	for {
		wait := k.begin(time.Now())
		var clock <-chan time.Time
		if wait > 0 {
			clock = time.After(wait)
		}
		select {
		case <-clock:
		case <-k.changed:
		}
		k.mu.Lock()
		stopping := k.stopping
		k.mu.Unlock()
		if stopping {
			return
		}
	}
}

// begin starts what is due now and says when to look again, 0 when nothing is planned.
func (k *Keeper) begin(now time.Time) time.Duration {
	k.mu.Lock()
	var wait time.Duration
	type planned struct {
		s  *Schedule
		at time.Time
	}
	var due []planned
	running := 0
	for _, s := range k.all {
		if s.Now != nil {
			running++
		}
	}
	for _, s := range k.all {
		if !s.On || s.Next.IsZero() || k.stopping {
			continue
		}
		left := s.Next.Sub(now)
		if left > 0 {
			if wait == 0 || left < wait {
				wait = left
			}
			continue
		}
		switch {
		case s.Now != nil:
			// The run before it still goes on: this one is left out, not piled up.
			k.d.Log.Info("still running, so this time is left out", "schedule", s.Name, "due", s.Next)
			k.plan(s, now)
			k.save()
		case !s.Late && -left > lateness:
			k.record(s, Run{Due: s.Next, Began: now, Ended: now, How: Missed})
			k.plan(s, now)
			k.save()
			if s.Off == over {
				k.news(s, "was missed on "+said(s.Runs[len(s.Runs)-1].Due)+", and is not made up for", true)
			}
		case running+len(due) >= together:
		default:
			due = append(due, planned{s, s.Next})
		}
		wait = min(cmp.Or(wait, glance), glance)
	}
	k.mu.Unlock()
	for _, p := range due {
		k.run(p.s, p.at)
	}
	return min(wait, glance)
}

// over is why a schedule of one moment is off afterwards.
const over = "over"

// plan finds the next time, and switches a schedule off that has none. It is called with the lock held.
func (k *Keeper) plan(s *Schedule, now time.Time) {
	w, z, err := s.time()
	if err != nil {
		s.On, s.Off, s.Next = false, err.Error(), time.Time{}
		return
	}
	if s.Next = w.Next(now, s.Created, z); s.Next.IsZero() {
		s.On, s.Off = false, over
	}
}

// time reads When and Zone back.
func (s *Schedule) time() (When, *time.Location, error) {
	z, err := zone(s.Zone)
	if err != nil {
		return When{}, nil, err
	}
	if t, err := time.ParseInLocation(kept, s.When, z); err == nil {
		return When{At: t}, z, nil // one that is past is no error here
	}
	w, err := Parse(s.When, time.Now(), z)
	return w, z, err
}

// Words is when it is due, as a person says it.
func (s *Schedule) Words() string {
	w, _, err := s.time()
	if err != nil {
		return s.When
	}
	return w.Words()
}

func (k *Keeper) record(s *Schedule, r Run) {
	s.Runs = append(s.Runs, r)
	if len(s.Runs) > maxRuns {
		s.Runs = slices.Clone(s.Runs[len(s.Runs)-maxRuns:])
	}
}

// Due is a prompt on its way to the terminal that has its conversation open.
type Due struct {
	Session string `json:"session"`
	Name    string `json:"name"`
	// Text is what the agent reads, Prompt what the screen shows.
	Text   string `json:"text"`
	Prompt string `json:"prompt"`
}

// run gives a schedule that is due to its terminal, or else runs it here.
func (k *Keeper) run(s *Schedule, due time.Time) {
	k.mu.Lock()
	one := *s
	k.mu.Unlock()
	now := time.Now()
	head := fmt.Sprintf("[The schedule %q is due: %s. It is now %s.", one.Name, one.Words(), now.Format("Monday, 2 January 2006 15:04"))
	if now.Sub(due) > lateness {
		head += fmt.Sprintf(" It was planned for %s, when this machine was asleep or off.", said(due))
	}
	if one.Session != "" && k.d.Offer("schedule.due", Due{Session: one.Session, Name: one.Name, Text: head + "]\n\n" + one.Prompt, Prompt: one.Prompt}) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if !k.has(s) {
			return
		}
		k.record(s, Run{Due: due, Began: now, Ended: now, How: Given, Session: one.Session})
		s.Failures, s.Held = 0, time.Time{}
		k.plan(s, time.Now())
		k.save()
		return
	}
	text := head + " Nobody is at the terminal. What needs their approval is refused, so do what is possible without it and name what is missing. " +
		"Do not wait for anybody, and do not schedule this again. Begin your answer with one line that says how it went: it is the first thing they read.]\n\n" + one.Prompt
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.has(s) || s.Now != nil || k.stopping {
		return
	}
	now = time.Now()
	started, err := k.launch(&one, text, now)
	if err != nil {
		k.settle(s, Run{Due: due, Began: now, Ended: now, How: Failed, Text: "it could not be started: " + err.Error()}, true)
	} else {
		started.Due = due
		s.Now = started
		k.follow(s)
	}
	k.plan(s, now)
	k.save()
}

// has reports whether a schedule was not removed meanwhile. It is called with the lock held.
func (k *Keeper) has(s *Schedule) bool { return slices.Contains(k.all, s) }

// Names of the variables a run gets from the service: what it is called to another dae that wants its
// conversation, and what its prompt is shown as. They are gone before the first command runs.
const (
	EnvCalled  = "DAEDALUS_CLI_RUN_CALLED"
	EnvDisplay = "DAEDALUS_CLI_RUN_DISPLAY"
)

// launch starts `dae -p` for a schedule, in a process of its own: it is the headless run everybody
// knows, an engine takes no memory of the service, and it goes on if the service is replaced.
func (k *Keeper) launch(s *Schedule, text string, now time.Time) (*current, error) {
	if st, err := os.Stat(s.Folder); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("there is no folder %s", s.Folder)
	}
	name := filepath.Join("runs", s.Name+"-"+now.Format("20060102-150405"))
	path := k.d.Place().File(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path+".prompt", []byte(text), 0o600); err != nil {
		return nil, err
	}
	in, err := os.Open(path + ".prompt")
	if err != nil {
		return nil, err
	}
	defer in.Close()
	out, err := os.OpenFile(path+".out", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	args := []string{k.d.Exe(), "-p", "--output-format", "json", "--timeout", longest.String()}
	if s.Mode == bypass {
		args = append(args, "--dangerously-skip-permissions")
	} else {
		args = append(args, "--permission-mode", s.Mode)
	}
	if s.Model != "" {
		args = append(args, "--model", s.Model)
	}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	if s.Session != "" && k.kept(s.Session) {
		args = append(args, "--resume", s.Session)
	} else {
		args = append(args, "--name", s.Name)
	}
	env := append(os.Environ(), EnvCalled+"=the schedule "+s.Name, EnvDisplay+"="+s.Prompt)
	if s.Path != "" {
		env = append(env, "PATH="+s.Path)
	}
	p, err := detached.Start(detached.Spec{Argv: args, Dir: s.Folder, Env: env, In: in, Out: out})
	if err != nil {
		return nil, err
	}
	k.d.Log.Info("a schedule runs", "schedule", s.Name, "pid", p.Pid)
	return &current{Process: p, Began: now, File: name}, nil
}

const bypass = "bypass"

// kept reports whether a conversation is there to go on with.
func (k *Keeper) kept(session string) bool {
	folders, _ := os.ReadDir(k.sessions)
	return slices.ContainsFunc(folders, func(d os.DirEntry) bool {
		_, err := os.Stat(filepath.Join(k.sessions, d.Name(), session+".jsonl"))
		return err == nil
	})
}

// follow waits for the end of a run. It is called with the lock held.
func (k *Keeper) follow(s *Schedule) {
	now := *s.Now
	go func() {
		exit, _ := now.Wait(context.Background())
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.stopping || !k.has(s) {
			return // the next service finds it as it is
		}
		path := k.d.Place().File(now.File)
		raw, _ := os.ReadFile(path + ".out")
		_ = os.Remove(path + ".out")
		_ = os.Remove(path + ".prompt")
		s.Now = nil
		r, code := outcome(raw, exit)
		r.Due, r.Began, r.Ended = now.Due, now.Began, time.Now()
		k.d.Log.Info("a schedule has run", "schedule", s.Name, "how", r.How, "exit", code)
		if r.How == Failed && strings.Contains(r.Text, "this session is open in") && (s.On || s.Off == over) && (s.Held.IsZero() || time.Since(s.Held) < patience) {
			// Somebody works in its conversation and did not take it. Soon they are done, or take it.
			if s.Held.IsZero() {
				s.Held = now.Due
			}
			s.On, s.Off, s.Next = true, "", time.Now().Add(again)
			k.save()
			return
		}
		// A provider that cannot be reached is no fault of the schedule: a laptop on a train would
		// lose all of them.
		const unreachable = 4
		k.settle(s, r, code != unreachable)
		k.save()
	}()
}

// settle keeps the outcome of a run and tells the person. It is called with the lock held.
func (k *Keeper) settle(s *Schedule, r Run, counts bool) {
	k.record(s, r)
	s.Held = time.Time{}
	text := "ran at " + said(r.Began)
	switch {
	case r.How == Done:
		s.Failures = 0
	case r.How == Failed && counts:
		s.Failures++
		fallthrough
	default:
		text = r.How + " at " + said(r.Began)
	}
	if line, _, _ := strings.Cut(strings.TrimSpace(r.Text), "\n"); line != "" {
		text += ": " + cutTo(line, 200)
	}
	if n := len(r.Refused); n > 0 {
		text += fmt.Sprintf(" (needed you for %s)", strings.Join(r.Refused[:min(n, 2)], ", "))
	}
	if s.Failures >= maxFailures && s.On {
		s.On, s.Off, s.Next = false, fmt.Sprintf("failed %d times in a row", s.Failures), time.Time{}
		text += fmt.Sprintf(". It has failed %d times in a row and is switched off", s.Failures)
	}
	k.news(s, text, r.How != Done)
}

func (k *Keeper) news(s *Schedule, text string, bad bool) {
	k.d.Tell(service.News{Title: s.Name, Text: text, Bad: bad})
}

// said is a moment as short as it can be.
func said(t time.Time) string {
	t = t.Local()
	if t.Format(time.DateOnly) == time.Now().Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format("2 January 15:04")
}

func cutTo(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n])) + "…"
	}
	return s
}

// outcome reads what `dae -p --output-format json` printed.
func outcome(raw []byte, exit detached.Exit) (Run, int) {
	var out struct {
		Type     string  `json:"type"`
		Session  string  `json:"session_id"`
		Result   string  `json:"result"`
		Error    string  `json:"error"`
		ExitCode *int    `json:"exit_code"`
		Cost     float64 `json:"total_cost_usd"`
		Denials  []struct {
			Tool  string         `json:"tool_name"`
			Input map[string]any `json:"tool_input"`
		} `json:"permission_denials"`
	}
	var other []string
	for _, line := range strings.Split(string(raw), "\n") {
		if json.Unmarshal([]byte(line), &out) != nil && strings.TrimSpace(line) != "" {
			other = append(other, strings.TrimSpace(line))
		}
	}
	if out.Type != "result" || out.ExitCode == nil {
		// It did not come to its end, or not even to its beginning.
		if text := strings.Join(other, "\n"); text != "" {
			return Run{How: Failed, Text: cutTo(text, keptText)}, exit.Code
		}
		return Run{How: CutOff, Text: "the run " + exit.String()}, exit.Code
	}
	r := Run{How: Done, Text: cutTo(cmp.Or(out.Result, out.Error), keptText), Session: out.Session, CostUSD: out.Cost}
	if *out.ExitCode != 0 {
		r.How, r.Text = Failed, cutTo(cmp.Or(out.Error, out.Result, fmt.Sprintf("exit code %d", *out.ExitCode)), keptText)
	}
	for _, d := range out.Denials {
		what := d.Tool
		for _, key := range []string{"command", "file_path", "url"} {
			if s, ok := d.Input[key].(string); ok {
				what += ": " + cutTo(strings.Join(strings.Fields(s), " "), 60)
				break
			}
		}
		if !slices.Contains(r.Refused, what) {
			r.Refused = append(r.Refused, what)
		}
	}
	return r, *out.ExitCode
}

// maxPrompt is what fits into a variable of a process on every system.
const maxPrompt = 20000

var errLong = fmt.Errorf("the prompt is longer than %d characters: put what is long into a file and name it", maxPrompt)

// Change is what may be changed of a schedule; what is nil stays.
type Change struct {
	Name   string  `json:"name"`
	Prompt *string `json:"prompt,omitempty"`
	When   *string `json:"when,omitempty"`
	Late   *bool   `json:"late,omitempty"`
	On     *bool   `json:"on,omitempty"`
	// Mode comes with a prompt the agent wrote: what it asks for runs with no more than the
	// conversation it was written in.
	Mode string `json:"mode,omitempty"`
}

func (k *Keeper) Call(_ context.Context, method string, params json.RawMessage) (any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if method == "add" {
		var s Schedule
		if err := json.Unmarshal(params, &s); err != nil {
			return nil, err
		}
		return k.add(s)
	}
	if method == "list" {
		all := make([]Schedule, 0, len(k.all))
		for _, s := range k.all {
			all = append(all, *s)
		}
		slices.SortStableFunc(all, func(a, b Schedule) int {
			// What comes next first, and what is off last.
			if a.On != b.On {
				if a.On {
					return -1
				}
				return 1
			}
			return a.Next.Compare(b.Next)
		})
		return all, nil
	}
	var c Change
	if err := json.Unmarshal(params, &c); err != nil {
		return nil, err
	}
	at := slices.IndexFunc(k.all, func(s *Schedule) bool { return s.Name == c.Name })
	if at < 0 {
		if len(k.all) == 0 {
			return nil, fmt.Errorf("there is no schedule %q, and none at all", c.Name)
		}
		var names []string
		for _, s := range k.all {
			names = append(names, s.Name)
		}
		slices.Sort(names)
		return nil, fmt.Errorf("there is no schedule %q; there are %s", c.Name, strings.Join(names, ", "))
	}
	s := k.all[at]
	switch method {
	case "get":
		return *s, nil
	case "cancel":
		k.all = slices.Delete(slices.Clone(k.all), at, at+1)
		if s.Now != nil {
			go s.Now.End(5 * time.Second)
		}
		k.save()
		return *s, nil
	case "run":
		if s.Now != nil {
			return nil, fmt.Errorf("%s runs already, since %s", s.Name, said(s.Now.Began))
		}
		go k.run(s, time.Now())
		return *s, nil
	case "change":
		return k.change(s, c)
	}
	return nil, fmt.Errorf("schedules have no method %s", method)
}

func (k *Keeper) add(s Schedule) (any, error) {
	switch {
	case !service.IsName(s.Name):
		return nil, errors.New("the name is 1 to 40 letters, digits, - and _, such as nightly-tests")
	case strings.TrimSpace(s.Prompt) == "":
		return nil, errors.New("the prompt is missing")
	case len(s.Prompt) > maxPrompt:
		return nil, errLong
	case !filepath.IsAbs(s.Folder):
		return nil, errors.New("the folder is missing")
	case s.Mode == "":
		return nil, errors.New("the permission mode is missing")
	}
	for i, other := range k.all {
		if other.Name != s.Name {
			continue
		}
		if other.On || other.Now != nil {
			return nil, fmt.Errorf("there is a schedule %q already (%s): change or cancel it, or take another name", s.Name, other.Words())
		}
		// One that is over makes room for the next of its name.
		k.all = slices.Delete(slices.Clone(k.all), i, i+1)
		break
	}
	s = Schedule{Name: s.Name, Prompt: s.Prompt, When: s.When, Zone: s.Zone, Late: s.Late, Folder: s.Folder, Model: s.Model, Effort: s.Effort, Mode: s.Mode, Path: s.Path, Session: s.Session, Created: time.Now()}
	if err := k.aim(&s, s.When); err != nil {
		return nil, err
	}
	kept := s
	k.all = append(k.all, &kept)
	k.save()
	return s, nil
}

// aim gives a schedule its time, in the form that is kept: "tomorrow" is a date from then on.
func (k *Keeper) aim(s *Schedule, when string) error {
	z, err := zone(s.Zone)
	if err != nil {
		return err
	}
	now := time.Now()
	w, err := Parse(when, now, z)
	if err != nil {
		return err
	}
	s.When, s.On, s.Off, s.Failures = w.String(), true, "", 0
	s.Next = w.Next(now, s.Created, z)
	return nil
}

func (k *Keeper) change(s *Schedule, c Change) (any, error) {
	next := *s
	if c.Prompt != nil {
		next.Prompt = *c.Prompt
		switch {
		case strings.TrimSpace(next.Prompt) == "":
			return nil, errors.New("the prompt is empty")
		case len(next.Prompt) > maxPrompt:
			return nil, errLong
		}
	}
	next.Mode = cmp.Or(c.Mode, next.Mode)
	if c.Late != nil {
		next.Late = *c.Late
	}
	if c.When != nil || c.On != nil && *c.On && !s.On {
		next.Created = time.Now()
		if err := k.aim(&next, cmp.Or(deref(c.When), s.When)); err != nil {
			return nil, err
		}
	}
	if c.On != nil && !*c.On {
		next.On, next.Off, next.Next = false, "switched off", time.Time{}
	}
	*s = next
	k.save()
	return next, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
