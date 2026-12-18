package agents

import (
	"sync"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// line is a queue of events without a bound. They come from places that must not wait, and go to a
// screen or a socket that may.
type line struct {
	out chan tui.Event

	mu    sync.Mutex
	queue []tui.Event
	wake  chan struct{}
	done  chan struct{}
	ended bool
}

func newLine() *line {
	l := &line{out: make(chan tui.Event, 64), wake: make(chan struct{}, 1), done: make(chan struct{})}
	go l.run()
	return l
}

// add reports how many wait.
func (l *line) add(events ...tui.Event) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ended {
		l.queue = append(l.queue, events...)
	}
	l.kick()
	return len(l.queue)
}

func (l *line) kick() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// end closes out after what was added before.
func (l *line) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = true
	l.kick()
}

// drop closes it at once: whoever read it has gone.
func (l *line) drop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-l.done:
	default:
		close(l.done)
	}
}

func (l *line) run() {
	defer close(l.out)
	for {
		l.mu.Lock()
		queue, ended := l.queue, l.ended
		l.queue = nil
		l.mu.Unlock()
		for _, e := range queue {
			select {
			case l.out <- e:
			case <-l.done:
				return
			}
		}
		if len(queue) > 0 {
			continue
		}
		if ended {
			return
		}
		select {
		case <-l.wake:
		case <-l.done:
			return
		}
	}
}
