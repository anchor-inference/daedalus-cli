package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
	"github.com/anchor-inference/daedalus-cli/internal/websearch"
)

// WebSearcher is a backend on this machine, where the person sets up who searches the web. It gives nil
// when it was made without that component.
type WebSearcher interface{ WebSearch() SearchKeeper }

func (m *Model) searchKeeper() SearchKeeper {
	if b, ok := m.backend.(WebSearcher); ok {
		return b.WebSearch()
	}
	return nil
}

// SearchKeeper is what /websearch shows and does. *websearch.Feature is one.
type SearchKeeper interface {
	Services(ctx context.Context) (websearch.Services, error)
	Search(ctx context.Context, ask websearch.Ask) (websearch.Answer, error)
	Check(ctx context.Context, id, key string) (websearch.Answer, error)
	// SetKey tries a key and keeps it when the service takes it.
	SetKey(ctx context.Context, id, key string) error
	ForgetKey(ctx context.Context, id string) error
	Move(ctx context.Context, id string, by int) error
	Switch(ctx context.Context, id string, on bool) error
	SetAddress(ctx context.Context, id, address string) error
	SetReader(ctx context.Context, id string) error
}

var _ SearchKeeper = (*websearch.Feature)(nil)

// searchDialog is /websearch: the services in their order, what one of them asks for, and a field to try
// them with.
type searchDialog struct {
	picker
	keeper   SearchKeeper
	services websearch.Services

	// entering is the service whose key or address is typed. A key is never drawn.
	entering *websearch.Service
	typed    string
	// removing asks once more before a key is forgotten.
	removing bool
	// reading is the list of the readers to choose from.
	reading *picker
	trial   *searchTrial

	// busy is what is waited for; said is what came of the last thing, about the service in of.
	busy   string
	said   string
	of     string
	failed bool
}

// searchTrial is the try-it field and what it brought.
type searchTrial struct {
	field  *textedit.Editor
	within int
	answer *websearch.Answer
	failed string
	top    int
}

var searchTimes = []struct{ value, label string }{{"", "any time"}, {"day", "the last day"}, {"week", "the last week"}, {"month", "the last month"}, {"year", "the last year"}}

// The rows that are no service.
const (
	tryRow    = "try"
	readerRow = "reader"
)

func (m *Model) openWebSearch(query string) tea.Cmd {
	keeper := m.searchKeeper()
	if keeper == nil {
		return nil
	}
	d := &searchDialog{keeper: keeper}
	d.picker = picker{title: "Web search", loading: true, subtitle: "The agent's searches go to the first of these. One that does not answer is left for the next."}
	d.below = func(m *Model, item *pickItem) []string { return d.about(m, item) }
	m.dialog = d
	if query = strings.TrimSpace(query); query != "" {
		d.try(query)
		return tea.Batch(d.reload(m), d.search(m))
	}
	return d.reload(m)
}

func (d *searchDialog) reload(m *Model) tea.Cmd {
	return m.load("services", func(ctx context.Context) (any, error) { return d.keeper.Services(ctx) })
}

// do is something that takes a while or changes the list.
func (d *searchDialog) do(m *Model, of, doing string, fn func(ctx context.Context) (string, error)) tea.Cmd {
	if d.busy != "" {
		return nil
	}
	d.busy, d.of, d.said, d.failed = doing, of, "", false
	return tea.Batch(m.load("done", func(ctx context.Context) (any, error) { return fn(ctx) }), m.tick())
}

// service is the one pointed at, nil on the other rows.
func (d *searchDialog) service() *websearch.Service {
	if item := d.current(); item != nil {
		if s, ok := item.value.(websearch.Service); ok {
			return &s
		}
	}
	return nil
}

func (d *searchDialog) list(m *Model) {
	at := any(nil)
	if item := d.current(); item != nil {
		at = rowID(*item)
	}
	d.items = []pickItem{{label: "Try a search", detail: "see who answers, with what and how fast", value: tryRow}}
	for _, group := range []struct {
		title string
		in    func(s websearch.Service) bool
	}{
		{"Asked in this order", func(s websearch.Service) bool { return s.Ready && s.On }},
		{"Switched off", func(s websearch.Service) bool { return s.Ready && !s.On }},
		{"Not set up", func(s websearch.Service) bool { return !s.Ready }},
	} {
		for _, s := range d.services.Services {
			if group.in(s) {
				d.items = append(d.items, pickItem{label: s.Label, detail: serviceState(m.now(), s), group: group.title, value: s})
			}
		}
	}
	reader := "nobody"
	for _, s := range d.services.Services {
		if s.ID == d.services.Reader {
			reader = s.Label
		}
	}
	d.items = append(d.items, pickItem{label: "Read by", detail: reader, group: "Pages that WebFetch cannot read by itself", value: readerRow})
	for i, item := range d.items {
		if rowID(item) == at {
			d.cursor = i
		}
	}
}

