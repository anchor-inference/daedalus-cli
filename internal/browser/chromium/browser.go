package chromium

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/cdp"
	"github.com/anchor-inference/daedalus-cli/internal/browser/netwall"
)

// Width and Height are the size of a page in CSS pixels, a small laptop's, unless a person made the
// window another one.
const (
	Width  = 1280
	Height = 800
)

// maxTabs bounds what a page can open. One past it is closed.
const maxTabs = 20

// What Chromium keeps of a tab's response bodies, in all and of one response. An answer of an API is
// far below the second; the oldest go first when the first is reached.
const (
	networkBuffer   = 8 << 20
	networkResource = 1 << 20
)

// Options say how to start a browser.
type Options struct {
	Path string
	// Profile is its folder, Downloads where it saves what a page gives it, each under the id Chromium
	// makes up for it.
	Profile, Downloads string
	// Window shows it on the person's screen.
	Window bool
	Wall   *netwall.Wall
	Log    *slog.Logger
	// Started is told the process as soon as there is one, for whoever ends it with this program.
	Started func(pid int)
	// OnTab and OnBrowser hear every event, in order. They must not wait for the browser.
	OnTab     func(*Tab, cdp.Event)
	OnBrowser func(cdp.Event)
}

// Browser is one running Chromium.
type Browser struct {
	Options
	Version string

	proc *process

	mu       sync.Mutex
	tabs     []*Tab
	active   *Tab
	sessions map[string]*Tab // by the session of the tab
	frames   map[string]*Tab // by the session of a frame in it that has a process of its own
	last     int
	changed  chan struct{}
}

type targetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	OpenerID string `json:"openerId"`
}

