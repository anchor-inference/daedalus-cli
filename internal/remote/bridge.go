package remote

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// Bridge is a backend with remote control over it. Every call reaches the backend it wraps, and every
// event of that backend reaches the screen; what the bridge changes is only who an event is said to
// come from, since the backend cannot know that a message it got was typed in the app.
type Bridge struct {
	tui.Backend
	opt Options

	// out feeds the screen from a queue without a bound: events come from several goroutines, and none
	// may wait for a screen that waits for a call.
	out     chan tui.Event
	outMu   sync.Mutex
	queue   []tui.Event
	ended   bool
	outWake chan struct{}

	mu   sync.Mutex
	log  *chatLog
	info tui.SessionInfo
	// name is the title the person gave with the command, where the backend has no titles to set.
	name  string
	usage tui.Usage
	todos []tui.Todo
	held  []tui.QueuedMessage
	// asked is what waits for the person, in the order it came; answered how the last of it ended.
	asked    []pending
	answered []answered
	// fromApp are the messages the app sent, by their client ids, with the images that came along;
	// commands the lines it sent that the session runs as its own commands, waiting for their message.
	fromApp  map[string][]fileRef
	commands []appLine
	// pictures are the images of messages typed here, until the message is written down.
	pictures map[string][]tui.Image
	// claims are the answers on their way to the backend, so that of two at once the first one counts.
	claims map[string]answered
	models []tui.ModelOption
	// opening is how many sessions are being opened. Events are kept back meanwhile: they go on from a
	// history that is not here yet.
	opening int
	early   []tui.Event

	link *connection
	// last is the status once a connection is over: off, or why it stopped.
	last tui.RemoteStatus
}

// pending is one question to the person: a permission, a question of the agent's, or a plan.
type pending struct {
	id   string
	kind string
	at   time.Time
	// event is what asked; view is the same as the app is told it.
	view pendingView
	// items are the questions, in order, which the answers must match in number.
	items int
}

type answered struct {
	ID       string `json:"id"`
	Decision string `json:"decision,omitempty"`
	Via      string `json:"via"`
}

type appLine struct{ line, id string }

// fileRef names an image the server keeps.
type fileRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mime"`
	Size int    `json:"size"`
}

const (
	viaApp      = "app"
	viaTerminal = "terminal"
)

// Controller is a backend with remote control.
type Controller interface {
	tui.Backend
	tui.RemoteController
	tui.Unpairer
	// Close says goodbye to the server, so the app shows at once that the terminal is gone. The wrapped
	// backend is its owner's to close.
	Close()
}

// full is a bridge over a backend that offers everything a screen can show. The interfaces are listed
// one by one because the screen finds them by looking: a wrapper that hid them would take features
// away from whoever turns remote control on.
type full struct {
	*Bridge
	tui.ContextSource
	tui.SideAsker
	tui.SideQuestionKeeper
	tui.SessionSearcher
	tui.JobKeeper
	tui.MCPKeeper
	tui.AgentLister
	tui.HookLister
	tui.MemoryLister
	tui.MemoryKeeper
	tui.SecretKeeper
	tui.RuleKeeper
	tui.GuardLister
	tui.Doctor
	tui.SkillKeeper
	tui.Extender
	tui.Suggester
	tui.GoalKeeper
	sessions
	plans
}

type sessions struct {
	tui.SessionKeeper
	b *Bridge
}

type plans struct {
	tui.PlanReviewer
	b *Bridge
}

var (
	_ tui.Everything = full{}
	_ Controller     = full{}
	_ Controller     = (*Bridge)(nil)
)

// Wrap puts remote control over a backend. It must be the only reader of the backend's events, and be
// there before the session is opened.
func Wrap(inner tui.Backend, opt Options) Controller {
	b := &Bridge{
		Backend: inner, opt: opt, out: make(chan tui.Event, 64), outWake: make(chan struct{}, 1), log: newLog(),
		fromApp: map[string][]fileRef{}, pictures: map[string][]tui.Image{}, claims: map[string]answered{},
	}
	go b.deliver()
	go b.read()
	all, ok := inner.(tui.Everything)
	if !ok {
		return b
	}
	f := full{Bridge: b, ContextSource: all, SideAsker: all, SideQuestionKeeper: all, SessionSearcher: all, JobKeeper: all, MCPKeeper: all, AgentLister: all, HookLister: all,
		MemoryLister: all, MemoryKeeper: all, SecretKeeper: all, RuleKeeper: all, GuardLister: all, Doctor: all, SkillKeeper: all, Extender: all, Suggester: all, GoalKeeper: all, sessions: sessions{all, b}, plans: plans{all, b}}
	if keeper, ok := inner.(tui.OwnAgent); ok {
		// An agent that keeps the person's own keys. Without this /login would offer to pair with a server
		// that this session does not run on.
		return struct {
			full
			tui.OwnAgent
		}{f, keeper}
	}
	return f
}

// Events is the wrapped backend's stream with the bridge's own events in it.
func (b *Bridge) Events() <-chan tui.Event { return b.out }

