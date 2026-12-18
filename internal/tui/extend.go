package tui

import (
	"context"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

// Extension is what a person installs from others.
type Extension string

const (
	SkillExtension   Extension = "skill"
	PackageExtension Extension = "package"
)

// Extender installs skills and packages, updates and removes them. What somebody published is fetched
// first, then shown, and put in place only when the person takes it.
type Extender interface {
	Packages(ctx context.Context) ([]PackageInfo, error)
	EnablePackage(ctx context.Context, name string, enabled bool) error
	// Offer fetches what source names: a folder, owner/repo at GitHub or an address. name is one of the
	// Choices of an offer before. The last offer stays until it is taken or another takes its place.
	Offer(ctx context.Context, kind Extension, source, name string) (Offer, error)
	// OfferUpdate fetches an installed one again.
	OfferUpdate(ctx context.Context, kind Extension, name string) (Offer, error)
	TakeOffer(ctx context.Context) error
	Remove(ctx context.Context, kind Extension, name string) error
}

// Offer is what was fetched and is not installed.
type Offer struct {
	Name string
	// Summary is what it brings, and above all what of it runs on the machine. Text is the whole of a
	// skill's SKILL.md.
	Summary, Text string
	// Choices, when there are any, are the things the source has: one of them is to be named.
	Choices []OfferChoice
	// Nothing says that it is there already, in its newest version. Asks says that a person has to look at
	// it: any but an update that brings nothing new that runs and undoes nothing they changed.
	Nothing, Asks bool
}

// OfferChoice is one of several. Source and Name ask for it.
type OfferChoice struct{ Label, Detail, Source, Name string }

// PackageInfo is an installed package.
type PackageInfo struct {
	Name, Description, Version, From string
	// Contents counts what it brings, Runs are lines about what of it runs by itself or has rights.
	Contents string
	Runs     []string
	// Settings are lines about the variables it reads, Unused what of it is not used here.
	Settings, Unused []string
	Enabled          bool
}

// openExtensions shows the list again, and above it what has just happened, if anything: the line for
// such things is below the prompt, which a list covers.
func (m *Model) openExtensions(kind Extension, happened string) tea.Cmd {
	open := m.openSkills
	if kind == PackageExtension {
		open = m.openPackages
	}
	cmd := open()
	if p, ok := m.dialog.(*picker); ok {
		p.subtitle = happened
	}
	return cmd
}

// skillGroups are the headings of the list, in their order.
var skillGroups = []string{"Global", "Project", "From packages"}

func skillGroup(s SkillInfo) int {
	switch {
	case s.Package != "":
		return 2
	case s.Scope == "project" || s.Scope == "local":
		return 1
	}
	return 0
}

// openSkills lists the skills, to use one or, where the backend can, to switch it, install another,
// update and remove it.
func (m *Model) openSkills() tea.Cmd {
	sep := " " + m.theme.Glyphs.Separator + " "
	p := &picker{title: "Skills", empty: "No skills were found. They are folders with a SKILL.md, here or in your own skills folder.", footer: "enter to use one" + sep + "esc to close"}
	m.dialog = p
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		s := item.value.(SkillInfo)
		if !s.Enabled || !s.Typed {
			return nil
		}
		m.closeDialog()
		m.editor.SetValue("/" + s.Name + " ")
		return nil
	}
	keeper, ok := m.backend.(SkillKeeper)
	if !ok {
		p.filterable = true
		for _, c := range m.commands {
			if c.Source == CommandSkill {
				p.items = append(p.items, pickItem{label: "/" + c.Name, detail: c.Description, right: c.Scope, value: SkillInfo{Name: c.Name, Enabled: true, Typed: true}})
			}
		}
		return nil
	}
	p.loading, p.footer = true, "enter to use"+sep+"space on or off"+sep+"i install"+sep+"u update"+sep+"d remove"+sep+"esc to close"
	reload := m.load("skills", func(ctx context.Context) (any, error) { return keeper.Skills(ctx) })
	p.loaded = func(m *Model, p *picker, data any) {
		skills, _ := data.([]SkillInfo)
		skills = slices.Clone(skills)
		slices.SortStableFunc(skills, func(a, b SkillInfo) int { return skillGroup(a) - skillGroup(b) })
		p.items = nil
		for _, s := range skills {
			item := pickItem{label: s.Name, detail: s.Description, group: skillGroups[skillGroup(s)], value: s}
			if s.Typed {
				item.label = "/" + s.Name
			}
			if !s.Enabled {
				item.right = "off"
			}
			p.items = append(p.items, item)
		}
	}
	p.below = func(m *Model, item *pickItem) []string {
		s := item.value.(SkillInfo)
		from := shortPath(s.Source)
		if s.From != "" {
			from = s.From + sep + from
		}
		out := append([]string{""}, m.fact("From", from, 10)...)
		if s.Edited {
			out = append(out, m.fact("Changed", "by you since it was installed, so it is not updated by itself", 10)...)
		}
		switch {
		case !s.Enabled && skillGroup(s) == 1:
			out = append(out, m.fact("Off", "in this folder: it does not start, and the next conversation is not told of it", 10)...)
		case !s.Enabled:
			out = append(out, m.fact("Off", "everywhere: it does not start, and the next conversation is not told of it", 10)...)
		case !s.Typed:
			out = append(out, m.fact("Starts", "by the model alone", 10)...)
		}
		return out
	}
	m.extending(p, SkillExtension, func(item pickItem) extended {
		s := item.value.(SkillInfo)
		return extended{name: s.Name, updates: s.Updates, removes: s.Removes, loss: "Its folder is deleted: " + shortPath(s.Source),
			toggle: func(ctx context.Context) error { return keeper.EnableSkill(ctx, s.Name, !s.Enabled) }}
	})
	return reload
}

