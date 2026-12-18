package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

// The questions the agent leaves and works on: a count in the footer, and /questions to answer them
// when the person likes. One that stops the work is questionDialog's.

// SideQuestionKeeper takes the answers. The questions themselves come with the session and as
// SideQuestionsChanged.
type SideQuestionKeeper interface {
	AnswerSideQuestions(ctx context.Context, answers []SideAnswer) error
}

// SideQuestion is one that waits for the person. Why says what hangs on it.
type SideQuestion struct {
	ID       string
	Question string
	Why      string
	Options  []string
	At       time.Time
}

// SideAnswer is what the person says to one of them: an option, their own text, or neither.
type SideAnswer struct {
	ID       string
	Selected []string
	Text     string
	// Decide leaves it to the agent, Dismiss puts the question aside.
	Decide, Dismiss bool
}

// SideQuestionsChanged replaces the list of those that wait.
type SideQuestionsChanged struct{ Items []SideQuestion }

// SideQuestionsAnswered is what the person answered, for the transcript.
type SideQuestionsAnswered struct{ Answers []AnsweredQuestion }

type AnsweredQuestion struct{ Question, Answer string }

func (SideQuestionsChanged) isEvent()  {}
func (SideQuestionsAnswered) isEvent() {}

// sideQuestions are the waiting questions and what the person has chosen for them so far. The choices
// outlive the dialog: somebody closes it to look something up.
type sideQuestions struct {
	items  []SideQuestion
	drafts map[string]*sideDraft
}

// sideDraft is the choice for one question. chosen counts its rows, -1 while nothing is chosen.
type sideDraft struct {
	cursor, chosen int
	own            *textedit.Editor
}

func (s *sideQuestions) draft(id string) *sideDraft {
	if s.drafts == nil {
		s.drafts = map[string]*sideDraft{}
	}
	if s.drafts[id] == nil {
		s.drafts[id] = &sideDraft{chosen: -1, own: textedit.New()}
	}
	return s.drafts[id]
}

// label is the count for the footer and for the line that ends a turn.
func (s *sideQuestions) label() string {
	if n := len(s.items); n > 0 {
		return fmt.Sprintf("%d %s", n, plural(n, "question", "questions"))
	}
	return ""
}

func (m *Model) sideAnswered(e SideQuestionsAnswered) {
	var lines []string
	for _, a := range e.Answers {
		lines = append(lines, a.Question+" "+m.theme.Glyphs.ArrowRight+" "+a.Answer)
	}
	m.appendBlock(&block{kind: blockAnswers, at: m.now(), tool: &toolCall{answers: lines, finished: true}})
}

// The rows after a question's own options.
const (
	rowOwn = iota
	rowDecide
	rowDismiss
	ownRows
)

// sideDialog is /questions: all that wait under each other, the one pointed at with its reason and its
// answers. What is chosen is sent together, so that the agent reads it at once.
type sideDialog struct {
	asides *sideQuestions
	// id is the question pointed at; empty on the row that sends.
	id     string
	typing bool
}

func (m *Model) openQuestions(line string) tea.Cmd {
	if len(m.asides.items) == 0 {
		return m.answer(line, "No question is waiting. The agent leaves one here when it can go on without the answer.")
	}
	d := &sideDialog{asides: &m.asides, id: m.asides.items[0].ID}
	for _, q := range m.asides.items {
		if d.said(q) == "" {
			d.id = q.ID
			break
		}
	}
	m.dialog = d
	return nil
}

// at is the place of the question pointed at, the number of questions for the row that sends. One that
// the agent took back while the person looked at it gives its place to the next.
func (d *sideDialog) at() int {
	items := d.asides.items
	for i, q := range items {
		if q.ID == d.id {
			return i
		}
	}
	if d.id != "" && len(items) > 0 {
		d.id, d.typing = items[0].ID, false
		return 0
	}
	return len(items)
}

func (d *sideDialog) point(at int) {
	d.typing = false
	switch items := d.asides.items; {
	case at < 0:
	case at < len(items):
		d.id = items[at].ID
	case len(items) > 1 && len(d.answers()) > 0:
		d.id = ""
	}
}

