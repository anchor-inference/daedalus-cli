package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/cdp"
	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
)

// uploadTarget is where an upload named by a ref goes: the file input's ref, and how it was found
// from the ref named ("itself", "label", "inside", "near"); Ref is "" when no input was found.
type uploadTarget struct {
	Ref string `json:"ref"`
	How string `json:"how"`
}

// chooserWait is how long a click is given to open the page's file chooser.
const chooserWait = 3 * time.Second

func (p *Model) fileTarget(ctx context.Context, t *chromium.Tab, d *doc, ref string) (*uploadTarget, error) {
	raw, err := p.callIn(ctx, t, d, "fileTarget", ref)
	if err != nil {
		return nil, err
	}
	if err := checkScript(raw); err != nil {
		return nil, err
	}
	var u uploadTarget
	if err := json.Unmarshal(raw, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// The functions run on the file input itself (Runtime.callFunctionOn), in our own world:
// what they keep on the element there is invisible to the page.
const (
	// armFiles starts listening for what the page will be told. On the window and in the capture
	// phase, so it hears the change before any listener of the page's, one of which may empty the
	// field (React upload widgets do, to let the same file be chosen again) or replace the input.
	armFiles = `function() {
  const el = this, rec = { input: 0, change: 0, seen: [] };
  const note = (e) => {
    if (e.target !== el) return;
    rec[e.type]++;
    if (e.type === "change") rec.seen = Array.from(el.files || [], (f) => f.name);
  };
  window.addEventListener("input", note, true);
  window.addEventListener("change", note, true);
  rec.off = () => { window.removeEventListener("input", note, true); window.removeEventListener("change", note, true); };
  el.__daeUpload = rec;
  return { multiple: !!el.multiple, disabled: !!el.disabled, type: (el.getAttribute("type") || "").toLowerCase() };
}`
	// readFiles says what the input holds now and what the page was told; with stop, it stops
	// listening.
	readFiles = `function(stop) {
  const rec = this.__daeUpload || { input: 0, change: 0, seen: [] };
  if (stop) {
    if (rec.off) rec.off();
    delete this.__daeUpload;
  }
  return { now: Array.from(this.files || [], (f) => f.name), seen: rec.seen, input: rec.input, change: rec.change, connected: this.isConnected };
}`
	// tellFiles sends the events a page's framework listens to, for files that are in the input.
	tellFiles = `function() {
  this.dispatchEvent(new Event("input", { bubbles: true, composed: true }));
  this.dispatchEvent(new Event("change", { bubbles: true }));
}`
)

func (p *Model) on(ctx context.Context, t *chromium.Tab, d *doc, obj, fn string, result any, args ...any) error {
	params := map[string]any{"objectId": obj, "functionDeclaration": fn, "returnByValue": true, "awaitPromise": true}
	if len(args) > 0 {
		list := make([]map[string]any, len(args))
		for i, a := range args {
			list[i] = map[string]any{"value": a}
		}
		params["arguments"] = list
	}
	var r evalResult
	if err := t.CallIn(ctx, d.session, "Runtime.callFunctionOn", params, &r); err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		return fmt.Errorf("the page refused the files: %s", r.ExceptionDetails.text())
	}
	if result != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, result)
	}
	return nil
}

