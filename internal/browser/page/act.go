package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/browser/sensitive"
)

// Step is one action on a page.
type Step struct {
	Action    string
	Ref       string
	ToRef     string
	Text      string
	Keys      string
	Option    string
	Direction string
	Submit    bool
	Paths     []string
	// X and Y are a point of the page's window, in CSS pixels, to act at instead of a ref: for what the
	// outline does not name (a canvas, a map). The element found there is classified and hit-tested as a
	// ref's would be.
	X, Y *float64
	// Open lets a step type into a password or card field of the page itself: on this machine it is the
	// developer's own form, with the developer's test account.
	Open bool
}

// MaxTypeText bounds what one type action inserts.
const MaxTypeText = 10000

// needsRef lists the actions that act on an element.
var needsRef = map[string]bool{"click": true, "double_click": true, "right_click": true, "hover": true, "type": true,
	"select": true, "check": true, "uncheck": true, "drag": true, "upload": true}

type box struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

func (b box) centre() point { return point{X: b.X + b.W/2, Y: b.Y + b.H/2} }

type point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Element is what an action lands on.
type Element struct {
	Role       string `json:"role"`
	Name       string `json:"name"`
	Href       string `json:"href"`
	Secret     bool   `json:"secret"`
	SecretKind string `json:"secret_kind"`
	Disabled   bool   `json:"disabled"`
	Checked    bool   `json:"checked"`
	File       bool   `json:"file"`
}

type prepared struct {
	Box     box     `json:"box"`
	Element Element `json:"element"`
}

// Target is where a step would act, and what it would do to the person there.
type Target struct {
	Element
	// Ref is the element acted on, when the step named a point, the focus or a label rather than it.
	Ref string
	// Kinds are the consequences a person must agree to, as package sensitive names them, and Form the
	// site that the form it sends goes to.
	Kinds []string
	Form  string

	d      *doc
	local  string
	at     point
	size   box
	upload string // how the file input was found from the ref, "" when none was
}

// Result is what an action did.
type Result struct {
	Target Target
	// Navigated says the page is another one than before, and URL which.
	Navigated bool
	URL       string
	NewTabs   []string
	Dialog    *chromium.Dialog
	// Told are the page's messages that were answered for it.
	Told             []chromium.Dialog
	Errors, Warnings int
	Downloads        []Download
	// Unchanged says a box was already as it should be.
	Unchanged bool
	Scroll    *Moved
	// Uploaded are the files the page took; Cleared says it emptied the field again, as pages do that
	// send a file at once.
	Uploaded []string
	Cleared  bool
	// Found is the element a scroll to a text stopped at.
	Found string
	// Diff are the lines of the outline that came (+) and went (-).
	Diff string
}

// Moved is how far a scroll went.
type Moved struct {
	By    float64
	AtEnd bool
	Pane  string // the pane's ref, or "" for the window
	// Below is how many screens are left under what shows.
	Below float64
}

// prepare brings the element into view and measures it, in the tab's viewport.
func (p *Model) prepare(ctx context.Context, t *chromium.Tab, d *doc, ref string) (*prepared, error) {
	return p.measureIn(ctx, t, d, ref, "prepare")
}

// measureIn runs prepare or measure (the same without scrolling) in the element's document, and
// moves its box into the tab's viewport.
func (p *Model) measureIn(ctx context.Context, t *chromium.Tab, d *doc, ref, fn string) (*prepared, error) {
	raw, err := p.callIn(ctx, t, d, fn, ref)
	if err != nil {
		return nil, err
	}
	if err := checkScript(raw); err != nil {
		return nil, err
	}
	var pr prepared
	if err := json.Unmarshal(raw, &pr); err != nil {
		return nil, err
	}
	if d.parent != nil {
		// Scrolling inside a frame can scroll the page around it too.
		if err := p.reoffset(ctx, t, d); err != nil {
			return nil, err
		}
		pr.Box.X += d.off.X
		pr.Box.Y += d.off.Y
	}
	return &pr, nil
}

