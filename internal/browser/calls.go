package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/page"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
)

// The tools.
const (
	Open = "BrowserOpen"
	Read = "BrowserRead"
	Act  = "BrowserAct"
	Eval = "BrowserEval"
)

// maxSteps is how much one call of BrowserAct does. More is done blind: pages change under the agent.
const maxSteps = 8

// maxWait is the longest one step waits.
const maxWait = 60 * time.Second

func text(description string) map[string]any {
	if description == "" {
		return map[string]any{"type": "string"}
	}
	return map[string]any{"type": "string", "description": description}
}

func flag(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}

func enum(description string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": description}
}

func object(properties map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

// What BrowserRead reads, and what a step of BrowserAct does.
var (
	reads   = []string{"outline", "text", "find", "picture", "console", "network", "element", "tabs"}
	actions = []string{"click", "double_click", "right_click", "hover", "type", "press", "select", "check", "uncheck", "scroll", "drag", "upload", "wait", "dialog", "close_tab"}
	waits   = []string{"text", "gone", "url", "load", "idle"}
)

// Specs are the four tools. They are divided by what the permission rules have to know: to look at a
// page, to act on one, and to run one's own code there are three things. The first line of each is
// all the model sees until it asks for one.
func (t *toolbox) Specs() []engine.ToolSpec {
	tab := text("A tab's name, such as t2; without it the one in front")
	return []engine.ToolSpec{
		{Name: Open, Deferred: true, ReadOnly: true, InputSchema: object(map[string]any{
			"url":     text("http or https. localhost works"),
			"go":      enum("Instead of a url", "back", "forward", "reload"),
			"tab":     text("The tab to use or to bring to the front; without it the one in front"),
			"new_tab": flag("Open it beside the others"),
			"window":  flag("true shows the person the browser's window, signed in as it is and with its tabs; false hides it again"),
		}),
			Description: "Open a web page in a real browser, on localhost too: to test a site, or to use one a plain download cannot show.\n" +
				"Answers with the page's outline: its text and controls, each with a ref such as e14 for the other tools. Refs hold until the page is another one.\n" +
				"When a page needs the person (a sign-in, a captcha, a payment), open it with window: true, ask them with AskUser to do it there and to tell you when it is done, and go on. Never ask for a password."},
		{Name: Read, Deferred: true, ReadOnly: true, InputSchema: object(map[string]any{
			"what":      enum("outline (the default): text and controls with refs; text: to read an article; find: where a text is; picture: how it looks; console and network: what is new there since the last look; element: markup, box, styles and why it does not show or take a click; tabs: all of them, and the files that were downloaded", reads...),
			"ref":       text("Only this element; for element the one to inspect"),
			"find":      text("find: the text. element: a CSS selector. network: part of the address"),
			"id":        text("network: one request with its headers and the answer's body"),
			"all":       flag("console and network: also what was shown before, and every picture, style and script"),
			"full_page": flag("picture: the whole length of the page"),
			"tab":       tab,
		}),
			Description: "Look at the page that is open in the browser: its outline, text, a picture, the console, the network, one element."},
		{Name: Act, Deferred: true, InputSchema: object(map[string]any{
			"steps": map[string]any{"type": "array", "minItems": 1, "maxItems": maxSteps, "items": object(map[string]any{
				"action":    enum("", actions...),
				"ref":       text("The element, from the outline"),
				"text":      text("type: replaces what the field holds. wait: what to wait for. scroll: the text to find. dialog: the answer to a prompt"),
				"submit":    flag("type: press Enter after it"),
				"keys":      text("press: Enter, Escape, Control+a, …"),
				"option":    text("select: the option's label"),
				"to_ref":    text("drag: where to"),
				"direction": enum("scroll", "up", "down", "left", "right"),
				"paths":     map[string]any{"type": "array", "items": text(""), "description": "upload: files"},
				"for":       enum("wait: until text shows, is gone, is in the url, the page has loaded, or its network is idle", waits...),
				"seconds":   map[string]any{"type": "number", "description": "wait: at most, 10 if not given"},
				"accept":    flag("dialog: OK or Cancel"),
				"x":         map[string]any{"type": "number", "description": "click at a point of a picture, where there is no ref"},
				"y":         map[string]any{"type": "number"},
			}, "action")},
			"tab": tab,
		}, "steps"),
			Description: "Act on the page that is open in the browser: click, type, press keys, select, scroll, drag, upload, wait, answer a dialog.\n" +
				"The steps are done in order until one fails; the answer says what changed. Steps that open another page come last, since its refs are new."},
		{Name: Eval, Deferred: true, InputSchema: object(map[string]any{
			"code": text("As in the console of a browser: await works, and the last value is the answer"),
			"tab":  tab,
		}, "code"),
			Description: "Run JavaScript in the page that is open in the browser, as in its console: to measure, to test, to try a change."},
	}
}

// args are a call's arguments, read with some patience: a model that names one as another program does
// is understood, since a refusal costs a whole request.
type args map[string]any

func (a args) str(names ...string) string {
	for _, n := range names {
		switch v := a[n].(type) {
		case string:
			if v != "" {
				return v
			}
		case float64, json.Number:
			return fmt.Sprint(v)
		}
	}
	return ""
}

func (a args) flag(names ...string) *bool {
	for _, n := range names {
		switch v := a[n].(type) {
		case bool:
			return &v
		case string:
			if b, err := strconv.ParseBool(v); err == nil {
				return &b
			}
		}
	}
	return nil
}

func (a args) yes(names ...string) bool { v := a.flag(names...); return v != nil && *v }

func (a args) number(name string) *float64 {
	switch v := a[name].(type) {
	case float64:
		return &v
	case string:
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return &f
		}
	}
	return nil
}

