package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// Hub stands between a conversation and whoever looks at it: the screen of this process, if it has one,
// and other terminals. Everybody gets every event and may do everything; whoever comes later is given
// the conversation so far.
//
// It must be the only reader of the backend's events, and be there before the session is opened.
type Hub struct {
	inner tui.Backend
	// grants is what the conversation may do, which no event tells.
	grants func() tui.AgentGrants
	// screen is what the screen of this process reads, nil without one.
	screen *line
	// changed is called after each change of the row. It must not block.
	changed func()

	mu      sync.Mutex
	viewers map[*viewer]struct{}
	// opening is how many sessions are being opened. Events are kept back meanwhile: they go on from a
	// history that is not here yet.
	opening int
	early   []tui.Event

	now tui.Session
	// log is the conversation so far. Of its pieces those before folded are joined for good. Those of the
	// turn under way are joined at its end, and when there are crowded many of them.
	log             []tui.Event
	folded, crowded int
	asked           []tui.Event
	// taken are the questions somebody has answered and the backend has not closed yet.
	taken map[string]bool
	began time.Time
	card  Row
	// saying is the message that streams, and its text.
	saying string
	said   strings.Builder
	// attempts are the sign-ins other terminals began.
	attempts map[string]tui.SignInAttempt
}

// NewHub puts a hub before a backend. With screen, Events is to be read.
func NewHub(inner tui.Backend, grants func() tui.AgentGrants, screen bool) *Hub {
	h := &Hub{inner: inner, grants: grants, changed: func() {}, viewers: map[*viewer]struct{}{}, taken: map[string]bool{}, attempts: map[string]tui.SignInAttempt{}}
	h.card = Row{State: Idle, Since: time.Now()}
	if screen {
		h.screen = newLine()
	}
	go h.read()
	return h
}

// Events is what the screen of this process reads.
func (h *Hub) Events() <-chan tui.Event { return h.screen.out }

