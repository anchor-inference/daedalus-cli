package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/update"
)

// Part is something that lives in the service. Everything it must not lose it writes down at once:
// the service may be killed, or replaced by a newer program, without another word.
type Part interface {
	// Name is what the methods it answers begin with, before the dot.
	Name() string
	// Start begins, or goes on with what an earlier service began.
	Start(d *Daemon) error
	// Call answers one method, named without the part. Caller says who asked.
	Call(ctx context.Context, method string, params json.RawMessage) (any, error)
	// Summary says in a few words what it has, such as "2 programs", and is empty for nothing.
	Summary() string
	// Stop ends everything that runs, because the person stops the service. What was wanted before is
	// taken up again by the next one.
	Stop()
}

// Options are what a service is started with.
type Options struct {
	Place Place
	// Version and Exe are of the program it runs.
	Version, Exe string
	// Autostart keeps the entry that starts the service at login as the person wants it.
	Autostart func() error
	Parts     []Part
}

// Daemon is the running service.
type Daemon struct {
	opt     Options
	Log     *slog.Logger
	started time.Time
	program os.FileInfo

	// answering counts the requests being answered: the program is not replaced under one.
	answering sync.WaitGroup
	stop      chan struct{}
	replace   chan string

	mu      sync.Mutex
	peers   []*Peer
	leaving bool
	// failed are the parts that did not start, set before anybody can ask.
	failed   map[string]error
	stopOnce sync.Once
	news     []News
}

// News is something that happened while nobody may have looked. A terminal that is open shows it, or
// else the next one that opens.
type News struct {
	At time.Time `json:"at"`
	// Title names what it is about, Text says what happened.
	Title string `json:"title"`
	Text  string `json:"text"`
	// Bad is something that needs the person.
	Bad bool `json:"bad,omitempty"`
	// See is the command that shows more, /services where it is empty.
	See string `json:"see,omitempty"`
}

// ErrRunning is a second service for the same place.
var ErrRunning = errors.New("the background service is running already")

// maxNews is how much is kept for somebody who does not come back.
const maxNews = 50

