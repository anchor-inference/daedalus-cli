package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// handler is the backend as the engine sees it.
type handler struct{ b *Backend }

func (h handler) Notify(method string, params json.RawMessage) {
	if method != "event" {
		return
	}
	var e engine.Event
	if json.Unmarshal(params, &e) == nil {
		h.b.event(e)
	}
}

func (h handler) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "tool.call":
		return decoded(params, func(c engine.ToolCall) (any, error) { return h.b.toolCall(ctx, c), nil })
	case "permission.request":
		return decoded(params, func(r engine.PermissionRequest) (any, error) { return h.b.permissionRequest(ctx, r), nil })
	case "question.ask":
		return decoded(params, func(q engine.QuestionRequest) (any, error) { return h.b.question(ctx, q), nil })
	case "text.clean":
		// What a server or a hook said to the engine. It is cleaned as every answer is, in Outgoing.
		decoder := json.NewDecoder(bytes.NewReader(params))
		decoder.UseNumber()
		var v any
		err := decoder.Decode(&v)
		return v, err
	}
	return nil, &engine.Error{Code: -32601, Message: "the client has no method " + method, Data: engine.ErrorData{Reason: engine.ReasonInvalid}}
}

// Outgoing takes the person's secrets out of everything that goes to the engine, and so to a model and
// into the conversation's file. Nothing else has to think of them: not a new tool, not a new message.
// The keys of the providers are for the engine itself.
func (h handler) Outgoing(method string, v any) any {
	switch method {
	case "initialize", "credentials.set", "providers.check":
		return v
	}
	return secrets.Everywhere(h.b.opt.Secrets, v)
}

func decoded[T any](params json.RawMessage, do func(T) (any, error)) (any, error) {
	var v T
	if err := json.Unmarshal(params, &v); err != nil {
		return nil, &engine.Error{Code: -32602, Message: err.Error(), Data: engine.ErrorData{Reason: engine.ReasonInvalid}}
	}
	return do(v)
}