func (h *Hub) read() {
	for e := range h.inner.Events() {
		h.mu.Lock()
		if h.opening > 0 {
			h.early = append(h.early, e)
		} else {
			h.pass(nil, h.note(e))
		}
		h.mu.Unlock()
		h.Look()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.screen != nil {
		h.screen.end()
	}
	for v := range h.viewers {
		v.leave()
	}
}

// maxBehind is how many events a terminal may be behind before it is given up: it has been stopped, or
// hangs.
const maxBehind = 50000

// pass gives events to everybody but one. The lock is held.
func (h *Hub) pass(but *viewer, events ...tui.Event) {
	if h.screen != nil {
		h.screen.add(events...)
	}
	for v := range h.viewers {
		if v != but && v.line.add(events...) > maxBehind {
			v.leave()
		}
	}
}

// note writes down what an event changes, and returns it as it is to be passed on. The lock is held.
func (h *Hub) note(e tui.Event) tui.Event {
	now, card := time.Now(), &h.card
	switch e := e.(type) {
	case tui.SessionUpdated:
		h.now.Info = e.Info
	case tui.ModelChanged:
		h.now.Info.Model, h.now.Info.Effort = e.Model, e.Effort
	case tui.HistoryReset:
		h.load(e.History)
	case tui.UserMessage:
		h.log = append(h.log, e)
		text := e.Display
		if text == "" {
			text = e.Text
		}
		if e.Text != goOnPrompt {
			if card.Title == "" {
				card.Title = cut(text, 80)
			}
			card.Prompt = clip(text, 500)
		}
		h.now.Queue = slices.DeleteFunc(slices.Clone(h.now.Queue), func(q tui.QueuedMessage) bool { return q.ID == e.ID })
	case tui.TurnStarted:
		h.now.Running, h.began = true, e.At
		if h.began.IsZero() {
			h.began = now
		}
		card.Doing = ""
		h.stand(Works)
	case tui.ThinkingDelta:
		h.log = append(h.log, e)
		card.Doing = "Thinking"
	case tui.TextDelta:
		h.log = append(h.log, e)
		if h.saying != e.MessageID {
			h.saying = e.MessageID
			h.said.Reset()
		}
		h.said.WriteString(e.Text)
		card.Doing = "Writing"
	case tui.MessageDone:
		h.log = append(h.log, e)
		if e.MessageID == h.saying {
			card.Said = clip(unmarked.Replace(h.said.String()), 2000)
		}
	case tui.MessageDiscarded:
		h.log = slices.DeleteFunc(h.log, func(old tui.Event) bool {
			t, text := old.(tui.TextDelta)
			th, thought := old.(tui.ThinkingDelta)
			return text && t.MessageID == e.MessageID || thought && th.MessageID == e.MessageID
		})
		h.folded = min(h.folded, len(h.log))
	case tui.ToolStarted:
		h.log = append(h.log, e)
		card.Doing = tui.Doing(e.Name, e.Input, h.now.Info.Cwd)
	case tui.ToolProgress:
		if h.log = append(h.log, e); len(h.log) > h.crowded {
			// A command can talk for an hour.
			h.log = append(h.log[:h.folded:h.folded], fold(h.log[h.folded:])...)
			h.crowded = len(h.log) + 4096
		}
	case tui.ToolFinished, tui.FileChanged, tui.SubagentChanged, tui.Notice, tui.HookRan, tui.GoalNote, tui.SideQuestionsAnswered:
		h.log = append(h.log, e)
	case tui.CompactionChanged:
		if e.Running {
			card.Doing = "Summarising the conversation"
		} else {
			h.log = append(h.log, e)
		}
	case tui.RetryScheduled:
		card.Doing = "Trying again: " + e.Message
	case tui.PermissionRequested, tui.QuestionAsked, tui.PlanProposed:
		h.asked = append(h.asked, e)
		h.stand(h.state())
	case tui.PermissionResolved:
		if h.close(e.ID) && e.Via == "" {
			e.Via = "terminal"
		}
		return e
	case tui.QuestionResolved:
		if h.close(e.ID) && e.Via == "" {
			e.Via = "terminal"
		}
		return e
	case tui.PlanResolved:
		h.close(e.ID)
	case tui.TodosChanged:
		h.now.Todos = e.Items
	case tui.QueueChanged:
		h.now.Queue = e.Items
	case tui.SideQuestionsChanged:
		h.now.Questions = e.Items
	case tui.JobsChanged:
		h.now.Jobs = slices.DeleteFunc(slices.Clone(e.Items), func(j tui.Job) bool { return j.State != tui.JobRunning })
	case tui.UsageChanged:
		h.now.Usage = e.Usage
	case tui.GoalChanged:
		h.now.Goal = e.Goal
		h.stand(h.state())
	case tui.TurnEnded:
		h.now.Running = false
		h.asked = nil
		clear(h.taken)
		h.log = append(h.log[:h.folded:h.folded], fold(h.log[h.folded:])...)
		h.ended(e)
		h.folded = len(h.log)
		h.stand(h.state())
	}
	return e
}

// ended keeps how a turn went. The line the screen draws at its end is no part of a history, so whoever
// comes later is told what went wrong in a notice.
func (h *Hub) ended(e tui.TurnEnded) {
	h.card.Doing = ""
	switch e.Outcome {
	case tui.TurnCompleted:
		h.card.State = Done
	case tui.TurnInterrupted:
		h.card.State = Interrupted
		h.log = append(h.log, tui.Notice{Text: "Interrupted"})
	default:
		h.card.State = Failed
		text := e.Err
		if text == "" {
			text = "the turn stopped at a limit"
		}
		h.card.Said = clip(text, 2000)
		h.log = append(h.log, tui.Notice{Level: tui.NoticeError, Text: text})
	}
	h.card.Since = time.Now()
}

// close takes a question off the list, and reports whether somebody here had answered it.
func (h *Hub) close(id string) bool {
	h.asked = slices.DeleteFunc(h.asked, func(e tui.Event) bool { return idOf(e) == id })
	mine := h.taken[id]
	delete(h.taken, id)
	h.stand(h.state())
	return mine
}

// stand changes the state, and the time since when.
func (h *Hub) stand(s State) {
	if h.card.State != s {
		h.card.State, h.card.Since = s, time.Now()
	}
}

// state is how the conversation stands by what is known now.
func (h *Hub) state() State {
	switch {
	case len(h.asked) > 0:
		switch h.asked[0].(type) {
		case tui.QuestionAsked:
			return Question
		case tui.PlanProposed:
			return Plan
		}
		return Permission
	case h.now.Running:
		return Works
	case h.now.Goal != nil && h.now.Goal.State == tui.GoalRunning:
		return Works
	case h.now.Goal != nil && h.now.Goal.State == tui.GoalAsking:
		return Question
	case h.now.Goal != nil && h.now.Goal.State == tui.GoalPaused && (h.card.State == Works || h.card.State.Waits() || h.card.State == Done):
		// It came to a limit, and goes on when the person says so.
		return Question
	case h.card.State == Works || h.card.State.Waits():
		// A goal has ended between two turns.
		return Done
	}
	return h.card.State
}

func idOf(e tui.Event) string {
	switch e := e.(type) {
	case tui.PermissionRequested:
		return e.Request.ID
	case tui.QuestionAsked:
		return e.Question.ID
	case tui.PlanProposed:
		return e.Plan.ID
	}
	return ""
}

// load takes a history in the place of the one there was. The lock is held.
func (h *Hub) load(history []tui.Event) {
	h.log, h.folded = nil, 0
	keep := h.card
	h.card = Row{State: keep.State, Since: keep.Since}
	for _, e := range history {
		switch e.(type) {
		case tui.UserMessage, tui.ThinkingDelta, tui.TextDelta, tui.MessageDone, tui.MessageDiscarded, tui.ToolStarted, tui.ToolProgress, tui.ToolFinished, tui.FileChanged,
			tui.SubagentChanged, tui.Notice, tui.HookRan, tui.GoalNote, tui.SideQuestionsAnswered, tui.CompactionChanged:
			h.note(e)
		}
	}
	h.card.Doing = keep.Doing
	h.log = fold(h.log)
	h.folded = len(h.log)
}

// fold joins the pieces of a message, and those of a command's output, which it leaves out once the
// command has ended.
func fold(events []tui.Event) []tui.Event {
	const most = 32 << 10
	out := make([]tui.Event, 0, len(events))
	at, texts := map[string]int{}, map[string]*strings.Builder{}
	piece := func(key, text string, e tui.Event) {
		if texts[key] == nil {
			at[key], texts[key] = len(out), &strings.Builder{}
			out = append(out, e)
		}
		texts[key].WriteString(text)
	}
	for _, e := range events {
		switch e := e.(type) {
		case tui.TextDelta:
			piece("text "+e.MessageID, e.Text, e)
		case tui.ThinkingDelta:
			piece("thinking "+e.MessageID, e.Text, e)
		case tui.ToolProgress:
			piece("output "+e.ID, e.Text, e)
		case tui.ToolFinished:
			if key := "output " + e.ID; texts[key] != nil {
				out[at[key]] = nil
				delete(texts, key)
			}
			out = append(out, e)
		default:
			out = append(out, e)
		}
	}
	for key, text := range texts {
		i := at[key]
		switch e := out[i].(type) {
		case tui.TextDelta:
			e.Text = text.String()
			out[i] = e
		case tui.ThinkingDelta:
			e.Text = text.String()
			out[i] = e
		case tui.ToolProgress:
			e.Text = text.String()
			e.Text = e.Text[max(len(e.Text)-most, 0):]
			out[i] = e
		}
	}
	return slices.DeleteFunc(out, func(e tui.Event) bool { return e == nil })
}

// snapshot is the conversation as it is, with its whole history or the end of it. The lock is held.
func (h *Hub) snapshot(whole bool) tui.Session {
	s := h.now
	s.Began = h.began
	s.History = append(h.log[:h.folded:h.folded], fold(h.log[h.folded:])...)
	const end = 120
	if n := len(s.History); !whole && n > end {
		s.History = s.History[n-end:]
	}
	s.Pending = slices.Clone(h.asked)
	return s
}

// Start opens a session, and shows it to everybody who looked at the one before.
func (h *Hub) Start(ctx context.Context, request tui.StartRequest) (tui.Session, error) {
	return h.open(nil, func() (tui.Session, error) { return h.inner.Start(ctx, request) })
}

// Clear opens the next session in the same folder.
func (h *Hub) Clear(ctx context.Context) (tui.Session, error) {
	return h.open(nil, func() (tui.Session, error) { return h.inner.Clear(ctx) })
}

// open opens a session for the screen of this process, or for the viewer by.
func (h *Hub) open(by *viewer, start func() (tui.Session, error)) (tui.Session, error) {
	h.mu.Lock()
	h.opening++
	h.mu.Unlock()
	s, err := start()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.opening--
	if err == nil {
		h.now = s
		h.now.History, h.now.Pending = nil, nil
		h.asked, h.began = nil, time.Now()
		clear(h.taken)
		h.card = Row{State: Idle, Since: time.Now()}
		h.load(s.History)
		for _, e := range s.Pending {
			h.note(e)
		}
		h.stand(h.state())
		events := []tui.Event{tui.SessionUpdated{Info: s.Info}, tui.HistoryReset{History: s.History}, tui.UsageChanged{Usage: s.Usage}, tui.TodosChanged{Items: s.Todos},
			tui.QueueChanged{Items: s.Queue}, tui.SideQuestionsChanged{Items: s.Questions}, tui.GoalChanged{Goal: s.Goal}}
		screen := h.screen
		if by == nil {
			h.screen = nil // it draws what is returned
		}
		h.pass(by, events...)
		h.screen = screen
	}
	if h.opening == 0 {
		for _, e := range h.early {
			h.pass(nil, h.note(e))
		}
		h.early = nil
	}
	go h.Look()
	return s, err
}

// ErrAnswered is the second of two answers.
var ErrAnswered = errors.New("this was already answered")

// settle passes an answer on if it is the first.
func (h *Hub) settle(id string, answer func() error) error {
	h.mu.Lock()
	open := slices.ContainsFunc(h.asked, func(e tui.Event) bool { return idOf(e) == id })
	if !open || h.taken[id] {
		h.mu.Unlock()
		return ErrAnswered
	}
	h.taken[id] = true
	h.mu.Unlock()
	err := answer()
	if err != nil {
		h.mu.Lock()
		delete(h.taken, id)
		h.mu.Unlock()
	}
	return err
}

// Decide answers a permission request.
func (h *Hub) Decide(ctx context.Context, id string, d tui.Decision) error {
	return h.settle(id, func() error { return h.inner.Decide(ctx, id, d) })
}

// Answer answers a question.
func (h *Hub) Answer(ctx context.Context, id string, answers []tui.Answer) error {
	return h.settle(id, func() error { return h.inner.Answer(ctx, id, answers) })
}

// DecidePlan answers a plan.
func (h *Hub) DecidePlan(ctx context.Context, id string, d tui.PlanDecision) error {
	reviewer, ok := h.inner.(tui.PlanReviewer)
	if !ok {
		return errors.New("this conversation has no plans")
	}
	return h.settle(id, func() error { return reviewer.DecidePlan(ctx, id, d) })
}

// Row is how the conversation stands, as far as the conversation knows.
func (h *Hub) Row() Row {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, s := h.card, h.now
	r.Session, r.Folder, r.Model, r.Effort, r.AgentGrants, r.Pid = s.Info.ID, s.Info.Cwd, s.Info.Model, s.Info.Effort, h.grants(), os.Getpid()
	if s.Info.Title != "" {
		r.Title = s.Info.Title
	}
	r.CostUSD, r.CostUnknown, r.Asides = s.Usage.CostUSD, s.Usage.CostUnknown, len(s.Questions)
	if g := s.Goal; g != nil && (g.State == tui.GoalRunning || g.State == tui.GoalAsking || g.State == tui.GoalPaused) {
		r.Goal = cut(g.Text, 200)
	}
	if len(h.asked) > 0 {
		r.Doing = wanted(h.asked[0])
	} else if r.State == Question {
		r.Doing = s.Goal.Reason
		if s.Goal.State == tui.GoalPaused {
			r.Doing = "the goal is paused: " + s.Goal.Reason
		}
	}
	r.Doing = cut(r.Doing, 200)
	for v := range h.viewers {
		if v.whole {
			r.Viewers++
		}
	}
	return r
}

// unmarked takes the marks of Markdown out of a text that is shown as it is.
var unmarked = strings.NewReplacer("**", "", "`", "")

// wanted is what a question is about, in a few words.
func wanted(e tui.Event) string {
	switch e := e.(type) {
	case tui.PermissionRequested:
		return strings.TrimSpace(e.Request.Tool + " " + e.Request.Text)
	case tui.QuestionAsked:
		if len(e.Question.Items) > 0 {
			return e.Question.Items[0].Text
		}
	case tui.PlanProposed:
		return "a plan to read"
	}
	return ""
}

// Look lets the row be looked at again: something has changed that no event tells of.
func (h *Hub) Look() {
	h.mu.Lock()
	changed := h.changed
	h.mu.Unlock()
	changed()
}

// Cut is what would be lost if the process ended now: whether something is under way, and the messages
// that wait for the end of the turn.
func (h *Hub) Cut() (working bool, queued []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, q := range h.now.Queue {
		queued = append(queued, q.Text)
	}
	return h.card.State == Works || h.card.State.Waits(), queued
}

// Quiet reports a conversation with nothing to do and nobody before it.
func (h *Hub) Quiet() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.opening == 0 && len(h.viewers) == 0 && len(h.now.Jobs) == 0 && len(h.now.Queue) == 0 && !h.card.State.Waits() && h.card.State != Works
}

