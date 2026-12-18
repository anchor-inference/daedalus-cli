package tui

import (
	"context"
	"errors"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// secretKept is one thing /logout can forget.
type secretKept struct {
	id, label, detail string
	forget            func(ctx context.Context) error
	// after is what the person should know once it is gone.
	after string
}

// secretsKept are the stored keys and the pairing with a server.
func (m *Model) secretsKept(ctx context.Context) ([]secretKept, error) {
	var out []secretKept
	if keeper, ok := m.backend.(ProviderKeeper); ok {
		providers, err := keeper.Providers(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range providers {
			if !p.Stored {
				continue
			}
			after := "The key of " + p.Label + " is gone from this machine. It still works until you revoke it with the provider."
			if p.Variable != "" {
				after += " " + p.Variable + " is set, and its key is used from now on."
			}
			detail := "its key"
			if p.SignsIn {
				detail, after = "the sign-in", "You are signed out of "+p.Label+"."
			}
			out = append(out, secretKept{id: p.ID, label: p.Label, detail: detail, after: after,
				forget: func(ctx context.Context) error { return keeper.RemoveProvider(ctx, p.ID) }})
		}
	}
	if pair, ok := m.backend.(Unpairer); ok {
		if server := pair.PairedWith(); server != "" {
			out = append(out, secretKept{id: server, label: server, detail: "the pairing of this machine", forget: pair.Unpair,
				after: "This machine is no longer paired with " + server + ". It stays in the app's Settings, under Devices, until you revoke it there."})
		}
	}
	return out, nil
}

// forgotten does it and says so. The models of a provider without its key are no longer offered.
func (m *Model) forgotten(line string, work func(ctx context.Context) (string, error)) tea.Cmd {
	done := m.side(line, work)
	return func() tea.Msg {
		said := done().(sideMsg)
		return thenMsg(func(m *Model) tea.Cmd { return tea.Batch(m.sideDone(said), m.loadModels()) })
	}
}

// logout forgets what is named, or lets the person choose.
func (m *Model) logout(line, name string) tea.Cmd {
	if name != "" {
		return m.forgotten(line, func(ctx context.Context) (string, error) {
			kept, err := m.secretsKept(ctx)
			if err != nil {
				return "", err
			}
			var ids []string
			for _, one := range kept {
				if strings.EqualFold(one.id, name) || strings.EqualFold(one.label, name) {
					return one.after, one.forget(ctx)
				}
				ids = append(ids, one.id)
			}
			if len(ids) == 0 {
				return "", errors.New("no key and no pairing is stored here")
			}
			return "", errors.New("nothing of " + name + " is stored; stored are: " + strings.Join(ids, ", "))
		})
	}
	p := &picker{title: "Log out", loading: true, subtitle: "What is chosen is forgotten on this machine.",
		empty: "No key and no pairing is stored on this machine.", footer: "enter to forget it " + m.theme.Glyphs.Separator + " esc to cancel"}
	p.loaded = func(m *Model, p *picker, data any) {
		kept, _ := data.([]secretKept)
		for _, one := range kept {
			p.items = append(p.items, pickItem{label: one.label, detail: one.detail, value: one})
		}
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		m.closeDialog()
		one := item.value.(secretKept)
		return m.forgotten(line, func(ctx context.Context) (string, error) { return one.after, one.forget(ctx) })
	}
	m.dialog = p
	return m.load("secrets", func(ctx context.Context) (any, error) { return m.secretsKept(ctx) })
}

// openDoctor shows what `dae doctor` prints.
func (m *Model) openDoctor() tea.Cmd {
	doctor, ok := m.backend.(Doctor)
	if !ok {
		return nil
	}
	var checks []Check
	p := &panel{title: "Doctor", loading: true, loaded: func(_ *Model, _ *panel, data any) { checks, _ = data.([]Check) }}
	p.lines = func(m *Model) []string {
		t := m.theme
		const label = 16
		var out []string
		for _, c := range checks {
			mark, shade := t.Fg(t.Palette.Success).Render(t.Glyphs.Check), t.Dim()
			if !c.OK {
				mark, shade = t.Fg(t.Palette.Error).Render(t.Glyphs.Cross), t.Fg(t.Palette.Error)
			}
			for i, line := range wrapPlain(c.Text, max(m.width-label-6, 10)) {
				if i == 0 {
					out = append(out, mark+" "+padRight(c.Label, label)+shade.Render(line))
				} else {
					out = append(out, strings.Repeat(" ", label+2)+shade.Render(line))
				}
			}
		}
		return out
	}
	m.dialog = p
	return m.load("doctor", func(ctx context.Context) (any, error) { return doctor.Checkup(ctx) })
}
