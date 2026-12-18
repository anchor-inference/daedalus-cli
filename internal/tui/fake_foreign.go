package tui

import (
	"context"
	"fmt"
	"time"
)

func (f *FakeLocal) ForeignSessions(ctx context.Context) ([]ForeignSession, error) {
	now, cwd := f.now(), f.info.Cwd
	return []ForeignSession{
		{Agent: "claude", AgentName: "Claude Code", ID: "c-1", Title: "Wrong totals on the invoice page", Cwd: cwd, Branch: "main", Updated: now.Add(-40 * time.Minute), Bytes: 2_400_000},
		{Agent: "codex", AgentName: "Codex", ID: "x-1", Title: "Show dates in the reader's zone", Cwd: cwd, Branch: "dates", Updated: now.Add(-5 * time.Hour), Bytes: 310_000, Copy: "s-6602"},
		{Agent: "grok", AgentName: "Grok CLI", ID: "g-1", Title: "Rename the helper", Cwd: "/work/other", Branch: "main", Updated: now.Add(-30 * time.Hour), Bytes: 52_000},
	}, nil
}

func (f *FakeLocal) ImportSession(ctx context.Context, agent, id string, again bool) (ImportedSession, error) {
	f.sleep(ctx, 15)
	made := ImportedSession{ID: "s-" + id, Cwd: f.info.Cwd, State: ImportNew}
	switch {
	case agent == "grok":
		made.Cwd, made.Elsewhere = "/work/other", true
	case agent == "codex" && !again:
		made.ID, made.State = "s-6602", ImportAhead
	}
	made.Command = fmt.Sprintf("dae --resume %s", made.ID)
	if made.Elsewhere {
		made.Command = "cd " + made.Cwd + " && " + made.Command
	}
	return made, nil
}
