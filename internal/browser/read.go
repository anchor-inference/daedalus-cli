package browser

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/browser/page"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

// reading is a call of BrowserRead.
type reading struct {
	what, ref, find, id string
	all, full           bool
}

func (t *toolbox) prepareRead(a args) (*hands.Prepared, error) {
	q := reading{what: a.str("what", "action"), ref: a.ref("ref"), find: a.str("find", "query", "text", "selector"), id: a.str("id", "request"), all: a.yes("all"), full: a.yes("full_page", "fullPage", "full")}
	if q.what == "" {
		switch {
		case q.id != "":
			q.what = "network"
		case q.find != "":
			q.what = "find"
		default:
			q.what = "outline"
		}
	}
	switch q.what {
	case "screenshot", "image":
		q.what = "picture"
	case "snapshot":
		q.what = "outline"
	case "logs":
		q.what = "console"
	}
	switch {
	case !slices.Contains(reads, q.what):
		return nil, fmt.Errorf("what is one of %s", strings.Join(reads, ", "))
	case q.what == "find" && q.find == "":
		return nil, errors.New("find is missing: the text to look for")
	case q.what == "element" && q.ref == "" && q.find == "":
		return nil, errors.New("give the element's ref, or a CSS selector in find")
	}
	_, tab, err := t.tab(a.str("tab"))
	if err != nil {
		return nil, err
	}
	p := &hands.Prepared{Call: permission.Call{ReadOnly: true}, Text: strings.TrimSpace(q.what + " " + cmp.Or(q.find, q.ref, q.id))}
	if q.what != "tabs" {
		p.Call.Sites = sites(tab)
	}
	p.Run = func(ctx context.Context) hands.Result {
		return t.do(ctx, func(ctx context.Context) (hands.Result, error) { return t.read(ctx, tab, q) })
	}
	return p, nil
}

func (t *toolbox) read(ctx context.Context, tab *chromium.Tab, q reading) (hands.Result, error) {
	r := t.browser()
	if r == nil {
		return hands.Result{}, errNoPage
	}
	answer := func(what, text string, notes ...string) (hands.Result, error) {
		return hands.Result{Text: t.titled(r, tab, notes) + "\n" + t.fenced(what, text)}, nil
	}
	popup := func(b *page.Blocker) []string {
		if b == nil {
			return nil
		}
		return []string{b.String() + "."}
	}
	switch q.what {
	case "outline":
		if q.ref == "" {
			return t.outline(ctx, r, tab, nil), nil
		}
		s, err := r.page.Snapshot(ctx, tab, q.ref, page.MaxChars, "")
		if err != nil {
			return hands.Result{}, err
		}
		return answer("outline of "+q.ref, s.Text)
	case "text":
		s, err := r.page.Text(ctx, tab, q.ref, page.MaxChars)
		if err != nil {
			return hands.Result{}, err
		}
		return answer("text", s.Text, popup(s.Blocker)...)
	case "find":
		f, err := r.page.Find(ctx, tab, q.find, false, false, page.DefaultFindMatches)
		if err != nil {
			return hands.Result{}, err
		}
		if f.Total == 0 {
			return hands.Result{Text: t.titled(r, tab, []string{quoted(q.find, 100) + " is not in the page's visible text."})}, nil
		}
		return answer("matches", f.Text)
	case "picture":
		shot, err := r.page.Screenshot(ctx, tab, q.ref, q.full)
		if err != nil {
			return hands.Result{}, err
		}
		image, size, err := picture(shot)
		if err != nil {
			return hands.Result{}, err
		}
		notes := append([]string{"A picture of it, " + size + ". If you see none here, your model takes no pictures: read the outline instead."}, popup(shot.Blocker)...)
		return hands.Result{Text: t.titled(r, tab, notes), Images: []engine.Content{image}}, nil
	case "console":
		return t.console(r, tab, q.all)
	case "network":
		return t.network(ctx, r, tab, q)
	case "element":
		found, err := r.page.Inspect(ctx, tab, q.ref, q.find, 4000)
		if err != nil {
			return hands.Result{}, err
		}
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(found); err != nil {
			return hands.Result{}, err
		}
		return answer("element", strings.TrimSpace(b.String()))
	}
	var b strings.Builder
	for _, x := range r.Tabs() {
		mark := ""
		if x == r.Active() {
			mark = " (in front)"
		}
		fmt.Fprintf(&b, "%s%s  %s  %s\n", x.ID, mark, short(x.Title(), 80), page.RedactURL(x.URL()))
	}
	for _, d := range downloaded(r.page.Files()) {
		b.WriteString(d + "\n")
	}
	n := len(r.Tabs())
	head := fmt.Sprintf("%d tabs", n)
	if n == 1 {
		head = "1 tab"
	}
	return hands.Result{Text: head + "\n" + t.fenced("tabs", strings.TrimSpace(b.String()))}, nil
}

// consoleKey and networkKey keep, with a tab, up to where it was read.
type consoleKey struct{}
type networkKey struct{}