// said is the choice for a question in words, empty while there is none.
func (d *sideDialog) said(q SideQuestion) string {
	draft := d.asides.draft(q.ID)
	switch n := draft.chosen - len(q.Options); {
	case draft.chosen < 0:
		return ""
	case n < 0:
		return q.Options[draft.chosen]
	case n == rowDecide:
		return "You decide"
	case n == rowDismiss:
		return "Put aside"
	}
	return strings.TrimSpace(draft.own.Expanded())
}

func (d *sideDialog) answers() []SideAnswer {
	var out []SideAnswer
	for _, q := range d.asides.items {
		said := d.said(q)
		if said == "" {
			continue
		}
		a := SideAnswer{ID: q.ID}
		switch n := d.asides.draft(q.ID).chosen - len(q.Options); {
		case n < 0:
			a.Selected = []string{said}
		case n == rowDecide:
			a.Decide = true
		case n == rowDismiss:
			a.Dismiss = true
		default:
			a.Text = said
		}
		out = append(out, a)
	}
	return out
}

func (d *sideDialog) view(m *Model) []string {
	t, g := m.theme, m.theme.Glyphs
	items := d.asides.items
	if len(items) == 0 {
		return m.framed("Questions", nil, 0, []string{t.Dim().Render("The agent has settled them itself.")}, "esc to close")
	}
	at := d.at()
	inner := max(m.width-4, 10)
	narrow := *m
	narrow.width = inner - 2
	var rows []string
	// from and to are the rows of the question pointed at, pointer is that of its answer.
	from, to, pointer := 0, 0, 0
	for i, q := range items {
		said := d.said(q)
		mark := t.Dim().Render(g.Box)
		if said != "" {
			mark = t.Fg(t.Palette.Success).Render(g.Check)
		}
		if i != at {
			text := t.Fg(t.Palette.Text).Render(ansi.Truncate(q.Question, max(inner-2, 4), g.Ellipsis))
			if said != "" {
				answer := ansi.Truncate(oneLine(said), max(inner/3, 8), g.Ellipsis)
				room := inner - ansi.StringWidth(answer) - 4
				text = joinEnds(t.Dim().Render(ansi.Truncate(q.Question, max(room, 4), g.Ellipsis)), t.Fg(t.Palette.Text).Render(answer), inner-2)
			}
			rows = append(rows, mark+" "+text)
			continue
		}
		if i > 0 {
			rows = append(rows, "")
		}
		from = len(rows)
		for n, line := range wrapPlain(q.Question, inner-2) {
			lead := "  "
			if n == 0 {
				lead = mark + " "
			}
			rows = append(rows, lead+t.Bold().Render(line))
		}
		if q.Why != "" {
			for _, line := range wrapPlain(q.Why, inner-2) {
				rows = append(rows, "  "+t.Dim().Render(line))
			}
		}
		draft := d.asides.draft(q.ID)
		labels := append(append([]string(nil), q.Options...), "Type something else", "You decide", "Put it aside")
		for n, label := range labels {
			pointed := draft.cursor == n
			if pointed {
				pointer = len(rows)
			}
			if n == len(q.Options)+rowOwn {
				if pointed && d.typing {
					for _, line := range narrow.typedOption(n+1, "", draft.own, "type your answer") {
						rows = append(rows, "  "+line)
					}
					continue
				}
				if !draft.own.Empty() {
					label = oneLine(draft.own.Value())
				}
			}
			if draft.chosen == n {
				label += " " + g.Check
			}
			for _, line := range narrow.option(n+1, label, pointed) {
				rows = append(rows, "  "+line)
			}
		}
		to = len(rows)
		if i < len(items)-1 {
			rows = append(rows, "")
		}
	}
	answers := len(d.answers())
	if len(items) > 1 && answers > 0 {
		send := fmt.Sprintf("Send %d %s", answers, plural(answers, "answer", "answers"))
		line := "  " + t.Fg(t.Palette.Text).Render(send)
		if at == len(items) {
			line = t.Fg(t.Palette.Suggestion).Render(g.Pointer + " " + send)
		}
		rows = append(rows, "", line)
		if at == len(items) {
			from, to, pointer = len(rows)-1, len(rows), len(rows)-1
		}
	}
	if room := m.pageRoom(); len(rows) > room {
		// As much of the question as there is room for, and the pointer in any case.
		top := max(min(max(to-room, 0), from), pointer-room+1)
		rows = rows[top:min(top+room, len(rows))]
	}
	keys := []string{"enter to choose"}
	switch {
	case d.typing:
		keys = []string{"enter to take it", "esc to leave it"}
	case at == len(items):
		keys = []string{"enter to send"}
	}
	if len(items) > 1 && !d.typing {
		keys = append(keys, "tab for the next question")
	}
	if !d.typing {
		keys = append(keys, "esc to answer later")
	}
	return m.framed("Questions", nil, 0, rows, strings.Join(keys, " "+g.Separator+" "))
}

