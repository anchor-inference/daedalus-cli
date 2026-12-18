package tui

import (
	"context"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// providerDialog is /login of an agent that pays for its models with the person's own plans and keys:
// the providers, and what one of them asks for. A key is never drawn, not even its length: what is on a
// screen is in its recordings and over its shoulders.
type providerDialog struct {
	picker
	keeper ProviderKeeper
	// entering is the provider that is being added, and asks what it wants to know.
	entering *ProviderInfo
	asks     fieldKind
	typed    string
	// address is the server's, while its key is asked for.
	address  string
	checking bool
	// refused is what was wrong with the last try.
	refused string
	// removing asks once more before something is forgotten.
	removing bool
	attempt  SignInAttempt
	// taken is true once a pasted address was accepted, and is being exchanged.
	taken bool
	// stop ends the wait for the browser.
	stop context.CancelFunc
}

type fieldKind int

const (
	asksKey fieldKind = iota
	asksAddress
	// asksServerKey is the key of the person's own server, which may have none.
	asksServerKey
	// asksBrowser waits for the browser, and takes the address it ended at.
	asksBrowser
)

func (m *Model) openProviders(keeper ProviderKeeper) tea.Cmd {
	d := &providerDialog{keeper: keeper}
	d.picker = picker{title: "Providers", loading: true, filterable: true, empty: "This build knows no providers.",
		subtitle: "Where the models come from. One is enough; keys are kept in this machine's credential store."}
	d.below = func(m *Model, item *pickItem) []string { return d.about(m, item.value.(ProviderInfo)) }
	m.dialog = d
	return d.reload(m)
}

func (d *providerDialog) reload(m *Model) tea.Cmd {
	return m.load("providers", func(ctx context.Context) (any, error) { return d.keeper.Providers(ctx) })
}

// forgettable reports whether there is something of it to forget.
func (p ProviderInfo) forgettable() bool { return p.Stored || p.Own }

// about says where the key of the provider pointed at is, or where to get one.
func (d *providerDialog) about(m *Model, p ProviderInfo) []string {
	t := m.theme
	text := ""
	switch {
	case d.removing && p.Own:
		return []string{"", t.Fg(t.Palette.Warning).Render("Forget the server " + p.Label + "? y to forget it, any other key to keep it")}
	case d.removing && p.SignsIn:
		return []string{"", t.Fg(t.Palette.Warning).Render("Sign out of " + p.Label + "? y to sign out, any other key to stay")}
	case d.removing:
		return []string{"", t.Fg(t.Palette.Warning).Render("Forget the stored key of " + p.Label + "? y to forget it, any other key to keep it")}
	case p.ID == OwnServer:
		text = "A model server of yours, on this machine or elsewhere."
	case p.SignsIn && p.Stored:
		text = "You are signed in. The plan pays for the models."
	case p.SignsIn:
		text = "Your plan pays for the models. You sign in in the browser; there is no key."
	case p.Variable != "" && p.Stored:
		text = "A key is stored here, and " + p.Variable + " is set as well."
	case p.Variable != "":
		text = "The key comes from " + p.Variable + "."
	case p.Stored:
		text = "The key is stored on this machine."
	case p.Own:
		text = "A server you added."
	case !p.NeedsKey && p.Ready:
		text = "It runs on this machine and needs no key."
	case !p.NeedsKey:
		text = "It needs no key. Start it on this machine, then press enter to look again."
	}
	out := []string{""}
	for _, part := range []string{text, p.Note} {
		if part != "" {
			for _, line := range wrapPlain(part, max(m.width-4, 10)) {
				out = append(out, t.Dim().Render(line))
			}
		}
	}
	switch {
	case p.KeyURL == "":
	case p.SignsIn:
		out = append(out, t.Dim().Render("What is left of it: ")+m.link(p.KeyURL))
	case !p.Ready:
		out = append(out, t.Dim().Render("Get a key at ")+m.link(p.KeyURL))
	}
	return append(out, d.trouble(m)...)
}

func (d *providerDialog) trouble(m *Model) []string {
	var out []string
	if d.refused != "" {
		for _, line := range wrapPlain(d.refused, max(m.width-4, 10)) {
			out = append(out, m.theme.Fg(m.theme.Palette.Error).Render(line))
		}
	}
	return out
}

// link is an address that can be clicked on.
func (m *Model) link(url string) string {
	t := m.theme
	return ansi.SetHyperlink(url) + t.Fg(t.Palette.Suggestion).Underline(true).Render(url) + ansi.ResetHyperlink()
}

func (d *providerDialog) view(m *Model) []string {
	if d.entering != nil {
		return d.form(m)
	}
	sep := " " + m.theme.Glyphs.Separator + " "
	d.footer = "enter to add a key"
	if item := d.current(); item != nil {
		p := item.value.(ProviderInfo)
		switch {
		case p.ID == OwnServer:
			d.footer = "enter to give its address"
		case p.SignsIn && p.Stored:
			d.footer = "enter to sign in again"
		case p.SignsIn:
			d.footer = "enter to sign in"
		case p.Stored && p.NeedsKey:
			d.footer = "enter to replace the key"
		case !p.NeedsKey:
			d.footer = "enter to look for it"
		}
		if p.forgettable() {
			d.footer += sep + "ctrl+d to forget it"
		}
	}
	d.footer += sep + "esc to close"
	if d.checking {
		d.footer = m.spin() + " Looking for it" + m.theme.Glyphs.Ellipsis
	}
	return d.picker.view(m)
}

// form is the field of the provider being added, with what to do about it.
func (d *providerDialog) form(m *Model) []string {
	t := m.theme
	sep := " " + t.Glyphs.Separator + " "
	p := d.entering
	inner := max(m.width-4, 10)
	var body []string
	say := func(text string) {
		for _, line := range wrapPlain(text, inner) {
			body = append(body, t.Dim().Render(line))
		}
	}
	title, empty, waits := "Key for "+p.Label, "paste the key", "Trying the key"
	hint := "enter to check and store it" + sep + "ctrl+u to clear" + sep + "esc to go back"
	switch d.asks {
	case asksKey:
		if p.Note != "" {
			say(p.Note)
		}
		if p.KeyURL != "" {
			body = append(body, t.Dim().Render("Get a key at ")+m.link(p.KeyURL))
		}
	case asksAddress:
		title, empty = p.Label, "http://127.0.0.1:8000/v1"
		say("The address it answers at, such as http://127.0.0.1:8000/v1.")
		hint = "enter to go on" + sep + "ctrl+u to clear" + sep + "esc to go back"
	case asksServerKey:
		title, empty, waits = "Key for "+d.address, "paste the key, or leave it empty", "Asking the server for its models"
		say("If the server wants no key, press enter.")
	case asksBrowser:
		title, empty, waits = "Sign in to "+p.Label, "paste the address here", "Waiting for the browser"
		hint = "ctrl+o to open the page again" + sep + "ctrl+y to copy its address" + sep + "esc to go back"
		if d.attempt == nil {
			break
		}
		if overSSH() {
			say("Open this page in the browser of your own computer; its address is copied:")
		} else {
			say("Sign in on the page that opens in your browser. If none does, open it yourself:")
		}
		// In full: somebody may have to copy it by hand.
		for rest := d.attempt.URL(); rest != ""; {
			n := min(inner, len(rest))
			body = append(body, ansi.SetHyperlink(d.attempt.URL())+t.Fg(t.Palette.Suggestion).Render(rest[:n])+ansi.ResetHyperlink())
			rest = rest[n:]
		}
		body = append(body, "")
		say("If the browser ends at a page that does not load, copy its address and paste it here.")
	}
	if len(body) > 0 {
		body = append(body, "")
	}
	field := t.Style().Reverse(true).Render(" ") + t.Faint().Render(empty)
	switch {
	case d.typed == "":
	case d.asks == asksAddress:
		field = t.Fg(t.Palette.Text).Render(d.typed) + t.Style().Reverse(true).Render(" ")
	default:
		// The address the browser ended at is a secret as well, for as long as its code counts.
		field = t.Fg(t.Palette.Text).Render(map[bool]string{true: "an address", false: "a key"}[d.asks == asksBrowser]+", not shown") + t.Style().Reverse(true).Render(" ")
	}
	body = append(body, t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" ")+field)
	if d.taken {
		waits = "Signing you in"
	}
	if d.checking {
		body = append(body, "", m.spin()+t.Dim().Render(" "+waits+t.Glyphs.Ellipsis))
		if d.asks != asksBrowser {
			hint = "esc to go back"
		}
	}
	if d.refused != "" {
		body = append(append(body, ""), d.trouble(m)...)
	}
	return m.framed(title, nil, 0, body, hint)
}