func rowID(item pickItem) any {
	if s, ok := item.value.(websearch.Service); ok {
		return s.ID
	}
	return item.value
}

// serviceState is how a service stands, in a few words.
func serviceState(now time.Time, s websearch.Service) string {
	if !s.Ready {
		if s.Needs == websearch.NeedsAddress {
			return "needs an address, or its component"
		}
		return "needs a key"
	}
	var parts []string
	switch {
	case s.Fault != nil:
		// The service's own sentence is below the list.
		why, _, _ := strings.Cut(s.Fault.Why, ": ")
		parts = append(parts, why)
	case s.Worked > 0:
		parts = append(parts, "answered "+relativeTime(now, time.Unix(s.Worked, 0)))
	}
	switch {
	case s.Needs == websearch.NeedsModel:
		parts = append(parts, "where the provider of the model has one")
	case s.From == "stored":
		parts = append(parts, "its key is stored")
	case s.From == "settings":
		parts = append(parts, s.Address)
	case s.From == "installed":
		parts = append(parts, "runs on this machine")
	case s.From != "":
		parts = append(parts, "uses "+s.From)
	default:
		parts = append(parts, "works without a key")
	}
	return strings.Join(parts, ", ")
}

// about is what the row pointed at means, and what came of the last try.
func (d *searchDialog) about(m *Model, item *pickItem) []string {
	t := m.theme
	s := d.service()
	if d.removing && s != nil {
		return []string{"", t.Fg(t.Palette.Warning).Render("Forget the stored key of " + s.Label + "? y to forget it, any other key to keep it")}
	}
	out := []string{""}
	say := func(text string) {
		for _, line := range wrapPlain(text, max(m.width-4, 10)) {
			out = append(out, t.Dim().Render(line))
		}
	}
	switch {
	case item.value == readerRow:
		say("Pages that are drawn by a script or refuse WebFetch go to this service, by their address. Those in your own network never do.")
	case s == nil:
	case s.Fault != nil:
		if d.said == "" || d.of != s.ID { // otherwise it is said below
			say(s.Label + " " + s.Fault.Why)
		}
		if until := time.Unix(s.Fault.Until, 0); s.On && until.After(m.now()) {
			say("The others are asked first for " + formatElapsed(until.Sub(m.now()).Round(time.Second)) + " more.")
		}
	case !s.Ready && s.Needs == websearch.NeedsAddress:
		say("Your own search engine. /components installs one here; enter takes the address of one that runs already.")
	case s.Needs == websearch.NeedsNothing && s.From == "":
		say("It answers without a key, up to a limit that all of these share. With a key the limit is yours.")
	}
	if s != nil && s.KeyURL != "" && (s.From == "" || s.Fault != nil) {
		out = append(out, t.Dim().Render("Get a key at ")+m.link(s.KeyURL))
	}
	switch {
	case d.busy != "":
		out = append(out, m.spin()+t.Dim().Render(" "+d.busy+t.Glyphs.Ellipsis))
	case d.said != "" && d.of == rowID(*item):
		colour := t.Palette.Success
		if d.failed {
			colour = t.Palette.Error
		}
		for _, line := range wrapPlain(d.said, max(m.width-4, 10)) {
			out = append(out, t.Fg(colour).Render(line))
		}
	}
	return out
}