func (a args) list(names ...string) []string {
	var out []string
	for _, n := range names {
		switch v := a[n].(type) {
		case string:
			if v != "" {
				out = append(out, v)
			}
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// ref is an element's name, also as it stands in the outline: "[ref=e14]", "ref=e14", "@e14".
func (a args) ref(names ...string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.Trim(a.str(names...), "[] "), "ref="), "@")
}

var bareHost = regexp.MustCompile(`^(localhost|[0-9.]+|\[[0-9a-fA-F:]+\]|[^/:?#]+\.localhost)?(:\d+)?([/?#]|$)`)

// address is what a person types into the address line as a full one.
func address(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "about:blank":
		return s, nil
	case strings.HasPrefix(s, "file:"), strings.HasPrefix(s, "/"):
		return "", errors.New("the browser opens http and https addresses, not files: serve the folder, for instance with `python3 -m http.server 8000 --bind 127.0.0.1`, and open it on localhost")
	case strings.HasPrefix(s, ":"):
		s = "http://localhost" + s
	case !strings.Contains(s, "://") && bareHost.MatchString(s):
		s = "http://" + s
	case !strings.Contains(s, "://"):
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return "", fmt.Errorf("%q is not an http or https address", s)
	}
	return u.String(), nil
}

// step is one step of a call of BrowserAct.
type step struct {
	page.Step
	// Kind is what it is besides an action on an element: wait, dialog, close_tab; empty for those.
	kind    string
	waitFor string
	wait    time.Duration
	accept  bool
	// agreed are the consequences the person is asked about before the call is run.
	agreed []string
}

func (t *toolbox) steps(a args) ([]step, error) {
	raw, _ := a["steps"].([]any)
	if raw == nil {
		if a.str("action") == "" {
			return nil, errors.New(`steps is missing, such as [{"action": "click", "ref": "e14"}]`)
		}
		raw = []any{map[string]any(a)}
	}
	if len(raw) == 0 || len(raw) > maxSteps {
		return nil, fmt.Errorf("a call has 1 to %d steps", maxSteps)
	}
	out := make([]step, 0, len(raw))
	for i, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("step %d is not an object", i+1)
		}
		s, err := t.step(m)
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
		out = append(out, s)
	}
	return out, nil
}

// words are other names of the actions.
var words = map[string]string{"fill": "type", "input": "type", "key": "press", "tap": "click", "dblclick": "double_click", "select_option": "select", "wait_for": "wait", "close": "close_tab"}

