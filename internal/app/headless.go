package app

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// Exit codes of headless mode (`dae -p`). They are the contract with scripts; README.md lists them.
const (
	ExitOK = 0
	// ExitFailed is a turn that ended in an error or at a limit, or any failure not listed below.
	ExitFailed = 1
	// ExitUsage is a command line that does not parse.
	ExitUsage = 2
	// ExitAuth is a provider without a key or that refused it, or a device the server does not know.
	ExitAuth = 3
	// ExitUnreachable is a provider or a server that could not be reached.
	ExitUnreachable = 4
	// ExitWaiting is a turn on a server that stopped on the operator: an approval or a question
	// headless mode cannot give. The session stays open, waiting, in the app.
	ExitWaiting = 5
	// ExitTimeout is --timeout running out, as timeout(1) reports it.
	ExitTimeout = 124
	// ExitInterrupted is Ctrl+C or a stop from elsewhere: the turn was stopped.
	ExitInterrupted = 130
)

// Format is how a headless run accounts for itself.
type Format string

const (
	// FormatText prints the answer on stdout; with Verbose, the tool calls on stderr.
	FormatText Format = "text"
	// FormatJSON prints one object when the turn ends.
	FormatJSON Format = "json"
	// FormatStreamJSON prints one object per line as things happen, the last of type "result".
	FormatStreamJSON Format = "stream-json"
)

// ParseFormat reads --output-format.
func ParseFormat(s string) (Format, error) {
	switch Format(s) {
	case FormatText, FormatJSON, FormatStreamJSON:
		return Format(s), nil
	}
	return "", fmt.Errorf("--output-format %q: want text, json or stream-json", s)
}

// Headless is one turn without a screen, or one after another with RunStream.
type Headless struct {
	Backend tui.Backend
	Format  Format
	Stdout  io.Writer
	Stderr  io.Writer
	Verbose bool
	// Request says which session to open; a prompt in it is not looked at.
	Request tui.StartRequest
	// Display is what the prompt of Run is shown as when somebody opens the conversation later.
	Display string
	// Goal makes the prompt of Run a goal: the run ends when it is reached or cannot go on.
	Goal bool
	// Context goes with the prompt of Run.
	Context []tui.ContextNote

	enc     *json.Encoder
	sid     string
	denials int
	// goesOn is true while another turn may follow: what runs in the background is left alone then.
	goesOn bool
}

// Record is one object of the json and stream-json formats. Type says which fields mean something:
// init, text, thinking, tool_use, tool_result, tool_output, permission, question, notice, connection,
// retry, compaction, subagent, goal, result.
type Record struct {
	Type      string         `json:"type"`
	SessionID string         `json:"session_id,omitempty"`
	RunID     string         `json:"run_id,omitempty"`
	Text      string         `json:"text,omitempty"`
	ID        string         `json:"id,omitempty"`
	ParentID  string         `json:"parent_tool_use_id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	Output    *string        `json:"output,omitempty"`
	IsError   *bool          `json:"is_error,omitempty"`
	Cwd       string         `json:"cwd,omitempty"`
	Model     string         `json:"model,omitempty"`
	Guard     string         `json:"guard,omitempty"`
	State     string         `json:"state,omitempty"`
	// Result fields.
	Subtype    string         `json:"subtype,omitempty"`
	Result     string         `json:"result,omitempty"`
	ExitCode   *int           `json:"exit_code,omitempty"`
	DurationMs int64          `json:"duration_ms,omitempty"`
	ToolCalls  int            `json:"tool_calls,omitempty"`
	NumTurns   int            `json:"num_turns,omitempty"`
	CostUSD    *float64       `json:"total_cost_usd,omitempty"`
	Usage      *Tokens        `json:"usage,omitempty"`
	Denials    []local.Denial `json:"permission_denials,omitempty"`
	// Receipts are the checks of the turn, in their order.
	Receipts   []tui.Receipt `json:"receipts,omitempty"`
	Background []Job         `json:"background_commands,omitempty"`
	// Goal is how the goal of --goal came out. In a record of type goal, State, Text and NextStep are
	// what the judge said after a turn.
	Goal     *Goal  `json:"goal,omitempty"`
	NextStep string `json:"next_step,omitempty"`
	// Structured is the answer as the schema of --json-schema wants it.
	Structured json.RawMessage `json:"structured_output,omitempty"`
	Error      string          `json:"error,omitempty"`
}

// Goal is a goal at the end of a run. State is reached, impossible, asking or paused, or running when
// the run was over before it; Reason is the judge's summary, its question, or what paused it.
type Goal struct {
	Text       string   `json:"text"`
	State      string   `json:"state"`
	Reason     string   `json:"reason,omitempty"`
	Turns      int      `json:"turns"`
	DurationMs int64    `json:"duration_ms"`
	CostUSD    *float64 `json:"cost_usd,omitempty"`
}

// Job is a command that still ran in the background when the turn ended. State is "stopped", or
// "running" in a stream of messages, where it goes on for the next one.
type Job struct {
	ID      string `json:"id"`
	Command string `json:"command"`
	State   string `json:"state"`
}

// Tokens is the use of a turn, named as the Messages API names it.
type Tokens struct {
	Input      int `json:"input_tokens"`
	Output     int `json:"output_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
}

