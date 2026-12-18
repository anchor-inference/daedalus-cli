package local

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// awaited is a prompt of a component whose turn somebody waits for.
type awaited struct {
	session string
	// run is the turn that read it, empty while it waits in the queue as item.
	run, item string
	done      chan string
}

// turn gives the agent a prompt once nothing runs, and waits for the end of the turn that reads it.
// The outcome is one of the engine's: completed, interrupted, failed or limit. A prompt the person
// takes back from the queue counts as interrupted.
func (b *Backend) turn(ctx context.Context, text, display string) (string, error) {
	id := b.newID("component")
	a := &awaited{session: b.SessionID(), done: make(chan string, 1)}
	b.mu.Lock()
	if b.awaited == nil {
		b.awaited = map[string]*awaited{}
	}
	b.awaited[id] = a
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.awaited, id)
		b.mu.Unlock()
	}()
	if err := b.Send(ctx, tui.Prompt{Text: text, Display: display, ClientID: id, Mode: tui.SendQueue}); err != nil {
		return "", err
	}
	select {
	case how := <-a.done:
		return how, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-b.done:
		return "", errors.New("the conversation was closed")
	}
}

// follow finds the turns of awaited prompts among the engine's events. It is called with the lock held.
func (b *Backend) follow(e engine.Event) {
	if len(b.awaited) == 0 {
		return
	}
	switch e.Kind {
	case "queue.changed":
		var p struct {
			Items []engine.QueuedItem `json:"items"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		for _, item := range p.Items {
			if a := b.awaited[item.ClientID]; a != nil {
				a.item = item.ID
			}
		}
	case "user.message":
		var p engine.UserMessage
		_ = json.Unmarshal(e.Payload, &p)
		if a := b.awaited[p.ClientID]; a != nil {
			a.run = b.running
		}
	case "turn.ended":
		var p engine.TurnEnded
		_ = json.Unmarshal(e.Payload, &p)
		b.settleTurns(func(a *awaited) bool { return a.run != "" && a.run == p.RunID }, p.Outcome)
	}
}

// settleTurns ends the waiting for some prompts. It is called with the lock held.
func (b *Backend) settleTurns(which func(*awaited) bool, how string) {
	for _, a := range b.awaited {
		if which(a) {
			select {
			case a.done <- how:
			default:
			}
		}
	}
}
