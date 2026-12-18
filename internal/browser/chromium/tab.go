package chromium

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/cdp"
)

// ErrEnded is what a call gets whose browser is gone.
var ErrEnded = errors.New("the browser has ended; BrowserOpen starts it again")

// ErrClosed is what a call gets whose tab is gone.
var ErrClosed = errors.New("the tab was closed; BrowserRead(what: tabs) lists those that are open")

// Dialog is a question of the page that waits for an answer.
type Dialog struct {
	Type          string `json:"type"`
	Message       string `json:"message"`
	DefaultPrompt string `json:"default_prompt,omitempty"`
}

// DialogError refuses a call on a page that is stopped by a dialog.
type DialogError struct{ *Dialog }

func (e DialogError) Error() string {
	return fmt.Sprintf("the page shows a %s: %q. Answer it first, with the step {action: dialog, accept: true or false}", e.Type, clip(e.Message, 300))
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Tab is one page.
type Tab struct {
	ID       string
	Browser  *Browser
	TargetID string
	session  string

	mu     sync.Mutex
	url    string
	title  string
	dialog *Dialog
	loader string          // the main frame's current document
	life   map[string]bool // lifecycle events of that document
	recent []string        // the main frame's last documents, oldest first, the current one last
	wake   chan struct{}
	closed bool
	values map[any]any
	frames map[string]string // frame id -> session, for the frames of other sites

	// told are the dialogs that were answered without asking, since the last look.
	told []Dialog
}

// Call sends a command to the page.
func (t *Tab) Call(ctx context.Context, method string, params, result any) error {
	return t.CallIn(ctx, "", method, params, result)
}

// CallIn sends a command to one of the tab's sessions: the page's (session "") or a frame's.
func (t *Tab) CallIn(ctx context.Context, session, method string, params, result any) error {
	if session == "" {
		session = t.session
	}
	err := t.Browser.proc.conn.Call(ctx, session, method, params, result)
	if errors.Is(err, cdp.ErrClosed) {
		return ErrEnded
	}
	return err
}

// Input sends one input event and waits until it was handled, or until it opened a dialog: a click
// whose handler calls confirm() is not answered before the dialog is, and the dialog is the input's
// effect, not a failure.
func (t *Tab) Input(ctx context.Context, method string, params any) error {
	reply := t.Browser.proc.conn.Send(ctx, t.session, method, params)
	for {
		wake := t.Wake()
		if t.Dialog() != nil {
			return nil
		}
		select {
		case err := <-reply:
			return err
		case <-wake:
			if t.Closed() {
				return nil // the click closed its own tab
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// FrameSession is the session of a frame that runs in a process of its own; "" when it runs in the
// page's.
func (t *Tab) FrameSession(frame string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.frames[frame]
}

func (t *Tab) setFrame(frame, session string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.frames == nil {
		t.frames = map[string]string{}
	}
	t.frames[frame] = session
}

func (t *Tab) dropFrame(session string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for f, s := range t.frames {
		if s == session {
			delete(t.frames, f)
		}
	}
}

// Value and SetValue keep what another package knows of the tab.
func (t *Tab) Value(key any) any {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.values[key]
}

func (t *Tab) SetValue(key, v any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.values == nil {
		t.values = map[any]any{}
	}
	t.values[key] = v
}

// URL and Title are the page's, as Chromium last reported them.
func (t *Tab) URL() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.url
}

func (t *Tab) Title() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.title
}

// Loader names the page's current document.
func (t *Tab) Loader() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.loader
}

// Dialog is the dialog open on the page, or nil.
func (t *Tab) Dialog() *Dialog {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dialog
}

// Closed reports whether the tab is gone.
func (t *Tab) Closed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closed
}

// Told are the dialogs answered without asking since it was last called.
func (t *Tab) Told() []Dialog {
	t.mu.Lock()
	defer t.mu.Unlock()
	told := t.told
	t.told = nil
	return told
}

// Wake is closed at the tab's next change: its lifecycle, a dialog, its end.
func (t *Tab) Wake() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.wake
}

func (t *Tab) broadcastLocked() {
	close(t.wake)
	t.wake = make(chan struct{})
}

func (t *Tab) markClosed() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	t.broadcastLocked()
}

func (t *Tab) renamed(url, title string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.url, t.title = url, title
}

