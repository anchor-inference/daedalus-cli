package tui

import (
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// SecretKeeper answers /secrets: values the agent's commands may use and no model gets to see.
type SecretKeeper interface {
	Secrets(ctx context.Context) ([]SecretInfo, error)
	// SetSecret keeps a value under a name, or with an empty one changes the description alone.
	SetSecret(ctx context.Context, s SecretInfo, value string) error
	RemoveSecret(ctx context.Context, s SecretInfo) error
}

// SecretInfo is what may be shown of one.
type SecretInfo struct {
	Name, Description string
	// Variable is what a command names it by.
	Variable string
	// Folder is the project it is for, empty for everywhere; Here says that it is this one.
	Folder  string
	Here    bool
	Updated time.Time
}

// secretsDialog is /secrets: the list, and the form for one.
type secretsDialog struct {
	picker
	keeper SecretKeeper
	form   *secretForm
	// removing asks once more: unlike a fact, a value that is gone is gone.
	removing bool
}

// secretForm is a secret being written. Its value is never drawn, not even its length.
type secretForm struct {
	info SecretInfo
	// known is true for one that is there already, whose name and place do not change.
	known   bool
	value   string
	field   int
	saving  bool
	refused string
}

const (
	secretName = iota
	secretAbout
	secretValue
	secretPlace
)

// addSecret is the row that opens an empty form.
type addSecret struct{}

func (m *Model) openSecrets() tea.Cmd {
	keeper, ok := m.backend.(SecretKeeper)
	if !ok {
		return nil
	}
	d := &secretsDialog{keeper: keeper}
	d.picker = picker{title: "Secrets", loading: true, subtitle: "The agent uses these in a command by their variables and never sees a value: where one comes back, «secret:name» stands in its place."}
	d.loaded = func(m *Model, p *picker, data any) {
		p.items = nil
		list, _ := data.([]SecretInfo)
		for _, group := range []string{"This project", "Everywhere", "Other projects"} {
			for _, s := range list {
				where := "Everywhere"
				if s.Folder != "" {
					where = map[bool]string{true: "This project", false: "Other projects"}[s.Here]
				}
				if where == group {
					p.items = append(p.items, pickItem{label: s.Name, detail: s.Description, right: s.Updated.Local().Format("2006-01-02"), group: group, value: s})
				}
			}
		}
		p.items = append(p.items, pickItem{label: "Add a secret", value: addSecret{}})
	}
	d.below = func(m *Model, item *pickItem) []string {
		s, ok := item.value.(SecretInfo)
		if !ok {
			return nil
		}
		if d.removing {
			return []string{"", m.theme.Fg(m.theme.Palette.Warning).Render("Delete " + s.Name + " and its value? y to delete it, any other key to keep it")}
		}
		out := append([]string{""}, m.fact("In a command", "$"+s.Variable, 14)...)
		if s.Folder != "" {
			out = append(out, m.fact("Project", shortPath(s.Folder), 14)...)
		}
		return out
	}
	m.dialog = d
	return d.reload(m)
}

func (d *secretsDialog) reload(m *Model) tea.Cmd {
	return m.load("secrets", func(ctx context.Context) (any, error) { return d.keeper.Secrets(ctx) })
}

func (d *secretsDialog) view(m *Model) []string {
	if d.form != nil {
		return d.drawForm(m)
	}
	sep := " " + m.theme.Glyphs.Separator + " "
	d.footer = "enter to add one" + sep + "esc to close"
	if item := d.current(); item != nil {
		if _, ok := item.value.(SecretInfo); ok {
			d.footer = "enter to change" + sep + "ctrl+d to delete" + sep + "esc to close"
		}
	}
	return d.picker.view(m)
}

func (d *secretsDialog) drawForm(m *Model) []string {
	t, f := m.theme, d.form
	sep := " " + t.Glyphs.Separator + " "
	cursor := t.Style().Reverse(true).Render(" ")
	row := func(field int, label, text, empty string) string {
		lead, style := "  ", t.Dim()
		active := f.field == field
		if active {
			lead, style = t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" "), t.Fg(t.Palette.Suggestion)
		}
		out := lead + style.Render(padRight(label, 14))
		if text != "" {
			out += t.Fg(t.Palette.Text).Render(text)
		}
		if active && field != secretPlace && !(f.known && field == secretName) {
			out += cursor
		}
		if text == "" {
			out += t.Faint().Render(empty)
		}
		return out
	}
	value, noValue := "", "type or paste it; it is not shown"
	if f.value != "" {
		value = "a value, not shown"
	}
	if f.known {
		noValue = "leave it empty to keep the one there is"
	}
	place := "everywhere"
	if f.info.Folder != "" {
		place = "this project only"
		if !f.info.Here {
			place = shortPath(f.info.Folder)
		}
	}
	body := []string{
		row(secretName, "Name", f.info.Name, "router_admin"),
		row(secretAbout, "What it is", f.info.Description, "the admin password of the router at 192.0.2.1"),
		row(secretValue, "Value", value, noValue),
		row(secretPlace, "Use it", place, ""),
		"",
	}
	about := "The agent reads the name and what it is for. The value goes into this machine's store of keys."
	if f.field == secretPlace && !f.known {
		about = "left and right change where it counts."
	}
	for _, line := range wrapPlain(about, max(m.width-4, 10)) {
		body = append(body, t.Dim().Render(line))
	}
	if f.refused != "" {
		body = append(body, "")
		for _, line := range wrapPlain(f.refused, max(m.width-4, 10)) {
			body = append(body, t.Fg(t.Palette.Error).Render(line))
		}
	}
	next := "enter for the next line" + sep + "ctrl+s to keep it"
	if f.field == f.last() {
		next = "enter to keep it"
	}
	title := "New secret"
	if f.known {
		title = "Change " + f.info.Name
	}
	return m.framed(title, nil, 0, body, next+sep+"ctrl+u to clear"+sep+"esc to go back")
}