func (d *sideDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	items := d.asides.items
	if len(items) == 0 {
		return d.cancel(m)
	}
	at := d.at()
	if d.typing {
		draft := d.asides.draft(d.id)
		switch msg.String() {
		case "esc":
			d.typing = false
			if draft.own.Empty() && draft.chosen == draft.cursor {
				draft.chosen = -1
			}
			return nil
		case "tab", "up":
			d.typing = false
		default:
			if draft.own.HandleKey(msg) != textedit.Submit {
				return nil
			}
			d.typing = false
			if draft.own.Empty() {
				return nil
			}
			return d.choose(m, at, draft.cursor)
		}
	}
	action, taken := m.action(msg, "Select", "Confirmation")
	if taken {
		return nil
	}
	switch action {
	case "select:cancel", "confirm:no":
		return d.cancel(m)
	case "select:previous", "confirm:previous":
		d.move(at, -1)
		return nil
	case "select:next", "confirm:next":
		d.move(at, 1)
		return nil
	case "select:accept", "confirm:yes":
		if at == len(items) {
			return d.send(m)
		}
		return d.choose(m, at, d.asides.draft(d.id).cursor)
	}
	switch msg.String() {
	case "left", "shift+tab":
		d.point(at - 1)
		return nil
	case "right", "tab":
		d.point(at + 1)
		return nil
	}
	if at == len(items) {
		return nil
	}
	if i, ok := digit(msg); ok {
		if i < len(items[at].Options)+ownRows {
			d.asides.draft(d.id).cursor = i
			return d.choose(m, at, i)
		}
		return nil
	}
	if draft := d.asides.draft(d.id); len(msg.Text) > 0 && draft.cursor == len(items[at].Options)+rowOwn {
		// Typing on the row that takes an answer is the answer.
		d.typing = true
		draft.own.HandleKey(msg)
	}
	return nil
}

// move goes through the answers of a question, and from its last one on to the next question.
func (d *sideDialog) move(at, delta int) {
	items := d.asides.items
	if at == len(items) {
		if delta < 0 {
			d.point(at - 1)
		}
		return
	}
	draft := d.asides.draft(d.id)
	switch next := draft.cursor + delta; {
	case next < 0:
		d.point(at - 1)
	case next >= len(items[at].Options)+ownRows:
		d.point(at + 1)
	default:
		draft.cursor = next
	}
}

// choose takes a row as the answer. A question that is alone is sent with it; otherwise the next one
// without an answer comes, and at last the row that sends.
func (d *sideDialog) choose(m *Model, at, row int) tea.Cmd {
	items := d.asides.items
	draft := d.asides.draft(items[at].ID)
	if row == len(items[at].Options)+rowOwn && !d.typing && (draft.own.Empty() || draft.chosen == row) {
		d.typing = true
		return nil
	}
	draft.chosen = row
	if len(items) == 1 {
		return d.send(m)
	}
	for i := 1; i < len(items); i++ {
		if next := (at + i) % len(items); d.said(items[next]) == "" {
			d.point(next)
			return nil
		}
	}
	d.point(len(items))
	return nil
}

func (d *sideDialog) send(m *Model) tea.Cmd {
	answers := d.answers()
	m.closeDialog()
	for _, a := range answers {
		delete(d.asides.drafts, a.ID)
	}
	keeper, ok := m.backend.(SideQuestionKeeper)
	if !ok || len(answers) == 0 {
		return nil
	}
	return m.call("questions", func(ctx context.Context) error { return keeper.AnswerSideQuestions(ctx, answers) })
}

func (d *sideDialog) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	return nil
}

func (d *sideDialog) update(*Model, dialogMsg) tea.Cmd { return nil }

func (d *sideDialog) paste(s string) {
	if d.typing {
		d.asides.draft(d.id).own.Paste(s)
	}
}