// viewer is another terminal that follows the conversation.
type viewer struct {
	h    *Hub
	conn *engine.Conn
	line *line
	// whole is one with the conversation open, unlike one that only looks at its end.
	whole bool
	hang  func()
}

// Serve lets another terminal in over a connection, until that ends.
func (h *Hub) Serve(c interface {
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	Close() error
}) {
	v := &viewer{h: h, hang: func() { _ = c.Close() }, line: newLine()}
	v.conn = engine.NewConn(c, c, v)
	go func() {
		for e := range v.line.out {
			if v.conn.Notify("event", wireEvent{e}) != nil {
				break
			}
		}
		_ = c.Close()
	}()
	<-v.conn.Done()
	v.line.drop()
	_ = c.Close()
	h.mu.Lock()
	delete(h.viewers, v)
	h.mu.Unlock()
	h.Look()
}

// leave lets go of the viewer once it has what was said before.
func (v *viewer) leave() { v.line.end() }

func (v *viewer) Notify(string, json.RawMessage) {}

// offered are the methods another terminal may call: what a screen asks of a backend.
var offered = func() map[string]bool {
	out := map[string]bool{}
	for _, of := range []reflect.Type{reflect.TypeFor[tui.Everything](), reflect.TypeFor[tui.OwnAgent](), reflect.TypeFor[tui.RemoteController]()} {
		for i := range of.NumMethod() {
			out[of.Method(i).Name] = true
		}
	}
	for _, own := range []string{"Events", "SignIn", "WebSearch"} {
		delete(out, own)
	}
	return out
}()

