package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/detached"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// Client is how the rest of dae speaks to the service: each question on a connection of its own, and
// the service is started when it is not there. Its zero value is of no use; NewClient makes one.
type Client struct {
	Place   Place
	config  feature.Config
	version string
	// Exe is the program the service is started from.
	Exe string
}

// ErrOff is a service the person switched off.
var ErrOff = errors.New("the background service is switched off; `dae service enable` switches it on")

// ErrNotRunning is a service that is not there.
var ErrNotRunning = errors.New("the background service is not running")

// NewClient makes a client for the service of one data folder.
func NewClient(configDir, dataDir, version string) *Client {
	exe, _ := os.Executable()
	return &Client{Place: At(dataDir), config: feature.Config{Dir: configDir}, version: version, Exe: exe}
}

// On reports whether the person wants the service.
func (c *Client) On() bool { return c.config.On(ID, true) }

// Call asks the service something and starts it first when it is not there.
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	conn, _, err := c.connect(ctx, true, Hello{}, silent{})
	if err != nil {
		return err
	}
	defer conn.close()
	return conn.call(ctx, method, params, result)
}

// Ask asks a service that runs, and starts none.
func (c *Client) Ask(ctx context.Context, method string, params, result any) error {
	conn, _, err := c.connect(ctx, false, Hello{}, silent{})
	if err != nil {
		return err
	}
	defer conn.close()
	return conn.call(ctx, method, params, result)
}

// Start starts the service when it is not there, and gives what is running then.
func (c *Client) Start(ctx context.Context) (Running, error) {
	conn, w, err := c.connect(ctx, true, Hello{}, silent{})
	if err != nil {
		return Running{}, err
	}
	conn.close()
	return w.Running, nil
}

