// Package page is what the agent sees of a page and how it acts on one: the outline with refs, the
// readable text, pictures with the secret fields hidden, real input, what an action would do to the
// person, uploads and downloads, the console and the network. Everything it reads from a page it reads
// through its own script in an isolated world.
package page

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/cdp"
	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
)

//go:embed js/page.js
var pageJS string

// worldName names our isolated world. A page cannot reach a world by its name.
const worldName = "dae"

// Model reads and acts on the pages of one browser.
type Model struct {
	// Downloads is the folder Chromium saves in, and Keep the one a finished file goes to under its own
	// name, where the agent finds it.
	Downloads, Keep string
	// Refused is why the network wall would not connect to a place, or nothing.
	Refused func(host string, port int) string

	mu    sync.Mutex
	files map[string]*Download // by Chromium's id
	order []*Download
}

// ErrStale is wrapped by what a call on an element gets that is not on the page any more.
var ErrStale = errors.New("take a new outline and use its refs")

// worldKey keys a document's world among a tab's values: the session and frame it was made in.
type worldKey struct{ session, frame string }

type world struct {
	loader string
	ctx    int
}

// scriptError is what the script answers when it cannot do what it was asked.
type scriptError struct {
	Error   string   `json:"error"`
	Ref     string   `json:"ref"`
	Options []string `json:"options"`
	Message string   `json:"message"`
}

// world returns the document's isolated world, creating it and running the script in it
// the first time. A world is kept for the tab's current top document: a navigation of the tab
// makes every world of it anew, and a frame's own navigation is met by the retry in eval.
func (p *Model) world(ctx context.Context, t *chromium.Tab, d *doc) (int, error) {
	loader := t.Loader()
	key := worldKey{d.session, d.frame}
	if w, ok := t.Value(key).(*world); ok && w != nil && w.loader == loader {
		return w.ctx, nil
	}
	frame := d.frame
	if frame == "" {
		frame = t.TargetID
	}
	var r struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	if err := t.CallIn(ctx, d.session, "Page.createIsolatedWorld", map[string]any{"frameId": frame, "worldName": worldName,
		"grantUniveralAccess": false}, &r); err != nil {
		return 0, err
	}
	expr := pageJS
	if d.prefix != "" {
		// The frame's refs begin with its own ref, so each names the document it lives in.
		b, _ := json.Marshal(d.prefix)
		expr += "\n;__dae.setPrefix(" + string(b) + ");"
	}
	var ev evalResult
	if err := t.CallIn(ctx, d.session, "Runtime.evaluate", map[string]any{"expression": expr, "contextId": r.ExecutionContextID,
		"returnByValue": true}, &ev); err != nil {
		return 0, err
	}
	if ev.ExceptionDetails != nil {
		return 0, fmt.Errorf("the page script did not load: %s", ev.ExceptionDetails.text())
	}
	t.SetValue(key, &world{loader: loader, ctx: r.ExecutionContextID})
	return r.ExecutionContextID, nil
}

type evalResult struct {
	Result struct {
		Type     string          `json:"type"`
		Value    json.RawMessage `json:"value"`
		ObjectID string          `json:"objectId"`
	} `json:"result"`
	ExceptionDetails *exception `json:"exceptionDetails"`
}

type exception struct {
	Text      string `json:"text"`
	Exception struct {
		Description string `json:"description"`
	} `json:"exception"`
}

func (e *exception) text() string {
	if e.Exception.Description != "" {
		return e.Exception.Description
	}
	return e.Text
}

// call runs __dae.<fn>(args…) in the world of the tab's own document and returns its value. A
// page stopped under a dialog cannot run anything, so an open dialog is refused before the call
// rather than waited on.
func (p *Model) call(ctx context.Context, t *chromium.Tab, fn string, args ...any) (json.RawMessage, error) {
	return p.callIn(ctx, t, top, fn, args...)
}

// callIn is call in one document's world.
func (p *Model) callIn(ctx context.Context, t *chromium.Tab, d *doc, fn string, args ...any) (json.RawMessage, error) {
	r, err := p.eval(ctx, t, d, fn, false, 0, args...)
	if err != nil {
		return nil, err
	}
	return r.Result.Value, nil
}

// object is call returning a handle on the result (an element) rather than its value.
func (p *Model) object(ctx context.Context, t *chromium.Tab, d *doc, fn string, args ...any) (string, error) {
	r, err := p.eval(ctx, t, d, fn, true, 0, args...)
	if err != nil {
		return "", err
	}
	if r.Result.ObjectID == "" {
		return "", errStale(fmt.Sprint(args...))
	}
	return r.Result.ObjectID, nil
}

