package programs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// ID is the programs among the features.
const ID = "services"

// Feature is their row of the components screen, and what gives the agent its tool.
type Feature struct {
	client *service.Client
	config feature.Config
}

// New makes it.
func New(client *service.Client, configDir string) *Feature {
	return &Feature{client: client, config: feature.Config{Dir: configDir}}
}

func (*Feature) Info() feature.Info {
	return feature.Info{ID: ID, Title: "Long-running programs",
		Summary: "Development servers and the like that outlive the conversation",
		Description: "The agent can start a program that stays when the conversation ends, such as a development server or a local database. " +
			"It is started again when it fails, and comes back after the machine was restarted. /services shows them, with their output, and stops them.\n\n" +
			"Starting one asks the same permission as any other command.",
		Background: "the programs the agent keeps running for you, such as a development server: they end, and new ones cannot be started"}
}

func (f *Feature) State(context.Context) feature.State {
	switch {
	case !f.config.On(ID, true):
		return feature.State{Condition: feature.Off, Text: "switched off"}
	case !f.client.On():
		return feature.State{Condition: feature.Unavailable, Text: "needs the background service, which is switched off"}
	}
	return feature.State{Condition: feature.Ready}
}

func (f *Feature) Settings(context.Context) []feature.Setting {
	return []feature.Setting{
		{Key: feature.Enabled, Label: "Let the agent keep programs running", Kind: feature.Toggle, Value: f.config.On(ID, true), Help: "Switched off, the agent has no tool for it. Programs that run go on until you stop them."},
		{Key: "open", Label: "What runs now", Kind: feature.Open, Value: "/services"},
	}
}

func (f *Feature) Set(_ context.Context, key string, value any) error {
	on, ok := value.(bool)
	if key != feature.Enabled || !ok {
		return fmt.Errorf("the programs have no setting %s = %v", key, value)
	}
	return f.config.Set(ID, feature.Enabled, on)
}

func (f *Feature) Tools(s feature.Session) (feature.Toolbox, error) {
	return &toolbox{client: f.client, session: s}, nil
}

type toolbox struct {
	client  *service.Client
	session feature.Session
}

// Tool is the name of the agent's tool.
const Tool = "Service"

func (*toolbox) Close() {}

func (*toolbox) Specs() []engine.ToolSpec {
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	return []engine.ToolSpec{{
		Name: Tool, Deferred: true,
		Description: "Keep a program running after this conversation: start, status, log, stop, restart, remove.\n" +
			"For development servers, databases and watchers the person goes on using. What only you need while you work runs better with Bash in the background. " +
			"start waits until the port answers, and says so when the program ends at once. It is started again when it fails, up to 5 times in a row, and after a restart of the machine; you are told when it is given up.",
		InputSchema: map[string]any{"type": "object", "required": []string{"action"}, "properties": map[string]any{
			"action":  map[string]any{"type": "string", "enum": []string{"start", "status", "log", "stop", "restart", "remove"}, "description": "status without a name lists all. remove stops it and forgets it with its log."},
			"name":    text("A short name, such as dev-server"),
			"command": text("start: the command, in the foreground (no &, no nohup)"),
			"folder":  text("start: where it runs, if not in the working folder"),
			"port":    map[string]any{"type": "integer", "description": "start: the port it listens on. It also gets it as PORT"},
			"health":  text("start: a path on the port that answers while it is well, such as /health. Silent for a minute, it is started again"),
			"restart": map[string]any{"type": "boolean", "description": "start: start it again when it fails (default true)"},
			"lines":   map[string]any{"type": "integer", "description": "log: how many of the last lines (default 100)"},
		}},
	}}
}

func (t *toolbox) Prepare(_, _ string, input map[string]any) (*hands.Prepared, error) {
	str := func(key string) string { s, _ := input[key].(string); return strings.TrimSpace(s) }
	num := func(key string) int { n, _ := input[key].(float64); return int(n) }
	name := str("name")
	action := str("action")
	switch action {
	case "start", "log", "stop", "restart", "remove":
		if name == "" {
			return nil, errors.New("name says which program")
		}
	case "status", "list":
	default:
		return nil, fmt.Errorf("there is no action %q: use start, status, log, stop, restart or remove", action)
	}
	switch action {
	case "status", "list":
		return &hands.Prepared{Call: permission.Call{ReadOnly: true}, Text: "status " + name, Run: func(ctx context.Context) hands.Result { return t.status(ctx, name) }}, nil
	case "log":
		return &hands.Prepared{Call: permission.Call{ReadOnly: true}, Text: "log " + name, Run: func(ctx context.Context) hands.Result { return t.log(ctx, name, num("lines")) }}, nil
	case "start":
		p := Program{Name: name, Command: str("command"), Folder: t.session.Cwd, Project: t.session.Cwd, Port: num("port"), Health: str("health"), Restart: true, Env: t.env(), Session: t.session.ID()}
		if restart, ok := input["restart"].(bool); ok {
			p.Restart = restart
		}
		if folder := str("folder"); folder != "" {
			if !filepath.IsAbs(folder) {
				folder = filepath.Join(p.Folder, folder)
			}
			p.Folder = filepath.Clean(folder)
		}
		if err := p.check(); err != nil {
			return nil, err
		}
		return &hands.Prepared{Call: t.judged(p), Text: p.Command, Description: "Keep it running as " + p.Name,
			Run: func(ctx context.Context) hands.Result { return t.change(ctx, "start", p) }}, nil
	}
	call := permission.Call{}
	if action == "restart" {
		// The command runs again, perhaps in another conversation with other rules.
		p, err := Get(context.Background(), t.client, name)
		if err != nil {
			return nil, err
		}
		call = t.judged(p)
	}
	return &hands.Prepared{Call: call, Text: action + " " + name,
		Run: func(ctx context.Context) hands.Result { return t.change(ctx, action, Named{Name: name}) }}, nil
}