// openPackages lists the installed packages.
func (m *Model) openPackages() tea.Cmd {
	keeper, ok := m.backend.(Extender)
	if !ok {
		return nil
	}
	sep := " " + m.theme.Glyphs.Separator + " "
	p := &picker{title: "Packages", loading: true, empty: "None yet. A package is a repository with skills, agents, commands, hooks or MCP servers, such as a plugin for Claude Code. Press i to install one.",
		footer: "space on or off" + sep + "i install" + sep + "u update" + sep + "d remove" + sep + "esc to close"}
	m.dialog = p
	p.loaded = func(m *Model, p *picker, data any) {
		packages, _ := data.([]PackageInfo)
		p.items = nil
		for _, it := range packages {
			item := pickItem{label: it.Name, detail: firstOf(it.Description, it.Contents), right: it.Version, value: it}
			if !it.Enabled {
				item.right = "off"
			}
			p.items = append(p.items, item)
		}
	}
	p.below = func(m *Model, item *pickItem) []string {
		it := item.value.(PackageInfo)
		out := append([]string{""}, m.fact("Brings", it.Contents, 10)...)
		out = append(out, m.fact("From", it.From, 10)...)
		for i, part := range [][]string{it.Runs, it.Settings} {
			label := []string{"Runs", "Reads"}[i]
			for j, line := range part {
				if j == 4 {
					out = append(out, m.fact("", m.theme.Glyphs.Ellipsis+" and more: dae packages list", 10)...)
					break
				}
				rows := m.fact(label, visible(oneLine(line)), 10)
				out, label = append(out, rows[:min(len(rows), 2)]...), ""
			}
		}
		if len(it.Unused) > 0 {
			out = append(out, m.fact("Not used", strings.Join(it.Unused, ", "), 10)...)
		}
		return out
	}
	m.extending(p, PackageExtension, func(item pickItem) extended {
		it := item.value.(PackageInfo)
		return extended{name: it.Name, updates: true, removes: true, loss: "Its files are deleted, with whatever it has kept.",
			toggle: func(ctx context.Context) error { return keeper.EnablePackage(ctx, it.Name, !it.Enabled) }}
	})
	return m.load("package", func(ctx context.Context) (any, error) { return keeper.Packages(ctx) })
}

// extended is one row of either list, and what can be done with it.
type extended struct {
	name             string
	updates, removes bool
	// loss is what removing it deletes.
	loss   string
	toggle func(ctx context.Context) error
}