func since(tab *chromium.Tab, key any) int64 {
	n, _ := tab.Value(key).(int64)
	return n
}

func logLine(l page.LogEntry) string {
	s := l.Level + ": " + l.Text
	if l.URL != "" {
		s += " (" + l.URL
		if l.Line > 0 {
			s += fmt.Sprintf(":%d", l.Line)
		}
		s += ")"
	}
	if l.Count > 1 {
		s += fmt.Sprintf(" ×%d", l.Count)
	}
	return s
}

func (t *toolbox) console(r *running, tab *chromium.Tab, all bool) (hands.Result, error) {
	after := since(tab, consoleKey{})
	if all {
		after = 0
	}
	logs, err := r.page.Logs(tab, after, "", page.LogsMax)
	if err != nil {
		return hands.Result{}, err
	}
	tab.SetValue(consoleKey{}, logs.Last)
	if len(logs.Entries) == 0 {
		none := "Its console is empty."
		if after > 0 {
			none = "Nothing new is in its console."
		}
		return hands.Result{Text: t.titled(r, tab, []string{none})}, nil
	}
	var lines, notes []string
	for _, l := range logs.Entries {
		lines = append(lines, logLine(l))
	}
	if logs.More > 0 {
		notes = append(notes, fmt.Sprintf("%d more are there; the same call gives them.", logs.More))
	}
	return hands.Result{Text: t.titled(r, tab, notes) + "\n" + t.fenced("console", strings.Join(lines, "\n"))}, nil
}

func (t *toolbox) network(ctx context.Context, r *running, tab *chromium.Tab, q reading) (hands.Result, error) {
	if q.id != "" {
		d, err := r.page.Request(ctx, tab, q.id, true, 50_000)
		if err != nil {
			return hands.Result{}, err
		}
		lines := []string{requestLine(d.Request), "", "Request headers"}
		for _, h := range d.Request.RequestHeaders {
			lines = append(lines, h.Name+": "+h.Value)
		}
		lines = append(lines, "", "Response headers")
		for _, h := range d.Request.ResponseHeaders {
			lines = append(lines, h.Name+": "+h.Value)
		}
		switch {
		case d.Body != nil:
			lines = append(lines, "", "Body", *d.Body)
			if d.Truncated {
				lines = append(lines, "(cut here)")
			}
		case d.BodyError != "":
			lines = append(lines, "", "Body: "+d.BodyError)
		}
		return hands.Result{Text: t.titled(r, tab, nil) + "\n" + t.fenced("request", strings.Join(lines, "\n"))}, nil
	}
	after := since(tab, networkKey{})
	f := page.NetworkFilter{Contains: q.find}
	if q.all {
		after = 0
	} else if q.find == "" {
		f.Types = []string{"document", "api"}
	}
	list, err := r.page.Network(tab, after, f, 100)
	if err != nil {
		return hands.Result{}, err
	}
	requests := list.Requests
	if len(f.Types) > 0 {
		// What failed is of interest whatever it is.
		bad, err := r.page.Network(tab, after, page.NetworkFilter{Failed: true}, 50)
		if err != nil {
			return hands.Result{}, err
		}
		for _, b := range bad.Requests {
			if !slices.ContainsFunc(requests, func(x *page.Request) bool { return x.Seq == b.Seq }) {
				requests = append(requests, b)
			}
		}
		slices.SortFunc(requests, func(a, b *page.Request) int { return cmp.Compare(a.Seq, b.Seq) })
	}
	tab.SetValue(networkKey{}, list.Last)
	if len(requests) == 0 {
		none := "It asked for nothing new but files. `all` lists everything."
		if q.all || q.find != "" {
			none = "There is no such request."
		}
		return hands.Result{Text: t.titled(r, tab, []string{none})}, nil
	}
	var lines, notes []string
	for _, x := range requests {
		lines = append(lines, requestLine(x))
	}
	if list.Skipped > 0 {
		notes = append(notes, fmt.Sprintf("%d earlier ones are left out; find narrows the list.", list.Skipped))
	}
	return hands.Result{Text: t.titled(r, tab, notes) + "\n" + t.fenced("network", strings.Join(lines, "\n"))}, nil
}

// requestLine is a request in one line: its id first, which the next call needs.
func requestLine(q *page.Request) string {
	s := q.ID + "  " + q.Method + " " + q.URL + "  "
	switch {
	case q.Blocked != "":
		return s + "not let out: " + q.Blocked
	case q.Failed != "":
		return s + "failed: " + q.Failed
	case q.Pending:
		return s + "waiting"
	}
	s += fmt.Sprint(q.Status)
	if q.MIME != "" {
		s += " " + q.MIME
	}
	s += fmt.Sprintf(", %s, %d ms", bytesOf(max(q.BodySize, q.Size)), q.MS)
	if q.Cached {
		s += ", from the cache"
	}
	if q.Redirect != "" {
		s += " → " + q.Redirect
	}
	return s
}