func (b *Bridge) emit(events ...tui.Event) {
	b.outMu.Lock()
	b.queue = append(b.queue, events...)
	b.outMu.Unlock()
	select {
	case b.outWake <- struct{}{}:
	default:
	}
}

func (b *Bridge) deliver() {
	for range b.outWake {
		for {
			b.outMu.Lock()
			queue, ended := b.queue, b.ended
			b.queue = nil
			b.outMu.Unlock()
			for _, event := range queue {
				b.out <- event
			}
			if len(queue) == 0 {
				if ended {
					close(b.out)
					return
				}
				break
			}
		}
	}
}

func (b *Bridge) read() {
	for event := range b.Backend.Events() {
		b.mu.Lock()
		if b.opening > 0 {
			b.early = append(b.early, event)
			b.mu.Unlock()
			continue
		}
		event = b.note(event)
		b.mu.Unlock()
		b.emit(event)
	}
	b.Close()
	b.outMu.Lock()
	b.ended = true
	b.outMu.Unlock()
	b.emit()
}

// note writes an event down and returns it as the screen should have it. The lock is held.
func (b *Bridge) note(event tui.Event) tui.Event {
	switch e := event.(type) {
	case tui.UserMessage:
		event = b.message(e)
		b.wake()
		return event
	case tui.HistoryReset:
		b.log = load(e.History, b.log.turn >= 0)
		b.restream()
	case tui.SessionUpdated:
		moved := e.Info.ID != b.info.ID
		if b.name != "" {
			e.Info.Title = b.name
		}
		b.info = e.Info
		event = e
		if moved {
			b.restream()
		}
		b.changed()
	case tui.ModelChanged:
		b.info.Model, b.info.Effort = e.Model, e.Effort
		b.changed()
	case tui.UsageChanged:
		b.usage = e.Usage
		b.changed()
	case tui.TodosChanged:
		b.todos = e.Items
		b.changed()
	case tui.QueueChanged:
		b.held = e.Items
		b.changed()
	case tui.PermissionRequested:
		b.ask(permissionView(e.Request))
	case tui.QuestionAsked:
		b.ask(questionView(e.Question))
	case tui.PlanProposed:
		b.log.apply(e)
		b.ask(planView(e.Plan))
		b.wake()
	case tui.PermissionResolved:
		e.Via = b.resolve(e.ID, e.Decision, e.Via)
		event = e
	case tui.QuestionResolved:
		e.Via = b.resolve(e.ID, "", e.Via)
		event = e
	case tui.PlanResolved:
		b.resolve(e.ID, map[bool]string{true: "allow", false: "deny"}[e.Approved], "")
	case tui.TurnEnded:
		b.log.apply(e)
		if len(b.asked) > 0 {
			// Nothing of a turn that is over waits for anybody, whether or not the backend said so.
			b.asked = nil
			b.changed()
		}
		b.wake()
	default:
		if b.log.apply(event) {
			b.wake()
		}
	}
	return event
}

// message settles where a message came from, which only the bridge knows.
func (b *Bridge) message(e tui.UserMessage) tui.UserMessage {
	id := e.ID
	files, sent := b.fromApp[id]
	if !sent {
		typed := orElse(e.Display, e.Text)
		if i := slices.IndexFunc(b.commands, func(c appLine) bool { return c.line == typed }); i >= 0 {
			id, sent = b.commands[i].id, true
			b.commands = slices.Delete(b.commands, i, i+1)
		}
	}
	if sent {
		e.Origin = viaApp
	}
	noted := e
	noted.ID = id
	b.log.apply(noted)
	r := &b.log.records[len(b.log.records)-1]
	for _, f := range files {
		r.Files = append(r.Files, f.ID)
	}
	if pictures := b.pictures[e.ID]; pictures != nil {
		r.pictures = pictures
		delete(b.pictures, e.ID)
	}
	return e
}

func (b *Bridge) ask(p pending) {
	if p.at.IsZero() {
		p.at = time.Now()
	}
	p.view.At = stamp(p.at)
	b.asked = append(b.asked, p)
	b.changed()
}

// resolve closes a question and says where it was answered, in the backend's word when it has one.
func (b *Bridge) resolve(id, decision, via string) string {
	claim, claimed := b.claims[id]
	delete(b.claims, id)
	b.asked = slices.DeleteFunc(b.asked, func(p pending) bool { return p.id == id })
	done := answered{ID: id, Decision: decision, Via: via}
	if claimed {
		done = claim
	}
	const most = 20
	if b.answered = append(b.answered, done); len(b.answered) > most {
		b.answered = b.answered[len(b.answered)-most:]
	}
	b.changed()
	if claimed && claim.Via == viaApp {
		return viaApp
	}
	return via
}

// Start opens a session and, when remote control is on, shows that one in the app from now on.
func (b *Bridge) Start(ctx context.Context, request tui.StartRequest) (tui.Session, error) {
	return b.opened(func() (tui.Session, error) { return b.Backend.Start(ctx, request) })
}

// Clear opens the next session in the same folder; the app follows, as with Start.
func (b *Bridge) Clear(ctx context.Context) (tui.Session, error) {
	return b.opened(func() (tui.Session, error) { return b.Backend.Clear(ctx) })
}

