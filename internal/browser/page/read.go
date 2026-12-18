package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
)

// The bounds of what one read returns.
const (
	DefaultMaxChars = 40000
	MaxChars        = 200000
)

func maxChars(n int) (int, error) {
	if n == 0 {
		return DefaultMaxChars, nil
	}
	if n < 100 || n > MaxChars {
		return 0, fmt.Errorf("max_chars must be 100-%d", MaxChars)
	}
	return n, nil
}

// Snapshot is the outline of a page.
type Snapshot struct {
	URL       string   `json:"url"`
	Title     string   `json:"title"`
	Text      string   `json:"text"`
	Refs      int      `json:"refs"`
	Truncated bool     `json:"truncated"`
	Frames    []Frame  `json:"frames"`
	Viewport  Size     `json:"viewport"`
	Scroll    Scrolled `json:"scroll"`
	Loading   bool     `json:"loading"`
	Blocker   *Blocker `json:"blocker,omitempty"`
}

// Blocker is a popup that covers the page: a modal dialog, or elements pinned over most of the
// window (a sign-in box on a dimmed backdrop, a notice, a consent wall). Every read reports it, since
// an agent that reads only the words under it waits for a page that will not move until the popup
// is closed or answered.
type Blocker struct {
	Kind        string `json:"kind"` // "dialog" (marked as one) or "overlay" (found by hit tests)
	Name        string `json:"name"` // its heading or first words, page content
	Ref         string `json:"ref"`  // the popup itself, for an outline of it alone
	Close       string `json:"close,omitempty"`
	Frame       string `json:"frame,omitempty"` // the frame inside it, whose refs begin with this
	CrossOrigin bool   `json:"cross_origin,omitempty"`
}

// String tells the agent of the popup, and what to do about it.
func (b *Blocker) String() string {
	s := "A popup covers the page: " + b.Kind
	if b.Name != "" {
		s += " " + quoteJSON(b.Name)
	}
	s += " [ref=" + b.Ref + "]"
	if b.Frame != "" {
		s += ", with the frame " + b.Frame + " in it"
	}
	if b.Close != "" {
		return s + "; its close control is " + b.Close
	}
	return s + "; answer or close it before anything under it"
}

// blocker is the tab's popup, or nil. It never fails a read: a page that cannot be asked is read as
// it was before. A close control inside a frame of another site (a sign-in box from another domain)
// is looked for in that frame's own world.
func (p *Model) blocker(ctx context.Context, t *chromium.Tab) *Blocker {
	if t.Dialog() != nil {
		// A page stopped under a JavaScript dialog answers nothing; the dialog is reported on its own.
		return nil
	}
	bctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := p.call(bctx, t, "blocker")
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var b Blocker
	if json.Unmarshal(raw, &b) != nil || b.Ref == "" {
		return nil
	}
	if b.Close == "" && b.Frame != "" && b.CrossOrigin {
		if c, err := p.child(bctx, t, top, b.Frame, false); err == nil {
			if raw, err := p.callIn(bctx, t, c, "closerRef"); err == nil {
				_ = json.Unmarshal(raw, &b.Close)
			}
		}
	}
	return &b
}

// Frame is a frame the snapshot met. Read says a frame of another site's document is in the outline.
type Frame struct {
	Ref         string `json:"ref"`
	URL         string `json:"url"`
	CrossOrigin bool   `json:"cross_origin"`
	Read        bool   `json:"read"`
}