// extending gives a list the keys to install, update, remove and switch.
func (m *Model) extending(p *picker, kind Extension, of func(pickItem) extended) {
	keeper, installs := m.backend.(Extender)
	field := textedit.New()
	footer := p.footer
	done := func() { p.typing, p.subtitle, p.footer = false, "", footer }
	ask := func() {
		p.footer = "enter to look at it " + m.theme.Glyphs.Separator + " esc to go back"
		p.subtitle = "A folder, owner/repo at GitHub, or an address: " + field.Value() + "_"
	}
	p.pasted = func(s string) { field.InsertText(s); ask() }
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if p.typing {
			if msg.String() == "esc" {
				done()
				return nil, true
			}
			if field.HandleKey(msg) != textedit.Submit {
				ask()
				return nil, true
			}
			source := strings.TrimSpace(field.Value())
			done()
			if source == "" {
				return nil, true
			}
			return m.offer(kind, func(ctx context.Context) (Offer, error) { return keeper.Offer(ctx, kind, source, "") }), true
		}
		key := msg.String()
		if key == "i" && installs {
			p.typing = true
			field.Reset()
			ask()
			return nil, true
		}
		if item == nil {
			return nil, false
		}
		it := of(*item)
		switch {
		case key == "space":
			item.right = m.theme.Glyphs.Ellipsis
			return m.extend(kind, "", it.toggle), true
		case key == "u" && installs && it.updates:
			return m.offer(kind, func(ctx context.Context) (Offer, error) { return keeper.OfferUpdate(ctx, kind, it.name) }), true
		case key == "u" && installs:
			p.subtitle = "Nothing is known of where " + it.name + " could be updated from"
			return nil, true
		case (key == "d" || key == "delete") && installs && it.removes:
			m.removeExtension(keeper, kind, it)
			return nil, true
		case (key == "d" || key == "delete") && installs:
			p.subtitle = it.name + " is not installed here: it belongs to the project, to a package or to another program"
			return nil, true
		}
		return nil, false
	}
}

// extend changes something and shows the list as it is then.
func (m *Model) extend(kind Extension, done string, fn func(ctx context.Context) error) tea.Cmd {
	asker := m.dialog
	return func() tea.Msg {
		if err := fn(m.ctx); err != nil {
			return dialogMsg{kind: string(kind), err: err, asker: asker}
		}
		return thenMsg(func(m *Model) tea.Cmd {
			// What is off or gone is not in the menu of commands either.
			cmds := []tea.Cmd{m.loadCommands()}
			if m.dialog == asker {
				cursor := 0
				if p, ok := asker.(*picker); ok && done == "" {
					cursor = p.cursor
				}
				cmds = append(cmds, m.openExtensions(kind, done))
				m.dialog.(*picker).cursor = cursor
			}
			return tea.Batch(cmds...)
		})
	}
}

func (m *Model) removeExtension(keeper Extender, kind Extension, it extended) {
	p := &picker{title: "Remove " + it.name + "?", subtitle: it.loss, numbered: true, items: []pickItem{{label: "Yes", value: true}, {label: "No", value: false}}}
	p.closed = func(m *Model) tea.Cmd { return m.openExtensions(kind, "") }
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		if !item.value.(bool) {
			return m.openExtensions(kind, "")
		}
		p.loading = true
		return m.extend(kind, "Removed "+it.name, func(ctx context.Context) error { return keeper.Remove(ctx, kind, it.name) })
	}
	m.dialog = p
}

// offer waits for what is fetched and then asks about it.
func (m *Model) offer(kind Extension, fetch func(ctx context.Context) (Offer, error)) tea.Cmd {
	keeper := m.backend.(Extender)
	p := &picker{title: "Install a " + string(kind), loading: true, footer: "enter to look at one " + m.theme.Glyphs.Separator + " esc to go back"}
	p.closed = func(m *Model) tea.Cmd { return m.openExtensions(kind, "") }
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		c := item.value.(OfferChoice)
		return m.offer(kind, func(ctx context.Context) (Offer, error) { return keeper.Offer(ctx, kind, c.Source, c.Name) })
	}
	m.dialog = p
	return func() tea.Msg {
		o, err := fetch(m.ctx)
		if err != nil {
			return dialogMsg{kind: string(kind), err: err, asker: p}
		}
		return thenMsg(func(m *Model) tea.Cmd {
			if m.dialog != p {
				return nil
			}
			switch {
			case o.Nothing:
				return m.openExtensions(kind, o.Name+" is there, in its newest version")
			case len(o.Choices) > 0:
				p.loading, p.filterable = false, true
				for _, c := range o.Choices {
					p.items = append(p.items, pickItem{label: c.Label, detail: c.Detail, value: c})
				}
			case !o.Asks:
				return m.extend(kind, "Updated "+o.Name, keeper.TakeOffer)
			default:
				m.dialog = &offerDialog{keeper: keeper, kind: kind, offer: o}
			}
			return nil
		})
	}
}