func (t *toolbox) step(a args) (step, error) {
	s := step{Step: page.Step{Action: a.str("action", "type"), Ref: a.ref("ref"), ToRef: a.ref("to_ref", "to"), Text: a.str("text", "value"), Keys: a.str("keys", "key"),
		Option: a.str("option", "label"), Direction: a.str("direction"), Submit: a.yes("submit"), X: a.number("x"), Y: a.number("y")}}
	if w := words[s.Action]; w != "" {
		s.Action = w
	}
	switch s.Action {
	case "":
		return s, errors.New("action is missing")
	case "select":
		if s.Option == "" {
			s.Option = s.Text
		}
	case "press":
		if s.Keys == "" {
			s.Keys = s.Text
		}
	case "upload":
		for _, p := range a.list("paths", "path", "files") {
			if !filepath.IsAbs(p) {
				p = filepath.Join(t.session.Cwd, p)
			}
			s.Paths = append(s.Paths, filepath.Clean(p))
		}
	case "wait":
		s.kind, s.waitFor, s.wait = "wait", a.str("for", "until"), 10*time.Second
		if n := a.number("seconds"); n != nil {
			s.wait = min(max(time.Duration(*n*float64(time.Second)), 0), maxWait)
		}
		switch {
		case s.waitFor == "" && s.Text != "":
			s.waitFor = "text"
		case s.waitFor != "" && !slices.Contains(waits, s.waitFor):
			return s, fmt.Errorf("for is one of %s", strings.Join(waits, ", "))
		case slices.Contains([]string{"text", "gone", "url"}, s.waitFor) && s.Text == "":
			return s, fmt.Errorf("to wait for %s, say which text", s.waitFor)
		}
	case "dialog":
		accept := a.flag("accept")
		if accept == nil {
			return s, errors.New("accept is missing: true is OK, false is Cancel")
		}
		s.kind, s.accept = "dialog", *accept
	case "close_tab":
		s.kind = "close_tab"
	default:
		if !slices.Contains(actions, s.Action) {
			return s, fmt.Errorf("there is no action %q; there are %s", s.Action, strings.Join(actions, ", "))
		}
	}
	return s, nil
}

// verbs are the actions as a person reads them, before and after.
var verbs = map[string][2]string{
	"click": {"click", "clicked"}, "double_click": {"double-click", "double-clicked"}, "right_click": {"right-click", "right-clicked"},
	"hover": {"point at", "pointed at"}, "type": {"type into", "typed into"}, "press": {"press", "pressed"}, "select": {"select in", "selected in"},
	"check": {"check", "checked"}, "uncheck": {"uncheck", "unchecked"}, "scroll": {"scroll", "scrolled"}, "drag": {"drag", "dragged"}, "upload": {"upload to", "uploaded to"},
	"wait": {"wait", "waited"}, "dialog": {"answer the dialog", "answered the dialog"}, "close_tab": {"close the tab", "closed the tab"},
}

// say is the step in words. what is the element, as the page names it, when it is known.
func (s step) say(done bool, what string) string {
	verb := verbs[s.Action][0]
	if done {
		verb = verbs[s.Action][1]
	}
	if what == "" {
		what = s.Ref
	}
	if what == "" && s.X != nil {
		what = fmt.Sprintf("the point %.0f,%.0f", *s.X, *s.Y)
	}
	switch s.Action {
	case "type":
		out := verb + " " + what
		if s.Submit {
			out += " and Enter"
		}
		return out + ": " + quoted(s.Text, 60)
	case "press":
		return strings.TrimSpace(verb + " " + s.Keys)
	case "select":
		return verb + " " + what + ": " + quoted(s.Option, 60)
	case "scroll":
		switch {
		case s.Direction != "":
			return verb + " " + s.Direction
		case s.Text != "":
			return verb + " to " + quoted(s.Text, 60)
		}
		return verb + " to " + what
	case "upload":
		var names []string
		for _, p := range s.Paths {
			names = append(names, filepath.Base(p))
		}
		return verb + " " + what + ": " + strings.Join(names, ", ")
	case "wait":
		switch s.waitFor {
		case "text":
			return verb + " for " + quoted(s.Text, 60)
		case "gone":
			return verb + " until " + quoted(s.Text, 60) + " is gone"
		case "url":
			return verb + " for an address with " + quoted(s.Text, 60)
		case "load", "idle":
			return verb + " for the page"
		}
		return verb + " " + s.wait.String()
	case "dialog":
		if s.accept {
			return verb + " with OK"
		}
		return verb + " with Cancel"
	case "close_tab":
		return verb
	}
	return strings.TrimSpace(verb + " " + what)
}

// short is a text of a page in one line of at most n characters.
func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}

func quoted(s string, n int) string { return "“" + short(s, n) + "”" }
