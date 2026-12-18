package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// providerDialog is /login of an agent that pays for its models with the person's own keys: the
// providers, and the field a key is typed into. The key is never drawn, not even its length: what is on
// a screen is in its recordings and over its shoulders.
type providerDialog struct {
	picker
	keeper ProviderKeeper
	// entering is the provider whose key is being typed.
	entering *ProviderInfo
	secret   string
	checking bool
	// refused is what was wrong with the last key.
	refused string
	// removing asks once more before a key is forgotten.
	removing bool
}

func (m *Model) openProviders(keeper ProviderKeeper) tea.Cmd {
	d := &providerDialog{keeper: keeper}
	d.picker = picker{title: "Providers", loading: true, empty: "This build knows no providers.",
		subtitle: "Where the models come from. One is enough; a key is kept in this machine's credential store."}
	d.below = func(m *Model, item *pickItem) []string { return d.about(m, item.value.(ProviderInfo)) }
	m.dialog = d
	return d.reload(m)
}

func (d *providerDialog) reload(m *Model) tea.Cmd {
	return m.load("providers", func(ctx context.Context) (any, error) { return d.keeper.Providers(ctx) })
}

// about says where the key of the provider pointed at is, or where to get one.
func (d *providerDialog) about(m *Model, p ProviderInfo) []string {
	t := m.theme
	text := ""
	switch {
	case d.removing:
		return []string{"", t.Fg(t.Palette.Warning).Render("Forget the stored key of " + p.Label + "? y to forget it, any other key to keep it")}
	case p.Variable != "" && p.Stored:
		text = "A key is stored here, and " + p.Variable + " is set as well."
	case p.Variable != "":
		text = "The key comes from " + p.Variable + "."
	case p.Stored:
		text = "The key is stored on this machine."
	case !p.NeedsKey && p.Ready:
		text = "It runs on this machine and needs no key."
	case !p.NeedsKey:
		text = "It needs no key. Start it on this machine, then press enter to look again."
	}
	out := []string{""}
	if text != "" {
		for _, line := range wrapPlain(text, max(m.width-4, 10)) {
			out = append(out, t.Dim().Render(line))
		}
	}
	if p.KeyURL != "" && !p.Ready {
		out = append(out, t.Dim().Render("Get a key at ")+d.link(m, p.KeyURL))
	}
	if d.refused != "" {
		for _, line := range wrapPlain(d.refused, max(m.width-4, 10)) {
			out = append(out, t.Fg(t.Palette.Error).Render(line))
		}
	}
	return out
}

func (d *providerDialog) link(m *Model, url string) string {
	t := m.theme
	return ansi.SetHyperlink(url) + t.Fg(t.Palette.Suggestion).Underline(true).Render(url) + ansi.ResetHyperlink()
}

func (d *providerDialog) view(m *Model) []string {
	t := m.theme
	sep := " " + t.Glyphs.Separator + " "
	if d.entering == nil {
		d.footer = "enter to add a key"
		if item := d.current(); item != nil {
			p := item.value.(ProviderInfo)
			switch {
			case p.Stored:
				d.footer = "enter to replace the key" + sep + "x to forget it"
			case !p.NeedsKey:
				d.footer = "enter to look for it"
			}
		}
		d.footer += sep + "esc to close"
		if d.checking {
			d.footer = m.spin() + " Looking for it" + t.Glyphs.Ellipsis
		}
		return d.picker.view(m)
	}
	p := d.entering
	var body []string
	if p.KeyURL != "" {
		body = append(body, t.Dim().Render("Get a key at ")+d.link(m, p.KeyURL), "")
	}
	field := t.Style().Reverse(true).Render(" ") + t.Faint().Render("paste the key")
	if d.secret != "" {
		field = t.Fg(t.Palette.Text).Render("a key, not shown") + t.Style().Reverse(true).Render(" ")
	}
	body = append(body, t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" ")+field)
	hint := "enter to check and store it" + sep + "ctrl+u to clear" + sep + "esc to go back"
	if d.checking {
		body = append(body, "", m.spin()+t.Dim().Render(" Trying the key"+t.Glyphs.Ellipsis))
		hint = "esc to go back"
	}
	if d.refused != "" {
		body = append(body, "")
		for _, line := range wrapPlain(d.refused, max(m.width-4, 10)) {
			body = append(body, t.Fg(t.Palette.Error).Render(line))
		}
	}
	return m.framed("Key for "+p.Label, nil, 0, body, hint)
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
			if p.NeedsKey {
				d.entering = &p
				return nil
			}
			return d.try(m, p.ID, "")
		case "x":
			d.removing = p.Stored
			return nil
		}
	}
	return d.picker.key(m, msg)
}

func (d *providerDialog) typeKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch k := msg.String(); {
	case k == "esc":
		d.entering, d.secret, d.refused, d.checking = nil, "", "", false
	case d.checking:
	case k == "enter":
		if d.secret != "" {
			return d.try(m, d.entering.ID, d.secret)
		}
	case k == "ctrl+u":
		d.secret = ""
	case k == "backspace":
		r := []rune(d.secret)
		d.secret = string(r[:max(len(r)-1, 0)])
	case msg.Text != "" && msg.Mod&^tea.ModShift == 0:
		d.secret += msg.Text
	}
	return nil
}

func (d *providerDialog) try(m *Model, id, key string) tea.Cmd {
	d.checking, d.refused = true, ""
	return tea.Batch(m.load("added", func(ctx context.Context) (any, error) { return nil, d.keeper.AddProvider(ctx, id, key) }), m.tick())
}

func (d *providerDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	if msg.kind == "providers" {
		d.loading = false
		if msg.err != nil {
			d.err = msg.err.Error()
			return nil
		}
		providers, _ := msg.data.([]ProviderInfo)
		d.items = nil
		g := m.theme.Glyphs
		for _, p := range providers {
			state := ""
			if p.Ready {
				state = g.Check + " ready"
			}
			d.items = append(d.items, pickItem{label: p.Label, right: state, value: p})
		}
		return nil
	}
	added := msg.kind == "added"
	if added && !d.checking {
		// The person went back while the key was tried; it may have been stored all the same.
		return d.reload(m)
	}
	d.checking = false
	if msg.err != nil {
		d.refused = msg.err.Error()
		return nil
	}
	d.entering, d.secret = nil, ""
	// Another provider brings other models.
	next := tea.Batch(d.reload(m), m.loadModels())
	if added && m.shut {
		return tea.Batch(next, m.startSession(m.options.Start))
	}
	return next
}

func (d *providerDialog) cancel(m *Model) tea.Cmd {
	d.secret = ""
	m.closeDialog()
	return nil
}

func (d *providerDialog) paste(s string) {
	if d.entering != nil && !d.checking {
		// A key copied from a page often brings the line's end with it.
		d.secret += strings.TrimSpace(s)
	}
}