func (h *Headless) stream(r Record) {
	if h.Format == FormatStreamJSON {
		r.SessionID = h.sid
		_ = h.enc.Encode(r)
	}
}

func (h *Headless) progress(format string, args ...any) {
	if h.Format == FormatText && h.Verbose {
		fmt.Fprintf(h.Stderr, format+"\n", args...)
	}
}

// open opens the session; the second value is an exit code when that failed.
func (h *Headless) open(ctx context.Context) (int, bool) {
	h.enc = json.NewEncoder(h.Stdout)
	h.enc.SetEscapeHTML(false)
	h.Request.Prompt = ""
	start := time.Now()
	snap, err := h.Backend.Start(ctx, h.Request)
	if err != nil {
		return h.finish(end{start: start, code: codeOf(ctx, err), err: err}), false
	}
	h.sid = snap.Info.ID
	h.stream(Record{Type: "init", Cwd: snap.Info.Cwd, Model: snap.Info.Model, Guard: guardName(h.Backend)})
	h.progress("session %s", h.sid)
	for _, e := range snap.History {
		// What is wrong with the configuration stands at the end of the history.
		if n, ok := e.(tui.Notice); ok {
			h.stream(Record{Type: "notice", Text: n.Text})
			h.progress("%s", n.Text)
		}
	}
	return 0, true
}

// codeOf is the exit code of a failed call, told from the run being over.
func codeOf(ctx context.Context, err error) int {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ExitTimeout
	case ctx.Err() != nil:
		return ExitInterrupted
	}
	return ExitCodeFor(err)
}

// Run runs one turn of prompt and returns the exit code.
func (h *Headless) Run(ctx context.Context, prompt string) int {
	if code, ok := h.open(ctx); !ok {
		return code
	}
	return h.turn(ctx, tui.Prompt{Text: prompt, Display: h.Display, Context: h.Context})
}

// RunStream runs a turn for every message on in, one JSON object a line in the form Claude Code
// takes: {"type":"user","message":{"role":"user","content":"…"}}, where content may be a list of
// text and image blocks. It returns the exit code of the last turn; a turn that failed does not end
// the conversation, the run being over does.
func (h *Headless) RunStream(ctx context.Context, in io.Reader) int {
	if code, ok := h.open(ctx); !ok {
		return code
	}
	type line struct {
		raw []byte
		err error
	}
	lines := make(chan line)
	go func() {
		defer close(lines)
		s := bufio.NewScanner(in)
		s.Buffer(nil, 64<<20)
		for s.Scan() {
			lines <- line{raw: append([]byte(nil), s.Bytes()...)}
		}
		if err := s.Err(); err != nil {
			lines <- line{err: err}
		}
	}()
	code := ExitOK
	h.goesOn = true
	for {
		select {
		case <-ctx.Done():
			return codeOf(ctx, ctx.Err())
		case l, ok := <-lines:
			if !ok {
				return code
			}
			if l.err == nil && strings.TrimSpace(string(l.raw)) == "" {
				continue
			}
			var prompt tui.Prompt
			if l.err == nil {
				prompt, l.err = parseMessage(l.raw)
			}
			if l.err != nil {
				return h.finish(end{start: time.Now(), code: ExitUsage, err: fmt.Errorf("stdin: %w", l.err)})
			}
			code = h.turn(ctx, prompt)
			if ctx.Err() != nil {
				return code
			}
		}
	}
}

