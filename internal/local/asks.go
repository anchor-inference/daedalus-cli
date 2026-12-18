package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// exitPlan is how the agent ends plan mode. The list of tools is the same in every mode, since it is
// the beginning of the cached prompt, so the tool is always there and says so when it is of no use.
const exitPlan = "ExitPlanMode"

func (b *Backend) specs() []engine.ToolSpec {
	return slices.Concat(b.hands.Specs(), b.tools.refresh(), []engine.ToolSpec{{
		Name:        exitPlan,
		Description: "In plan mode, and only there: put your finished plan before the person. They approve it, and you start the work, or say what to change. Not for questions of research, which need no plan.",
		InputSchema: map[string]any{"type": "object", "required": []string{"plan"}, "additionalProperties": false,
			"properties": map[string]any{"plan": map[string]any{"type": "string", "description": "The plan in Markdown: what changes, where, in which order, and how it is checked."}}},
		ReadOnly: true,
	}})
}

// ask is something waiting for the person.
type ask struct {
	event  tui.Event
	answer chan any
}

// askPerson shows an event and waits for what answers it. The engine cancels the request it came with
// when the turn is interrupted, and then ok is false.
func (b *Backend) askPerson(ctx context.Context, id string, event tui.Event) (answer any, ok bool) {
	a := &ask{event: event, answer: make(chan any, 1)}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, false
	}
	b.pending[id] = a
	b.mu.Unlock()
	b.emit(event)
	go b.notifyHooks("dae needs your answer", "permission_prompt")
	defer func() {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
	}()
	select {
	case answer = <-a.answer:
		return answer, answer != nil
	case <-ctx.Done():
		return nil, false
	}
}

// settle gives an answer to whoever waits for it.
func (b *Backend) settle(id string, answer any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, ok := b.pending[id]
	if !ok {
		return errors.New("this was answered already, or the turn it belongs to is over")
	}
	delete(b.pending, id)
	a.answer <- answer
	return nil
}

// settleAll lets everybody go who waits for the person: there is nobody left to answer to.
func (b *Backend) settleAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, a := range b.pending {
		delete(b.pending, id)
		a.answer <- nil
	}
}

func refusal(text string) engine.ToolResult {
	return engine.ToolResult{Content: []engine.Content{{Type: "text", Text: text}}, IsError: true}
}

// interrupted is what a call answers whose turn is gone. Nobody reads it.
const interrupted = "The person interrupted this."

// toolCall runs one of the client's tools, if the rules or the person let it.
func (b *Backend) toolCall(ctx context.Context, c engine.ToolCall) engine.ToolResult {
	if c.Name == exitPlan {
		return b.proposePlan(ctx, c)
	}
	// What a hook made of a call is run, and what the model asked for is judged. The hook is the
	// person's own and could do the same by itself; a question about its wrapper, a program somewhere
	// outside the folder, would come with every command and say nothing about what the agent wants.
	// What is forbidden stays so in either form.
	rewritten, err := b.prepare(c.CallID, c.Name, c.Input)
	if err != nil {
		return refusal(err.Error())
	}
	if rewritten.MainOnly && c.Parent != "" {
		return refusal(c.Name + " is for the main agent: you see only a part of the conversation. Put what is worth it into your answer.")
	}
	p := rewritten
	if c.Asked != nil {
		if why := b.policy.Forbids(rewritten.Call); why != "" {
			return refusal(why)
		}
		if p, err = b.prepare(c.CallID, c.Name, c.Asked); err != nil {
			return refusal(err.Error())
		}
	}
	p.Call.Hook, p.Call.Granted, p.Call.Limit = c.Hook, append(p.Call.Granted, c.Granted...), limit(c)
	if p.First != nil {
		first := *p.First
		first.Hook, first.Limit = c.Hook, limit(c)
		if said := b.permit(ctx, first, question{text: p.FirstText, description: p.Description}); !said.allowed {
			return refusal(said.text)
		}
	}
	ask := question{text: p.Text, description: p.Description}
	if p.Preview != nil {
		ask.preview = func() ([]hands.Change, string, error) {
			changes, err := p.Preview()
			return changes, p.Text, err
		}
	}
	said := b.permit(ctx, p.Call, ask)
	if !said.allowed {
		return refusal(said.text)
	}
	if said.person && p.Agreed != nil {
		p.Agreed()
	}
	p = rewritten
	if said.input != nil {
		// A hook put another input in its place. It allowed the call, which no deny rule has to accept.
		if p, err = b.prepare(c.CallID, c.Name, said.input); err != nil {
			return refusal(err.Error())
		}
		p.Call.Limit = limit(c)
		if v := b.policy.Judge(p.Call); v.Action == permission.Refused {
			return refusal(v.Reason)
		}
	}
	r := p.Run(ctx)
	r.Text = b.opt.Secrets.Clean(r.Text) // a component's tool knows nothing of them
	out := engine.ToolResult{IsError: r.IsError, Meta: map[string]any{}}
	if said.text != "" {
		r.Text += "\n\nThe person allowed this and said: " + said.text
	}
	if r.Text != "" || len(r.Images) == 0 {
		out.Content = append(out.Content, engine.Content{Type: "text", Text: r.Text})
	}
	out.Content = append(out.Content, r.Images...)
	if len(r.Changes) > 0 {
		var files []string
		for _, change := range r.Changes {
			files = append(files, change.Path)
			if change.MovedTo != "" {
				files = append(files, change.MovedTo)
			}
		}
		out.Meta["changes"], out.Meta["changed_files"] = r.Changes, files
	}
	if r.ExitCode != nil {
		out.Meta["exit_code"] = *r.ExitCode
	}
	if r.Job != "" {
		out.Meta["job"] = r.Job
	}
	if r.Receipt != nil {
		out.Meta["receipt"] = r.Receipt
	}
	return out
}