// attach puts the files into the file input obj and proves they arrived: the input holds them, or the
// page was told of them (its change event saw them) and took them away itself. Anything else is an
// error, never "done": a tool once answered done on a form that had no file.
func (p *Model) attach(ctx context.Context, t *chromium.Tab, d *doc, obj string, paths []string, res *Result) error {
	var armed struct {
		Multiple bool   `json:"multiple"`
		Disabled bool   `json:"disabled"`
		Type     string `json:"type"`
	}
	if err := p.on(ctx, t, d, obj, armFiles, &armed); err != nil {
		return err
	}
	read := func() (*filesNow, error) {
		var r filesNow
		return &r, p.on(ctx, t, d, obj, readFiles, &r, true)
	}
	err := func() error {
		switch {
		case armed.Type != "file":
			return errors.New("the chooser belongs to something that is not a file input")
		case armed.Disabled:
			return errors.New("the file input is disabled; the page enables it once the form allows a file")
		case len(paths) > 1 && !armed.Multiple:
			return errors.New("this file input takes one file; upload them one at a time, or to an input that takes several")
		}
		return t.CallIn(ctx, d.session, "DOM.setFileInputFiles", map[string]any{"files": paths, "objectId": obj}, nil)
	}()
	if err != nil {
		_, _ = read()
		return err
	}
	want := make([]string, len(paths))
	for i, path := range paths {
		want[i] = filepath.Base(path)
	}
	// The browser tells the page as it sets the files; a moment is allowed for it all the same.
	for i := 0; i < 10; i++ {
		var peek filesNow
		if err := p.on(ctx, t, d, obj, readFiles, &peek, false); err != nil || peek.Change > 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	got, err := read()
	if err != nil {
		return err
	}
	if got.Change == 0 && sameNames(got.Now, want) {
		// The files are in, and the page was not told: say it as the chooser would.
		if err := p.on(ctx, t, d, obj, armFiles, nil); err == nil {
			_ = p.on(ctx, t, d, obj, tellFiles, nil)
			if again, err := read(); err == nil {
				got = again
			}
		}
	}
	if !(got.Change > 0 && sameNames(got.Seen, want)) && !sameNames(got.Now, want) {
		return fmt.Errorf("the files did not attach: the file input holds %d of the %d after the upload, and the page was not told of them; "+
			"look at the page for a message of its own, or try the button that opens its chooser", len(got.Now), len(want))
	}
	res.Uploaded, res.Cleared = want, len(got.Now) == 0 || !got.Connected
	return nil
}

type filesNow struct {
	Now       []string `json:"now"`
	Seen      []string `json:"seen"`
	Input     int      `json:"input"`
	Change    int      `json:"change"`
	Connected bool     `json:"connected"`
}

func sameNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// chooserKey keys, among a tab's values, the channel an upload through a chooser waits on.
type chooserKey struct{}

type chooserOpened struct {
	BackendNodeID int    `json:"backendNodeId"`
	Mode          string `json:"mode"`
}

// chooserEvent hands Page.fileChooserOpened to the upload waiting for it, if one is.
func (p *Model) chooserEvent(t *chromium.Tab, e cdp.Event) {
	ch, _ := t.Value(chooserKey{}).(chan chooserOpened)
	if ch == nil {
		return
	}
	var c chooserOpened
	if json.Unmarshal(e.Params, &c) != nil {
		return
	}
	select {
	case ch <- c:
	default:
	}
}

// attachByChooser clicks ref with the page's file chooser intercepted, and puts the files in the input
// the chooser was opened for.
func (p *Model) attachByChooser(ctx context.Context, t *chromium.Tab, d *doc, ref string, paths []string, res *Result, click func() error) error {
	if err := t.CallIn(ctx, d.session, "Page.setInterceptFileChooserDialog", map[string]any{"enabled": true}, nil); err != nil {
		return err
	}
	ch := make(chan chooserOpened, 1)
	t.SetValue(chooserKey{}, ch)
	defer func() {
		t.SetValue(chooserKey{}, (chan chooserOpened)(nil))
		// Off again, so a chooser a person opens later is the browser's own.
		_ = t.CallIn(context.WithoutCancel(ctx), d.session, "Page.setInterceptFileChooserDialog", map[string]any{"enabled": false}, nil)
	}()
	if err := click(); err != nil {
		return err
	}
	var opened chooserOpened
	select {
	case opened = <-ch:
	case <-time.After(chooserWait):
		return fmt.Errorf("%s is not a file input, none is near it, and clicking it opened no file chooser; "+
			"find the page's file input with BrowserRead(what: element, find: \"input[type=file]\") and upload to its ref", ref)
	case <-ctx.Done():
		return ctx.Err()
	}
	if opened.Mode == "selectSingle" && len(paths) > 1 {
		return errors.New("the page's chooser takes one file; upload them one at a time")
	}
	id, err := p.world(ctx, t, d)
	if err != nil {
		return err
	}
	var node struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := t.CallIn(ctx, d.session, "DOM.resolveNode", map[string]any{"backendNodeId": opened.BackendNodeID, "executionContextId": id}, &node); err != nil {
		return err
	}
	return p.attach(ctx, t, d, node.Object.ObjectID, paths, res)
}
