// Package foreign finds the conversations other agents keep on this machine (Claude Code, Codex, Grok,
// pi) and reads one as messages of ours.
//
// It only reads. The formats are read by the copy of the daemon's readers in internal/ptyd, which also
// masks what looks like a key; here their turns become what a model of any provider can be sent: no
// thinking, no calls of tools that do not exist here, no pictures that cannot be opened.
package foreign

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/ptyd/sidechan/sessions"
)

// Conversation is one as a list shows it.
type Conversation struct {
	// Agent is the program's id, AgentName what people call it.
	Agent     string
	AgentName string
	ID        string
	Title     string
	Cwd       string
	Branch    string
	Updated   time.Time
	Bytes     int64
}

// Reading is a conversation read through.
type Reading struct {
	Conversation
	Created  time.Time
	Model    string
	Mark     string
	Messages []engine.ImportMessage
	Left     Left
}

// Left is what did not come along as it was.
type Left struct {
	// Thinking is another model's: no provider takes it from anybody but the one who wrote it.
	Thinking bool
	Pictures int
	// Told are the calls of tools there are none of here. They stand in the text.
	Told   int
	Masked int
}

// Library is the conversations of one home folder.
type Library struct {
	service *sessions.Service
	names   map[string]string
}

// New reads those under home.
func New(home string) *Library {
	parsers := sessions.Parsers()
	l := &Library{service: sessions.NewService(sessions.NewEnv(home, nil), parsers), names: map[string]string{}}
	for _, p := range parsers {
		l.names[p.ID()] = p.Name()
	}
	return l
}

// Agents are the programs that can be read: their ids and names.
func (l *Library) Agents() map[string]string { return l.names }

// List is every conversation of every program, the newest first.
func (l *Library) List(ctx context.Context) ([]Conversation, error) {
	var mu sync.Mutex
	var all []Conversation
	var failed error
	var wg sync.WaitGroup
	for id := range l.names {
		wg.Go(func() {
			headers, err := l.service.All(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = err
			}
			for _, h := range headers {
				all = append(all, l.conversation(h))
			}
		})
	}
	wg.Wait()
	slices.SortStableFunc(all, func(a, b Conversation) int { return b.Updated.Compare(a.Updated) })
	return all, failed
}

func (l *Library) conversation(h sessions.Header) Conversation {
	return Conversation{Agent: h.Harness, AgentName: l.names[h.Harness], ID: h.ID, Title: h.Title, Cwd: filepath.FromSlash(h.Cwd), Branch: h.Branch,
		Updated: h.UpdatedAt.Time, Bytes: h.Bytes}
}

// Read reads a conversation whole.
func (l *Library) Read(ctx context.Context, agent, id string) (Reading, error) {
	c := &converter{name: l.names[agent], open: map[string]*call{}}
	whole, err := l.service.ReadWhole(ctx, agent, id, c.take)
	if err != nil {
		return Reading{}, err
	}
	r := Reading{Conversation: l.conversation(whole.Header), Created: whole.Header.StartedAt.Time, Model: c.model, Mark: whole.Mark}
	if r.Model == "" {
		r.Model = whole.Header.Model
	}
	c.cwd = r.Cwd
	r.Messages, r.Left = c.messages()
	r.Left.Masked = whole.Masked
	return r, nil
}

// Note says where the conversation came from and what is not as it was, for the person who reads it.
func (r Reading) Note() string {
	text := "Brought over from " + r.AgentName
	if !r.Updated.IsZero() {
		text += ", last used on " + r.Updated.Local().Format("2 January 2006")
	}
	text += "."
	var without []string
	if r.Left.Thinking {
		without = append(without, "its thinking")
	}
	if n := r.Left.Pictures; n > 0 {
		without = append(without, counted(n, "picture"))
	}
	if len(without) > 0 {
		text += " Without " + strings.Join(without, " and ") + "."
	}
	if n := r.Left.Told; n > 0 {
		text += " " + sentence(n, "call of a tool that does not exist here became text.", "calls of tools that do not exist here became text.")
	}
	if n := r.Left.Masked; n > 0 {
		text += " " + sentence(n, "text that looked like a secret was masked.", "texts that looked like secrets were masked.")
	}
	return text
}

func counted(n int, what string) string {
	if n == 1 {
		return "a " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func sentence(n int, one, many string) string {
	if n == 1 {
		return "One " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