func parseMessage(raw []byte) (tui.Prompt, error) {
	var m struct {
		Type    string `json:"type"`
		Message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return tui.Prompt{}, err
	}
	if m.Type != "user" {
		return tui.Prompt{}, fmt.Errorf("a message of type %q: only \"user\" is taken", m.Type)
	}
	var text string
	if json.Unmarshal(m.Message.Content, &text) == nil {
		return tui.Prompt{Text: text}, nil
	}
	var blocks []struct {
		Type   string `json:"type"`
		Text   string `json:"text"`
		Source struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		} `json:"source"`
	}
	if err := json.Unmarshal(m.Message.Content, &blocks); err != nil {
		return tui.Prompt{}, errors.New("message.content is neither a text nor a list of blocks")
	}
	var p tui.Prompt
	var parts []string
	for _, b := range blocks {
		switch {
		case b.Type == "text":
			parts = append(parts, b.Text)
		case b.Type == "image" && b.Source.Type == "base64":
			data, err := base64.StdEncoding.DecodeString(b.Source.Data)
			if err != nil {
				return p, fmt.Errorf("an image: %w", err)
			}
			p.Images = append(p.Images, tui.Image{MIME: b.Source.MediaType, Data: data})
		default:
			return p, fmt.Errorf("a block of type %q: only text and base64 images are taken", b.Type)
		}
	}
	p.Text = strings.Join(parts, "\n")
	return p, nil
}

// end is how a turn came out.
type end struct {
	start time.Time
	run   string
	tools int
	// receipts are what the checks of the turn came to.
	receipts []tui.Receipt
	code     int
	limit    bool
	answer   string
	// structured is the answer as the schema wants it; a script that reads text gets this and not what
	// stands around it.
	structured json.RawMessage
	usage      *tui.Usage
	goal       *tui.Goal
	err        error
}