// Run is the service, until it is stopped or ctx ends.
func Run(ctx context.Context, opt Options) error {
	if err := os.MkdirAll(opt.Place.Dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(opt.Place.File("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	// The one that is being replaced holds it for a moment more.
	for end := time.Now().Add(handover); ; time.Sleep(50 * time.Millisecond) {
		mine, err := config.TryLock(lock, true)
		if err != nil {
			return fmt.Errorf("%s: %w", lock.Name(), err)
		}
		if mine {
			break
		}
		if r, _ := opt.Place.running(); time.Now().After(end) || !r.leaving(opt.Place) {
			return ErrRunning
		}
	}
	_ = os.Remove(opt.Place.File("leaving"))
	out, err := openLog(opt.Place.LogFile())
	if err != nil {
		return err
	}
	defer out.Close()
	d := &Daemon{opt: opt, Log: slog.New(slog.NewTextHandler(out, nil)), started: time.Now(), failed: map[string]error{}, stop: make(chan struct{}), replace: make(chan string, 1)}
	d.program, _ = os.Stat(opt.Exe)
	if err := opt.Place.Load("news.json", &d.news); err != nil {
		d.Log.Warn("the news kept for the person are lost", "err", err)
	}
	listener, err := d.open()
	if err != nil {
		d.Log.Error("no socket", "err", err)
		return err
	}
	defer listener.Close()
	d.Log.Info("the service has started", "version", opt.Version, "pid", os.Getpid(), "socket", listener.Addr())
	for _, p := range opt.Parts {
		if err := p.Start(d); err != nil {
			// The others still do their work, and this one says what is wrong when it is asked. It has to
			// stay away from its file, which it would write without what it could not read.
			d.Log.Error("a part did not start", "part", p.Name(), "err", err)
			d.failed[p.Name()] = err
		}
	}
	go d.accept(listener)
	if opt.Autostart != nil {
		if err := opt.Autostart(); err != nil {
			d.Log.Warn("the service will not start at login", "err", err)
		}
	}
	// A minute is soon enough to notice an update, and costs nothing while the service is idle.
	look := time.NewTicker(time.Minute)
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			d.leave("it was asked to by a signal")
			return nil
		case <-d.stop:
			d.leave("it was stopped")
			return nil
		case exe := <-d.replace:
			if err := d.handOver(exe, lock); err != nil {
				d.Log.Error("the newer program did not take over", "program", exe, "err", err)
				continue
			}
			return nil
		case <-look.C:
			d.lookForUpdate()
		}
	}
}

// handover is how long a service waits for the one it takes over from.
const handover = 10 * time.Second

// leaving reports whether a service is on its way out, so that its successor waits for the lock.
func (r Running) leaving(p Place) bool {
	_, err := os.Stat(p.File("leaving"))
	return err == nil
}

// leave ends what runs.
func (d *Daemon) leave(why string) {
	d.mu.Lock()
	d.leaving = true
	peers := slices.Clone(d.peers)
	d.mu.Unlock()
	// A client that only lost the connection would start the service again.
	for _, p := range peers {
		_ = p.conn.Notify("stopping", nil)
	}
	for _, p := range d.opt.Parts {
		if d.failed[p.Name()] == nil {
			p.Stop()
		}
	}
	// The answer to whoever asked for the stop is still on its way.
	time.Sleep(50 * time.Millisecond)
	r, _ := d.opt.Place.running()
	d.clear(r)
	_ = os.Remove(d.opt.Place.File("running.json"))
	d.Log.Info("the service has ended", "why", why)
}

// lookForUpdate sees whether the program this service runs was replaced.
func (d *Daemon) lookForUpdate() {
	now, err := os.Stat(d.opt.Exe)
	if err != nil || d.program == nil || os.SameFile(now, d.program) && now.ModTime().Equal(d.program.ModTime()) {
		return
	}
	// Once for each new file, also when it does not start.
	d.program = now
	d.succeed(d.opt.Exe)
}

func (d *Daemon) succeed(exe string) {
	select {
	case d.replace <- exe:
	default:
	}
}

// handOver puts a newer program in the place of this one. Nothing that runs is ended: programs and
// runs are found again by the next service from what is written down.
func (d *Daemon) handOver(exe string, lock *os.File) error {
	d.mu.Lock()
	d.leaving = true
	d.mu.Unlock()
	done := make(chan struct{})
	go func() { d.answering.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(handover / 2):
	}
	d.Log.Info("a newer program takes over", "program", exe)
	err := successor(d, exe, lock)
	d.mu.Lock()
	d.leaving = false
	d.mu.Unlock()
	return err
}

// shortest is what a socket's path may have on every system: macOS gives it 104 bytes, the last for
// the end of the text.
const shortest = 103

// open opens the socket and writes down where it is.
func (d *Daemon) open() (net.Listener, error) {
	before, _ := d.opt.Place.running()
	d.clear(before)
	listener, path, err := d.opt.Place.Listen("socket")
	if err != nil {
		return nil, err
	}
	return listener, d.opt.Place.Save("running.json", Running{Pid: os.Getpid(), Version: d.opt.Version, Protocol: Protocol, Exe: d.opt.Exe, Socket: path, Started: d.started})
}

// Listen opens a socket of this name and says where it is. It is in the service's own folder, which only
// its owner can enter; where that path is too long for a socket, in a temporary folder as closed.
func (p Place) Listen(name string) (net.Listener, string, error) {
	path := p.File(name)
	if len(path) > shortest {
		dir, err := os.MkdirTemp(os.Getenv("XDG_RUNTIME_DIR"), "dae-")
		if err != nil {
			if dir, err = os.MkdirTemp("", "dae-"); err != nil {
				return nil, "", err
			}
		}
		path = filepath.Join(dir, "socket")
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, "", err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, "", err
	}
	return listener, path, nil
}

// Unlink removes a socket that Listen made and nobody listens on any more, with its folder where it has
// one of its own.
func (p Place) Unlink(path string) {
	_ = os.Remove(path)
	if filepath.Base(path) == "socket" && strings.HasPrefix(filepath.Base(filepath.Dir(path)), "dae-") {
		_ = os.Remove(filepath.Dir(path))
	}
}

// clear removes the socket a service before this one used.
func (d *Daemon) clear(r Running) {
	_ = os.Remove(d.opt.Place.File("socket"))
	if r.Socket != "" {
		d.opt.Place.Unlink(r.Socket)
	}
}

func (d *Daemon) accept(listener net.Listener) {
	for {
		c, err := listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				d.Log.Error("the socket is gone", "err", err)
				d.halt()
			}
			return
		}
		p := &Peer{d: d, net: c}
		ready := make(chan struct{})
		p.ready = ready
		p.conn = engine.NewConn(c, hasty{c}, p)
		close(ready)
		go func() {
			<-p.conn.Done()
			_ = c.Close()
			d.mu.Lock()
			d.peers = slices.DeleteFunc(d.peers, func(q *Peer) bool { return q == p })
			d.mu.Unlock()
		}()
	}
}

