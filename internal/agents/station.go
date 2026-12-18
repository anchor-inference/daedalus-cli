package agents

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/service"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// Station is a process with a conversation open: it lets other terminals in and tells the service how
// the conversation stands.
type Station struct {
	opt      StationOptions
	listener net.Listener
	address  string
	kick     chan struct{}
	// Dismissed is closed when the service does not know this agent any more: it was deleted.
	Dismissed chan struct{}
	dismiss   sync.Once
}

// StationOptions say whose conversation it is.
type StationOptions struct {
	Place service.Place
	Hub   *Hub
	// ID is the agent's, or empty for a new one.
	ID   string
	Kind tui.AgentKind
	// Title is for a conversation that is called by what started it, such as a schedule.
	Title          string
	Branch, Origin string
}

// NewID names a row.
func NewID() string {
	var raw [4]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// Open begins to listen.
func Open(opt StationOptions) (*Station, error) {
	if opt.ID == "" {
		opt.ID = NewID()
	}
	if err := os.MkdirAll(opt.Place.File(ID), 0o700); err != nil {
		return nil, err
	}
	// One that ended without a word has left its socket behind.
	_ = os.Remove(opt.Place.File(filepath.Join(ID, opt.ID)))
	listener, address, err := opt.Place.Listen(filepath.Join(ID, opt.ID))
	if err != nil {
		return nil, err
	}
	s := &Station{opt: opt, listener: listener, address: address, kick: make(chan struct{}, 1), Dismissed: make(chan struct{})}
	opt.Hub.mu.Lock()
	opt.Hub.changed = s.look
	opt.Hub.mu.Unlock()
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go opt.Hub.Serve(c)
		}
	}()
	return s, nil
}

// Close lets nobody in any more.
func (s *Station) Close() {
	_ = s.listener.Close()
	s.opt.Place.Unlink(s.address)
}

func (s *Station) look() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Row is how the conversation stands.
func (s *Station) Row() Row {
	r := s.opt.Hub.Row()
	r.ID, r.Kind, r.Address, r.Branch, r.Origin = s.opt.ID, s.opt.Kind, s.address, s.opt.Branch, s.opt.Origin
	if s.opt.Title != "" {
		r.Title = s.opt.Title
	}
	return r
}

// rhythm is the shortest time between two reports, and between two lists for a screen.
const rhythm = 100 * time.Millisecond

// Report tells a service how the conversation stands, now and after each change, until gone ends. It is
// service.Terminal's Joined.
func (s *Station) Report(gone context.Context, ask service.Asker) {
	var told string
	for {
		raw, _ := json.Marshal(s.Row())
		if string(raw) != told {
			var answer struct {
				Unknown bool `json:"unknown"`
			}
			err := ask(gone, ID+".report", json.RawMessage(raw), &answer)
			switch {
			case err == nil && answer.Unknown:
				s.dismiss.Do(func() { close(s.Dismissed) })
				return
			case err == nil:
				told = string(raw)
			case gone.Err() != nil:
				return
			default:
				// It is being replaced, and the next one asks anew.
				s.look()
			}
		}
		select {
		case <-time.After(rhythm):
		case <-gone.Done():
			return
		}
		select {
		case <-s.kick:
		case <-gone.Done():
			return
		}
	}
}

// Task is what an agent is started for.
type Task struct {
	Prompt string `json:"prompt,omitempty"`
	// GoOn takes up what was interrupted: the goal, or the turn, with the prompt if there is one.
	GoOn bool `json:"go_on,omitempty"`
	// Goal is whether the prompt is a goal to work toward.
	Goal bool `json:"goal,omitempty"`
}

// Errand is what the process of an agent is given on its input.
type Errand struct {
	Task Task `json:"task"`
	// Grants are those of a conversation that goes on, nil for a new one: its flags say them.
	Grants *tui.AgentGrants `json:"grants,omitempty"`
}

// Begin gives a conversation its task. s is how it was opened.
func (t Task) Begin(ctx context.Context, b tui.Backend, s tui.Session) error {
	keeper, _ := b.(tui.GoalKeeper)
	switch {
	case t.Prompt != "" && t.Goal && keeper != nil:
		return keeper.SetGoal(ctx, tui.Prompt{Text: t.Prompt})
	case t.Prompt != "" && t.GoOn:
		return b.Send(ctx, tui.Prompt{Text: goOnPrompt + "\n\n" + t.Prompt, Display: t.Prompt})
	case t.Prompt != "":
		return b.Send(ctx, tui.Prompt{Text: t.Prompt})
	case !t.GoOn:
		return nil
	case s.Goal != nil && keeper != nil && (s.Goal.State == tui.GoalPaused || s.Goal.State == tui.GoalRunning || s.Goal.State == tui.GoalAsking):
		return keeper.ResumeGoal(ctx)
	}
	return b.Send(ctx, tui.Prompt{Text: goOnPrompt, Display: "Go on"})
}

// Empty is being started only to be looked at.
func (t Task) Empty() bool { return t.Prompt == "" && !t.GoOn }

// goOnPrompt is what an agent is told that was cut off in the middle of a turn.
const goOnPrompt = "[Your last turn was cut off before it was over. Look at what is done and what is not, then go on with what you were asked. A command that ran then may have been stopped in the middle.]"

var errNotThere = errors.New("there is no such agent any more")