// joined is the answer to "join": the conversation, and what a screen asks for while it draws and cannot
// wait for.
type joined struct {
	Session wireSession
	Guards  []tui.Guard
	Remote  tui.RemoteStatus
	Limits  tui.GoalLimits
}

func (v *viewer) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	h := v.h
	// The row has things no event tells of, such as the mode.
	defer h.Look()
	args := arguments(params)
	switch method {
	case "join":
		var whole bool
		if err := args.at(0, &whole); err != nil {
			return nil, err
		}
		j := joined{}
		if g, ok := h.inner.(tui.GuardLister); ok {
			j.Guards = g.Guards()
		}
		if r, ok := h.inner.(tui.RemoteController); ok {
			j.Remote = r.Remote()
		}
		if g, ok := h.inner.(tui.GoalKeeper); ok {
			j.Limits = g.UsualGoalLimits()
		}
		h.mu.Lock()
		v.whole = whole
		h.viewers[v] = struct{}{}
		j.Session = sessionOut(h.snapshot(whole))
		h.mu.Unlock()
		return j, nil
	case "Start":
		var request tui.StartRequest
		if err := args.at(0, &request); err != nil {
			return nil, err
		}
		s, err := h.open(v, func() (tui.Session, error) { return h.inner.Start(ctx, request) })
		return outgoing(s), err
	case "Clear":
		s, err := h.open(v, func() (tui.Session, error) { return h.inner.Clear(ctx) })
		return outgoing(s), err
	case "Decide", "Answer", "DecidePlan":
		return call(ctx, reflect.ValueOf(h).MethodByName(method), args)
	case "SignIn":
		keeper, ok := h.inner.(tui.ProviderKeeper)
		var id string
		if err := args.at(0, &id); err != nil || !ok {
			return nil, errors.Join(err, errNot(method))
		}
		attempt, err := keeper.SignIn(ctx, id)
		if err != nil {
			return nil, err
		}
		h.mu.Lock()
		key := fmt.Sprint("sign-in ", len(h.attempts))
		h.attempts[key] = attempt
		h.mu.Unlock()
		return []string{key, attempt.URL()}, nil
	}
	if name, found := strings.CutPrefix(method, "SignIn."); found {
		var key string
		if err := args.at(0, &key); err != nil {
			return nil, err
		}
		h.mu.Lock()
		attempt := h.attempts[key]
		if name == "Close" {
			h.attempts[key] = nil
		}
		h.mu.Unlock()
		if attempt == nil {
			return nil, errors.New("this sign-in is over")
		}
		return call(ctx, reflect.ValueOf(attempt).MethodByName(name), args[1:])
	}
	if name, found := strings.CutPrefix(method, "WebSearch."); found {
		searcher, ok := h.inner.(tui.WebSearcher)
		if !ok {
			return nil, errNot(method)
		}
		return call(ctx, reflect.ValueOf(searcher.WebSearch()).MethodByName(name), args)
	}
	if !offered[method] {
		return nil, errNot(method)
	}
	return call(ctx, reflect.ValueOf(h.inner).MethodByName(method), args)
}

