package local

import (
	"sync"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// pump carries events to the screen. The engine's reader must never wait for a screen that is busy
// drawing, and no event may be dropped, so they queue here without a bound; pieces of the same text
// that pile up are joined, which keeps the queue short when it would grow.
type pump struct {
	mu     sync.Mutex
	queue  []tui.Event
	wake   chan struct{}
	out    chan tui.Event
	done   chan struct{}
	closed bool
	// held keeps everything back while a session is being opened, so that the screen has its history
	// before the events that follow it.
	held bool
}

func (p *pump) hold(held bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held = held
	p.poke()
}

func (p *pump) poke() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func newPump() *pump {
	p := &pump{wake: make(chan struct{}, 1), out: make(chan tui.Event, 64), done: make(chan struct{})}
	go p.run()
	return p
}

func (p *pump) add(e tui.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if n := len(p.queue); n == 0 || !joined(&p.queue[n-1], e) {
		p.queue = append(p.queue, e)
	}
	p.poke()
}

func joined(last *tui.Event, e tui.Event) bool {
	switch e := e.(type) {
	case tui.TextDelta:
		if l, ok := (*last).(tui.TextDelta); ok && l.MessageID == e.MessageID {
			l.Text += e.Text
			*last = l
			return true
		}
	case tui.ThinkingDelta:
		if l, ok := (*last).(tui.ThinkingDelta); ok && l.MessageID == e.MessageID {
			l.Text += e.Text
			*last = l
			return true
		}
	case tui.ToolProgress:
		if l, ok := (*last).(tui.ToolProgress); ok && l.ID == e.ID {
			const most = 64 << 10
			l.Text += e.Text
			if len(l.Text) > most {
				l.Text = l.Text[len(l.Text)-most/2:] // the screen shows the last lines
			}
			*last = l
			return true
		}
	}
	return false
}

func (p *pump) run() {
	defer close(p.out)
	for {
		p.mu.Lock()
		var queue []tui.Event
		if !p.held {
			queue, p.queue = p.queue, nil
		}
		closed := p.closed
		p.mu.Unlock()
		for _, e := range queue {
			select {
			case p.out <- e:
			case <-p.done:
				return
			}
		}
		if len(queue) > 0 {
			continue
		}
		if closed {
			return
		}
		select {
		case <-p.wake:
		case <-p.done:
			return
		}
	}
}

// close ends the stream. What is still queued is given up: whoever closes has stopped reading.
func (p *pump) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		close(p.done)
	}
}