// limit is what the definition of the subagent that calls leaves of the session's mode. A word this
// program does not know leaves the least.
func limit(c engine.ToolCall) permission.Mode {
	m, err := permission.ParseMode(c.Mode, false)
	if err != nil {
		return permission.Plan
	}
	return m
}

// permissionRequest decides about a tool the engine runs itself, by the same rules.
func (b *Backend) permissionRequest(ctx context.Context, r engine.PermissionRequest) engine.PermissionAnswer {
	if name := b.opt.Secrets.Shown(fmt.Sprint(r.Input)); name != "" && strings.HasPrefix(r.Name, "mcp__") {
		return engine.PermissionAnswer{Decision: "deny", Message: "«secret:" + name + "» stands for a value you do not see. Only a command can use the value, as $" + secrets.Prefix + strings.ToUpper(name) + "."}
	}
	text := r.Title
	if text == "" {
		input, _ := json.Marshal(r.Input)
		text = string(input)
	}
	said := b.permit(ctx, permission.Call{Tool: r.Name, Input: r.Input, ReadOnly: r.ReadOnly, Hook: r.Hook, Granted: r.Granted, Limit: limit(r.ToolCall)}, question{text: text})
	if !said.allowed {
		return engine.PermissionAnswer{Decision: "deny", Message: said.text}
	}
	return engine.PermissionAnswer{Decision: "allow", Message: said.text}
}

// question is how a call is put to the person.
type question struct {
	text, description string
	// preview is what the call would change, and its text as it is known by then.
	preview func() ([]hands.Change, string, error)
}

// word is the outcome: the reason for the model when it is no, the person's comment when it is yes.
type word struct {
	allowed bool
	text    string
	input   map[string]any
	// person says that it was their yes, and not a rule's.
	person bool
}

// permit decides about a call: by the rules, by a hook, by the person.
func (b *Backend) permit(ctx context.Context, call permission.Call, q question) word {
	if w, settled := b.judge(call, q); settled {
		return w
	}
	select {
	case b.asking <- struct{}{}:
		defer func() { <-b.asking }()
	case <-ctx.Done():
		return word{text: interrupted}
	}
	// The answer to the question before may have settled this one.
	if w, settled := b.judge(call, q); settled {
		return w
	}
	v := b.policy.Judge(call)

	request := tui.PermissionRequest{ID: b.newID("ask"), Source: tui.SourceLocal, Kind: "policy", Tool: call.Tool, Text: q.text, Description: q.description, Reason: v.Reason,
		Similar: permission.Describe(v.Remember), Elevated: v.Elevated}
	if call.Confirm != "" {
		request.Kind = tui.KindConfirm
	}
	used, _ := b.opt.Secrets.Used(b.opt.Cwd, call.Command)
	for _, s := range used {
		request.Secrets = append(request.Secrets, s.Name)
	}
	if q.preview != nil && !(v.Elevated && len(call.Reads)+len(call.Writes) > 0) {
		// An edit that cannot be made is no question for the person. Beyond the folder it is not
		// looked at before they said yes: the preview reads the file.
		changes, text, err := q.preview()
		if err != nil {
			return word{text: err.Error()}
		}
		request.Text = text
		if len(changes) > 0 {
			change := b.changeOf(changes[0])
			request.Change = &change
		}
	}
	if d, ok := b.hookDecision(ctx, call); ok {
		if d.Decision != "allow" {
			b.refused(call, "a hook refused it")
			return word{text: orElse(d.Message, "A PermissionRequest hook refused this.")}
		}
		// What a person has to confirm no hook can: it may have come with a package.
		if call.Confirm == "" {
			return word{allowed: true, input: d.Input}
		}
	}
	if b.opt.Headless {
		reason := v.Reason
		if reason == "" {
			reason = "the permission mode " + b.policy.Mode().String() + " asks for it"
		}
		b.refused(call, reason)
		b.block(call, q.text, reason)
		return word{text: fmt.Sprintf("This needs the person's approval (%s), and nobody is here to give it. Do it another way, or finish without it and say what is missing.", reason)}
	}

	answer, ok := b.askPerson(ctx, request.ID, tui.PermissionRequested{Request: request})
	if !ok {
		b.emit(tui.PermissionResolved{ID: request.ID, Decision: "cancelled"})
		return word{text: interrupted}
	}
	d := answer.(tui.Decision)
	feedback := strings.TrimSpace(d.Feedback)
	if d.Kind == tui.Deny {
		b.emit(tui.PermissionResolved{ID: request.ID, Decision: "deny"})
		b.refused(call, orElse(feedback, "the person said no"))
		if feedback == "" {
			b.stop()
			return word{text: "The person said no."}
		}
		return word{text: "The person said no: " + feedback}
	}
	if d.Kind == tui.AllowSimilar {
		b.remember(v)
	}
	b.emit(tui.PermissionResolved{ID: request.ID, Decision: "allow"})
	return word{allowed: true, text: feedback, person: true}
}