// Size is a viewport's, in CSS pixels.
type Size struct {
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// Scrolled is how far the page is scrolled: the window's, or the pane's that scrolls in its place,
// in pixels and in screens of that pane.
type Scrolled struct {
	Top    float64 `json:"top"`
	Height float64 `json:"height"`
	View   float64 `json:"view"`
	Above  float64 `json:"above"`
	Below  float64 `json:"below"`
	// Pane is the ref of the pane that scrolls in the window's place, "" when the window scrolls.
	Pane string `json:"pane,omitempty"`
}

// outlined is what the script's snapshot answers: the outline in its parts, for the frames of other
// sites to be spliced in.
type outlined struct {
	URL       string   `json:"url"`
	Title     string   `json:"title"`
	Header    []string `json:"header"`
	Lines     []string `json:"lines"`
	Tail      []string `json:"tail"`
	Refs      int      `json:"refs"`
	Truncated bool     `json:"truncated"`
	Used      int      `json:"used"`
	Frames    []struct {
		Ref         string `json:"ref"`
		URL         string `json:"url"`
		CrossOrigin bool   `json:"cross_origin"`
		Line        int    `json:"line"`
		Depth       int    `json:"depth"`
	} `json:"frames"`
	Viewport Size     `json:"viewport"`
	Scroll   Scrolled `json:"scroll"`
	Loading  bool     `json:"loading"`
}

// Views the snapshot has: the whole page, or what is on screen and half a screen around it.
const (
	ViewPage     = "page"
	ViewViewport = "viewport"
)

type snapOpts struct {
	View   string     `json:"view,omitempty"`
	Band   [2]float64 `json:"band,omitzero"`
	Header bool       `json:"header"`
	Marks  bool       `json:"marks"`
}

// Snapshot is the page's outline with refs, of one element's subtree when scope is set. The
// documents of frames of other sites are read in their own worlds and spliced under their frame's
// line, while the budget lasts.
func (p *Model) Snapshot(ctx context.Context, t *chromium.Tab, scope string, max int, view string) (*Snapshot, error) {
	n, err := maxChars(max)
	if err != nil {
		return nil, err
	}
	if view == "" {
		view = ViewPage
	}
	if view != ViewPage && view != ViewViewport {
		return nil, fmt.Errorf("view must be page or viewport")
	}
	d, local := top, ""
	if scope != "" {
		if d, local, err = p.docOf(ctx, t, scope); err != nil {
			return nil, err
		}
	}
	opts := snapOpts{View: view, Header: scope == "", Marks: true}
	o, err := p.outlineIn(ctx, t, d, local, n, opts)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{URL: o.URL, Title: o.Title, Refs: o.Refs, Truncated: o.Truncated, Frames: []Frame{}, Viewport: o.Viewport,
		Scroll: o.Scroll, Loading: o.Loading}
	if d != top {
		// A scoped snapshot of a frame's document is still the tab's page.
		s.URL, s.Title = t.URL(), t.Title()
	}
	lines := p.splice(ctx, t, d, o, n-o.Used, opts, s, 0)
	s.Text = strings.Join(append(append(o.Header, lines...), o.Tail...), "\n")
	if scope == "" {
		// After the outline, so the popup's refs are the ones the outline gave the same elements.
		s.Blocker = p.blocker(ctx, t)
	}
	return s, nil
}

func (p *Model) outlineIn(ctx context.Context, t *chromium.Tab, d *doc, scope string, n int, opts snapOpts) (*outlined, error) {
	p.markListeners(ctx, t, d)
	raw, err := p.callIn(ctx, t, d, "snapshot", scope, n, opts)
	if err != nil {
		return nil, err
	}
	if err := checkScript(raw); err != nil {
		return nil, err
	}
	var o outlined
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// splice reads the frames of other sites o met and puts their lines under their frame's line, each
// with at most the budget left, and records the frames in s. A frame it cannot read says why on its
// line.
func (p *Model) splice(ctx context.Context, t *chromium.Tab, d *doc, o *outlined, left int, opts snapOpts, s *Snapshot, depth int) []string {
	under := map[int][]string{}
	note := map[int]string{}
	for _, f := range o.Frames {
		fr := Frame{Ref: f.Ref, URL: f.URL, CrossOrigin: f.CrossOrigin}
		if f.CrossOrigin {
			switch {
			case depth >= maxFrameDepth || len(s.Frames) >= maxCrossFrames:
				note[f.Line] = " (another site's frame; not read: too many frames; BrowserRead with ref=" + f.Ref + " reads it)"
			case left < 300:
				note[f.Line] = " (another site's frame; not read: the outline is full; BrowserRead with ref=" + f.Ref + " reads it)"
			default:
				lines, err := p.frameLines(ctx, t, d, f.Ref, left, opts, s, depth)
				if err != nil {
					note[f.Line] = " (another site's frame; not read: " + reason(err) + ")"
					break
				}
				fr.Read = true
				under[f.Line] = indent(lines, f.Depth+1)
				for _, l := range lines {
					left -= len(l) + 2*(f.Depth+1) + 1
				}
			}
		}
		s.Frames = append(s.Frames, fr)
	}
	if len(under) == 0 && len(note) == 0 {
		return o.Lines
	}
	out := make([]string, 0, len(o.Lines))
	for i, l := range o.Lines {
		out = append(out, l+note[i])
		out = append(out, under[i]...)
	}
	return out
}

// frameLines is the outline of the document of frame fref of d, its own frames of other sites in it.
func (p *Model) frameLines(ctx context.Context, t *chromium.Tab, d *doc, fref string, left int, opts snapOpts, s *Snapshot, depth int) ([]string, error) {
	c, err := p.child(ctx, t, d, fref, false)
	if err != nil {
		return nil, err
	}
	co := snapOpts{View: opts.View, Marks: opts.Marks}
	if opts.View == ViewViewport {
		// The band is the tab's viewport's, in the frame's own coordinates.
		co.Band = [2]float64{-0.5*s.Viewport.H - c.off.Y, 1.5*s.Viewport.H - c.off.Y}
	}
	o, err := p.outlineIn(ctx, t, c, "", max(100, left), co)
	if err != nil {
		return nil, err
	}
	s.Refs += o.Refs
	s.Truncated = s.Truncated || o.Truncated
	lines := p.splice(ctx, t, c, o, left-o.Used, opts, s, depth+1)
	return append(lines, o.Tail...), nil
}

// reason is an error in a few words for a line of the outline.
func reason(err error) string { return clipText(err.Error(), 120) }

// Text is the readable text of a page.
type Text struct {
	URL       string   `json:"url"`
	Title     string   `json:"title"`
	Text      string   `json:"text"`
	Truncated bool     `json:"truncated"`
	Blocker   *Blocker `json:"blocker,omitempty"`
}

// Text is the page's readable text, or one element's.
func (p *Model) Text(ctx context.Context, t *chromium.Tab, ref string, max int) (*Text, error) {
	n, err := maxChars(max)
	if err != nil {
		return nil, err
	}
	d, local := top, ref
	if ref != "" {
		if d, local, err = p.docOf(ctx, t, ref); err != nil {
			return nil, err
		}
	}
	raw, err := p.callIn(ctx, t, d, "readable", local, n)
	if err != nil {
		return nil, err
	}
	if err := checkScript(raw); err != nil {
		return nil, err
	}
	var out Text
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if d != top {
		out.URL, out.Title = t.URL(), t.Title()
	} else if local == "" {
		// The readable text skips what is not the page's main content, and a sign-in box from another
		// site is not in it at all: the words alone read as a page still loading.
		out.Blocker = p.blocker(ctx, t)
	}
	return &out, nil
}

// Picture is a picture of a page.
type Picture struct {
	JPEG          []byte
	Width, Height int
	Blocker       *Blocker
}

// maxPicture bounds the height of a picture of the whole page: past it Chromium has no texture to draw
// into, and a model sees nothing on a picture so long.
const maxPicture = 8000

// Screenshot takes a picture of what shows, of the whole page, or of one element, with every secret
// field hidden for the moment of it. One of its pixels is one of the page's, so that a point read off
// the picture is the point to act at.
func (p *Model) Screenshot(ctx context.Context, t *chromium.Tab, ref string, full bool) (*Picture, error) {
	if d := t.Dialog(); d != nil {
		return nil, chromium.DialogError{Dialog: d}
	}
	var x, y float64
	w, h := p.size(ctx, t)
	switch {
	case ref != "":
		d, local, err := p.docOf(ctx, t, ref)
		if err != nil {
			return nil, err
		}
		pr, err := p.prepare(ctx, t, d, local)
		if err != nil {
			return nil, err
		}
		x, y, w, h = pr.Box.X, pr.Box.Y, pr.Box.W, pr.Box.H
	case full:
		var lm struct {
			CSSContentSize struct {
				Width  float64 `json:"width"`
				Height float64 `json:"height"`
			} `json:"cssContentSize"`
		}
		if err := t.Call(ctx, "Page.getLayoutMetrics", nil, &lm); err != nil {
			return nil, err
		}
		w, h = lm.CSSContentSize.Width, lm.CSSContentSize.Height
	}
	h = min(h, maxPicture)
	if w < 1 || h < 1 {
		return nil, errors.New("the element has no size on the page")
	}
	// Every document's secret fields are hidden, the frames' of other sites too: each world masks its
	// own.
	cross, missed := p.crossDocs(ctx, t, top, maxMaskedFrames)
	if missed > 0 {
		return nil, fmt.Errorf("%d frame(s) of another site could not be reached to hide their secret fields, so no picture is taken", missed)
	}
	docs := append([]*doc{top}, cross...)
	defer func() {
		// The masks come off whatever happened to the capture.
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, d := range docs {
			_, _ = p.callIn(uctx, t, d, "mask", false)
		}
	}()
	for _, d := range docs {
		if _, err := p.callIn(ctx, t, d, "mask", true); err != nil {
			return nil, fmt.Errorf("secret fields could not be hidden, so no picture is taken: %w", err)
		}
	}
	var shot struct {
		Data []byte `json:"data"`
	}
	// The capture is in the screen's pixels: on a screen of a high density it would come back twice as
	// wide, and every point read off it would be wrong.
	if err := t.Call(ctx, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 80, "captureBeyondViewport": full,
		"clip": map[string]any{"x": x, "y": y, "width": w, "height": h, "scale": 1 / p.pixelRatio(ctx, t)}}, &shot); err != nil {
		return nil, err
	}
	out := &Picture{JPEG: shot.Data, Width: int(math.Round(w)), Height: int(math.Round(h))}
	if ref == "" {
		out.Blocker = p.blocker(ctx, t)
	}
	return out, nil
}

// Wait waits for something on the page, at most timeout, and reports whether it came.
func (p *Model) Wait(ctx context.Context, t *chromium.Tab, what, value string, timeout time.Duration) (bool, error) {
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch what {
	case "load", "idle":
		name := "load"
		if what == "idle" {
			name = "networkIdle"
		}
		err := t.WaitLifecycle(wctx, name)
		if err != nil && wctx.Err() != nil && ctx.Err() == nil {
			return false, nil
		}
		return err == nil, err
	case "text", "gone", "url":
		if value == "" {
			return false, fmt.Errorf("waiting for %s needs a text", what)
		}
	default:
		return false, errors.New("for must be load, idle, text, gone or url")
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		// A document replaced under the check is only a moment to check again.
		ok, err := p.check(wctx, t, what, value)
		if dialog := (chromium.DialogError{}); errors.As(err, &dialog) || errors.Is(err, chromium.ErrClosed) || errors.Is(err, chromium.ErrEnded) {
			return false, err
		}
		if ok {
			return true, nil
		}
		select {
		case <-tick.C:
		case <-wctx.Done():
			return false, ctx.Err()
		}
	}
}

func (p *Model) check(ctx context.Context, t *chromium.Tab, what, value string) (bool, error) {
	switch what {
	case "url":
		raw, err := p.call(ctx, t, "href")
		if err != nil {
			return false, err
		}
		var href string
		_ = json.Unmarshal(raw, &href)
		return strings.Contains(href, value), nil
	case "text":
		raw, err := p.call(ctx, t, "hasText", value)
		if err != nil {
			return false, err
		}
		return string(raw) == "true", nil
	case "gone":
		// A ref, or else a text, that is no longer on the page.
		if isRef(value) {
			d, local, err := p.docOf(ctx, t, value)
			if errors.Is(err, ErrStale) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			raw, err := p.callIn(ctx, t, d, "exists", local)
			if err != nil {
				return false, err
			}
			return string(raw) == "false", nil
		}
		raw, err := p.call(ctx, t, "hasText", value)
		if err != nil {
			return false, err
		}
		return string(raw) == "false", nil
	}
	return false, nil
}

// isRef says s is an element's ref: e<n>, after the refs of the frames it is in (f2e7, f2f1e3).
func isRef(s string) bool {
	i := strings.LastIndexByte(s, 'e')
	if i < 0 || i == len(s)-1 || (i > 0 && !isFrameRef(s[:i])) {
		return false
	}
	for _, c := range s[i+1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// AnswerDialog accepts or dismisses the page's dialog. When an action opened it, the difference is what
// the action and the answer changed together, since the page could not be read between them.
func (p *Model) AnswerDialog(ctx context.Context, t *chromium.Tab, accept bool, text string) (*Result, error) {
	if t.Dialog() == nil {
		return nil, errors.New("no dialog is open on this page")
	}
	before, _ := t.Value(dialogBeforeKey{}).(*dialogBefore)
	t.SetValue(dialogBeforeKey{}, (*dialogBefore)(nil))
	loader, url, files := t.Loader(), t.URL(), p.downloads()
	params := map[string]any{"accept": accept}
	if text != "" {
		params["promptText"] = text
	}
	if err := t.Call(ctx, "Page.handleJavaScriptDialog", params, nil); err != nil {
		return nil, err
	}
	// The answer means the dialog is gone: wait for the event that says so.
	for deadline := time.After(5 * time.Second); t.Dialog() != nil; {
		select {
		case <-t.Wake():
		case <-deadline:
			return nil, errors.New("the dialog did not close")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p.settle(ctx, t, loader)
	res := &Result{URL: t.URL(), Dialog: t.Dialog(), Told: t.Told(), Downloads: p.DownloadsSince(files, 2*time.Second)}
	res.Navigated = t.Loader() != loader || res.URL != url
	if !res.Navigated && res.Dialog == nil && before != nil && before.loader == loader && !t.Closed() {
		res.Diff = diff(before.lines, p.region(ctx, t), 2000)
	}
	return res, nil
}

// pixelRatio is the page's devicePixelRatio, or 1 when it cannot be read.
func (p *Model) pixelRatio(ctx context.Context, t *chromium.Tab) float64 {
	var r struct {
		Result struct {
			Value float64 `json:"value"`
		} `json:"result"`
	}
	if err := t.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "devicePixelRatio", "returnByValue": true}, &r); err != nil {
		return 1
	}
	if r.Result.Value <= 0 {
		return 1
	}
	return r.Result.Value
}