// hasty is a connection to a dae that has to read. One whose terminal is suspended does not, and
// everything the service does would wait for it once the socket is full. It is cut off instead, and
// connects again when it wakes.
type hasty struct{ net.Conn }

func (c hasty) Write(b []byte) (int, error) {
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	n, err := c.Conn.Write(b)
	if err != nil {
		_ = c.Close()
	}
	return n, err
}

func (d *Daemon) halt() { d.stopOnce.Do(func() { close(d.stop) }) }

// Status is the answer to "status".
type Status struct {
	Running
	// Parts says what each part has, where it has something.
	Parts []string `json:"parts"`
	// Terminals is how many conversations are open in terminals that know the service.
	Terminals int `json:"terminals"`
}

// Peer is one dae that is connected.
type Peer struct {
	d     *Daemon
	net   net.Conn
	conn  *engine.Conn
	ready chan struct{}
	// hosted is a conversation without a terminal.
	hosted bool
}

type callerKey struct{}

// Caller is who asked what a Part answers.
func Caller(ctx context.Context) *Peer {
	p, _ := ctx.Value(callerKey{}).(*Peer)
	return p
}

// Say sends the peer something it did not ask for.
func (p *Peer) Say(method string, params any) error { return p.conn.Notify(method, params) }

// Gone is closed when the peer has gone.
func (p *Peer) Gone() <-chan struct{} { return p.conn.Done() }

// Hello is how a client introduces itself.
type Hello struct {
	Protocol int    `json:"protocol"`
	Version  string `json:"version"`
	Exe      string `json:"exe"`
	// Terminal is one with a conversation open and a person before it, who is given news, and the
	// prompts of schedules.
	Terminal bool `json:"terminal,omitempty"`
	// Hosted is one with a conversation open that runs in the background: it is given the prompts of
	// schedules and no news, since nobody reads them there.
	Hosted bool `json:"hosted,omitempty"`
}

// Welcome is the answer. Replacing says that this service makes room for a newer one: the client
// connects again.
type Welcome struct {
	Running
	Replacing bool `json:"replacing,omitempty"`
}

func (p *Peer) Notify(string, json.RawMessage) {}

func (p *Peer) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	<-p.ready
	d := p.d
	if method == "hello" {
		return d.hello(p, params)
	}
	d.mu.Lock()
	leaving := d.leaving
	if !leaving {
		d.answering.Add(1)
	}
	d.mu.Unlock()
	if leaving {
		return nil, errors.New("the background service is ending; try again")
	}
	defer d.answering.Done()
	switch method {
	case "status":
		return d.status(), nil
	case "stop":
		d.halt()
		return nil, nil
	case "restart":
		d.succeed(d.opt.Exe)
		return nil, nil
	}
	name, rest, _ := strings.Cut(method, ".")
	for _, part := range d.opt.Parts {
		if part.Name() == name {
			if err := d.failed[name]; err != nil {
				return nil, fmt.Errorf("the background service could not start its %s: %w. Repair that or move it away, then: dae service restart", name, err)
			}
			return part.Call(context.WithValue(ctx, callerKey{}, p), rest, params)
		}
	}
	return nil, &engine.Error{Code: -32601, Message: "the background service has no method " + method, Data: engine.ErrorData{Reason: engine.ReasonInvalid}}
}