// eval runs one function of the script. timeout, when set, ends a script that runs longer (a
// pattern of the agent's that backtracks forever), which the page's own thread would otherwise wait
// out with it.
func (p *Model) eval(ctx context.Context, t *chromium.Tab, d *doc, fn string, byRef bool, timeout time.Duration, args ...any) (*evalResult, error) {
	parts := make([]string, len(args))
	for i, a := range args {
		b, err := json.Marshal(a)
		if err != nil {
			return nil, err
		}
		parts[i] = string(b)
	}
	expr := "__dae." + fn + "(" + strings.Join(parts, ",") + ")"
	for attempt := 0; ; attempt++ {
		if dl := t.Dialog(); dl != nil {
			return nil, chromium.DialogError{Dialog: dl}
		}
		if t.Closed() {
			return nil, chromium.ErrClosed
		}
		id, err := p.world(ctx, t, d)
		if err != nil {
			return nil, err
		}
		params := map[string]any{"expression": expr, "contextId": id, "returnByValue": !byRef, "awaitPromise": true}
		if timeout > 0 {
			params["timeout"] = timeout.Milliseconds()
		}
		var r evalResult
		began := time.Now()
		err = t.CallIn(ctx, d.session, "Runtime.evaluate", params, &r)
		if err != nil && timeout > 0 && time.Since(began) >= timeout {
			// Chromium ends a script past its timeout with an internal error rather than an exception.
			return nil, fmt.Errorf("%s took longer than %s on this page and was stopped", fn, timeout)
		}
		if err != nil && attempt == 0 && strings.Contains(err.Error(), "context") {
			// The document changed between the world's creation and the call: once more on the new one.
			t.SetValue(worldKey{d.session, d.frame}, (*world)(nil))
			continue
		}
		if err != nil {
			return nil, err
		}
		if r.ExceptionDetails != nil {
			if timeout > 0 && strings.Contains(r.ExceptionDetails.text(), "Execution was terminated") {
				return nil, fmt.Errorf("%s took longer than %s on this page and was stopped", fn, timeout)
			}
			return nil, fmt.Errorf("the page script failed in %s: %s", fn, r.ExceptionDetails.text())
		}
		return &r, nil
	}
}

func errStale(ref string) error {
	return fmt.Errorf("ref %s is not on the page any more: %w", ref, ErrStale)
}

// checkScript turns the script's own error answers into errors.
func checkScript(raw json.RawMessage) error {
	var se scriptError
	if json.Unmarshal(raw, &se) != nil || se.Error == "" {
		return nil
	}
	switch se.Error {
	case "stale":
		return errStale(se.Ref)
	case "no_option":
		return fmt.Errorf("no such option; the options are: %s", strings.Join(se.Options, ", "))
	case "not_select":
		return fmt.Errorf("select works on a <select>; click the option instead")
	case "bad_regex":
		return fmt.Errorf("not a regular expression: %s", se.Message)
	case "nothing":
		return fmt.Errorf("nothing is at that point of the page")
	case "bad_selector":
		return fmt.Errorf("not a CSS selector: %s", se.Message)
	case "no_match":
		return fmt.Errorf("no element of the page matches %s", se.Message)
	}
	return fmt.Errorf("the page script answered %s", se.Error)
}

// TabEvent follows what a page says and asks for: its console and its requests.
func (p *Model) TabEvent(t *chromium.Tab, e cdp.Event) {
	switch {
	case strings.HasPrefix(e.Method, "Network."):
		p.networkEvent(t, e)
	case strings.HasPrefix(e.Method, "Runtime.") || e.Method == "Log.entryAdded" || e.Method == "Page.javascriptDialogOpening":
		p.logEvent(t, e)
	case e.Method == "Page.fileChooserOpened":
		p.chooserEvent(t, e)
	}
}

// Challenged says what on the page only a person can pass, or nothing: a captcha, or a site that asks
// for a name and a password before it shows anything.
func (p *Model) Challenged(ctx context.Context, t *chromium.Tab) string {
	if p.DocumentStatus(t) == 401 {
		return "the site asks for a user name and a password (HTTP authentication)"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := p.call(ctx, t, "captchas")
	var found []string
	if err != nil || json.Unmarshal(raw, &found) != nil || len(found) == 0 {
		return ""
	}
	return "the page shows a captcha"
}

// size is the viewport in CSS pixels, read from the page: a person may have made the window another
// size than it began with.
func (p *Model) size(ctx context.Context, t *chromium.Tab) (w, h float64) {
	var r struct {
		Result struct {
			Value []float64 `json:"value"`
		} `json:"result"`
	}
	err := t.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "[innerWidth, innerHeight]", "returnByValue": true}, &r)
	if err != nil || len(r.Result.Value) != 2 || r.Result.Value[0] < 1 || r.Result.Value[1] < 1 {
		return chromium.Width, chromium.Height
	}
	return r.Result.Value[0], r.Result.Value[1]
}