// refresh asks for the address and the title: a title that a script sets announces itself in no event.
func (t *Tab) refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var r struct {
		TargetInfo targetInfo `json:"targetInfo"`
	}
	if t.Browser.Call(ctx, "Target.getTargetInfo", map[string]any{"targetId": t.TargetID}, &r) == nil {
		t.renamed(r.TargetInfo.URL, r.TargetInfo.Title)
	}
}

// recentDocuments is how many of the main frame's documents a tab remembers: enough to tell that the
// tab has gone past the one a navigation asked for, however quickly a page sends it on.
const recentDocuments = 8

func (t *Tab) current(loader string) {
	t.recent = append(t.recent, loader)
	t.recent = t.recent[max(0, len(t.recent)-recentDocuments):]
	t.loader, t.life = loader, map[string]bool{}
}

func (t *Tab) event(e cdp.Event) {
	switch e.Method {
	case "Page.lifecycleEvent":
		var p struct {
			FrameID  string `json:"frameId"`
			LoaderID string `json:"loaderId"`
			Name     string `json:"name"`
		}
		if json.Unmarshal(e.Params, &p) != nil || p.FrameID != t.TargetID {
			return
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if p.LoaderID != t.loader {
			t.current(p.LoaderID)
		} else if p.Name == "init" {
			t.life = map[string]bool{}
		}
		t.life[p.Name] = true
		t.broadcastLocked()
	case "Page.frameStartedNavigating":
		// Only the person, the agent and the page itself load a page anew: another page that sends it to
		// its own address once more is not called a reload.
		var p struct {
			FrameID string `json:"frameId"`
			Type    string `json:"navigationType"`
			URL     string `json:"url"`
		}
		if json.Unmarshal(e.Params, &p) == nil && p.FrameID == t.TargetID && strings.HasPrefix(p.Type, "reload") {
			t.Browser.Wall.Expect(p.URL)
		}
	case "Page.frameNavigated":
		// A page that comes back whole from the browser's memory loads nothing, and no event says that it
		// is there but this one.
		var p struct {
			Type  string `json:"type"`
			Frame struct {
				ID       string `json:"id"`
				LoaderID string `json:"loaderId"`
			} `json:"frame"`
		}
		if json.Unmarshal(e.Params, &p) != nil || p.Type != "BackForwardCacheRestore" || p.Frame.ID != t.TargetID {
			return
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		t.current(p.Frame.LoaderID)
		for _, name := range []string{"DOMContentLoaded", "load", "networkIdle"} {
			t.life[name] = true
		}
		t.broadcastLocked()
	case "Page.javascriptDialogOpening":
		var d Dialog
		if json.Unmarshal(e.Params, &d) != nil {
			return
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		// An alert has one answer, and it stops the page until somebody gives it. The question before a
		// page is left comes from the agent's own navigation, which is what it asked for. A confirm or a
		// prompt is a decision, and stays the agent's.
		if d.Type == "alert" || d.Type == "beforeunload" {
			d.Message = clip(d.Message, 1000)
			t.told = append(t.told, d)
			t.told = t.told[max(0, len(t.told)-10):]
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = t.Call(ctx, "Page.handleJavaScriptDialog", map[string]any{"accept": true}, nil)
			}()
			return
		}
		t.dialog = &d
		t.broadcastLocked()
	case "Page.javascriptDialogClosed":
		t.mu.Lock()
		defer t.mu.Unlock()
		t.dialog = nil
		t.broadcastLocked()
	}
}

// WaitLifecycle waits until the current document has seen a lifecycle event ("load", "networkIdle").
func (t *Tab) WaitLifecycle(ctx context.Context, name string) error {
	for {
		t.mu.Lock()
		ok, wake, closed, dialog := t.life[name], t.wake, t.closed, t.dialog
		t.mu.Unlock()
		switch {
		case ok:
			return nil
		case closed:
			return ErrClosed
		case dialog != nil:
			return DialogError{dialog}
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// parsedGrace is how long a parsed document is given to reach its load event before a navigation
// returns without it. The load event waits for every frame on the page, and advertising keeps adding
// frames for as long as the page has not fired it: on some news sites it never comes, while the words
// were there after a second. Two seconds after it was parsed a page had at least 93 % of the text it
// ended with, over 58 that were measured.
const parsedGrace = 3 * time.Second

// waitDocument waits for the document a navigation brought and reports whether it loaded. A document
// the page sends the tab on to stands in for the one asked for, whose load will never come now.
func (t *Tab) waitDocument(ctx context.Context, loader string) (bool, error) {
	var parsed string
	var enough <-chan time.Time
	for {
		t.mu.Lock()
		// Ours or one after it: a late event of the page left also makes it current for a moment, and its
		// load is not this navigation's.
		at := slices.Index(t.recent, loader)
		ours := at >= 0 && slices.Index(t.recent, t.loader) >= at
		current, loaded, ready := t.loader, t.life["load"], t.life["DOMContentLoaded"]
		wake, closed, dialog := t.wake, t.closed, t.dialog
		t.mu.Unlock()
		switch {
		case ours && loaded:
			return true, nil
		case closed:
			return false, ErrClosed
		case dialog != nil:
			return false, DialogError{dialog}
		}
		if ours && ready && parsed != current {
			parsed, enough = current, time.After(parsedGrace)
		}
		select {
		case <-wake:
		case <-enough:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// Arrival is where a navigation ended.
type Arrival struct {
	// Failed is why the page did not come, in Chromium's word for it.
	Failed string
	// Loading is a page that can be read while something on it is still on its way.
	Loading bool
}

// Navigate opens an address and waits until the page is there to read, at most timeout.
func (t *Tab) Navigate(ctx context.Context, url string, timeout time.Duration) (Arrival, error) {
	return t.travel(ctx, timeout, func(ctx context.Context) (string, string, error) {
		t.Browser.Wall.Expect(url)
		var r struct {
			LoaderID  string `json:"loaderId"`
			ErrorText string `json:"errorText"`
		}
		err := t.Call(ctx, "Page.navigate", map[string]any{"url": url}, &r)
		return r.LoaderID, r.ErrorText, err
	})
}

// History goes back (-1), forward (1) or loads the page anew (0).
func (t *Tab) History(ctx context.Context, delta int, timeout time.Duration) (Arrival, error) {
	return t.travel(ctx, timeout, func(ctx context.Context) (string, string, error) {
		before := t.Loader()
		if delta == 0 {
			if err := t.Call(ctx, "Page.reload", nil, nil); err != nil {
				return "", "", err
			}
		} else {
			var h struct {
				CurrentIndex int `json:"currentIndex"`
				Entries      []struct {
					ID  int    `json:"id"`
					URL string `json:"url"`
				} `json:"entries"`
			}
			if err := t.Call(ctx, "Page.getNavigationHistory", nil, &h); err != nil {
				return "", "", err
			}
			i := h.CurrentIndex + delta
			if i < 0 || i >= len(h.Entries) {
				return "", "", errors.New("there is no page to go to in that direction")
			}
			t.Browser.Wall.Expect(h.Entries[i].URL)
			if err := t.Call(ctx, "Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[i].ID}, nil); err != nil {
				return "", "", err
			}
		}
		// A new document announces itself; a page that moved within its document does not, and is there at
		// once.
		for wait := time.After(400 * time.Millisecond); ; {
			wake := t.Wake()
			if now := t.Loader(); now != before {
				return now, "", nil
			}
			select {
			case <-wake:
			case <-wait:
				return "", "", nil
			case <-ctx.Done():
				return "", "", ctx.Err()
			}
		}
	})
}

func (t *Tab) travel(ctx context.Context, timeout time.Duration, begin func(context.Context) (loader, failed string, err error)) (Arrival, error) {
	if d := t.Dialog(); d != nil {
		return Arrival{}, DialogError{d}
	}
	limited, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	slow := func(err error) (Arrival, error) {
		if limited.Err() != nil && ctx.Err() == nil {
			// Slow pages are common; what has loaded is usable, and the agent is told.
			t.refresh(ctx)
			return Arrival{Loading: true}, nil
		}
		return Arrival{}, err
	}
	loader, failed, err := begin(limited)
	if err != nil {
		return slow(err)
	}
	loaded := true
	if failed == "" && loader != "" {
		if loaded, err = t.waitDocument(limited, loader); err != nil {
			return slow(err)
		}
	}
	t.refresh(ctx)
	return Arrival{Failed: failed, Loading: !loaded}, nil
}

// Arrived waits for a document that is on its way, as long as Navigate would.
func (t *Tab) Arrived(ctx context.Context) {
	_, _ = t.waitDocument(ctx, t.Loader())
	t.refresh(ctx)
}