func (h *Headless) turn(ctx context.Context, prompt tui.Prompt) int {
	out := end{start: time.Now()}
	finish := func(code int, err error) int {
		out.code, out.err = code, err
		return h.finish(out)
	}
	send := h.Backend.Send
	if h.Goal {
		keeper, ok := h.Backend.(tui.GoalKeeper)
		if !ok {
			return finish(ExitUsage, errors.New("--goal is for the agent on this machine, and this conversation is on a server"))
		}
		send = keeper.SetGoal
	}
	if err := send(ctx, prompt); err != nil {
		return finish(codeOf(ctx, err), err)
	}
	started := false
	// With a goal the end of a turn is not the end: it waits here for the judge's word or the next turn.
	var over *tui.TurnEnded
	// The last message is the answer. A server keeps it in the transcript, which is asked instead: a
	// connection that dropped part way leaves the streamed copy short.
	var message string
	var text strings.Builder
	answer := func() string {
		if b, ok := h.Backend.(interface {
			FinalAnswer(ctx context.Context, sid, run string) string
		}); ok {
			return b.FinalAnswer(ctx, h.sid, out.run)
		}
		return text.String()
	}
	for {
		var ev tui.Event
		var ok bool
		select {
		case ev, ok = <-h.Backend.Events():
			if !ok {
				return finish(ExitFailed, errors.New("the backend closed"))
			}
		case <-ctx.Done():
			// The turn is stopped, not left running unseen: a script that gave up on it does not
			// expect it to go on changing files.
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = h.Backend.Interrupt(stopCtx)
			cancel()
			out.answer = text.String()
			return finish(codeOf(ctx, ctx.Err()), ctx.Err())
		}
		run := out.run
		switch e := ev.(type) {
		case tui.TurnStarted:
			started, over = true, nil
			out.run = e.RunID
		case tui.GoalChanged:
			out.goal = e.Goal
			if over != nil && (e.Goal == nil || e.Goal.State != tui.GoalRunning) {
				return finish(h.ending(ctx, &out, *over))
			}
		case tui.GoalNote:
			h.stream(Record{Type: "goal", RunID: run, State: string(e.Verdict), Text: e.Text, NextStep: e.Next})
			h.progress("goal: %s", strings.TrimSpace(string(e.Verdict)+" "+firstLine(orElse(e.Next, e.Text))))
		case tui.TextDelta:
			if started {
				if e.MessageID != message {
					message = e.MessageID
					text.Reset()
				}
				text.WriteString(e.Text)
				h.stream(Record{Type: "text", RunID: run, ID: e.MessageID, Text: e.Text})
			}
		case tui.MessageDiscarded:
			if e.MessageID == message {
				text.Reset()
			}
			h.stream(Record{Type: "discarded", RunID: run, ID: e.MessageID})
		case tui.ThinkingDelta:
			if started && h.Verbose {
				h.stream(Record{Type: "thinking", RunID: run, Text: e.Text})
			}
		case tui.ToolStarted:
			if !started {
				continue
			}
			out.tools++
			h.stream(Record{Type: "tool_use", RunID: run, ID: e.ID, ParentID: e.Parent, Name: e.Name, Input: e.Input})
			h.progress("● %s(%s)", e.Name, describeInput(e.Input))
		case tui.ToolFinished:
			if !started {
				continue
			}
			if e.Receipt != nil {
				out.receipts = append(out.receipts, *e.Receipt)
			}
			output, isErr := e.Output, e.IsError
			h.stream(Record{Type: "tool_result", RunID: run, ID: e.ID, Output: &output, IsError: &isErr})
			h.progress("  ⎿ %s", firstLine(e.Output))
		case tui.PermissionRequested:
			h.stream(Record{Type: "permission", RunID: run, ID: e.Request.ID, Name: e.Request.Tool, Text: e.Request.Text})
			if e.Request.Source == tui.SourceServer {
				msg := "the turn waits for an approval: " + strings.TrimSpace(e.Request.Tool+" "+e.Request.Text) + " (answer it in the app, or run without -p)"
				return finish(ExitWaiting, errors.New(msg))
			}
		case tui.QuestionAsked:
			text := ""
			if len(e.Question.Items) > 0 {
				text = e.Question.Items[0].Text
			}
			h.stream(Record{Type: "question", RunID: run, ID: e.Question.ID, Text: text})
			return finish(ExitWaiting, errors.New("the agent asks: "+text+" (answer it in the app, or run without -p)"))
		case tui.DeviceWaiting:
			state := "resumed"
			if e.Waiting {
				state = "waiting"
				h.progress("the turn waits for the device %s to reconnect", e.Device)
			}
			h.stream(Record{Type: "device", RunID: run, State: state, Name: e.Device})
		case tui.ToolProgress:
			if h.Verbose {
				h.stream(Record{Type: "tool_output", RunID: run, ID: e.ID, Text: e.Text})
			}
		case tui.SubagentChanged:
			h.stream(Record{Type: "subagent", RunID: run, ID: e.ID, Name: e.Name, Text: e.Description, State: e.State})
		case tui.RetryScheduled:
			h.stream(Record{Type: "retry", RunID: run, Name: e.Reason, Text: e.Message})
			h.progress("%s: trying again in %s", e.Message, e.In)
		case tui.CompactionChanged:
			state := "finished"
			if e.Running {
				state = "started"
			} else if e.Err != "" {
				state = "failed"
			}
			h.stream(Record{Type: "compaction", RunID: run, State: state, Error: e.Err})
		case tui.Notice:
			h.stream(Record{Type: "notice", RunID: run, Text: e.Text})
			if e.Level != tui.NoticeInfo {
				h.progress("%s", e.Text)
			}
		case tui.ConnectionChanged:
			h.stream(Record{Type: "connection", State: connName(e.State), Error: e.Err})
			if e.State == tui.Unauthorized {
				return finish(ExitAuth, errors.New("the server refused this device's credential: run dae login with the server's address"))
			}
			if e.State == tui.Reconnecting {
				h.progress("connection lost, reconnecting (%s)", e.Err)
			}
		case tui.TurnEnded:
			if !started || (run != "" && e.RunID != "" && e.RunID != run) {
				continue
			}
			out.answer, out.structured = answer(), e.Structured
			out.add(e.Usage)
			if out.goal != nil && out.goal.State == tui.GoalRunning {
				over = &e
				continue
			}
			return finish(h.ending(ctx, &out, e))
		}
	}
}

// ending is the exit code after the last turn. How that turn ended comes first: a goal only pauses
// because a turn failed, and the failure is what a script has to know.
func (h *Headless) ending(ctx context.Context, out *end, e tui.TurnEnded) (int, error) {
	deadline, timed := ctx.Deadline()
	// The engine asks for a last answer shortly before the time is up, and ends there.
	late := timed && time.Until(deadline) < deadline.Sub(out.start)/3
	switch e.Outcome {
	case tui.TurnInterrupted:
		return ExitInterrupted, errors.New("the turn was stopped")
	case tui.TurnFailed:
		return exitFor(e.Reason), errors.New(orElse(e.Err, "the turn failed"))
	}
	if goal := out.goal; goal != nil {
		switch {
		case goal.State == tui.GoalReached:
			return ExitOK, nil
		case goal.State == tui.GoalAsking:
			return ExitWaiting, errors.New("the goal needs an answer: " + goal.Reason)
		case goal.State == tui.GoalImpossible:
			return ExitFailed, errors.New("the goal cannot be reached: " + goal.Reason)
		case e.Outcome != tui.TurnLimited || !late:
			return ExitFailed, errors.New("the goal is not reached: " + goal.Reason)
		}
	}
	if e.Outcome != tui.TurnLimited {
		return ExitOK, nil
	}
	if late {
		return ExitTimeout, errors.New("the time was up before it was done")
	}
	out.limit = true
	return ExitFailed, errors.New(orElse(e.Err, "the turn reached its limit before it was done"))
}