func (d *searchDialog) view(m *Model) []string {
	switch {
	case d.trial != nil:
		return d.trialView(m)
	case d.reading != nil:
		return d.reading.view(m)
	case d.entering != nil:
		return d.form(m)
	}
	sep := " " + m.theme.Glyphs.Separator + " "
	hints := []string{"enter to open"}
	if s := d.service(); s != nil {
		switch {
		case !s.Ready:
			hints = []string{"enter to set it up"}
		default:
			hints = []string{"enter to check", "shift+up/down to move", "space to switch off"}
			if !s.On {
				hints = []string{"space to switch on"}
			}
			if s.TakesKey() {
				hints = append(hints, "e for the key")
			} else if s.Needs == websearch.NeedsAddress {
				hints = append(hints, "e for the address")
			}
			if s.Stored() || s.From == "settings" {
				hints = append(hints, "ctrl+d to forget")
			}
		}
	}
	d.footer = strings.Join(append(hints, "esc to close"), sep)
	return d.picker.view(m)
}

// form asks for the key or the address of a service.
func (d *searchDialog) form(m *Model) []string {
	t := m.theme
	s := d.entering
	address := s.Needs == websearch.NeedsAddress
	inner := max(m.width-4, 10)
	var body []string
	say := func(text string) {
		for _, line := range wrapPlain(text, inner) {
			body = append(body, t.Dim().Render(line))
		}
	}
	title, empty := "Key for "+s.Label, "paste the key"
	if address {
		title, empty = "Address of "+s.Label, "http://127.0.0.1:8888"
		say("Where your instance answers. Its settings must allow the json format.")
	} else {
		say("It is tried with one search before it is stored.")
		body = append(body, t.Dim().Render("Get a key at ")+m.link(s.KeyURL))
	}
	field := t.Style().Reverse(true).Render(" ") + t.Faint().Render(empty)
	switch {
	case d.typed == "":
	case address:
		field = t.Fg(t.Palette.Text).Render(d.typed) + t.Style().Reverse(true).Render(" ")
	default:
		field = t.Fg(t.Palette.Text).Render("a key, not shown") + t.Style().Reverse(true).Render(" ")
	}
	body = append(body, "", t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Pointer+" ")+field)
	if d.busy != "" {
		body = append(body, "", m.spin()+t.Dim().Render(" "+d.busy+t.Glyphs.Ellipsis))
	}
	if d.failed && d.said != "" {
		body = append(body, "")
		for _, line := range wrapPlain(d.said, inner) {
			body = append(body, t.Fg(t.Palette.Error).Render(line))
		}
	}
	sep := " " + t.Glyphs.Separator + " "
	return m.framed(title, nil, 0, body, "enter to check and store it"+sep+"ctrl+u to clear"+sep+"esc to go back")
}

// trialView is the try-it field with what the search brought.
func (d *searchDialog) trialView(m *Model) []string {
	t := m.theme
	r := d.trial
	inner := max(m.width-4, 10)
	text := r.field.Value()
	cursor := min(r.field.Cursor(), len(text))
	field := t.Style().Reverse(true).Render(" ") + t.Faint().Render("what to search for")
	if text != "" {
		under, rest := " ", ""
		if cursor < len(text) {
			first := []rune(text[cursor:])[0]
			under, rest = string(first), text[cursor+len(string(first)):]
		}
		colour := t.Fg(t.Palette.Text)
		field = colour.Render(text[:cursor]) + t.Style().Reverse(true).Render(under) + colour.Render(rest)
	}
	head := []string{
		t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Prompt+" ") + field,
		t.Dim().Render("  Pages from " + searchTimes[r.within].label),
		"",
	}
	var rows []string
	add := func(style func(...string) string, text, indent string) {
		for _, line := range wrapPlain(text, inner-len(indent)) {
			rows = append(rows, indent+style(line))
		}
	}
	switch {
	case d.busy != "":
		rows = append(rows, m.spin()+t.Dim().Render(" "+d.busy+t.Glyphs.Ellipsis))
	case r.failed != "":
		add(t.Fg(t.Palette.Error).Render, r.failed, "")
	case r.answer != nil:
		a := r.answer
		for _, p := range a.Passed {
			add(t.Fg(t.Palette.Warning).Render, p.Label+" "+p.Why, "")
		}
		what := countOf(len(a.Results), "result")
		if a.Text != "" {
			what = "a report"
		}
		rows = append(rows, t.Fg(t.Palette.Success).Render(a.Label)+t.Dim().Render(" answered in "+a.Took()+" with "+what))
		if a.Remark != "" {
			add(t.Dim().Render, a.Remark, "")
		}
		for _, one := range a.Results {
			rows = append(rows, "")
			title := one.Title
			if one.Date != "" {
				title += "  " + one.Date
			}
			rows = append(rows, t.Fg(t.Palette.Text).Render(ansiTruncate(m, title, inner)), t.Fg(t.Palette.Suggestion).Render(ansiTruncate(m, one.URL, inner)))
			if one.Snippet != "" {
				rows = append(rows, t.Dim().Render(ansiTruncate(m, one.Snippet, inner)))
			}
		}
		if a.Text != "" {
			rows = append(rows, "")
			for _, line := range strings.Split(a.Text, "\n") {
				add(t.Fg(t.Palette.Text).Render, line, "")
			}
		}
	}
	room := max(m.pageRoom()-len(head), 3)
	r.top = step(r.top, 0, max(len(rows)-room, 0)+1)
	shown := rows[r.top:min(r.top+room, len(rows))]
	sep := " " + t.Glyphs.Separator + " "
	hint := "enter to search" + sep + "tab for the time" + sep
	if len(rows) > room {
		hint += "up/down to read on" + sep
	}
	return m.framed("Try a search", nil, 0, append(head, shown...), hint+"esc to go back")
}