func (d *providerDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	if d.entering != nil {
		return d.typeKey(m, msg)
	}
	item := d.current()
	if d.removing {
		d.removing = false
		if item == nil || msg.String() != "y" {
			return nil
		}
		id := item.value.(ProviderInfo).ID
		return m.load("removed", func(ctx context.Context) (any, error) { return nil, d.keeper.RemoveProvider(ctx, id) })
	}
	d.refused = ""
	if item != nil && !d.checking {
		p := item.value.(ProviderInfo)
		switch msg.String() {
		case "enter":
			switch {
			case p.ID == OwnServer:
				d.entering, d.asks = &p, asksAddress
			case p.SignsIn:
				d.entering, d.asks = &p, asksBrowser
				return d.signIn(m)
			case p.NeedsKey:
				d.entering, d.asks = &p, asksKey
			default:
				return d.try(m, p.ID, "")
			}
			return nil
		case "ctrl+d":
			d.removing = p.forgettable()
			return nil
		}
	}
	return d.picker.key(m, msg)
}

// leave goes back to the list. What is being tried is tried to its end, but nobody waits for it.
func (d *providerDialog) leave() {
	if d.stop != nil {
		d.stop()
		d.stop = nil
	}
	if d.attempt != nil {
		d.attempt.Close()
	}
	d.entering, d.typed, d.address, d.refused, d.checking, d.attempt, d.taken = nil, "", "", "", false, nil, false
}

