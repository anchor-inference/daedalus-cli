package voice

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
)

// source is a microphone that is open.
type source interface {
	// Samples waits for what was heard since the last call, at most a moment. io.EOF comes after Stop,
	// when everything heard until then was handed over.
	Samples() ([]int16, error)
	// Stop ends the recording, from any goroutine.
	Stop()
	// Close comes after Stop. It lets go of everything, and deletes what was written down.
	Close()
}

// Stage is how far a dictation is.
type Stage int

const (
	// Opening is the moment until the microphone gives something, Hearing while the person speaks.
	Opening Stage = iota
	Hearing
	// Finishing is after the person has stopped, while the last words are recognised.
	Finishing
	Done
)

// Heard is a dictation as it is now.
type Heard struct {
	Stage Stage
	// Levels are the last moments of loudness, from 0 to 1, the newest at the end.
	Levels []float64
	// Text is what was understood so far. Until the stage is Done its end may still change.
	Text string
	// Silent says that nothing but silence has come from the microphone so far.
	Silent bool
	// Took is how long the last words took after the person had stopped.
	Took time.Duration
	Err  error
}

// Dictation is one under way, as the screen sees it.
type Dictation interface {
	// Now is how it stands.
	Now() Heard
	// Finish stops the microphone; the stage Done follows with the words.
	Finish()
	// Cancel throws all of it away and comes back when nothing of it runs any more.
	Cancel()
}

// listening is the Dictation there is.
type listening struct {
	cancel context.CancelFunc
	finish chan struct{}
	once   sync.Once
	ended  chan struct{}

	mu  sync.Mutex
	now Heard
}

const (
	// pause is how long somebody is quiet before what they said is recognised; breath is after how much
	// speech without a pause that is done anyway.
	pause  = 250 * time.Millisecond
	breath = 3 * time.Second
	// longest is what the models hear in one piece. They were trained on phrases, and with a minute at
	// once they lose whole sentences.
	longest = 20 * time.Second
	// shown is how many moments of loudness are kept, moment how long one is.
	shown  = 32
	moment = 60 * time.Millisecond
	// first is how long a microphone may take for its first sound. The question of the system whether
	// the terminal may listen is answered within it, or asked again.
	first = 20 * time.Second
)

func frames(d time.Duration) int { return int(d / (time.Second / 50)) }

// ErrSilence is a recording without any sound in it.
var ErrSilence = errors.New("the microphone gave nothing but silence. " + silenceHelp)

func (l *listening) Now() Heard {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.now
	h.Levels = append([]float64(nil), h.Levels...)
	return h
}

func (l *listening) Finish() { l.once.Do(func() { close(l.finish) }) }

func (l *listening) Cancel() {
	l.cancel()
	<-l.ended
}

func (l *listening) change(f func(h *Heard)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f(&l.now)
}

// listen begins a dictation. The speech engine is at work only for the moments it recognises
// something, and no model stays in memory between them.
func listen(ctx context.Context, open func(ctx context.Context) (source, error), recognise func(ctx context.Context, samples []int16) (string, error)) *listening {
	ctx, cancel := context.WithCancel(ctx)
	l := &listening{cancel: cancel, finish: make(chan struct{}), ended: make(chan struct{})}
	l.now.Silent = true
	go func() {
		defer close(l.ended)
		defer cancel()
		d := dictation{l: l, recognise: recognise, results: make(chan result, 1)}
		text, err := d.run(ctx, open)
		l.change(func(h *Heard) {
			h.Stage, h.Text, h.Err = Done, text, err
			if !d.stopped.IsZero() {
				h.Took = time.Since(d.stopped)
			}
		})
	}()
	return l
}

// dictation is the work behind a listening. While the person speaks, everything since the last cut is
// recognised again at each pause: the words appear early, and become better with what follows them. When
// the person stops after a pause, as most do, they are there already.
type dictation struct {
	l         *listening
	recognise func(ctx context.Context, samples []int16) (string, error)
	window    window
	// settled are the words before the window, partial those of its first covered frames.
	settled []string
	partial string
	covered int
	// working is the piece that is being recognised now.
	working *piece
	results chan result
	failed  error
	stopped time.Time
}

// piece is a stretch from the beginning of the window. A final one is cut off when it is done.
type piece struct {
	frames int
	final  bool
	cancel context.CancelFunc
}

type result struct {
	piece *piece
	text  string
	err   error
}

