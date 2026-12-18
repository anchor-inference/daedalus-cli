package browser

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/browser/netwall"
	"github.com/anchor-inference/daedalus-cli/internal/browser/page"
	"github.com/anchor-inference/daedalus-cli/internal/browser/sensitive"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

// grave are the consequences a person is asked about in every mode that asks at all: what cannot be
// taken back, or is done in their name. Those that are not here, such as agreeing to terms,
// are asked about each time where actions are asked about at all.
var grave = map[string]string{
	sensitive.Credentials: "sends a sign-in",
	sensitive.Purchase:    "buys or pays something",
	sensitive.Send:        "sends or publishes something",
	sensitive.Destroy:     "deletes or cancels something",
}

// consequences are the grave ones of a step. On this machine there are none: it is the developer's own
// site, and what it deletes is test data. A form there that goes elsewhere counts as elsewhere.
func consequences(tab *chromium.Tab, to *page.Target) []string {
	if netwall.Local(hostOf(tab.URL())) {
		if u, err := url.Parse(to.Form); err != nil || u.Hostname() == "" || netwall.Local(u.Hostname()) {
			return nil
		}
	}
	return slices.DeleteFunc(slices.Clone(to.Kinds), func(k string) bool { return grave[k] == "" })
}

func (t *toolbox) prepareAct(a args) (*hands.Prepared, error) {
	steps, err := t.steps(a)
	if err != nil {
		return nil, err
	}
	_, done, err := t.take(t.life)
	if err != nil {
		return nil, err
	}
	defer done()
	r, tab, err := t.tab(a.str("tab"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(t.life, lookTime)
	defer cancel()
	own := netwall.Local(hostOf(tab.URL()))
	p := &hands.Prepared{Call: permission.Call{Sites: sites(tab)}}
	var lines, whys []string
	light := false
	for i := range steps {
		s := &steps[i]
		s.Open = own
		what := s.Ref
		if s.kind == "" && tab.Dialog() == nil {
			to, err := r.page.Look(ctx, tab, s.Step)
			var secret page.SecretError
			switch {
			case errors.As(err, &secret):
				return nil, err
			case err != nil:
				// The first says so now. A later one may act on what the steps before it bring.
				if i == 0 {
					return nil, err
				}
			default:
				what = named(to)
				s.agreed = consequences(tab, to)
				light = light || len(to.Kinds) > len(s.agreed)
				for _, k := range s.agreed {
					if !slices.Contains(whys, grave[k]) {
						whys = append(whys, grave[k])
					}
				}
			}
		}
		p.Call.Reads = append(p.Call.Reads, s.Paths...)
		lines = append(lines, s.say(false, what))
	}
	p.Text = strings.Join(lines, "\n") + "\non " + where(tab.URL())
	if len(whys) > 0 {
		p.Call.Confirm = "this " + strings.Join(whys, ", and ") + ", in your name"
	} else if !light && len(p.Call.Reads) == 0 {
		t.grants(p, Act, tab)
	}
	p.Run = func(ctx context.Context) hands.Result {
		return t.do(ctx, func(ctx context.Context) (hands.Result, error) { return t.act(ctx, tab, steps) })
	}
	return p, nil
}

// named is an element as a person knows it.
func named(to *page.Target) string {
	role := to.Role
	if role == "" || role == "generic" {
		role = "element"
	}
	if to.Name == "" {
		return strings.TrimSpace(role + " " + to.Ref)
	}
	return role + " " + quoted(to.Name, 60)
}

func (t *toolbox) act(ctx context.Context, tab *chromium.Tab, steps []step) (hands.Result, error) {
	r := t.browser()
	if r == nil {
		return hands.Result{}, errNoPage
	}
	began := tab.URL()
	var done []string
	var last *page.Result
	for i, s := range steps {
		line, res, err := t.one(ctx, r, tab, s)
		if err != nil {
			if t.browser() == nil {
				return hands.Result{}, chromium.ErrEnded
			}
			if line == "" {
				line = "Step " + fmt.Sprint(i+1) + " (" + s.say(false, "") + ") failed"
			}
			line = sentence(line + ": " + err.Error())
			if left := len(steps) - i - 1; left > 0 {
				line += fmt.Sprintf(" The %d after it were not done.", left)
			}
			out := t.after(ctx, r, tab, began, done, last)
			out.Text, out.IsError = line+"\n"+out.Text, true
			return out, nil
		}
		done = append(done, line)
		if res != nil {
			last = res
			done = append(done, told(res)...)
		}
		if tab.Closed() {
			if i+1 < len(steps) {
				return hands.Result{Text: strings.Join(append(done, "The tab is closed, and the steps after that were not done."), "\n"), IsError: true}, nil
			}
			now := r.Active()
			if now == nil {
				return hands.Result{Text: "No tab is open any more."}, nil
			}
			return hands.Result{Text: t.titled(r, now, append(done, "This tab is in front now."))}, nil
		}
	}
	return t.after(ctx, r, tab, began, done, last), nil
}

// after is the answer to some steps: what they did, and what is on the page now.
func (t *toolbox) after(ctx context.Context, r *running, tab *chromium.Tab, began string, done []string, last *page.Result) hands.Result {
	if d := tab.Dialog(); d != nil {
		return hands.Result{Text: t.titled(r, tab, append(done, dialog(d)))}
	}
	now := tab.URL()
	switch {
	case hostOf(now) != hostOf(began):
		// The rules were asked about the page it was.
		return hands.Result{Text: t.titled(r, tab, append(done, "The page is one of another site now. BrowserRead reads it."))}
	case last != nil && last.Navigated:
		if status := r.page.DocumentStatus(tab); status >= 400 {
			done = append(done, fmt.Sprintf("The server answered %d.", status))
		}
		return t.outline(ctx, r, tab, done)
	case last != nil && last.Diff != "":
		return hands.Result{Text: t.titled(r, tab, done) + "\n" + t.fenced("changes", last.Diff)}
	}
	return hands.Result{Text: t.titled(r, tab, done)}
}

// one does a single step and says what it did.
func (t *toolbox) one(ctx context.Context, r *running, tab *chromium.Tab, s step) (string, *page.Result, error) {
	switch s.kind {
	case "wait":
		if s.waitFor == "" {
			select {
			case <-time.After(s.wait):
			case <-ctx.Done():
				return "", nil, ctx.Err()
			}
			return sentence(s.say(true, "")), nil, nil
		}
		came, err := r.page.Wait(ctx, tab, s.waitFor, s.Text, s.wait)
		if err != nil {
			return "", nil, err
		}
		if !came {
			why := fmt.Sprintf("it did not come within %s", s.wait)
			for _, u := range r.page.UnansweredSince(tab, time.Now().Add(-5*time.Minute), 3) {
				why += fmt.Sprintf("; %s has not answered for %.0f s", u.Host, float64(u.MS)/1000)
			}
			return "", nil, errors.New(why)
		}
		return sentence(s.say(true, "")), nil, nil
	case "dialog":
		res, err := r.page.AnswerDialog(ctx, tab, s.accept, s.Text)
		if err != nil {
			return "", nil, err
		}
		return sentence(s.say(true, "")), res, nil
	case "close_tab":
		if err := r.CloseTab(ctx, tab); err != nil {
			return "", nil, err
		}
		return sentence(s.say(true, "")), nil, nil
	}
	to, err := r.page.Look(ctx, tab, s.Step)
	if err != nil {
		return "", nil, err
	}
	for _, k := range consequences(tab, to) {
		if !slices.Contains(s.agreed, k) {
			return "It was not done", nil, fmt.Errorf("to %s %s, and the person was not asked. Call it again on its own, so that they are", s.say(false, named(to)), grave[k])
		}
	}
	res, err := r.page.Act(ctx, tab, s.Step, to)
	if err != nil {
		return "", nil, err
	}
	return sentence(s.say(true, named(to))), res, nil
}

// told is what happened besides.
func told(res *page.Result) []string {
	var out []string
	if res.Unchanged {
		out = append(out, "It was so already.")
	}
	if m := res.Scroll; m != nil {
		switch {
		case res.Found != "":
			out = append(out, "The text is at "+res.Found+".")
		case m.AtEnd:
			out = append(out, "This is the end.")
		default:
			out = append(out, fmt.Sprintf("%.1f screens are left below.", m.Below))
		}
	}
	if len(res.Uploaded) > 0 && res.Cleared {
		out = append(out, "The page took the file and emptied the field again.")
	}
	for _, d := range res.Told {
		out = append(out, "The page said "+quoted(d.Message, 300)+".")
	}
	for _, id := range res.NewTabs {
		out = append(out, "It opened the tab "+id+"; BrowserOpen with that tab shows it.")
	}
	return append(append(out, downloaded(res.Downloads)...), loud(res.Errors)...)
}