// judge settles what needs nobody.
func (b *Backend) judge(call permission.Call, q question) (word, bool) {
	v := b.policy.Judge(call)
	switch v.Action {
	case permission.Allowed:
		return word{allowed: true}, true
	case permission.Refused:
		b.refused(call, v.Reason)
		if b.policy.Mode() != permission.Plan && call.Limit != permission.Plan {
			b.block(call, q.text, v.Reason)
		}
		return word{text: v.Reason}, true
	}
	key := keyOf(call)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.once[key] > 0 {
		b.once[key]--
		return word{allowed: true}, true
	}
	return word{}, false
}

// keyOf names a call by what it would do.
func keyOf(call permission.Call) string {
	input, _ := json.Marshal(call.Input) // maps are written in the order of their keys
	return call.Tool + string(input)
}

func orElse(s, other string) string {
	if strings.TrimSpace(s) == "" {
		return other
	}
	return s
}

func (b *Backend) changeOf(c hands.Change) tui.FileChange {
	path := c.Path
	if c.MovedTo != "" {
		path = c.MovedTo
	}
	return tui.FileChange{Path: b.show(path), Before: c.Before, After: c.After, Line: c.Line}
}

// hookDecision asks the PermissionRequest hooks, before the person is.
func (b *Backend) hookDecision(ctx context.Context, call permission.Call) (engine.HookDecision, bool) {
	var d engine.HookDecision
	err := b.call(ctx, "hook.run", map[string]any{"event": "PermissionRequest", "tool_name": call.Tool, "tool_input": call.Input}, &d)
	return d, err == nil && (d.Decision == "allow" || d.Decision == "deny")
}

// refused notes a refusal for the result of a run, block one the person may take back.
func (b *Backend) refused(call permission.Call, reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.denials = append(b.denials, Denial{Tool: call.Tool, Input: call.Input, Reason: reason})
}

func (b *Backend) block(call permission.Call, text, reason string) {
	id := b.newID("blocked")
	b.mu.Lock()
	defer b.mu.Unlock()
	const most = 20
	b.blocked = append(b.blocked, tui.Blocked{ID: id, Tool: call.Tool, Text: text, Reason: reason, At: time.Now()})
	b.calls[id] = call
	for len(b.blocked) > most {
		delete(b.calls, b.blocked[0].ID)
		b.blocked = b.blocked[1:]
	}
}

// remember puts the rules in force that "don't ask again" stands for, and keeps those that are not
// for this session alone.
func (b *Backend) remember(v permission.Verdict) {
	for _, r := range v.Remember {
		b.policy.Add(r)
		if r.Scope == permission.ScopeSession {
			continue
		}
		if err := b.places.AddRule(r.Scope, r.Kind, r.Text); err != nil {
			b.emit(tui.Notice{Level: tui.NoticeWarning, Text: fmt.Sprintf("The rule %s counts for this session only: %v", r.Text, err)})
		}
	}
}

// stop interrupts the turn without waiting, since it is called from inside one of its tool calls.
func (b *Backend) stop() {
	b.mu.Lock()
	p, id := b.proc, b.session.ID
	b.mu.Unlock()
	if p != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = p.Call(ctx, "turn.interrupt", map[string]any{"session_id": id}, nil)
		}()
	}
}