// searchFound is the end of one search, which may be of a field that was left.
type searchFound struct {
	trial  *searchTrial
	answer websearch.Answer
	err    error
}

func countOf(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return itoa(n) + " " + what
}

func (d *searchDialog) try(query string) {
	d.trial = &searchTrial{field: textedit.New()}
	d.trial.field.InsertText(query)
}

func (d *searchDialog) search(m *Model) tea.Cmd {
	r := d.trial
	ask := websearch.Ask{Query: strings.TrimSpace(r.field.Value()), TimeRange: searchTimes[r.within].value}
	if ask.Query == "" || d.busy != "" {
		return nil
	}
	r.answer, r.failed, r.top, d.busy = nil, "", 0, "Searching"
	return tea.Batch(m.load("found", func(ctx context.Context) (any, error) {
		a, err := d.keeper.Search(ctx, ask)
		return searchFound{r, a, err}, nil
	}), m.tick())
}

func (d *searchDialog) paste(s string) {
	s = strings.Join(strings.Fields(s), " ")
	switch {
	case d.trial != nil:
		d.trial.field.InsertText(s)
	case d.entering != nil && d.busy == "":
		d.typed += s
	}
}

func (d *searchDialog) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	return nil
}

func (d *searchDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch {
	case d.trial != nil:
		return d.trialKey(m, msg)
	case d.reading != nil:
		return d.reading.key(m, msg)
	case d.entering != nil:
		return d.formKey(m, msg)
	}
	s := d.service()
	if d.removing {
		d.removing = false
		if s == nil || msg.String() != "y" {
			return nil
		}
		return d.do(m, s.ID, "Forgetting it", func(ctx context.Context) (string, error) { return "", d.keeper.ForgetKey(ctx, s.ID) })
	}
	stroke := msg.String()
	if d.loading || d.err != "" {
		return d.picker.key(m, msg)
	}
	if s == nil {
		if item := d.current(); stroke == "enter" && item != nil {
			if item.value == readerRow {
				d.chooseReader(m)
			} else {
				d.try("")
			}
			return nil
		}
		return d.picker.key(m, msg)
	}
	if d.busy != "" && stroke != "esc" {
		return nil
	}
	move := func(by int) tea.Cmd {
		if !s.Ready || !s.On {
			return nil
		}
		return d.do(m, s.ID, "Moving it", func(ctx context.Context) (string, error) { return "", d.keeper.Move(ctx, s.ID, by) })
	}
	switch stroke {
	case "shift+up", "K":
		return move(-1)
	case "shift+down", "J":
		return move(1)
	case "space":
		if !s.Ready {
			return nil
		}
		return d.do(m, s.ID, "Switching it", func(ctx context.Context) (string, error) { return "", d.keeper.Switch(ctx, s.ID, !s.On) })
	case "e":
		if s.Needs != websearch.NeedsModel {
			d.enter(s)
		}
		return nil
	case "ctrl+d":
		switch {
		case s.Stored():
			d.removing = true
		case s.From == "settings":
			return d.do(m, s.ID, "Forgetting it", func(ctx context.Context) (string, error) { return "", d.keeper.SetAddress(ctx, s.ID, "") })
		}
		return nil
	case "enter":
		if !s.Ready {
			d.enter(s)
			return nil
		}
		return d.do(m, s.ID, "Asking "+s.Label, func(ctx context.Context) (string, error) {
			a, err := d.keeper.Check(ctx, s.ID, "")
			if err != nil {
				return "", err
			}
			if a.Text != "" {
				return "It answered in " + a.Took() + ".", nil
			}
			return "It answered in " + a.Took() + " with " + countOf(len(a.Results), "result") + ".", nil
		})
	}
	return d.picker.key(m, msg)
}