// judged is a program as the permission rules see it: the command that runs, where it runs.
func (t *toolbox) judged(p Program) permission.Call {
	command := p.Command
	if permission.Real(p.Folder) != permission.Real(t.session.Cwd) {
		command = hands.Within(p.Folder, command)
	}
	return permission.Call{Command: command}
}

// env is what a command of this conversation gets too. PATH above all: the service may have been
// started at the login, where nobody had set up a version manager yet.
func (t *toolbox) env() map[string]string {
	env := hands.Quiet()
	env["PATH"] = os.Getenv("PATH")
	for k, v := range t.session.Env {
		env[k] = v
	}
	return env
}

func failed(err error) hands.Result { return hands.Result{Text: err.Error(), IsError: true} }

func (t *toolbox) change(ctx context.Context, action string, params any) hands.Result {
	var p Program
	if err := t.client.Call(ctx, "programs."+action, params, &p); err != nil {
		// The end of its output may be in it.
		return hands.Result{Text: hands.Plain([]byte(err.Error()), t.session.Env), IsError: true}
	}
	switch action {
	case "stop":
		return hands.Result{Text: p.Name + " is stopped."}
	case "remove":
		return hands.Result{Text: p.Name + " is stopped and forgotten."}
	}
	return hands.Result{Text: Line(p) + "\nIts output goes to " + p.Log}
}

func (t *toolbox) status(ctx context.Context, name string) hands.Result {
	all, err := List(ctx, t.client)
	if err != nil {
		return failed(err)
	}
	var lines []string
	for _, p := range all {
		if name == "" || p.Name == name {
			lines = append(lines, Line(p)+"\n  "+p.Command+"\n  in "+p.Folder+", output in "+p.Log)
		}
	}
	switch {
	case len(lines) > 0:
		return hands.Result{Text: strings.Join(lines, "\n")}
	case name != "":
		return failed(fmt.Errorf("there is no program %q", name))
	}
	return hands.Result{Text: "No program is kept running."}
}

func (t *toolbox) log(ctx context.Context, name string, lines int) hands.Result {
	text, err := Log(ctx, t.client, name, lines)
	if err != nil {
		return failed(err)
	}
	return hands.Result{Text: cmp.Or(hands.Plain([]byte(text), t.session.Env), "It has printed nothing yet.")}
}

// List are the programs there are. A service that does not run has none running, and is not started
// for the question: what it will start again is in its file.
func List(ctx context.Context, c *service.Client) ([]Program, error) {
	var all []Program
	err := c.Ask(ctx, "programs.list", nil, &all)
	if errors.Is(err, service.ErrNotRunning) {
		err = c.Place.Load(file, &all)
		for i := range all {
			if all[i].On() {
				all[i].State, all[i].Exit = Stopped, "the background service is not running"
			}
		}
	}
	return all, err
}

// Get is one of them.
func Get(ctx context.Context, c *service.Client, name string) (Program, error) {
	var p Program
	err := c.Call(ctx, "programs.get", Named{Name: name}, &p)
	return p, err
}

// Log is the end of the output of one.
func Log(ctx context.Context, c *service.Client, name string, lines int) (string, error) {
	var out struct {
		Text string `json:"text"`
	}
	err := c.Call(ctx, "programs.log", Named{Name: name, Lines: lines}, &out)
	return out.Text, err
}

// Change stops, restarts or removes one.
func Change(ctx context.Context, c *service.Client, action, name string) (Program, error) {
	var p Program
	err := c.Call(ctx, "programs."+action, Named{Name: name}, &p)
	return p, err
}

// Line says how a program is.
func Line(p Program) string { return p.Name + ": " + Standing(p) }

// Standing is its state in a few words.
func Standing(p Program) string {
	switch p.State {
	case Running:
		text := "running for " + age(p.Started)
		if p.Port > 0 {
			text += fmt.Sprintf(", http://localhost:%d", p.Port)
			switch {
			case p.Well == nil:
				text += " does not answer yet"
			case !*p.Well:
				text += " does not answer"
			}
		}
		if p.Restarts > 0 {
			text += fmt.Sprintf(", started again %d× after failures", p.Restarts)
		}
		return text
	case Waiting:
		return fmt.Sprintf("failed (%s), starting again", p.Exit)
	case Failed:
		return "failed: " + p.Exit
	case Stopped:
		if p.Exit != "" {
			return "stopped: " + p.Exit
		}
	case Ended:
		if p.Exit != "" {
			return "ended: " + p.Exit
		}
	}
	return string(p.State)
}

func age(since time.Time) string {
	d := time.Since(since)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