func (d *secretsDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	if d.form != nil {
		return d.typeInto(m, msg)
	}
	item := d.current()
	if d.removing {
		d.removing = false
		if item == nil || msg.String() != "y" {
			return nil
		}
		s := item.value.(SecretInfo)
		return m.load("removed", func(ctx context.Context) (any, error) { return nil, d.keeper.RemoveSecret(ctx, s) })
	}
	if item != nil {
		s, known := item.value.(SecretInfo)
		switch msg.String() {
		case "enter":
			d.form = &secretForm{info: s, known: known}
			if known {
				d.form.field = secretAbout
			}
			return nil
		case "ctrl+d", "delete":
			d.removing = known
			return nil
		}
	}
	return d.picker.key(m, msg)
}

func (d *secretsDialog) typeInto(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	f := d.form
	first, last := secretName, f.last()
	if f.known {
		first = secretAbout
	}
	text := f.text()
	switch k := msg.String(); {
	case k == "esc":
		d.form = nil
	case f.saving:
	case k == "ctrl+s", k == "enter" && f.field == last:
		return d.save(m)
	case k == "enter", k == "tab", k == "down":
		f.field = min(f.field+1, last)
	case k == "shift+tab", k == "up":
		f.field = max(f.field-1, first)
	case f.field == secretPlace && (k == "left" || k == "right" || k == "space"):
		// The folder itself is the keeper's to know.
		f.info.Here = f.info.Folder == ""
		f.info.Folder = map[bool]string{true: ".", false: ""}[f.info.Here]
	case text == nil:
	case k == "ctrl+u":
		*text = ""
	case k == "backspace":
		r := []rune(*text)
		*text = string(r[:max(len(r)-1, 0)])
	case msg.Text != "" && msg.Mod&^tea.ModShift == 0:
		*text += msg.Text
	}
	return nil
}

func (f *secretForm) last() int {
	if f.known {
		return secretValue
	}
	return secretPlace
}

func (f *secretForm) text() *string {
	switch f.field {
	case secretName:
		return &f.info.Name
	case secretAbout:
		return &f.info.Description
	case secretValue:
		return &f.value
	}
	return nil
}

func (d *secretsDialog) save(m *Model) tea.Cmd {
	f := d.form
	f.saving, f.refused = true, ""
	info, value := f.info, f.value
	return m.load("saved", func(ctx context.Context) (any, error) { return nil, d.keeper.SetSecret(ctx, info, value) })
}

func (d *secretsDialog) cancel(m *Model) tea.Cmd {
	if d.form != nil {
		d.form = nil
		return nil
	}
	return d.picker.cancel(m)
}

func (d *secretsDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	switch msg.kind {
	case "saved":
		if d.form != nil {
			d.form.saving = false
			if msg.err != nil {
				d.form.refused = msg.err.Error()
				return nil
			}
			d.form = nil
		}
		return d.reload(m)
	case "removed":
		if msg.err != nil {
			return d.picker.update(m, msg)
		}
		return d.reload(m)
	}
	return d.picker.update(m, msg)
}

func (d *secretsDialog) paste(s string) {
	if d.form == nil {
		return
	}
	if d.form.field == secretValue {
		d.form.value += s // a key may have several lines
		return
	}
	if text := d.form.text(); text != nil {
		*text += strings.Join(strings.Fields(s), " ")
	}
}

// Uses names the secrets of a request in a line for the person, empty without any.
func (r PermissionRequest) Uses() string {
	switch len(r.Secrets) {
	case 0:
		return ""
	case 1:
		return "It gets your secret " + r.Secrets[0] + "."
	}
	return "It gets your secrets " + strings.Join(r.Secrets, ", ") + "."
}
