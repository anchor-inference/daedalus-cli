package tui

import (
	"context"
	"errors"
	"slices"
	"time"
)

// FakeAgents are the conversations of a machine for tests.
type FakeAgents struct {
	Rows []AgentRow
	// Asked are the things done, as "stop api".
	Asked  []string
	Begun  []NewAgent
	Opened []*FakeAgentView
	// Refuse is what starting one ends with.
	Refuse error
}

// FakeAgentView is a conversation opened from the list.
type FakeAgentView struct {
	*Fake
	Whole, Closed bool
}

func (v *FakeAgentView) Close() { v.Closed = true }

// NewFakeAgents has one conversation in each state.
func NewFakeAgents(now time.Time) *FakeAgents {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	return &FakeAgents{Rows: []AgentRow{
		{ID: "own", Kind: AgentInTerminal, Title: "Design the settings page", Folder: "/work/project", Model: "anthropic/claude-sonnet-5", AgentGrants: AgentGrants{Mode: "auto"}, State: AgentIdle, Since: ago(time.Minute), Address: "own"},
		{ID: "api", Kind: AgentInBackground, Session: "s-api", Title: "Move the API to the new router", Folder: "/work/trees/api", Origin: "/work/project", Branch: "worktree-api", Model: "anthropic/claude-sonnet-5",
			AgentGrants: AgentGrants{Mode: "auto"}, State: AgentWorks, Doing: "Running go test ./...", Since: ago(12 * time.Minute), CostUSD: 1.42, Goal: "All tests pass on the new router", Address: "api"},
		{ID: "push", Kind: AgentInBackground, Session: "s-push", Title: "Prepare the release", Folder: "/work/project", AgentGrants: AgentGrants{Mode: "ask"}, State: AgentPermission, Doing: "Bash git push origin v1.2.0", Since: ago(3 * time.Minute), CostUSD: 0.31, Address: "push"},
		{ID: "docs", Kind: AgentInBackground, Session: "s-docs", Title: "Write the guide", Folder: "/work/site", State: AgentDone, Prompt: "Write a guide for people who install it for the first time",
			Said: "The guide is in docs/first-steps.md.\nIt has five parts.", Since: ago(2 * time.Hour), CostUSD: 0.2, Asides: 2},
		{ID: "cut", Kind: AgentInBackground, Session: "s-cut", Title: "Update the dependencies", Folder: "/work/site", State: AgentInterrupted, Doing: "Interrupted at: Running npm update", Since: ago(26 * time.Hour)},
		{ID: "night", Kind: AgentScheduled, Session: "s-night", Title: "the schedule nightly-tests", Folder: "/work/project", State: AgentQuestion, Doing: "Which of the two failing tests first?", Since: ago(time.Minute), Address: "night"},
	}}
}

func (f *FakeAgents) Own() string { return "own" }

func (f *FakeAgents) Watch(context.Context) <-chan AgentRows {
	out := make(chan AgentRows, 1)
	out <- AgentRows{Rows: f.Rows}
	return out
}

func (f *FakeAgents) at(id string) *AgentRow {
	i := slices.IndexFunc(f.Rows, func(r AgentRow) bool { return r.ID == id })
	if i < 0 {
		return &AgentRow{}
	}
	return &f.Rows[i]
}

func (f *FakeAgents) Open(_ context.Context, row AgentRow, whole bool) (AgentView, error) {
	if row.ID == "" {
		return nil, errors.New("there is no such agent")
	}
	f.at(row.ID).Address = row.ID
	v := &FakeAgentView{Fake: NewFake(row.Folder), Whole: whole}
	v.History = []Event{UserMessage{ID: "u", Text: firstOf(row.Prompt, row.Title)}, TextDelta{MessageID: "a", Text: "I look at it."}, MessageDone{MessageID: "a"}}
	f.Opened = append(f.Opened, v)
	return v, nil
}

func (f *FakeAgents) Begin(_ context.Context, n NewAgent) (AgentRow, error) {
	if f.Refuse != nil {
		return AgentRow{}, f.Refuse
	}
	f.Begun = append(f.Begun, n)
	r := AgentRow{ID: "new", Kind: AgentInBackground, Title: n.Prompt, Folder: n.Folder, State: AgentQueued}
	f.Rows = append(f.Rows, r)
	return r, nil
}

func (f *FakeAgents) did(what string, row AgentRow) error {
	f.Asked = append(f.Asked, what+" "+row.ID)
	return nil
}

func (f *FakeAgents) GoOn(_ context.Context, row AgentRow) error      { return f.did("go on", row) }
func (f *FakeAgents) Interrupt(_ context.Context, row AgentRow) error { return f.did("interrupt", row) }
func (f *FakeAgents) Stop(_ context.Context, row AgentRow) error      { return f.did("stop", row) }
func (f *FakeAgents) Remove(_ context.Context, row AgentRow) (string, error) {
	return "The worktree has 1 changed file and was kept, on the branch worktree-api: /work/trees/api", f.did("remove", row)
}

func (f *FakeAgents) Models(context.Context) ([]ModelOption, error) {
	return []ModelOption{{ID: "anthropic/claude-opus-5-5", Label: "Opus"}, {ID: "openai/gpt-6", Label: "GPT"}}, nil
}
