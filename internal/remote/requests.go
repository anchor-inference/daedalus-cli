package remote

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/exec"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// request is everything an app's request may carry.
type request struct {
	SessionID string    `json:"session_id"`
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	Queue     bool      `json:"queue"`
	Files     []fileRef `json:"files"`
	Decision  string    `json:"decision"`
	Feedback  string    `json:"feedback"`
	Answers   []struct {
		Selected []string `json:"selected"`
		Custom   string   `json:"custom"`
	} `json:"answers"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Focus  string `json:"focus"`
	Title  string `json:"title"`
}

type modelView struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Efforts []string `json:"efforts"`
	Default string   `json:"default"`
	Window  int      `json:"context_window"`
}

// gone is a request about something that is over: the app then says where it was answered.
func gone(message string) *exec.Error {
	return &exec.Error{Code: exec.CodeNotFound, Message: message}
}

// Request carries out what the person did in the app. There is nothing here that names a tool or a
// command of the machine: the words go to the agent, whose calls pass the rules of this terminal.
func (c *connection) Request(ctx context.Context, method string, params json.RawMessage) (any, *exec.Error) {
	var p request
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &exec.Error{Code: exec.CodeInvalidParams, Message: err.Error()}
	}
	b := c.b
	b.mu.Lock()
	mine := p.SessionID == c.session && b.link == c && c.ready
	b.mu.Unlock()
	if !mine {
		return nil, gone("this terminal shows another session now")
	}
	done := map[string]any{}
	var err error
	switch method {
	case "mirror.send":
		var command bool
		if command, err = c.sendWords(ctx, p); command {
			done["command"] = true
		}
	case "mirror.withdraw":
		var text string
		if text, err = b.Backend.Withdraw(ctx, p.ID); err != nil {
			return nil, gone("the agent has read this message already")
		}
		b.mu.Lock()
		files := b.fromApp[p.ID]
		delete(b.fromApp, p.ID)
		delete(c.seen, p.ID)
		b.mu.Unlock()
		done["text"], done["files"] = text, append([]fileRef{}, files...)
	case "mirror.interrupt":
		b.mu.Lock()
		running := b.log.turn >= 0
		b.mu.Unlock()
		if running {
			err = b.Backend.Interrupt(ctx)
		}
	case "mirror.decide":
		err = c.decide(ctx, p)
	case "mirror.answer":
		answers := make([]tui.Answer, 0, len(p.Answers))
		for _, a := range p.Answers {
			answers = append(answers, tui.Answer{Selected: a.Selected, Custom: a.Custom})
		}
		if n := c.items(p.ID); n > 0 && n != len(answers) {
			return nil, &exec.Error{Code: exec.CodeInvalidParams, Message: "every question needs its answer"}
		}
		err = b.answer(ctx, p.ID, answers, viaApp)
	case "mirror.models":
		var models []tui.ModelOption
		if models, err = b.listModels(ctx); err == nil {
			list := make([]modelView, 0, len(models))
			for _, m := range models {
				list = append(list, modelView{ID: m.ID, Label: orElse(m.Label, m.ID), Efforts: append([]string{}, m.Efforts...), Window: m.ContextWindow})
			}
			b.mu.Lock()
			done["models"], done["model"], done["effort"] = list, b.info.Model, b.info.Effort
			b.mu.Unlock()
		}
	case "mirror.model":
		err = c.setModel(ctx, p.Model, p.Effort)
	case "mirror.compact":
		err = b.Backend.Compact(ctx, p.Focus)
	case "mirror.rename":
		err = b.rename(ctx, p.Title)
	default:
		return nil, &exec.Error{Code: exec.CodeMethodNotFound, Message: "this terminal knows no " + method}
	}
	switch {
	case errors.Is(err, errAnswered):
		return nil, gone(err.Error())
	case err != nil:
		return nil, exec.Refuse("terminal", err.Error())
	}
	return done, nil
}

// items is how many questions an open request asks.
func (c *connection) items(id string) int {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	for _, p := range c.b.asked {
		if p.id == id {
			return p.items
		}
	}
	return 0
}

func (c *connection) setModel(ctx context.Context, model, effort string) error {
	if model == "" {
		// The app changes the effort alone.
		c.b.mu.Lock()
		model = c.b.info.Model
		c.b.mu.Unlock()
	}
	return c.b.Backend.SetModel(ctx, model, effort)
}

func (c *connection) decide(ctx context.Context, p request) error {
	b := c.b
	b.mu.Lock()
	kind := ""
	for _, open := range b.asked {
		if open.id == p.ID {
			kind = open.kind
		}
	}
	b.mu.Unlock()
	if kind == "plan" {
		// The guard the work starts under is the one that asks about every edit: whoever approves from
		// afar has not seen this terminal's other choices.
		return b.decidePlan(ctx, p.ID, tui.PlanDecision{Approved: p.Decision != "deny", Guard: tui.GuardAsk, Feedback: p.Feedback}, viaApp)
	}
	decision, ok := map[string]tui.DecisionKind{"allow": tui.Allow, "similar": tui.AllowSimilar, "deny": tui.Deny}[p.Decision]
	if !ok {
		return errors.New("a decision is allow, similar or deny")
	}
	return b.decide(ctx, p.ID, tui.Decision{Kind: decision, Feedback: p.Feedback}, viaApp)
}

// sendWords hands a message on, or runs the session's own command that it names. It reports a command,
// which need not become a message of the conversation.
func (c *connection) sendWords(ctx context.Context, p request) (command bool, err error) {
	b := c.b
	b.mu.Lock()
	if p.ID == "" {
		p.ID = newID()
	}
	if c.seen[p.ID] {
		b.mu.Unlock()
		return false, nil
	}
	c.seen[p.ID] = true
	b.mu.Unlock()
	defer func() {
		if err != nil {
			b.mu.Lock()
			delete(c.seen, p.ID)
			delete(b.fromApp, p.ID)
			b.mu.Unlock()
		}
	}()

	if len(p.Files) == 0 && strings.HasPrefix(p.Text, "/") {
		if command, err = c.runCommand(ctx, p); command || err != nil {
			return command, err
		}
	}
	prompt := tui.Prompt{Text: p.Text, ClientID: p.ID}
	if p.Queue {
		prompt.Mode = tui.SendQueue
	}
	for _, f := range p.Files {
		data, err := c.client.MirrorFile(ctx, p.SessionID, f.ID)
		if err != nil {
			return false, errors.New("the image could not be fetched: " + err.Error())
		}
		prompt.Images = append(prompt.Images, tui.Image{Name: f.Name, MIME: f.MIME, Data: data})
	}
	b.mu.Lock()
	b.fromApp[p.ID] = p.Files
	b.mu.Unlock()
	return false, b.Backend.Send(ctx, prompt)
}

// runCommand runs a line that names one of the session's commands. A line that names none is words: a
// message may begin with a path.
func (c *connection) runCommand(ctx context.Context, p request) (bool, error) {
	b := c.b
	name, args, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(p.Text), "/"), " ")
	args = strings.TrimSpace(args)
	switch name {
	case "compact":
		return true, b.Backend.Compact(ctx, args)
	case "model":
		if args != "" {
			model, effort, _ := strings.Cut(args, " ")
			return true, b.Backend.SetModel(ctx, model, strings.TrimSpace(effort))
		}
	case "rename":
		return true, b.rename(ctx, args)
	}
	if tui.Builtin(name) {
		return true, errors.New("/" + name + " works in the terminal only")
	}
	commands, err := b.Backend.Commands(ctx)
	if err != nil {
		return false, nil
	}
	for _, command := range commands {
		if command.Name != name && !slices.Contains(command.Aliases, name) {
			continue
		}
		line := strings.TrimSpace(p.Text)
		b.mu.Lock()
		b.commands = append(b.commands, appLine{line, p.ID})
		b.mu.Unlock()
		return true, b.Backend.RunCommand(ctx, line)
	}
	return false, nil
}