// SecretError refuses to type into a field that is the person's.
type SecretError struct{ Kind string }

func (e SecretError) Error() string {
	return "this is a " + strings.ReplaceAll(orDefault(e.Kind, "password"), "_", " ") + " field, and only the person fills it in. " +
		"Show them the page with BrowserOpen(window: true) and ask them to do it, or ask them to sign in"
}

// Look finds where a step would act and says what it would do, without doing it. The element may be
// scrolled into view for it.
func (p *Model) Look(ctx context.Context, t *chromium.Tab, s Step) (*Target, error) {
	if err := check(s); err != nil {
		return nil, err
	}
	to := &Target{d: top, local: s.Ref}
	var err error
	measure := "prepare"
	switch {
	case s.X != nil:
		w, h := p.size(ctx, t)
		to.at = point{X: *s.X, Y: *s.Y}
		if to.at.X < 0 || to.at.Y < 0 || to.at.X >= w || to.at.Y >= h {
			return nil, fmt.Errorf("x and y must be inside the page's window, %.0fx%.0f", w, h)
		}
		if to.d, to.local, err = p.atPoint(ctx, t, to.at); err != nil {
			return nil, err
		}
		measure = "measure"
	case s.Action == "press" && s.Ref == "":
		if to.d, to.local, err = p.focused(ctx, t); err != nil {
			return nil, err
		}
		measure = "measure"
	case s.Ref != "":
		if to.d, to.local, err = p.docOf(ctx, t, s.Ref); err != nil {
			return nil, err
		}
		if to.local == "" && (s.Action != "scroll" || s.Direction != "") {
			// The frame's own ref: bringing it into view (docOf did) is all a frame takes.
			return nil, fmt.Errorf("%s is a frame; act on an element inside it", s.Ref)
		}
		if s.Action == "scroll" && s.Direction != "" {
			measure = "measure" // the pane is scrolled where it is, not first brought to the middle
		}
	}
	if s.Action == "upload" {
		found, err := p.fileTarget(ctx, t, to.d, to.local)
		if err != nil {
			return nil, err
		}
		if found.Ref != "" {
			// Files are set on the input, never clicked into it: a hidden one (0x0, visibility: hidden, as
			// sites keep theirs) takes them as well as a shown one, and is not scrolled to.
			to.local, to.upload, measure = found.Ref, found.How, "measure"
		}
	}
	if to.local == "" {
		return to, nil
	}
	pr, err := p.measureIn(ctx, t, to.d, to.local, measure)
	if err != nil {
		return nil, err
	}
	to.Element, to.size = pr.Element, pr.Box
	if to.local != s.Ref {
		to.Ref = to.local
	}
	if s.X == nil {
		to.at = pr.Box.centre()
		if s.Action != "scroll" && s.Action != "press" && to.upload == "" && (pr.Box.W < 1 || pr.Box.H < 1) {
			return nil, fmt.Errorf("%s has no size on the page; it cannot be acted on", s.Ref)
		}
	}
	keys, _ := parseKeys(s.Keys)
	if to.Secret && !(s.Open && to.d.parent == nil) && (s.Action == "type" || s.Action == "select" || s.Action == "press" && keys.printable()) {
		return nil, SecretError{to.SecretKind}
	}
	// Enter with any modifier held counts as Enter: Chromium submits a form on Shift, Ctrl, Alt or
	// Meta+Enter as on Enter alone. The page is told the kind, not the action: only Enter submits, and a
	// Tab pressed in a field of a form does not.
	kind := s.Action
	if kind == "press" && keys.key.Key != "Enter" {
		kind = "keys"
	}
	raw, err := p.callIn(ctx, t, to.d, "evidence", to.local, kind, s.Submit)
	if err != nil {
		return nil, err
	}
	if err := checkScript(raw); err != nil {
		return nil, err
	}
	var ev sensitive.Evidence
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, err
	}
	to.Kinds = sensitive.Classify(kind, ev, s.Submit)
	to.Form = ev.FormAction
	return to, nil
}