func (d *providerDialog) typeKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	browser := d.asks == asksBrowser
	switch k := msg.String(); {
	case k == "esc":
		d.leave()
	case d.checking && !browser:
	case k == "enter":
		return d.accept(m)
	case browser && d.attempt != nil && k == "ctrl+o":
		return m.openBrowser(d.attempt.URL())
	case browser && d.attempt != nil && k == "ctrl+y":
		m.flash("Copied the link")
		return tea.Batch(tea.SetClipboard(d.attempt.URL()), m.tick())
	case k == "ctrl+u":
		d.typed = ""
	case k == "backspace":
		r := []rune(d.typed)
		d.typed = string(r[:max(len(r)-1, 0)])
	case msg.Text != "" && msg.Mod&^tea.ModShift == 0:
		d.typed += msg.Text
	}
	return nil
}

func (d *providerDialog) accept(m *Model) tea.Cmd {
	typed := strings.TrimSpace(d.typed)
	switch d.asks {
	case asksBrowser:
		if d.attempt == nil {
			if d.checking {
				return nil
			}
			return d.signIn(m)
		}
		d.refused = ""
		if typed != "" {
			d.typed = ""
			if err := d.attempt.Paste(typed); err != nil {
				d.refused = err.Error()
			} else {
				d.taken = true
			}
		}
		return nil
	case asksServerKey:
		d.checking, d.refused = true, ""
		address := d.address
		return tea.Batch(m.load("added", func(ctx context.Context) (any, error) { return d.keeper.AddServer(ctx, address, typed) }), m.tick())
	}
	switch {
	case typed == "":
		return nil
	case d.asks == asksAddress:
		d.address, d.typed, d.asks, d.refused = typed, "", asksServerKey, ""
		return nil
	}
	return d.try(m, d.entering.ID, typed)
}