// Stop stops it and waits until it has gone.
func (c *Client) Stop(ctx context.Context) error {
	conn, _, err := c.connect(ctx, false, Hello{}, silent{})
	if err != nil {
		return err
	}
	defer conn.close()
	if err := conn.call(ctx, "stop", nil, nil); err != nil {
		return err
	}
	select {
	case <-conn.rpc.Done():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type connection struct {
	net net.Conn
	rpc *engine.Conn
}

func (c *connection) close() { _ = c.net.Close() }

func (c *connection) call(ctx context.Context, method string, params, result any) error {
	err := c.rpc.Call(ctx, method, params, result)
	if errors.Is(err, engine.ErrClosed) {
		return errors.New("the background service ended before it answered; `dae service logs` may say why")
	}
	return err
}

type silent struct{}

func (silent) Notify(string, json.RawMessage) {}
func (silent) Request(context.Context, string, json.RawMessage) (any, error) {
	return nil, errors.New("nobody is here")
}

// patience is how long a service may take to start, or to make room for a newer one.
const patience = 10 * time.Second

// connect is a greeted connection. With start the service is started when there is none.
func (c *Client) connect(ctx context.Context, start bool, as Hello, handler engine.Handler) (*connection, Welcome, error) {
	if start && !c.On() {
		return nil, Welcome{}, ErrOff
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	var child detached.Process
	for {
		conn, w, err := c.dial(ctx, as, handler)
		switch {
		case err == nil && !w.Replacing:
			return conn, w, nil
		case err == nil:
			conn.close()
		case !errors.Is(err, ErrNotRunning) && !errors.Is(err, engine.ErrClosed):
			return nil, w, err
		case !start && errors.Is(err, ErrNotRunning) && !c.leaving():
			return nil, w, err
		case start && errors.Is(err, ErrNotRunning) && child.Pid == 0 && !c.leaving():
			if child, err = c.spawn(); err != nil {
				return nil, w, fmt.Errorf("the background service does not start: %w", err)
			}
			// Nobody else collects it once it has ended.
			go func(p detached.Process) { _, _ = p.Wait(context.Background()) }(child)
		case child.Pid != 0 && !child.Alive():
			// It ended at once: another one was faster and answers in a moment, or something is wrong.
			time.Sleep(200 * time.Millisecond)
			if conn, w, err := c.dial(ctx, as, handler); err == nil && !w.Replacing {
				return conn, w, nil
			}
			return nil, w, fmt.Errorf("the background service does not start%s", c.lastWords())
		}
		select {
		case <-ctx.Done():
			return nil, w, fmt.Errorf("the background service does not answer%s", c.lastWords())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (c *Client) leaving() bool { return Running{}.leaving(c.Place) }

func (c *Client) dial(ctx context.Context, as Hello, handler engine.Handler) (*connection, Welcome, error) {
	var w Welcome
	r, err := c.Place.running()
	if err != nil || r.Socket == "" {
		return nil, w, ErrNotRunning
	}
	n, err := (&net.Dialer{}).DialContext(ctx, "unix", r.Socket)
	if err != nil {
		return nil, w, ErrNotRunning
	}
	conn := &connection{net: n, rpc: engine.NewConn(n, n, handler)}
	as.Protocol, as.Version, as.Exe = Protocol, c.version, c.Exe
	if err := conn.rpc.Call(ctx, "hello", as, &w); err != nil {
		conn.close()
		return nil, w, err
	}
	return conn, w, nil
}

func (c *Client) spawn() (detached.Process, error) {
	if c.Exe == "" {
		return detached.Process{}, errors.New("the path of this program is not known")
	}
	if err := os.MkdirAll(c.Place.Dir, 0o700); err != nil {
		return detached.Process{}, err
	}
	return detached.Start(detached.Spec{Argv: []string{c.Exe, "service", "run"}, Dir: c.Place.Dir, Env: os.Environ()})
}

// lastWords is the end of the log, for an error that says more than that nothing came.
func (c *Client) lastWords() string {
	raw, err := os.ReadFile(c.Place.LogFile())
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if err != nil || lines[len(lines)-1] == "" {
		return ""
	}
	return ". Its log ends with: " + lines[len(lines)-1]
}

// Terminal is what an open conversation does for the service.
type Terminal struct {
	// News shows what happened while nobody looked.
	News func([]News)
	// Take is offered something, such as the prompt of a schedule, and says whether it took it.
	Take func(method string, params json.RawMessage) bool
	// Hosted is a conversation that runs in the background: it gets no news.
	Hosted bool
	// Joined is called on its own each time the conversation is known to a service, with the way to ask
	// that one something; gone ends with the connection.
	Joined func(gone context.Context, ask Asker)
}

// Asker asks the service something over a connection that stays.
type Asker func(ctx context.Context, method string, params, result any) error

type terminalHandler struct {
	t        Terminal
	mu       sync.Mutex
	stopping bool
}

func (h *terminalHandler) Notify(method string, params json.RawMessage) {
	switch method {
	case "news":
		var news []News
		if json.Unmarshal(params, &news) == nil {
			h.t.News(news)
		}
	case "stopping":
		h.mu.Lock()
		h.stopping = true
		h.mu.Unlock()
	}
}

func (h *terminalHandler) Request(_ context.Context, method string, params json.RawMessage) (any, error) {
	return map[string]bool{"taken": h.t.Take(method, params)}, nil
}

// watching is how often a terminal looks whether a service it does not start itself is there.
const watching = 2 * time.Second

// Attach keeps an open conversation known to the service until ctx ends. It starts the service, and
// comes back to it when that was killed or replaced. One that the person stopped or switched off, or
// that does not start, it leaves alone until somebody else has started it. It returns at once and never
// fails loudly: the conversation works without the service.
func (c *Client) Attach(ctx context.Context, t Terminal, failed func(error)) {
	go func() {
		start := true
		for wait := time.Second; ; wait = min(2*wait, time.Minute) {
			h := &terminalHandler{t: t}
			as := Hello{Terminal: !t.Hosted, Hosted: t.Hosted}
			conn, _, err := c.connect(ctx, start, as, h)
			for err != nil {
				if start && ctx.Err() == nil && !errors.Is(err, ErrOff) {
					failed(err)
				}
				start = false
				select {
				case <-time.After(watching):
				case <-ctx.Done():
					return
				}
				conn, _, err = c.connect(ctx, start, as, h)
			}
			began := time.Now()
			here, gone := context.WithCancel(ctx)
			if t.Joined != nil {
				go t.Joined(here, conn.call)
			}
			select {
			case <-conn.rpc.Done():
			case <-ctx.Done():
			}
			gone()
			conn.close()
			h.mu.Lock()
			stopping := h.stopping
			h.mu.Unlock()
			if ctx.Err() != nil {
				return
			}
			start = !stopping
			if time.Since(began) > time.Minute {
				wait = time.Second
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return
			}
		}
	}()
}

// Listen asks a running service for something that goes on, and gives heard whatever comes of it, until
// ctx or the service ends. heard must not block.
func (c *Client) Listen(ctx context.Context, method string, params any, heard func(method string, params json.RawMessage)) error {
	conn, _, err := c.connect(ctx, false, Hello{}, listener(heard))
	if err != nil {
		return err
	}
	defer conn.close()
	if err := conn.call(ctx, method, params, nil); err != nil {
		return err
	}
	select {
	case <-conn.rpc.Done():
		return ErrNotRunning
	case <-ctx.Done():
		return ctx.Err()
	}
}

type listener func(method string, params json.RawMessage)

func (l listener) Notify(method string, params json.RawMessage) { l(method, params) }
func (listener) Request(context.Context, string, json.RawMessage) (any, error) {
	return nil, errors.New("nobody is here")
}

// LastLog is the end of what the service says of itself.
func (c *Client) LastLog(lines int) []string {
	var all []string
	for _, path := range []string{c.Place.LogFile() + ".old", c.Place.LogFile()} {
		if raw, err := os.ReadFile(path); err == nil {
			all = append(all, strings.Split(strings.TrimSpace(string(raw)), "\n")...)
		}
	}
	return all[max(len(all)-lines, 0):]
}