// Start starts a browser with one empty tab.
func Start(ctx context.Context, o Options) (*Browser, error) {
	b := &Browser{Options: o, sessions: map[string]*Tab{}, frames: map[string]*Tab{}, changed: make(chan struct{})}
	var err error
	if b.proc, err = start(o, b.event); err != nil {
		return nil, fmt.Errorf("the browser did not start: %w", err)
	}
	if o.Started != nil {
		o.Started(b.proc.pid)
	}
	began := time.Now()
	var v struct {
		Product string `json:"product"`
	}
	if err := b.proc.firstAnswer(ctx, &v); err != nil {
		b.Close()
		return nil, fmt.Errorf("the browser did not start: %w", err)
	}
	b.Version = v.Product
	for _, call := range []struct {
		method string
		params map[string]any
	}{
		{"Browser.setDownloadBehavior", map[string]any{"behavior": "allowAndName", "downloadPath": o.Downloads, "eventsEnabled": true}},
		{"Target.setDiscoverTargets", map[string]any{"discover": true}},
		// Every new page waits for its setup before its first script.
		{"Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}},
	} {
		if err := b.proc.conn.Call(ctx, "", call.method, call.params, nil); err != nil {
			b.Close()
			return nil, fmt.Errorf("the browser did not start: %w", err)
		}
	}
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := b.await(wait, func() *Tab { return b.active }); err != nil {
		b.Close()
		return nil, errors.New("the browser did not start: it opened no page")
	}
	o.Log.Info("browser started", "version", b.Version, "pid", b.proc.pid, "window", o.Window, "ms", time.Since(began).Milliseconds())
	return b, nil
}

// Close ends the browser and everything it started.
func (b *Browser) Close() { b.proc.close(3 * time.Second) }

// Done is closed when the browser has ended, for whatever reason.
func (b *Browser) Done() <-chan struct{} { return b.proc.done }

// Call sends a command to the browser itself.
func (b *Browser) Call(ctx context.Context, method string, params, result any) error {
	return b.proc.conn.Call(ctx, "", method, params, result)
}

func (b *Browser) broadcastLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// await waits until found, asked under the lock, has a tab.
func (b *Browser) await(ctx context.Context, found func() *Tab) (*Tab, error) {
	for {
		b.mu.Lock()
		t, changed := found(), b.changed
		b.mu.Unlock()
		if t != nil {
			return t, nil
		}
		select {
		case <-changed:
		case <-b.proc.done:
			return nil, ErrEnded
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Tabs are the open tabs in the order they opened.
func (b *Browser) Tabs() []*Tab {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*Tab(nil), b.tabs...)
}

// Active is the tab a call without one means; nil when none is open.
func (b *Browser) Active() *Tab {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active
}

// Tab finds a tab by its name.
func (b *Browser) Tab(id string) *Tab {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range b.tabs {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// Select makes t the active tab and brings it to the front.
func (b *Browser) Select(ctx context.Context, t *Tab) {
	b.mu.Lock()
	b.active = t
	b.mu.Unlock()
	_ = b.Call(ctx, "Target.activateTarget", map[string]any{"targetId": t.TargetID}, nil)
}

// NewTab opens an empty tab and makes it the active one.
func (b *Browser) NewTab(ctx context.Context) (*Tab, error) {
	if len(b.Tabs()) >= maxTabs {
		return nil, fmt.Errorf("%d tabs are open, which is the most; close one first", maxTabs)
	}
	var r struct {
		TargetID string `json:"targetId"`
	}
	if err := b.Call(ctx, "Target.createTarget", map[string]any{"url": "about:blank"}, &r); err != nil {
		return nil, fmt.Errorf("a new tab: %w", err)
	}
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	t, err := b.await(wait, func() *Tab {
		for _, t := range b.tabs {
			if t.TargetID == r.TargetID {
				return t
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("a new tab: %w", err)
	}
	b.Select(ctx, t)
	return t, nil
}

// CloseTab closes a tab and waits until it is gone.
func (b *Browser) CloseTab(ctx context.Context, t *Tab) error {
	if err := b.Call(ctx, "Target.closeTarget", map[string]any{"targetId": t.TargetID}, nil); err != nil {
		return err
	}
	for !t.Closed() {
		wake := t.Wake()
		if t.Closed() {
			break
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// event sorts what the browser says. It runs on the one goroutine that reads, so whatever has to wait
// for an answer goes to one of its own.
func (b *Browser) event(e cdp.Event) {
	if e.Method == "Target.attachedToTarget" {
		go b.attached(e.Session, e.Params)
		return
	}
	if e.Session == "" {
		b.browserEvent(e)
		return
	}
	b.mu.Lock()
	t, frame := b.sessions[e.Session], b.frames[e.Session]
	b.mu.Unlock()
	if e.Method == "Target.detachedFromTarget" {
		if t == nil {
			t = frame
		}
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(e.Params, &p) == nil && t != nil {
			b.mu.Lock()
			delete(b.frames, p.SessionID)
			b.mu.Unlock()
			t.dropFrame(p.SessionID)
		}
		return
	}
	if t == nil {
		return // a frame's own events are not its tab's
	}
	t.event(e)
	b.OnTab(t, e)
}

func (b *Browser) browserEvent(e cdp.Event) {
	switch e.Method {
	case "Target.targetInfoChanged":
		var p struct {
			TargetInfo targetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(e.Params, &p) != nil {
			return
		}
		for _, t := range b.Tabs() {
			if t.TargetID == p.TargetInfo.TargetID {
				t.renamed(p.TargetInfo.URL, p.TargetInfo.Title)
			}
		}
	case "Target.targetDestroyed", "Target.targetCrashed":
		var p struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(e.Params, &p) == nil {
			b.gone(p.TargetID)
		}
	}
	b.OnBrowser(e)
}

// gone forgets a tab that closed, or whose page crashed.
func (b *Browser) gone(target string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, t := range b.tabs {
		if t.TargetID != target {
			continue
		}
		b.tabs = append(b.tabs[:i:i], b.tabs[i+1:]...)
		delete(b.sessions, t.session)
		for s, of := range b.frames {
			if of == t {
				delete(b.frames, s)
			}
		}
		if b.active == t {
			b.active = nil
			if n := len(b.tabs); n > 0 {
				b.active = b.tabs[min(i, n-1)]
			}
		}
		t.markClosed()
		b.broadcastLocked()
		return
	}
}

// attached takes what the browser attached to. A page becomes a tab; a frame of another site, which
// Chromium runs in a process of its own, is followed so that it can be read; anything else, such as a
// worker, is let go. Each of them waits until it is told to run.
func (b *Browser) attached(parent string, raw json.RawMessage) {
	var p struct {
		SessionID  string     `json:"sessionId"`
		TargetInfo targetInfo `json:"targetInfo"`
	}
	if json.Unmarshal(raw, &p) != nil || p.SessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	follow := call{"Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}}
	run := call{"Runtime.runIfWaitingForDebugger", nil}
	if parent != "" && p.TargetInfo.Type == "iframe" {
		b.mu.Lock()
		t := b.sessions[parent]
		if t == nil {
			t = b.frames[parent]
		}
		if t != nil {
			b.frames[p.SessionID] = t
		}
		b.mu.Unlock()
		if t != nil {
			t.setFrame(p.TargetInfo.TargetID, p.SessionID)
			b.prepare(ctx, p.SessionID, follow, run)
			return
		}
	}
	if parent != "" || p.TargetInfo.Type != "page" {
		b.prepare(ctx, p.SessionID, run, call{"Runtime.disable", nil})
		_ = b.proc.conn.Call(ctx, parent, "Target.detachFromTarget", map[string]any{"sessionId": p.SessionID}, nil)
		return
	}
	b.mu.Lock()
	if len(b.tabs) >= maxTabs {
		b.mu.Unlock()
		_ = b.Call(ctx, "Target.closeTarget", map[string]any{"targetId": p.TargetInfo.TargetID}, nil)
		return
	}
	b.last++
	t := &Tab{ID: "t" + strconv.Itoa(b.last), Browser: b, TargetID: p.TargetInfo.TargetID, session: p.SessionID,
		url: p.TargetInfo.URL, title: p.TargetInfo.Title, life: map[string]bool{}, wake: make(chan struct{})}
	// Its events count from the first one: a page that a click opened may be loaded before it is set up.
	b.sessions[p.SessionID] = t
	b.mu.Unlock()
	calls := []call{
		{"Page.enable", nil},
		{"Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}},
		{"Network.enable", map[string]any{"maxTotalBufferSize": networkBuffer, "maxResourceBufferSize": networkResource}},
		{"Runtime.enable", nil},
		{"Log.enable", nil},
		// A page in a tab behind the front one believes that it has the focus, or it would not take keys.
		{"Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}},
		follow,
	}
	if !b.Window {
		calls = append(calls, call{"Emulation.setDeviceMetricsOverride", map[string]any{"width": Width, "height": Height, "deviceScaleFactor": 1, "mobile": false}})
	}
	b.prepare(ctx, p.SessionID, append(calls, run)...)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tabs = append(b.tabs, t)
	if b.active == nil {
		b.active = t
	}
	b.broadcastLocked()
}

type call struct {
	method string
	params map[string]any
}

// prepare sends commands to a page that has not run yet, and only then waits for the answers: the
// renderer of a window a page opened is paused until it is let run and cannot answer before.
func (b *Browser) prepare(ctx context.Context, session string, calls ...call) {
	replies := make([]<-chan error, len(calls))
	for i, c := range calls {
		replies[i] = b.proc.conn.Send(ctx, session, c.method, c.params)
	}
	for i, r := range replies {
		if err := <-r; err != nil {
			b.Log.Debug("page setup", "method", calls[i].method, "err", err)
		}
	}
}
