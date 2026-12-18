package remote

import (
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// state is everything that has a current value rather than a history. It travels whole.
type state struct {
	SessionID  string        `json:"session_id"`
	Title      string        `json:"title"`
	Model      string        `json:"model"`
	ModelLabel string        `json:"model_label"`
	Effort     string        `json:"effort"`
	Usage      usageView     `json:"usage"`
	Todos      []todoView    `json:"todos"`
	Queue      []queueView   `json:"queue"`
	Pending    []pendingView `json:"pending"`
	Answered   []answered    `json:"answered"`
}

type usageView struct {
	Input   int     `json:"input"`
	Output  int     `json:"output"`
	Cached  int     `json:"cached"`
	Context int     `json:"context"`
	Window  int     `json:"window"`
	CostUSD float64 `json:"cost_usd"`
}

type todoView struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

type queueView struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type pendingView struct {
	ID       string     `json:"id"`
	Kind     string     `json:"kind"`
	Tool     string     `json:"tool,omitempty"`
	Text     string     `json:"text,omitempty"`
	Similar  string     `json:"similar,omitempty"`
	Diff     string     `json:"diff,omitempty"`
	Elevated bool       `json:"elevated,omitempty"`
	Items    []itemView `json:"items,omitempty"`
	At       string     `json:"at"`
}

type itemView struct {
	Header  string       `json:"header"`
	Text    string       `json:"text"`
	Multi   bool         `json:"multi"`
	Custom  bool         `json:"custom"`
	Options []optionView `json:"options"`
}

type optionView struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

func permissionView(r tui.PermissionRequest) pending {
	text := r.Text
	if r.Description != "" && r.Description != r.Text {
		text = r.Description + "\n" + r.Text
	}
	if uses := r.Uses(); uses != "" {
		text += "\n\n" + uses
	}
	// The app draws plain text, where a character that turns the direction around hides a part as well as
	// it does here.
	view := pendingView{ID: r.ID, Kind: "approval", Tool: r.Tool, Text: clip(tui.Visible(text), 4000), Similar: tui.Visible(r.Similar), Elevated: r.Elevated}
	if r.Change != nil {
		view.Diff = unified(*r.Change, maxDiff)
	}
	return pending{id: r.ID, kind: "approval", view: view}
}

// planView puts a plan as an approval: allowing it starts the work, refusing it with a word sends the
// agent back to it, as the same two answers do here.
func planView(p tui.Plan) pending {
	return pending{id: p.ID, kind: "plan", view: pendingView{ID: p.ID, Kind: "approval", Tool: "Plan", Text: clip(p.Text, 4000)}}
}

func questionView(q tui.Question) pending {
	view := pendingView{ID: q.ID, Kind: "question"}
	for _, item := range q.Items {
		one := itemView{Header: item.Header, Text: item.Text, Multi: item.Multi, Custom: item.Custom, Options: []optionView{}}
		for _, o := range item.Options {
			one.Options = append(one.Options, optionView{o.Label, o.Description})
		}
		view.Items = append(view.Items, one)
	}
	return pending{id: q.ID, kind: "question", view: view, items: len(q.Items)}
}

// state is the session as it stands. The lock is held.
func (b *Bridge) state() state {
	u := b.usage
	out := state{
		Title: b.title(), Model: b.info.Model, ModelLabel: b.info.Model, Effort: b.info.Effort,
		Usage: usageView{Input: u.InputTokens + u.CacheRead + u.CacheWrite, Output: u.OutputTokens, Cached: u.CacheRead, Context: u.ContextTokens, Window: u.ContextWindow, CostUSD: u.CostUSD},
		Todos: []todoView{}, Queue: []queueView{}, Pending: []pendingView{}, Answered: append([]answered{}, b.answered...),
	}
	for _, m := range b.models {
		if m.ID == b.info.Model && m.Label != "" {
			out.ModelLabel = m.Label
		}
	}
	for _, t := range b.todos {
		out.Todos = append(out.Todos, todoView{t.Text, [...]string{"pending", "active", "done"}[t.Status]})
	}
	for _, q := range b.held {
		out.Queue = append(out.Queue, queueView{q.ID, clip(q.Text, maxText)})
	}
	for _, p := range b.asked {
		out.Pending = append(out.Pending, p.view)
	}
	return out
}

// title is what the app lists the session by: its own title, or its first words until it has one.
func (b *Bridge) title() string {
	if t := strings.TrimSpace(b.info.Title); t != "" {
		return t
	}
	for _, r := range b.log.records {
		if r.Kind == "user" {
			return clip(strings.Join(strings.Fields(r.Text), " "), 100)
		}
	}
	return ""
}