func (d *searchDialog) enter(s *websearch.Service) {
	d.entering, d.typed, d.said, d.failed = s, "", "", false
	if s.Needs == websearch.NeedsAddress && s.From == "settings" {
		d.typed = s.Address
	}
}

func (d *searchDialog) formKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch k := msg.String(); {
	case k == "esc":
		// What is being tried is tried to its end, and the list says what came of it.
		d.entering, d.typed, d.said = nil, "", ""
	case d.busy != "":
	case k == "enter":
		s, typed := d.entering, strings.TrimSpace(d.typed)
		if typed == "" {
			return nil
		}
		if s.Needs == websearch.NeedsAddress {
			return d.do(m, s.ID, "Trying it", func(ctx context.Context) (string, error) {
				return "It answers.", d.keeper.SetAddress(ctx, s.ID, typed)
			})
		}
		return d.do(m, s.ID, "Trying the key", func(ctx context.Context) (string, error) {
			return "The key works and is stored.", d.keeper.SetKey(ctx, s.ID, typed)
		})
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

func (d *searchDialog) chooseReader(m *Model) {
	p := &picker{title: "Who reads the pages that WebFetch cannot", footer: "enter to choose " + m.theme.Glyphs.Separator + " esc to go back",
		items: []pickItem{{label: "Nobody", detail: "the agent is told why the page could not be read", value: ""}}}
	for _, s := range d.services.Services {
		if !s.Reads {
			continue
		}
		detail := "with your key"
		switch {
		case s.CanRead() && s.From == "":
			detail = "without a key, up to its limit"
		case !s.CanRead():
			detail = "needs a key first"
		}
		p.items = append(p.items, pickItem{label: s.Label, detail: detail, value: s.ID})
	}
	p.cursor = max(slices.IndexFunc(p.items, func(i pickItem) bool { return i.value == d.services.Reader }), 0)
	p.extra = func(_ *Model, msg tea.KeyPressMsg, _ *pickItem) (tea.Cmd, bool) {
		if msg.String() != "esc" {
			return nil, false
		}
		d.reading = nil
		return nil, true
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd {
		d.reading = nil
		return d.do(m, readerRow, "Keeping it", func(ctx context.Context) (string, error) {
			return "", d.keeper.SetReader(ctx, item.value.(string))
		})
	}
	d.reading = p
}

func (d *searchDialog) trialKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	r := d.trial
	switch msg.String() {
	case "esc":
		d.trial, d.busy = nil, ""
		return d.reload(m)
	case "enter":
		return d.search(m)
	case "tab":
		r.within = (r.within + 1) % len(searchTimes)
	case "shift+tab":
		r.within = (r.within + len(searchTimes) - 1) % len(searchTimes)
	case "up":
		r.top--
	case "down":
		r.top++
	case "pgup":
		r.top -= m.pageRoom() / 2
	case "pgdown":
		r.top += m.pageRoom() / 2
	default:
		r.field.HandleKey(msg)
	}
	return nil
}

func (d *searchDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	switch msg.kind {
	case "services":
		d.loading = false
		if msg.err != nil {
			d.err = capital(msg.err.Error())
			return nil
		}
		d.services = msg.data.(websearch.Services)
		d.list(m)
	case "found":
		found := msg.data.(searchFound)
		if d.trial != found.trial {
			return nil
		}
		d.busy = ""
		if found.err != nil {
			d.trial.failed = capital(found.err.Error())
			return nil
		}
		d.trial.answer = &found.answer
	case "done":
		d.busy = ""
		if d.failed = msg.err != nil; d.failed {
			d.said = capital(msg.err.Error())
		} else {
			d.said, _ = msg.data.(string)
			d.entering, d.typed = nil, ""
		}
		return d.reload(m)
	}
	return nil
}