func (d *providerDialog) try(m *Model, id, key string) tea.Cmd {
	d.checking, d.refused = true, ""
	return tea.Batch(m.load("added", func(ctx context.Context) (any, error) { return nil, d.keeper.AddProvider(ctx, id, key) }), m.tick())
}

func (d *providerDialog) signIn(m *Model) tea.Cmd {
	d.checking, d.refused = true, ""
	id := d.entering.ID
	return tea.Batch(m.load("begun", func(ctx context.Context) (any, error) { return d.keeper.SignIn(ctx, id) }), m.tick())
}

// signInDone is the end of one attempt, which may be one that was left.
type signInDone struct {
	attempt SignInAttempt
	err     error
}

func (d *providerDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	switch msg.kind {
	case "providers":
		d.list(m, msg)
		return nil
	case "begun":
		attempt, _ := msg.data.(SignInAttempt)
		if d.entering == nil || d.asks != asksBrowser || d.attempt != nil {
			if attempt != nil && msg.err == nil {
				attempt.Close()
			}
			return nil
		}
		if msg.err != nil {
			d.checking, d.refused = false, msg.err.Error()
			return nil
		}
		ctx, stop := context.WithCancel(m.ctx)
		d.attempt, d.stop = attempt, stop
		return tea.Batch(m.openBrowser(attempt.URL()), m.load("signed", func(context.Context) (any, error) {
			return signInDone{attempt, attempt.Wait(ctx)}, nil
		}))
	case "signed":
		done := msg.data.(signInDone)
		if done.attempt != d.attempt {
			return nil
		}
		d.attempt.Close()
		d.attempt, d.stop, d.taken = nil, nil, false
		msg.kind, msg.err = "added", done.err
	}
	added := msg.kind == "added"
	if added && !d.checking {
		// The person went back while it was tried; it may have been stored all the same.
		return d.reload(m)
	}
	d.checking = false
	if msg.err != nil {
		d.refused = msg.err.Error()
		return nil
	}
	d.leave()
	d.filter = ""
	// Another provider brings other models.
	next := tea.Batch(d.reload(m), m.loadModels())
	if added && m.shut {
		return tea.Batch(next, m.startSession(m.options.Start))
	}
	return next
}

// list fills the rows, and keeps the pointer at the provider it was at.
func (d *providerDialog) list(m *Model, msg dialogMsg) {
	d.loading = false
	if msg.err != nil {
		d.err = msg.err.Error()
		return
	}
	at := ""
	if item := d.current(); item != nil {
		at = item.value.(ProviderInfo).ID
	}
	providers, _ := msg.data.([]ProviderInfo)
	d.items = nil
	for _, g := range GroupProviders(providers) {
		for _, p := range g.Providers {
			state := ""
			if p.Ready {
				state = m.theme.Glyphs.Check + " ready"
			}
			d.items = append(d.items, pickItem{label: p.Label, right: state, value: p, group: g.Title, find: p.ID})
		}
	}
	for i, row := range d.visible() {
		if d.items[row].value.(ProviderInfo).ID == at {
			d.cursor = i
		}
	}
}

func (d *providerDialog) cancel(m *Model) tea.Cmd {
	d.leave()
	m.closeDialog()
	return nil
}

func (d *providerDialog) paste(s string) {
	switch {
	case d.entering == nil:
		d.picker.paste(strings.TrimSpace(s))
	case !d.checking || d.asks == asksBrowser:
		// A key copied from a page often brings the line's end with it.
		d.typed += strings.TrimSpace(s)
	}
}

// overSSH reports that the browser is on another machine than this program.
func overSSH() bool { return os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" }