// Act does what Look found, as real input, and reports what changed.
func (p *Model) Act(ctx context.Context, t *chromium.Tab, s Step, to *Target) (*Result, error) {
	res := &Result{}
	var before []string
	if to.local != "" {
		before = p.region(ctx, t)
	}
	loader, url := t.Loader(), t.URL()
	logs, files := p.Mark(t), p.downloads()
	t.Told()
	open := map[string]bool{}
	for _, x := range t.Browser.Tabs() {
		open[x.ID] = true
	}
	if err := p.dispatch(ctx, t, s, to, res); err != nil {
		return nil, err
	}
	p.settle(ctx, t, loader)
	res.Target = *to
	res.URL = t.URL()
	res.Navigated = t.Loader() != loader || res.URL != url
	for _, x := range t.Browser.Tabs() {
		if !open[x.ID] {
			res.NewTabs = append(res.NewTabs, x.ID)
		}
	}
	if res.Dialog = t.Dialog(); res.Dialog != nil && to.local != "" {
		// The page cannot be read while the dialog is open; what the action and the answer change
		// together is told when the dialog is answered, against the page as it was before.
		t.SetValue(dialogBeforeKey{}, &dialogBefore{loader: loader, lines: before})
	}
	res.Told = t.Told()
	res.Errors, res.Warnings = p.LogCounts(t, logs)
	res.Downloads = p.DownloadsSince(files, 2*time.Second)
	if to.local != "" && !res.Navigated && res.Dialog == nil && !t.Closed() {
		res.Diff = diff(before, p.region(ctx, t), 2000)
	}
	return res, nil
}

// dialogBeforeKey keeps, among a tab's values, the outline from before the action that opened the
// dialog now open.
type dialogBeforeKey struct{}

type dialogBefore struct {
	loader string
	lines  []string
}