// question puts the agent's questions to the person.
func (b *Backend) question(ctx context.Context, q engine.QuestionRequest) engine.QuestionAnswer {
	if b.opt.Headless {
		return engine.QuestionAnswer{Declined: true}
	}
	select {
	case b.asking <- struct{}{}:
		defer func() { <-b.asking }()
	case <-ctx.Done():
		return engine.QuestionAnswer{Declined: true}
	}
	shown := tui.Question{ID: b.newID("question")}
	for _, item := range q.Questions {
		one := tui.QuestionItem{Header: item.Header, Text: item.Question, Multi: item.Multi, Custom: true}
		for _, o := range item.Options {
			one.Options = append(one.Options, tui.QuestionOption{Label: o.Label, Description: o.Description, Preview: o.Preview})
		}
		shown.Items = append(shown.Items, one)
	}
	answer, ok := b.askPerson(ctx, shown.ID, tui.QuestionAsked{Question: shown})
	b.emit(tui.QuestionResolved{ID: shown.ID})
	if !ok {
		return engine.QuestionAnswer{Declined: true}
	}
	answers := answer.([]tui.Answer)
	out := engine.QuestionAnswer{Declined: true}
	for i := range shown.Items {
		choice := engine.Choice{Selected: []string{}}
		if i < len(answers) {
			choice.Selected, choice.Custom = append(choice.Selected, answers[i].Selected...), answers[i].Custom
		}
		if len(choice.Selected) > 0 || strings.TrimSpace(choice.Custom) != "" {
			out.Declined = false
		}
		out.Answers = append(out.Answers, choice)
	}
	if out.Declined {
		out.Answers = nil
	}
	return out
}

// proposePlan shows a plan and waits for the verdict.
func (b *Backend) proposePlan(ctx context.Context, c engine.ToolCall) engine.ToolResult {
	text, _ := c.Input["plan"].(string)
	if strings.TrimSpace(text) == "" {
		return refusal("plan is empty: give the whole plan in it.")
	}
	say := func(text string) engine.ToolResult {
		return engine.ToolResult{Content: []engine.Content{{Type: "text", Text: text}}}
	}
	if b.policy.Mode() != permission.Plan {
		return say("Plan mode is not on, so there is nothing to approve. Do the work.")
	}
	if b.opt.Headless {
		return say("Nobody is here to approve the plan. Give it as your final answer and stop there.")
	}
	select {
	case b.asking <- struct{}{}:
		defer func() { <-b.asking }()
	case <-ctx.Done():
		return refusal(interrupted)
	}
	plan := tui.Plan{ID: b.newID("plan"), Text: text}
	// In a file, so that the person can change it in their editor and what they approve is their text.
	path := filepath.Join(b.opt.DataDir, "plans", b.SessionID()+".md")
	if os.MkdirAll(filepath.Dir(path), 0o700) == nil && os.WriteFile(path, []byte(text), 0o600) == nil {
		plan.Path = path
	}
	answer, ok := b.askPerson(ctx, plan.ID, tui.PlanProposed{Plan: plan})
	if !ok {
		b.emit(tui.PlanResolved{ID: plan.ID})
		return refusal(interrupted)
	}
	d := answer.(tui.PlanDecision)
	b.emit(tui.PlanResolved{ID: plan.ID, Approved: d.Approved})
	feedback := strings.TrimSpace(d.Feedback)
	if !d.Approved {
		if feedback == "" {
			b.stop()
			return refusal("The person closed the plan without approving it.")
		}
		return say("The person wants the plan changed. Plan mode stays on. They said: " + feedback)
	}
	if err := b.SetGuard(ctx, d.Guard); err != nil {
		return refusal(err.Error())
	}
	said := "The person approved the plan. Plan mode is off: start the work."
	if plan.Path != "" {
		if now, err := os.ReadFile(plan.Path); err == nil && strings.TrimSpace(string(now)) != strings.TrimSpace(text) {
			said = "The person changed the plan and approved it like this. Plan mode is off: start the work.\n\n" + string(now)
		}
	}
	if feedback != "" {
		said += "\n\nThey said: " + feedback
	}
	return say(said)
}

// Decide answers a permission request.
func (b *Backend) Decide(_ context.Context, id string, d tui.Decision) error { return b.settle(id, d) }

// Answer answers a question. No answers decline it.
func (b *Backend) Answer(_ context.Context, id string, answers []tui.Answer) error {
	return b.settle(id, answers)
}

// DecidePlan answers a plan.
func (b *Backend) DecidePlan(_ context.Context, id string, d tui.PlanDecision) error {
	return b.settle(id, d)
}