func (d *Daemon) hello(p *Peer, params json.RawMessage) (any, error) {
	var h Hello
	if err := json.Unmarshal(params, &h); err != nil {
		return nil, err
	}
	w := Welcome{Running: Running{Pid: os.Getpid(), Version: d.opt.Version, Protocol: Protocol, Exe: d.opt.Exe, Started: d.started}}
	if update.Newer(h.Version, d.opt.Version) && h.Exe != "" {
		w.Replacing = true
		d.succeed(h.Exe)
		return w, nil
	}
	if h.Protocol != Protocol {
		return nil, fmt.Errorf("the background service is dae %s and this is dae %s: close this dae and start it again", d.opt.Version, h.Version)
	}
	if !h.Terminal && !h.Hosted {
		return w, nil
	}
	d.mu.Lock()
	p.hosted = h.Hosted
	d.peers = append(d.peers, p)
	if p.hosted {
		d.mu.Unlock()
		return w, nil
	}
	news := d.news
	d.news = nil
	if len(news) > 0 {
		d.keepNews()
	}
	d.mu.Unlock()
	if len(news) > 0 {
		// After the answer to this, which the client reads first either way.
		go func() { _ = p.conn.Notify("news", news) }()
	}
	return w, nil
}

func (d *Daemon) status() Status {
	s := Status{Running: Running{Pid: os.Getpid(), Version: d.opt.Version, Protocol: Protocol, Exe: d.opt.Exe, Started: d.started}, Parts: []string{}}
	for _, p := range d.opt.Parts {
		if err := d.failed[p.Name()]; err != nil {
			s.Parts = append(s.Parts, p.Name()+" did not start: "+err.Error())
		} else if text := p.Summary(); text != "" {
			s.Parts = append(s.Parts, text)
		}
	}
	d.mu.Lock()
	for _, p := range d.peers {
		if !p.hosted {
			s.Terminals++
		}
	}
	d.mu.Unlock()
	return s
}

func (d *Daemon) keepNews() {
	if err := d.opt.Place.Save("news.json", d.news); err != nil {
		d.Log.Error("the news cannot be kept", "err", err)
	}
}

// Place is where the service keeps its files; each part has its own there.
func (d *Daemon) Place() Place { return d.opt.Place }

// Exe is the program the service runs, which is also the newest one after an update.
func (d *Daemon) Exe() string { return d.opt.Exe }

// Offer asks the open terminals one after another to take something, and reports whether one did.
func (d *Daemon) Offer(method string, params any) bool {
	d.mu.Lock()
	peers := slices.Clone(d.peers)
	d.mu.Unlock()
	for _, p := range peers {
		var answer struct {
			Taken bool `json:"taken"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := p.conn.Call(ctx, method, params, &answer)
		cancel()
		if err == nil && answer.Taken {
			return true
		}
	}
	return false
}

// Tell gives the person a piece of news: in every open terminal, or in the next one that opens.
func (d *Daemon) Tell(n News) {
	if n.At.IsZero() {
		n.At = time.Now()
	}
	if d.TellNow(n) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.news = append(d.news, n)
	if len(d.news) > maxNews {
		d.news = d.news[len(d.news)-maxNews:]
	}
	d.keepNews()
}

// TellNow gives it to the terminals that are open, and reports whether there was one. It is for what is
// old news to whoever comes later.
func (d *Daemon) TellNow(n News) bool {
	d.Log.Info("news", "about", n.Title, "text", n.Text)
	d.mu.Lock()
	peers := slices.Clone(d.peers)
	d.mu.Unlock()
	told := false
	for _, p := range peers {
		if !p.hosted && p.conn.Notify("news", []News{n}) == nil {
			told = true
		}
	}
	return told
}