// atPoint is the element a click at pt would act on, and its document: into frames of other sites
// as the point leads.
func (p *Model) atPoint(ctx context.Context, t *chromium.Tab, pt point) (*doc, string, error) {
	d := top
	x, y := pt.X, pt.Y
	for depth := 0; ; depth++ {
		raw, err := p.callIn(ctx, t, d, "elementAt", x, y)
		if err != nil {
			return nil, "", err
		}
		if err := checkScript(raw); err != nil {
			return nil, "", err
		}
		var r struct {
			Ref   string  `json:"ref"`
			Frame string  `json:"frame"`
			X     float64 `json:"x"`
			Y     float64 `json:"y"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, "", err
		}
		if r.Frame == "" || depth >= maxFrameDepth {
			if r.Ref == "" {
				return nil, "", fmt.Errorf("nothing that can be acted on is at that point")
			}
			return d, r.Ref, nil
		}
		if d, err = p.child(ctx, t, d, r.Frame, false); err != nil {
			return nil, "", err
		}
		x, y = r.X, r.Y
	}
}

// focused is the element with the focus and its document, through frames of other sites.
func (p *Model) focused(ctx context.Context, t *chromium.Tab) (*doc, string, error) {
	d := top
	for depth := 0; ; depth++ {
		raw, err := p.callIn(ctx, t, d, "focusedRef")
		if err != nil {
			return nil, "", err
		}
		var r struct {
			Ref   string `json:"ref"`
			Frame string `json:"frame"`
		}
		_ = json.Unmarshal(raw, &r)
		if r.Frame == "" || depth >= maxFrameDepth {
			return d, r.Ref, nil
		}
		if d, err = p.child(ctx, t, d, r.Frame, false); err != nil {
			return nil, "", err
		}
	}
}

// region is the page's outline for an action's difference, the frames of other sites spliced in.
func (p *Model) region(ctx context.Context, t *chromium.Tab) []string {
	return p.regionIn(ctx, t, top, 0)
}

func (p *Model) regionIn(ctx context.Context, t *chromium.Tab, d *doc, depth int) []string {
	raw, err := p.callIn(ctx, t, d, "region")
	if err != nil {
		return nil
	}
	var r struct {
		Lines  []string `json:"lines"`
		Frames []struct {
			Ref   string `json:"ref"`
			Line  int    `json:"line"`
			Depth int    `json:"depth"`
		} `json:"frames"`
	}
	if json.Unmarshal(raw, &r) != nil || len(r.Frames) == 0 || depth >= maxFrameDepth {
		return r.Lines
	}
	under := map[int][]string{}
	for i, f := range r.Frames {
		if i >= maxCrossFrames {
			break
		}
		c, err := p.child(ctx, t, d, f.Ref, false)
		if err != nil {
			continue
		}
		under[f.Line] = indent(p.regionIn(ctx, t, c, depth+1), f.Depth+1)
	}
	out := make([]string, 0, len(r.Lines))
	for i, l := range r.Lines {
		out = append(out, l)
		out = append(out, under[i]...)
	}
	return out
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func check(s Step) error {
	switch s.Action {
	case "click", "double_click", "right_click", "hover", "check", "uncheck":
	case "type":
		if len([]rune(s.Text)) > MaxTypeText {
			return fmt.Errorf("type takes at most %d characters", MaxTypeText)
		}
	case "press":
		if _, err := parseKeys(s.Keys); err != nil {
			return err
		}
	case "select":
		if s.Option == "" {
			return errors.New("select needs the option's label")
		}
	case "scroll":
		switch s.Direction {
		case "", "up", "down", "left", "right":
		default:
			return errors.New("direction is up, down, left or right")
		}
		if s.Ref == "" && s.Direction == "" && strings.TrimSpace(s.Text) == "" {
			return errors.New("scroll needs a ref, a direction (up, down, left, right) or a text to find")
		}
	case "drag":
		if s.ToRef == "" {
			return errors.New("drag needs to_ref")
		}
	case "upload":
		if len(s.Paths) == 0 {
			return errors.New("upload needs paths")
		}
	default:
		return fmt.Errorf("there is no action %q", s.Action)
	}
	if (s.X == nil) != (s.Y == nil) {
		return errors.New("a point needs both x and y")
	}
	if s.X != nil {
		switch s.Action {
		case "click", "double_click", "right_click", "hover":
		default:
			return errors.New("only click, double_click, right_click and hover act at a point")
		}
		if s.Ref != "" {
			return errors.New("give a point or a ref, not both")
		}
		return nil
	}
	if needsRef[s.Action] && s.Ref == "" {
		return fmt.Errorf("%s needs a ref from the outline", s.Action)
	}
	return nil
}

func (p *Model) mouse(ctx context.Context, t *chromium.Tab, typ string, pt point, button string, clicks int) error {
	params := map[string]any{"type": typ, "x": pt.X, "y": pt.Y}
	if typ != "mouseMoved" {
		params["button"] = button
		params["clickCount"] = clicks
		if typ == "mousePressed" {
			params["buttons"] = map[string]int{"left": 1, "right": 2}[button]
		}
	}
	return t.Input(ctx, "Input.dispatchMouseEvent", params)
}

// reach moves the mouse to the point and, for an element in a frame of another site, waits until
// the frame's page sees the pointer over it. Right after a screenshot Chromium routes input at such a frame to the
// page around it for a moment: the press would focus the frame and do nothing in it (measured on
// the pinned build: 12 clicks of 12 lost after a screenshot, none after a second's pause). The
// tab's own elements are reached at once and not asked about.
func (p *Model) reach(ctx context.Context, t *chromium.Tab, d *doc, ref string, pt point) error {
	for attempt := 0; ; attempt++ {
		if err := p.mouse(ctx, t, "mouseMoved", pt, "", 0); err != nil {
			return err
		}
		if d.parent == nil || ref == "" || attempt >= 20 {
			return nil
		}
		raw, err := p.callIn(ctx, t, d, "hovered", ref)
		if err != nil {
			return err
		}
		var h struct {
			Hovered bool `json:"hovered"`
		}
		if json.Unmarshal(raw, &h) == nil && h.Hovered {
			return nil
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// click presses the button at a point, the pointer brought there first.
func (p *Model) click(ctx context.Context, t *chromium.Tab, d *doc, ref string, pt point, button string, count int) error {
	if err := p.reach(ctx, t, d, ref, pt); err != nil {
		return err
	}
	for i := 1; i <= count && t.Dialog() == nil; i++ {
		if err := p.mouse(ctx, t, "mousePressed", pt, button, i); err != nil {
			return err
		}
		if err := p.mouse(ctx, t, "mouseReleased", pt, button, i); err != nil {
			return err
		}
	}
	return nil
}

// covered refuses a click whose point another element covers: clicking it would act on something
// the snapshot did not name, which is how a page steers an agent's click. When another point of the
// element is free, that point is returned to click instead. An element in a frame is checked in its
// frame, and the frame in the page around it, since a page can cover a frame as it can an element.
func (p *Model) covered(ctx context.Context, t *chromium.Tab, d *doc, ref string, pt point) (point, error) {
	raw, err := p.callIn(ctx, t, d, "hit", ref, pt.X-d.off.X, pt.Y-d.off.Y)
	if err != nil {
		return pt, err
	}
	if err := checkScript(raw); err != nil {
		return pt, err
	}
	var h struct {
		OK        bool     `json:"ok"`
		CoveredBy string   `json:"covered_by"`
		CoverRef  string   `json:"covered_ref"`
		X         *float64 `json:"x"`
		Y         *float64 `json:"y"`
	}
	_ = json.Unmarshal(raw, &h)
	if !h.OK {
		return pt, p.coveredErr(ctx, t, ref, h.CoveredBy, h.CoverRef)
	}
	if h.X != nil && h.Y != nil {
		pt = point{X: *h.X + d.off.X, Y: *h.Y + d.off.Y}
	}
	for c := d; c.parent != nil; c = c.parent {
		par := c.parent
		raw, err := p.callIn(ctx, t, par, "hitFrame", c.prefix, pt.X-par.off.X, pt.Y-par.off.Y)
		if err != nil {
			return pt, err
		}
		if err := checkScript(raw); err != nil {
			return pt, err
		}
		h.OK, h.CoveredBy, h.CoverRef = false, "", ""
		_ = json.Unmarshal(raw, &h)
		if !h.OK {
			return pt, p.coveredErr(ctx, t, ref, h.CoveredBy, h.CoverRef)
		}
	}
	return pt, nil
}

// coveredErr names what covers ref, by its ref too, and the page's popup when there is one: an agent
// told only "covered" clicked again, or read the page, and never closed the box in its way.
func (p *Model) coveredErr(ctx context.Context, t *chromium.Tab, ref, by, byRef string) error {
	what := orDefault(by, "something else")
	if byRef != "" {
		what += " [ref=" + byRef + "]"
	}
	msg := fmt.Sprintf("%s is covered by %s where it would be clicked; deal with that first", ref, what)
	if b := p.blocker(ctx, t); b != nil {
		msg += ". " + b.String()
	}
	return errors.New(msg)
}

func (p *Model) press(ctx context.Context, t *chromium.Tab, c chord) error {
	for _, m := range c.mods {
		k := modifiers[m].key
		if err := t.Input(ctx, "Input.dispatchKeyEvent", map[string]any{"type": "rawKeyDown", "key": k.Key, "code": k.Code,
			"windowsVirtualKeyCode": k.KeyCode, "modifiers": c.modBits}); err != nil {
			return err
		}
	}
	down := map[string]any{"type": "rawKeyDown", "key": c.key.Key, "code": c.key.Code, "windowsVirtualKeyCode": c.key.KeyCode,
		"modifiers": c.modBits}
	if c.key.Text != "" {
		down["type"] = "keyDown"
		down["text"] = c.key.Text
		down["unmodifiedText"] = c.key.Text
	}
	if err := t.Input(ctx, "Input.dispatchKeyEvent", down); err != nil {
		return err
	}
	if err := t.Input(ctx, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": c.key.Key, "code": c.key.Code,
		"windowsVirtualKeyCode": c.key.KeyCode, "modifiers": c.modBits}); err != nil {
		return err
	}
	for i := len(c.mods) - 1; i >= 0; i-- {
		k := modifiers[c.mods[i]].key
		if err := t.Input(ctx, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": k.Key, "code": k.Code,
			"windowsVirtualKeyCode": k.KeyCode}); err != nil {
			return err
		}
	}
	return nil
}

func (p *Model) dispatch(ctx context.Context, t *chromium.Tab, s Step, to *Target, res *Result) error {
	d, ref := to.d, to.local
	if to.Disabled && s.Action != "scroll" && s.Action != "hover" && s.Action != "press" {
		return fmt.Errorf("%s is disabled", ref)
	}
	click := func(button string, count int) error {
		at, err := p.covered(ctx, t, d, ref, to.at)
		if err != nil {
			return err
		}
		to.at = at
		return p.click(ctx, t, d, ref, at, button, count)
	}
	run := func(fn string, args ...any) error {
		raw, err := p.callIn(ctx, t, d, fn, args...)
		if err != nil {
			return err
		}
		return checkScript(raw)
	}
	switch s.Action {
	case "click":
		return click("left", 1)
	case "double_click":
		return click("left", 2)
	case "right_click":
		return click("right", 1)
	case "hover":
		return p.reach(ctx, t, d, ref, to.at)
	case "check", "uncheck":
		if to.Checked == (s.Action == "check") {
			res.Unchanged = true
			return nil
		}
		return click("left", 1)
	case "type":
		// Focused by a real click where the field can be clicked, so the page sees what a person's
		// typing makes it see; then its content is selected and replaced.
		if at, err := p.covered(ctx, t, d, ref, to.at); err == nil {
			if err := p.click(ctx, t, d, ref, at, "left", 1); err != nil {
				return err
			}
		}
		if err := run("selectAll", ref); err != nil {
			return err
		}
		if s.Text == "" {
			if err := p.press(ctx, t, chord{key: named["Delete"]}); err != nil {
				return err
			}
		} else if err := t.Input(ctx, "Input.insertText", map[string]any{"text": s.Text}); err != nil {
			return err
		}
		if s.Submit {
			return p.press(ctx, t, chord{key: named["Enter"]})
		}
		return nil
	case "press":
		c, _ := parseKeys(s.Keys)
		if s.Ref != "" {
			if err := run("focus", ref); err != nil {
				return err
			}
		}
		return p.press(ctx, t, c)
	case "select":
		return run("selectOption", ref, s.Option)
	case "scroll":
		return p.scroll(ctx, t, s, d, ref, res)
	case "drag":
		td, tref, err := p.docOf(ctx, t, s.ToRef)
		if err != nil {
			return err
		}
		end, err := p.prepare(ctx, t, td, tref)
		if err != nil {
			return err
		}
		// The source may have scrolled out while the target came in: measured again.
		from, err := p.prepare(ctx, t, d, ref)
		if err != nil {
			return err
		}
		a, b := from.Box.centre(), end.Box.centre()
		if err := p.mouse(ctx, t, "mouseMoved", a, "", 0); err != nil {
			return err
		}
		if err := p.mouse(ctx, t, "mousePressed", a, "left", 1); err != nil {
			return err
		}
		for i := 1; i <= 10; i++ {
			f := float64(i) / 10
			if err := t.Call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": a.X + (b.X-a.X)*f,
				"y": a.Y + (b.Y-a.Y)*f, "button": "left", "buttons": 1}, nil); err != nil {
				return err
			}
		}
		return p.mouse(ctx, t, "mouseReleased", b, "left", 1)
	case "upload":
		if to.upload != "" {
			obj, err := p.object(ctx, t, d, "element", ref)
			if err != nil {
				return err
			}
			return p.attach(ctx, t, d, obj, s.Paths, res)
		}
		// Not a file input and none found near it: a button that opens the page's chooser, from an input
		// made on the fly or kept elsewhere. The click opens it and the files go to the input the chooser
		// belongs to, which the browser names.
		return p.attachByChooser(ctx, t, d, ref, s.Paths, res, func() error { return click("left", 1) })
	}
	return fmt.Errorf("there is no action %q", s.Action)
}

// scroll moves the page: an element into view (Look did it already), the pane that scrolls an element
// by most of its height or width, the window by most of a screen, or the page to the first text that
// holds a phrase. It turns the mouse wheel; a pane that does not move for the wheel is scrolled by the
// script. What moved, and by how much, is said, so a wheel that moved nothing (a list that scrolls in a
// pane of its own elsewhere) does not pass for a scroll.
func (p *Model) scroll(ctx context.Context, t *chromium.Tab, s Step, d *doc, ref string, res *Result) error {
	if s.Direction == "" {
		if ref != "" {
			return nil
		}
		return p.scrollToText(ctx, t, s.Text, res)
	}
	if ref != "" {
		return p.scrollPane(ctx, t, d, ref, s.Direction, res)
	}
	before := p.scrolled(ctx, t)
	w, h := p.size(ctx, t)
	dx, dy := wheelDelta(s.Direction, w, h)
	if err := p.wheel(ctx, t, point{X: w / 2, Y: h / 2}, dx, dy); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	if after := p.scrolled(ctx, t); before != nil && after != nil && dy != 0 {
		res.Scroll = &Moved{Pane: after.Pane, Below: after.Below, AtEnd: dy > 0 && after.Below < 0.05 || dy < 0 && after.Above < 0.05}
		if before.Pane == after.Pane {
			res.Scroll.By = after.Top - before.Top
		}
	}
	return nil
}

func (p *Model) scrolled(ctx context.Context, t *chromium.Tab) *Scrolled {
	raw, err := p.call(ctx, t, "scrollState")
	var st Scrolled
	if err != nil || json.Unmarshal(raw, &st) != nil {
		return nil
	}
	return &st
}

// wheelDelta is most of a view in the direction: 80 %, so a line cut at the edge shows again.
func wheelDelta(direction string, w, h float64) (float64, float64) {
	switch direction {
	case "up":
		return 0, -h * 0.8
	case "left":
		return -w * 0.8, 0
	case "right":
		return w * 0.8, 0
	}
	return 0, h * 0.8
}

func (p *Model) wheel(ctx context.Context, t *chromium.Tab, at point, dx, dy float64) error {
	return t.Call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": at.X, "y": at.Y,
		"deltaX": dx, "deltaY": dy}, nil)
}

type paneInfo struct {
	Window bool    `json:"window"`
	Ref    string  `json:"ref"`
	Box    box     `json:"box"`
	Top    float64 `json:"top"`
	Left   float64 `json:"left"`
	Height float64 `json:"height"`
	Width  float64 `json:"width"`
	ViewH  float64 `json:"view_h"`
	ViewW  float64 `json:"view_w"`
}

func (p *Model) pane(ctx context.Context, t *chromium.Tab, d *doc, ref string, horizontal bool) (*paneInfo, error) {
	raw, err := p.callIn(ctx, t, d, "scrollInfo", ref, horizontal)
	if err != nil {
		return nil, err
	}
	if err := checkScript(raw); err != nil {
		return nil, err
	}
	var pi paneInfo
	return &pi, json.Unmarshal(raw, &pi)
}

// scrollPane scrolls the pane an element is in (a list, a sidebar, a table that scrolls of its own),
// or the window when nothing inside the page scrolls it.
func (p *Model) scrollPane(ctx context.Context, t *chromium.Tab, d *doc, ref, direction string, res *Result) error {
	horizontal := direction == "left" || direction == "right"
	before, err := p.pane(ctx, t, d, ref, horizontal)
	if err != nil {
		return err
	}
	w, h := p.size(ctx, t)
	at := point{X: w / 2, Y: h / 2}
	if !before.Window {
		if err := p.reoffset(ctx, t, d); err != nil {
			return err
		}
		at = point{X: d.off.X + before.Box.X + before.Box.W/2, Y: d.off.Y + before.Box.Y + before.Box.H/2}
		w, h = before.ViewW, before.ViewH
	}
	dx, dy := wheelDelta(direction, w, h)
	if err := p.wheel(ctx, t, at, dx, dy); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	after, err := p.pane(ctx, t, d, ref, horizontal)
	if err != nil {
		return err
	}
	moved := func() float64 {
		if horizontal {
			return after.Left - before.Left
		}
		return after.Top - before.Top
	}
	if moved() == 0 && !before.Window && before.Ref != "" {
		// A pane whose page stops the wheel (or hands it to the page around it) still scrolls.
		if raw, err := p.callIn(ctx, t, d, "scrollBy", before.Ref, dx, dy); err == nil && checkScript(raw) == nil {
			if a, err := p.pane(ctx, t, d, ref, horizontal); err == nil {
				after = a
			}
		}
	}
	atEnd := after.Top+after.ViewH >= after.Height-1
	switch direction {
	case "up":
		atEnd = after.Top <= 0
	case "left":
		atEnd = after.Left <= 0
	case "right":
		atEnd = after.Left+after.ViewW >= after.Width-1
	}
	res.Scroll = &Moved{By: moved(), AtEnd: atEnd, Pane: before.Ref}
	if after.ViewH > 0 {
		res.Scroll.Below = max(0, (after.Height-after.Top-after.ViewH)/after.ViewH)
	}
	return nil
}

// scrollToText brings the first text holding the phrase into view: the page's own first, then its
// frames of other sites.
func (p *Model) scrollToText(ctx context.Context, t *chromium.Tab, text string, res *Result) error {
	cross, _ := p.crossDocs(ctx, t, top, maxCrossFrames)
	for _, d := range append([]*doc{top}, cross...) {
		raw, err := p.callIn(ctx, t, d, "scrollToText", text)
		if err != nil {
			continue
		}
		var r struct {
			Found bool   `json:"found"`
			Ref   string `json:"ref"`
		}
		if json.Unmarshal(raw, &r) == nil && r.Found {
			res.Found = r.Ref
			return nil
		}
	}
	return fmt.Errorf("no visible text on the page holds %q", text)
}

// settle gives an action's consequences a moment to show: a navigation it started is waited for to its
// load, at most 10 s, anything else for a part of a second.
func (p *Model) settle(ctx context.Context, t *chromium.Tab, loader string) {
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) && t.Loader() == loader && t.Dialog() == nil && !t.Closed() {
		select {
		case <-t.Wake():
		case <-time.After(time.Until(deadline)):
		case <-ctx.Done():
			return
		}
	}
	if t.Loader() != loader && t.Dialog() == nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		t.Arrived(ctx)
	}
}

// diff is what an action changed near its element: lines that appeared (+) and went (-), at most
// limit bytes.
func diff(before, after []string, limit int) string {
	before, after = unfocused(before), unfocused(after)
	seen := map[string]int{}
	for _, l := range before {
		seen[l]++
	}
	var out []string
	for _, l := range after {
		if seen[l] > 0 {
			seen[l]--
			continue
		}
		out = append(out, "+ "+strings.TrimLeft(l, " "))
	}
	for _, l := range before {
		if seen[l] > 0 {
			seen[l]--
			out = append(out, "- "+strings.TrimLeft(l, " "))
		}
	}
	var b strings.Builder
	for _, l := range out {
		if b.Len()+len(l)+1 > limit {
			b.WriteString("… (more changed; read the outline)\n")
			break
		}
		b.WriteString(l + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// unfocused drops the focus marker: where the focus went is the least of what an action changed,
// and every click moves it.
func unfocused(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.Replace(l, " [focused]", "", 1)
	}
	return out
}