func errNot(method string) error { return fmt.Errorf("not possible in this conversation (%s)", method) }

// args are the arguments of a call, without its context.
type args []json.RawMessage

func arguments(params json.RawMessage) args {
	var out args
	_ = json.Unmarshal(params, &out)
	return out
}

func (a args) at(i int, v any) error {
	if i >= len(a) {
		return errors.New("an argument is missing")
	}
	return json.Unmarshal(a[i], v)
}

// call calls a method of the backend by its name. The methods are those of the interfaces the screen
// knows, so a new one needs a line in Far and nothing here.
func call(ctx context.Context, method reflect.Value, given args) (any, error) {
	if !method.IsValid() {
		return nil, errors.New("not possible in this conversation")
	}
	t := method.Type()
	in := make([]reflect.Value, 0, t.NumIn())
	for i := range t.NumIn() {
		if t.In(i) == reflect.TypeFor[context.Context]() {
			in = append(in, reflect.ValueOf(ctx))
			continue
		}
		v := reflect.New(t.In(i))
		if err := given.at(len(in)-countContext(t, i), v.Interface()); err != nil {
			return nil, err
		}
		in = append(in, v.Elem())
	}
	var result any
	for _, out := range method.Call(in) {
		if err, ok := out.Interface().(error); ok {
			return nil, err
		}
		if out.Type() != reflect.TypeFor[error]() {
			result = out.Interface()
		}
	}
	return outgoing(result), nil
}

// countContext is how many of the first i parameters are a context, 0 or 1.
func countContext(t reflect.Type, i int) int {
	if i > 0 && t.In(0) == reflect.TypeFor[context.Context]() {
		return 1
	}
	return 0
}