func (d *dictation) run(ctx context.Context, open func(ctx context.Context) (source, error)) (string, error) {
	// A microphone ends with Stop, and not with the context, so that it gives what it still has.
	mic, err := open(ctx)
	if err != nil {
		return "", err
	}
	heard, broke := make(chan []int16), make(chan error, 1)
	go func() {
		defer close(heard)
		for {
			samples, err := mic.Samples()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					broke <- err
				}
				return
			}
			select {
			case heard <- samples:
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() {
		mic.Stop()
		for range heard { // nobody may be in it when it is closed
		}
		mic.Close()
		if d.working != nil {
			<-d.results
		}
	}()
	finish, late := d.l.finish, time.After(first)
	for open := true; open; {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-finish:
			finish, late = nil, nil
			d.stopped = time.Now()
			d.l.change(func(h *Heard) { h.Stage = Finishing })
			mic.Stop()
		case <-late:
			return "", errors.New("the microphone gives no sound. " + silenceHelp)
		case samples, ok := <-heard:
			if open = ok; ok {
				late = nil
				d.take(samples)
			}
		case r := <-d.results:
			if d.done(r); d.failed != nil {
				return d.text(), d.failed // nobody should go on speaking to an engine that does not hear
			}
		}
		if finish != nil {
			d.next(ctx)
		}
	}
	select {
	case err = <-broke: // what was said until then is still worth something
	default:
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if d.window.peak == 0 && len(d.settled) == 0 {
		if err == nil && len(d.window.levels) >= frames(time.Second) { // the first moments may well be empty
			err = ErrSilence
		}
		return "", err
	}
	text, failed := d.rest(ctx)
	return text, errors.Join(err, failed)
}

// take puts new samples behind the others and shows how loud they were.
func (d *dictation) take(samples []int16) {
	before := len(d.window.levels)
	d.window.add(samples)
	d.l.change(func(h *Heard) {
		if h.Stage == Opening {
			h.Stage = Hearing
		}
		h.Silent = d.window.peak == 0
		step := frames(moment)
		for i := before; i < len(d.window.levels); i++ {
			if i%step == 0 {
				h.Levels = append(h.Levels, 0)
			}
			if n := len(h.Levels); n > 0 {
				h.Levels[n-1] = max(h.Levels[n-1], meter(d.window.levels[i]))
			}
		}
		h.Levels = h.Levels[max(len(h.Levels)-shown, 0):]
	})
}

// next begins to recognise when there is something new and the engine is free.
func (d *dictation) next(ctx context.Context) {
	if d.working != nil {
		return
	}
	now, voice := len(d.window.levels), d.window.lastVoice()
	switch {
	case now >= frames(longest):
		d.start(ctx, d.window.quietest(), true)
	case voice > d.covered && (now-voice >= frames(pause) || now-d.covered >= frames(breath)):
		d.start(ctx, now, false)
	}
}

func (d *dictation) start(ctx context.Context, upTo int, final bool) {
	speech := d.window.speech(upTo)
	if speech == nil {
		if final {
			d.window.drop(upTo)
			d.partial, d.covered = "", 0
		}
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	p := &piece{frames: upTo, final: final, cancel: cancel}
	d.working = p
	speech = append([]int16(nil), speech...)
	go func() {
		text, err := d.recognise(ctx, speech)
		cancel()
		d.results <- result{p, text, err}
	}()
}

func (d *dictation) done(r result) {
	d.working = nil
	if r.err != nil {
		if !errors.Is(r.err, context.Canceled) {
			d.failed = r.err
		}
		return
	}
	if !r.piece.final {
		d.partial, d.covered = r.text, r.piece.frames
	} else {
		if r.text != "" {
			d.settled = append(d.settled, r.text)
		}
		d.window.drop(r.piece.frames)
		d.partial, d.covered = "", 0
		if d.window.lastVoice() > 0 {
			return // the words that follow are shown with those that were behind the cut
		}
	}
	d.l.change(func(h *Heard) { h.Text = d.text() })
}

func (d *dictation) text() string {
	if d.partial == "" {
		return strings.Join(d.settled, " ")
	}
	return strings.Join(append(d.settled[:len(d.settled):len(d.settled)], d.partial), " ")
}

// rest recognises what has no words yet, after the person has stopped.
func (d *dictation) rest(ctx context.Context) (string, error) {
	for {
		now, voice := len(d.window.levels), d.window.lastVoice()
		if p := d.working; p != nil {
			if !p.final && p.frames < voice {
				p.cancel() // it has less than all, and all of it is asked for now
			}
			d.done(<-d.results)
			continue
		}
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case d.failed != nil:
			return d.text(), d.failed
		case voice <= d.covered:
			return d.text(), nil
		case now >= frames(longest):
			d.start(ctx, d.window.quietest(), true)
		default:
			d.start(ctx, now, false)
		}
	}
}
