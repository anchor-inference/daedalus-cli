package local

import (
	"bufio"
	"context"
	"encoding/json"
	"os"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// copies are the sessions made from conversations of other agents, the latest of each.
func (b *Backend) copies(ctx context.Context) (map[[2]string]engine.SessionRow, error) {
	p, err := b.engine(ctx)
	if err != nil {
		return nil, err
	}
	var found struct {
		Sessions []engine.SessionRow `json:"sessions"`
	}
	if err := p.Call(ctx, "session.list", map[string]any{"limit": 1_000_000}, &found); err != nil {
		return nil, err
	}
	copies := map[[2]string]engine.SessionRow{}
	for _, s := range found.Sessions {
		if s.Origin == nil {
			continue
		}
		of := [2]string{s.Origin.Agent, s.Origin.ID}
		if _, later := copies[of]; !later {
			copies[of] = s
		}
	}
	return copies, nil
}

// ForeignSessions are the conversations other agents keep on this machine, the newest first.
func (b *Backend) ForeignSessions(ctx context.Context) ([]tui.ForeignSession, error) {
	copies, err := b.copies(ctx)
	if err != nil {
		return nil, err
	}
	list, err := b.foreign.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]tui.ForeignSession, 0, len(list))
	for _, c := range list {
		out = append(out, tui.ForeignSession{Agent: c.Agent, AgentName: c.AgentName, ID: c.ID, Title: c.Title, Cwd: permission.Real(c.Cwd), Branch: c.Branch, Updated: c.Updated,
			Bytes: c.Bytes, Copy: copies[[2]string{c.Agent, c.ID}].ID})
	}
	return out, nil
}

// ImportSession makes a session of another agent's conversation, or finds the one made before.
func (b *Backend) ImportSession(ctx context.Context, agent, id string, again bool) (tui.ImportedSession, error) {
	none := tui.ImportedSession{}
	copies, err := b.copies(ctx)
	if err != nil {
		return none, err
	}
	read, err := b.foreign.Read(ctx, agent, id)
	if err != nil {
		return none, err
	}
	before, there := copies[[2]string{agent, id}]
	there = there && !again
	found := b.imported(before.ID, before.Title, before.Cwd, tui.ImportThere)
	if there && before.Origin.Mark == read.Mark {
		return found, nil
	}
	if there && !before.Untouched {
		found.State = tui.ImportAhead
		return found, nil
	}

	note := read.Note()
	cwd := permission.Real(read.Cwd)
	if st, err := os.Stat(cwd); read.Cwd == "" || err != nil || !st.IsDir() {
		// The project was moved or deleted. It goes on here rather than nowhere.
		if read.Cwd != "" {
			note += " Its folder " + read.Cwd + " is not there any more, so it goes on in this one."
		}
		cwd = b.opt.Cwd
	}
	messages, err := b.writeMessages(read.Messages)
	if err != nil {
		return none, err
	}
	defer os.Remove(messages)
	ask := engine.ImportSession{Cwd: cwd, Branch: read.Branch, Title: read.Title, Model: read.Model, Note: note, Messages: messages,
		Origin: engine.Origin{Agent: agent, Name: read.AgentName, ID: id, Mark: read.Mark}}
	if !read.Created.IsZero() {
		ask.CreatedAt = read.Created.UnixMilli()
	}
	if !read.Updated.IsZero() {
		ask.UpdatedAt = read.Updated.UnixMilli()
	}
	state := tui.ImportNew
	if there {
		ask.Replace, state = before.ID, tui.ImportUpdated
	}
	p, err := b.engine(ctx)
	if err != nil {
		return none, err
	}
	var made struct {
		SessionID string `json:"session_id"`
	}
	err = p.Call(ctx, "session.import", ask, &made)
	if there && engine.Reason(err) == engine.ReasonBusy {
		// Somebody has it open and may be about to write in it: it is left as it is.
		return found, nil
	}
	if err != nil {
		return none, err
	}
	title := read.Title
	if there {
		title = before.Title
	}
	result := b.imported(made.SessionID, title, cwd, state)
	result.Note = note
	return result, nil
}

func (b *Backend) imported(id, title, cwd string, state tui.ImportState) tui.ImportedSession {
	s := tui.ImportedSession{ID: id, Title: title, Cwd: cwd, State: state, Command: "dae --resume " + id}
	if permission.Real(cwd) != b.opt.Cwd {
		s.Elsewhere, s.Command = true, "cd "+ShellQuote(cwd)+" && "+s.Command
	}
	return s
}

// writeMessages puts messages into a file for the engine: a long conversation does not fit into one
// message of the protocol.
func (b *Backend) writeMessages(messages []engine.ImportMessage) (path string, err error) {
	f, err := os.CreateTemp(b.temp, "import-*.jsonl")
	if err != nil {
		return "", err
	}
	defer func() {
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, m := range messages {
		if err := enc.Encode(m); err != nil {
			return "", err
		}
	}
	return f.Name(), w.Flush()
}