// offerDialog shows what would be installed, and asks.
type offerDialog struct {
	keeper Extender
	kind   Extension
	offer  Offer
	cursor int
	busy   bool
	err    string
}

func (d *offerDialog) content(m *Model, width int) []string {
	text := d.offer.Summary
	if d.offer.Text != "" {
		text += "\n\n" + m.dashes() + "\n" + d.offer.Text
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line == m.dashes() {
			out = append(out, line)
			continue
		}
		for _, row := range wrapPlain(visible(strings.TrimSuffix(line, "\r")), width) {
			out = append(out, m.theme.Fg(m.theme.Palette.Text).Render(row))
		}
	}
	return out
}

func (d *offerDialog) view(m *Model) []string {
	t := m.theme
	tail := []string{t.Fg(t.Palette.Text).Render("Install it, for all your projects?")}
	if d.err != "" {
		tail = nil
		for _, line := range wrapPlain(d.err, m.width-2) {
			tail = append(tail, t.Fg(t.Palette.Error).Render(line))
		}
	}
	tail = append(append(tail, m.option(1, "Yes", d.cursor == 0)...), m.option(2, "No", d.cursor == 1)...)
	content, more := d.content(m, max(m.width-2, 8)), ""
	if room := max(m.height-len(tail)-8, 3); len(content) > room {
		more = "ctrl+o shows all " + itoa(len(content)) + " lines"
		content = append(content[:room-1:room-1], t.Dim().Render(t.Glyphs.Ellipsis+" +"+itoa(len(content)-room+1)+" lines"))
	}
	body := append(append([]string{m.dashes()}, content...), m.dashes())
	body = append(append(body, tail...), "")
	if d.busy {
		body = append(body, m.hints("installing"+t.Glyphs.Ellipsis))
	} else {
		body = append(body, m.hints("enter to answer", "esc to go back", more))
	}
	return m.boxed(t.Palette.Permission, "Install the "+string(d.kind)+" "+visible(d.offer.Name), "", body)
}

func (d *offerDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	if msg.String() == "ctrl+o" {
		m.openText("Install the "+string(d.kind)+" "+d.offer.Name, func(width int) []string { return d.content(m, width) })
		return nil
	}
	if d.busy {
		return nil
	}
	action, taken := m.action(msg, "Confirmation", "Select")
	if taken {
		return nil
	}
	switch action {
	case "confirm:previous", "select:previous":
		d.cursor = step(d.cursor, -1, 2)
	case "confirm:next", "select:next":
		d.cursor = step(d.cursor, 1, 2)
	case "confirm:yes", "select:accept":
		return d.answer(m, d.cursor)
	case "confirm:no", "select:cancel":
		return d.answer(m, 1)
	default:
		if i, ok := digit(msg); ok && i < 2 {
			return d.answer(m, i)
		}
	}
	return nil
}

func (d *offerDialog) answer(m *Model, i int) tea.Cmd {
	if i == 1 {
		return m.openExtensions(d.kind, "")
	}
	d.busy, d.err = true, ""
	return m.extend(d.kind, "Installed "+d.offer.Name, d.keeper.TakeOffer)
}

func (d *offerDialog) cancel(m *Model) tea.Cmd { return m.openExtensions(d.kind, "") }

func (d *offerDialog) update(_ *Model, msg dialogMsg) tea.Cmd {
	d.busy = false
	if msg.err != nil {
		d.err = msg.err.Error()
	}
	return nil
}