// add counts the usage of one more turn.
func (e *end) add(u tui.Usage) {
	if u.Requests == 0 {
		return
	}
	if e.usage == nil {
		e.usage = &tui.Usage{}
	}
	e.usage.Requests += u.Requests
	e.usage.InputTokens += u.InputTokens
	e.usage.OutputTokens += u.OutputTokens
	e.usage.CacheRead += u.CacheRead
	e.usage.CacheWrite += u.CacheWrite
	e.usage.CostUSD += u.CostUSD
	e.usage.CostUnknown = e.usage.CostUnknown || u.CostUnknown
}

func orElse(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// background gives account of the commands that still run in the background. Nobody is left to see
// what they do after a single run, so they are ended here, before the result names them, and not
// silently with the process.
func (h *Headless) background() []Job {
	b, ok := h.Backend.(interface {
		tui.JobKeeper
		Jobs() []tui.Job
	})
	if !ok {
		return nil
	}
	var out []Job
	for _, j := range b.Jobs() {
		if j.State != tui.JobRunning {
			continue
		}
		state := "running"
		if !h.goesOn {
			if b.KillJob(context.Background(), j.ID) != nil {
				continue
			}
			state = "stopped"
		}
		out = append(out, Job{ID: j.ID, Command: j.Command, State: state})
	}
	return out
}

func (h *Headless) finish(e end) int {
	background := h.background()
	subtype := map[int]string{ExitOK: "success", ExitFailed: "error", ExitAuth: "unauthorized", ExitUnreachable: "unreachable",
		ExitWaiting: "waiting_for_operator", ExitTimeout: "timeout", ExitInterrupted: "interrupted", ExitUsage: "usage"}[e.code]
	if e.limit {
		subtype = "limit"
	}
	if e.goal != nil && e.code == ExitFailed && (e.goal.State == tui.GoalImpossible || e.goal.State == tui.GoalPaused) {
		subtype = "goal_" + string(e.goal.State)
	}
	if h.Format == FormatText {
		if len(e.structured) > 0 {
			e.answer = string(e.structured)
		}
		if e.answer != "" {
			fmt.Fprintln(h.Stdout, strings.TrimRight(e.answer, "\n"))
		}
		if e.err != nil {
			fmt.Fprintln(h.Stderr, "dae: "+e.err.Error())
		}
		for _, j := range background {
			fmt.Fprintf(h.Stderr, "dae: stopped in the background: %s\n", firstLine(j.Command))
		}
		return e.code
	}
	code, isErr := e.code, e.code != ExitOK
	r := Record{Type: "result", Subtype: subtype, SessionID: h.sid, RunID: e.run, Result: e.answer, IsError: &isErr,
		ExitCode: &code, DurationMs: time.Since(e.start).Milliseconds(), ToolCalls: e.tools, Background: background, Structured: e.structured, Receipts: e.receipts}
	if u := e.usage; u != nil {
		r.NumTurns = u.Requests
		r.Usage = &Tokens{Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}
		if !u.CostUnknown {
			r.CostUSD = &u.CostUSD
		}
	}
	if g := e.goal; g != nil {
		r.Goal = &Goal{Text: g.Text, State: string(g.State), Reason: g.Reason, Turns: g.Turns, DurationMs: g.Worked.Milliseconds()}
		if !g.CostUnknown {
			// The judge's requests are in it, which belong to no turn.
			r.Goal.CostUSD, r.CostUSD = &g.CostUSD, &g.CostUSD
		}
	}
	if b, ok := h.Backend.(interface{ Denials() []local.Denial }); ok {
		// Those of this turn: the backend counts for the whole run.
		all := b.Denials()
		r.Denials = all[h.denials:]
		h.denials = len(all)
	}
	if e.err != nil {
		r.Error = e.err.Error()
	}
	_ = h.enc.Encode(r)
	return e.code
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	if len(s) > 160 {
		return s[:160] + "…"
	}
	return s
}

func connName(s tui.ConnState) string {
	switch s {
	case tui.Connecting:
		return "connecting"
	case tui.Online:
		return "online"
	case tui.Reconnecting:
		return "reconnecting"
	case tui.Offline:
		return "offline"
	case tui.Unauthorized:
		return "unauthorized"
	}
	return "unknown"
}