func at(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// event takes one event of the engine: what the backend itself must know of it, then the screen's
// form. It runs in the engine's reader, in order, so a prompt is known here before the first call
// made for it.
func (b *Backend) event(e engine.Event) {
	b.mu.Lock()
	if b.holding && (e.SessionID != b.session.ID || !b.live) {
		b.stash = append(b.stash, e)
		b.mu.Unlock()
		return
	}
	if e.SessionID != b.session.ID {
		b.mu.Unlock()
		return
	}
	switch e.Kind {
	case "turn.started":
		var p engine.TurnStarted
		_ = json.Unmarshal(e.Payload, &p)
		b.running = p.RunID
	case "turn.ended":
		b.running = ""
	case "user.message":
		var p engine.UserMessage
		_ = json.Unmarshal(e.Payload, &p)
		if b.snap != nil {
			b.snap.Begin(p.ID)
		}
	case "usage.changed":
		var p engine.UsageChanged
		_ = json.Unmarshal(e.Payload, &p)
		b.usage = usageOf(p.Usage, p.ContextUsed, p.ContextWindow)
	case "goal.changed":
		var p engine.GoalChanged
		_ = json.Unmarshal(e.Payload, &p)
		b.goal = p.Goal
	case "session.updated":
		var p struct {
			Session engine.SessionInfo `json:"session"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		b.session = p.Session
	}
	b.follow(e)
	stream := b.stream
	p, id := b.proc, b.session.ID
	b.mu.Unlock()
	var shorter engine.Compaction
	if e.Kind == "compaction" && json.Unmarshal(e.Payload, &shorter) == nil && shorter.State == "finished" && p != nil {
		// The provider has to read the conversation anew as it is, so what the components say may
		// be as it is now. This is the engine's reader, which must not wait for the engine.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			b.brief(ctx, p, id)
		}()
	}
	for _, out := range b.translate(e, stream) {
		b.emit(out)
	}
}

// history is a snapshot's events as the screen draws them.
func (b *Backend) history(events []engine.Event) []tui.Event {
	var out []tui.Event
	stream := map[string]bool{}
	for _, e := range events {
		out = append(out, b.translate(e, stream)...)
	}
	return secrets.Everywhere(b.opt.Secrets, out)
}

// translate turns one event of the engine into the screen's. stream holds the messages whose text
// came in pieces: what comes whole, as all of history does, is given as one piece.
func (b *Backend) translate(e engine.Event, stream map[string]bool) []tui.Event {
	switch e.Kind {
	case "turn.started":
		return decode(e, func(p engine.TurnStarted) []tui.Event { return one(tui.TurnStarted{RunID: p.RunID, At: at(p.At)}) })
	case "user.message":
		return decode(e, func(p engine.UserMessage) []tui.Event {
			id := p.ClientID
			if id == "" {
				id = p.ID
			}
			return one(tui.UserMessage{ID: id, Text: p.Text, Display: p.Display, Images: len(p.Images), At: at(p.At)})
		})
	case "message.delta":
		return decode(e, func(p engine.MessageText) []tui.Event {
			stream[p.Channel+p.MessageID] = true
			return one(piece(p))
		})
	case "message.done":
		return decode(e, func(p engine.MessageText) []tui.Event {
			id := messageID(p)
			if stream[p.Channel+p.MessageID] || p.Channel != "thinking" && stream["text"+p.MessageID] {
				delete(stream, p.Channel+p.MessageID)
				return one(tui.MessageDone{MessageID: id})
			}
			if p.Text == "" {
				return nil
			}
			return []tui.Event{piece(p), tui.MessageDone{MessageID: id}}
		})
	case "message.discarded":
		return decode(e, func(p engine.MessageText) []tui.Event {
			return []tui.Event{tui.MessageDiscarded{MessageID: thinkingID(p.MessageID)}, tui.MessageDiscarded{MessageID: p.MessageID}}
		})
	case "tool.started":
		return decode(e, func(p engine.ToolStarted) []tui.Event {
			return one(tui.ToolStarted{ID: p.ID, Name: p.Name, Input: p.Input, Parent: p.Parent, At: at(p.At)})
		})
	case "tool.output":
		return decode(e, func(p engine.ToolOutput) []tui.Event { return one(tui.ToolProgress{ID: p.ID, Text: p.Text}) })
	case "tool.finished":
		return decode(e, b.finished)
	case "todos.changed":
		return decode(e, func(p struct {
			Items []engine.TodoItem `json:"items"`
		}) []tui.Event {
			return one(tui.TodosChanged{Items: todos(p.Items)})
		})
	case "questions.changed":
		return decode(e, func(p struct {
			Items []engine.SideQuestion `json:"items"`
		}) []tui.Event {
			return one(tui.SideQuestionsChanged{Items: sideQuestions(p.Items)})
		})
	case "questions.answered":
		return decode(e, func(p struct {
			Answers []tui.AnsweredQuestion `json:"answers"`
		}) []tui.Event {
			return one(tui.SideQuestionsAnswered{Answers: p.Answers})
		})
	case "queue.changed":
		return decode(e, func(p struct {
			Items []engine.QueuedItem `json:"items"`
		}) []tui.Event {
			return one(tui.QueueChanged{Items: queue(p.Items)})
		})
	case "usage.changed":
		return decode(e, func(p engine.UsageChanged) []tui.Event {
			return one(tui.UsageChanged{Usage: usageOf(p.Usage, p.ContextUsed, p.ContextWindow)})
		})
	case "subagent.changed":
		return decode(e, func(p engine.SubagentChanged) []tui.Event {
			return one(tui.SubagentChanged{ID: p.ID, Name: p.Name, Description: p.Description, State: p.State, Detail: p.Activity, ToolCalls: p.ToolCalls, Tokens: p.Tokens, Background: p.Background, Again: p.Again})
		})
	case "compaction":
		return decode(e, func(p engine.Compaction) []tui.Event {
			return one(tui.CompactionChanged{Running: p.State == "started", Summary: p.Summary, Auto: p.Reason == "auto", Before: p.Before, After: p.After, Err: p.Error})
		})
	case "retry":
		return decode(e, func(p engine.Retry) []tui.Event {
			return one(tui.RetryScheduled{Attempt: p.Attempt, Max: p.Max, In: time.Duration(p.InMs) * time.Millisecond, Reason: p.Reason, Message: p.Message})
		})
	case "session.updated":
		return decode(e, func(p struct {
			Session engine.SessionInfo `json:"session"`
		}) []tui.Event {
			return []tui.Event{tui.SessionUpdated{Info: b.info(p.Session)}, tui.ModelChanged{Model: p.Session.Model, Effort: p.Session.Effort}}
		})
	case "goal.changed":
		return decode(e, func(p engine.GoalChanged) []tui.Event { return one(tui.GoalChanged{Goal: goalOf(p.Goal)}) })
	case "goal.note":
		return decode(e, func(p engine.GoalNote) []tui.Event { return one(goalNote(p)) })
	case "mcp.changed":
		return decode(e, func(p struct {
			Servers []engine.MCPServer `json:"servers"`
		}) []tui.Event {
			return one(tui.MCPChanged{Servers: servers(p.Servers)})
		})
	case "hook":
		return decode(e, func(p engine.Hook) []tui.Event {
			return one(tui.HookRan{Event: p.Event, Command: p.Command, Outcome: p.Outcome, Message: p.Message})
		})
	case "notice":
		return decode(e, func(p engine.Notice) []tui.Event {
			level := map[string]tui.NoticeLevel{"warning": tui.NoticeWarning, "error": tui.NoticeError}[p.Level]
			return one(tui.Notice{Level: level, Text: p.Text})
		})
	case "turn.ended":
		return decode(e, func(p engine.TurnEnded) []tui.Event {
			out := tui.TurnEnded{RunID: p.RunID, At: at(p.At), Usage: usageOf(p.Usage, 0, 0), Structured: p.Structured,
				Outcome: map[string]tui.TurnOutcome{"interrupted": tui.TurnInterrupted, "failed": tui.TurnFailed, "limit": tui.TurnLimited}[p.Outcome]}
			out.Usage.Duration = time.Duration(p.DurationMs) * time.Millisecond
			if p.Error != nil {
				out.Err, out.Reason = p.Error.Message, p.Error.Reason
			}
			return one(out)
		})
	}
	return nil
}

func decode[T any](e engine.Event, to func(T) []tui.Event) []tui.Event {
	var p T
	if json.Unmarshal(e.Payload, &p) != nil {
		return nil
	}
	return to(p)
}

func one(e tui.Event) []tui.Event { return []tui.Event{e} }

// The thinking and the text of one reply share an id in the engine. On the screen they are two
// messages.
func thinkingID(id string) string { return id + "-thinking" }

func messageID(p engine.MessageText) string {
	if p.Channel == "thinking" {
		return thinkingID(p.MessageID)
	}
	return p.MessageID
}

func piece(p engine.MessageText) tui.Event {
	if p.Channel == "thinking" {
		return tui.ThinkingDelta{MessageID: thinkingID(p.MessageID), Text: p.Text}
	}
	return tui.TextDelta{MessageID: p.MessageID, Text: p.Text}
}

func (b *Backend) finished(p engine.ToolFinished) []tui.Event {
	var out []tui.Event
	var meta struct {
		Changes []hands.Change `json:"changes"`
		Receipt *hands.Receipt `json:"receipt"`
	}
	_ = json.Unmarshal(p.Meta, &meta)
	for _, c := range meta.Changes {
		out = append(out, tui.FileChanged{ToolID: p.ID, Change: b.changeOf(c)})
	}
	done := tui.ToolFinished{ID: p.ID, Output: p.Output, IsError: p.IsError, At: at(p.At)}
	if r := meta.Receipt; r != nil {
		done.Receipt = &tui.Receipt{Claim: r.Claim, Command: r.Command, ExitCode: r.ExitCode, TestsRun: r.TestsRun, TestsSkipped: r.TestsSkipped, DurationMs: r.DurationMs, Digest: r.Digest,
			Verified: r.Verified, Why: r.Why, At: at(r.At)}
	}
	return append(out, done)
}

func todos(items []engine.TodoItem) []tui.Todo {
	out := make([]tui.Todo, 0, len(items))
	for _, t := range items {
		out = append(out, tui.Todo{Text: t.Text, ActiveText: t.ActiveText, Status: map[string]tui.TodoStatus{"pending": tui.TodoPending, "active": tui.TodoActive, "done": tui.TodoDone}[t.Status]})
	}
	return out
}

func sideQuestions(items []engine.SideQuestion) []tui.SideQuestion {
	out := make([]tui.SideQuestion, 0, len(items))
	for _, q := range items {
		out = append(out, tui.SideQuestion{ID: q.ID, Question: q.Question, Why: q.Why, Options: q.Options, At: at(q.At)})
	}
	return out
}

func queue(items []engine.QueuedItem) []tui.QueuedMessage {
	out := make([]tui.QueuedMessage, 0, len(items))
	for _, q := range items {
		m := tui.QueuedMessage{ID: q.ID, Text: q.Text}
		if q.Mode == "queue" {
			m.Mode = tui.SendQueue
		}
		out = append(out, m)
	}
	return out
}

func usageOf(u engine.Usage, used, window int) tui.Usage {
	out := tui.Usage{InputTokens: u.Input, OutputTokens: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Requests: u.Requests, ContextTokens: used, ContextWindow: window,
		CostUSD: u.CostUSD, CostUnknown: !u.CostKnown && u.Requests > 0, Duration: time.Duration(u.DurationMs) * time.Millisecond, APIDuration: time.Duration(u.APIDurationMs) * time.Millisecond}
	for _, m := range u.ByModel {
		share := tui.ModelUsage{Model: m.Model, InputTokens: m.Input, OutputTokens: m.Output, CacheRead: m.CacheRead, CacheWrite: m.CacheWrite, Requests: m.Requests, CostUnknown: m.CostUSD == nil}
		if m.CostUSD != nil {
			share.CostUSD = *m.CostUSD
		}
		out.ByModel = append(out.ByModel, share)
	}
	return out
}

func servers(list []engine.MCPServer) []tui.MCPServer {
	out := make([]tui.MCPServer, 0, len(list))
	for _, s := range list {
		out = append(out, tui.MCPServer{Name: s.Name, Scope: s.Scope, State: tui.MCPState(s.State), Tools: s.Tools, Err: s.Error, NeedsAuth: s.NeedsAuth})
	}
	return out
}

// onOutput is what a foreground command prints.
func (b *Backend) onOutput(callID, text string) {
	if callID != "" && text != "" {
		b.emit(tui.ToolProgress{ID: callID, Text: text})
	}
}

// onJob tells the screen of a background job, and the engine: a goal is not judged while one runs, and
// the agent hears of an end it does not know.
func (b *Backend) onJob(e hands.JobEvent) {
	b.emit(tui.JobsChanged{Items: b.Jobs()})
	b.mu.Lock()
	p, id, live, closed := b.proc, b.session.ID, b.live, b.closed
	if e.State == hands.JobRunning {
		b.jobOf[e.ID] = id
	}
	mine := b.jobOf[e.ID] == id
	b.mu.Unlock()
	if p == nil || !live || closed || !mine {
		return
	}
	_ = p.Notify("job.changed", engine.JobChanged{SessionID: id, JobID: e.ID, Command: e.Command, State: string(e.State), ExitCode: e.ExitCode, Tail: e.Tail, Known: e.Known})
}

// Jobs are the background commands, ended ones too.
func (b *Backend) Jobs() []tui.Job {
	var out []tui.Job
	for _, j := range b.hands.Jobs() {
		job := tui.Job{ID: j.ID, Command: j.Command, Description: j.Description, State: tui.JobState(j.State), Started: j.Started, Ended: j.Ended}
		if j.ExitCode != nil {
			job.ExitCode = *j.ExitCode
		}
		out = append(out, job)
	}
	return out
}

func (b *Backend) info(s engine.SessionInfo) tui.SessionInfo {
	return tui.SessionInfo{ID: s.ID, Title: s.Title, Cwd: s.Cwd, Model: s.Model, Effort: s.Effort, Server: "this machine",
		Transcript: b.transcript(s.ID)}
}

// newID is an id for what this process asks and sends.
func (b *Backend) newID(kind string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	return fmt.Sprintf("%s-%d-%d", kind, b.nextID, time.Now().UnixNano()%1_000_000)
}