func (b *Bridge) opened(open func() (tui.Session, error)) (tui.Session, error) {
	b.mu.Lock()
	b.opening++
	b.mu.Unlock()
	session, err := open()
	b.mu.Lock()
	b.opening--
	if err == nil {
		if session.Info.ID != b.info.ID {
			b.name = ""
		} else if b.name != "" {
			session.Info.Title = b.name
		}
		b.info, b.usage, b.todos, b.held = session.Info, session.Usage, session.Todos, session.Queue
		b.asked, b.answered, b.commands = nil, nil, nil
		clear(b.claims)
		b.log = load(session.History, session.Running)
		for _, event := range session.Pending {
			b.note(event)
		}
		b.restream()
		b.changed()
	}
	var early []tui.Event
	if b.opening == 0 {
		for _, event := range b.early {
			early = append(early, b.note(event))
		}
		b.early = nil
	}
	b.mu.Unlock()
	b.emit(early...)
	return session, err
}

// Send delivers what was typed here.
func (b *Bridge) Send(ctx context.Context, prompt tui.Prompt) error {
	if prompt.ClientID == "" {
		prompt.ClientID = newID()
	}
	b.mu.Lock()
	if len(prompt.Images) > 0 && b.link != nil {
		b.pictures[prompt.ClientID] = prompt.Images
	}
	b.mu.Unlock()
	err := b.Backend.Send(ctx, prompt)
	if err != nil {
		b.mu.Lock()
		delete(b.pictures, prompt.ClientID)
		b.mu.Unlock()
	}
	return err
}

// errAnswered is the second of two answers.
var errAnswered = errors.New("this was already answered")

// settle passes an answer on if it is the first. The claim stays until the backend reports the question
// closed, which is when its Via is needed.
func (b *Bridge) settle(id, decision, via string, answer func() error) error {
	b.mu.Lock()
	if claim, taken := b.claims[id]; taken {
		b.mu.Unlock()
		return fmt.Errorf("%w in the %s", errAnswered, claim.Via)
	}
	if via == viaApp && !slices.ContainsFunc(b.asked, func(p pending) bool { return p.id == id }) {
		b.mu.Unlock()
		return errAnswered
	}
	b.claims[id] = answered{ID: id, Decision: decision, Via: via}
	b.mu.Unlock()
	err := answer()
	if err != nil {
		b.mu.Lock()
		delete(b.claims, id)
		b.mu.Unlock()
	}
	return err
}

func (b *Bridge) decide(ctx context.Context, id string, decision tui.Decision, via string) error {
	word := map[tui.DecisionKind]string{tui.Allow: "allow", tui.AllowSimilar: "similar", tui.Deny: "deny"}[decision.Kind]
	return b.settle(id, word, via, func() error { return b.Backend.Decide(ctx, id, decision) })
}

// Decide answers a permission request from here.
func (b *Bridge) Decide(ctx context.Context, id string, decision tui.Decision) error {
	return b.decide(ctx, id, decision, viaTerminal)
}

func (b *Bridge) answer(ctx context.Context, id string, answers []tui.Answer, via string) error {
	return b.settle(id, "", via, func() error { return b.Backend.Answer(ctx, id, answers) })
}

// Answer answers a question from here.
func (b *Bridge) Answer(ctx context.Context, id string, answers []tui.Answer) error {
	return b.answer(ctx, id, answers, viaTerminal)
}

func (p plans) DecidePlan(ctx context.Context, id string, decision tui.PlanDecision) error {
	return p.b.decidePlan(ctx, id, decision, viaTerminal)
}

func (b *Bridge) decidePlan(ctx context.Context, id string, decision tui.PlanDecision, via string) error {
	reviewer, ok := b.Backend.(tui.PlanReviewer)
	if !ok {
		return errors.New("this session has no plans to decide about")
	}
	return b.settle(id, map[bool]string{true: "allow", false: "deny"}[decision.Approved], via, func() error { return reviewer.DecidePlan(ctx, id, decision) })
}

func (s sessions) RenameSession(ctx context.Context, id, title string) error {
	if err := s.SessionKeeper.RenameSession(ctx, id, title); err != nil {
		return err
	}
	s.b.titled(id, title)
	return nil
}

// titled takes over a new title of the open session and tells the screen.
func (b *Bridge) titled(id, title string) {
	b.mu.Lock()
	if id != "" && id != b.info.ID {
		b.mu.Unlock()
		return
	}
	b.info.Title = title
	if b.name != "" {
		b.name = title
	}
	info := b.info
	b.changed()
	b.mu.Unlock()
	b.emit(tui.SessionUpdated{Info: info})
}

// rename sets the session's title wherever this backend keeps one.
func (b *Bridge) rename(ctx context.Context, title string) error {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return errors.New("a title needs words")
	}
	b.mu.Lock()
	id := b.info.ID
	keeper, ok := b.Backend.(tui.SessionKeeper)
	if !ok {
		b.name = title
	}
	b.mu.Unlock()
	if ok {
		if err := keeper.RenameSession(ctx, id, title); err != nil {
			return err
		}
	}
	b.titled(id, title)
	return nil
}
