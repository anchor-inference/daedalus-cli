package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// ID is the service among the features.
const ID = feature.Service

// autostartKey is the setting that keeps the service across logins.
const autostartKey = "autostart"

// Feature is the service's row of the components screen.
type Feature struct{ client *Client }

// New makes it.
func New(client *Client) *Feature { return &Feature{client: client} }

func (*Feature) Info() feature.Info {
	return feature.Info{ID: ID, Title: "Background service",
		Summary: "Keeps programs and schedules going when no terminal is open",
		Description: "One small process of yours that stays when the last terminal is closed. It keeps the programs running that the agent started, " +
			"such as a development server, and runs what you have scheduled.\n\n" +
			"It listens on a socket only you can open, never on the network. While nothing is due it does nothing and no model is asked. " +
			"What it runs for you by itself has the permission mode you scheduled it with, and costs what any conversation costs."}
}

func (f *Feature) State(ctx context.Context) feature.State {
	if !f.client.On() {
		return feature.State{Condition: feature.Off, Text: "switched off"}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var s Status
	switch err := f.client.Ask(ctx, "status", nil, &s); {
	case errors.Is(err, ErrNotRunning):
		return feature.State{Condition: feature.Ready, Text: "not running; it starts when something needs it"}
	case err != nil:
		return feature.State{Condition: feature.Broken, Text: err.Error()}
	}
	return feature.State{Condition: feature.Ready, Text: s.String()}
}

// String is the state in one line.
func (s Status) String() string {
	return strings.Join(append([]string{fmt.Sprintf("running since %s (process %d)", since(s.Started), s.Pid)}, s.Parts...), ", ")
}

func since(t time.Time) string {
	t = t.Local()
	if t.Format(time.DateOnly) == time.Now().Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format("2 January 15:04")
}

func (f *Feature) Settings(context.Context) []feature.Setting {
	login := feature.Setting{Key: autostartKey, Label: "Start when you log in", Kind: feature.Toggle, Value: f.client.autostarts(),
		Help: "Schedules then run even if you have not opened dae since you logged in."}
	if err := possible(); err != nil {
		login.Help = "Not possible here: " + err.Error() + ". The service starts with the first dae instead."
	}
	return []feature.Setting{
		{Key: feature.Enabled, Label: "Run the background service", Kind: feature.Toggle, Value: f.client.On(),
			Help: "Switched off, nothing of dae runs without a terminal."},
		login,
		{Key: "log", Label: "Log", Kind: feature.Open, Value: "/services log", Help: "What the service did and what went wrong: " + f.client.Place.LogFile()},
		{Key: "restart", Label: "Restart it", Kind: feature.Action, Help: "The programs it keeps running go on meanwhile."},
	}
}

func (f *Feature) Set(ctx context.Context, key string, value any) error {
	on, isBool := value.(bool)
	switch {
	case key == feature.Enabled && isBool:
		return f.client.Switch(ctx, on)
	case key == autostartKey && isBool:
		if err := f.client.config.Set(ID, autostartKey, on); err != nil {
			return err
		}
		return f.client.KeepAutostart()
	case key == "restart":
		return f.client.Restart(ctx)
	}
	return fmt.Errorf("the background service has no setting %s = %v", key, value)
}

// Switch switches the service on and starts it, or stops it and takes its entry of the login away.
func (c *Client) Switch(ctx context.Context, on bool) error {
	if err := c.config.Set(ID, feature.Enabled, on); err != nil {
		return err
	}
	if on {
		_, err := c.Start(ctx)
		return err
	}
	err := c.Stop(ctx)
	if errors.Is(err, ErrNotRunning) {
		err = nil
	}
	return errors.Join(err, c.KeepAutostart())
}

// Restart puts the installed program in the place of the running one; what it runs goes on.
func (c *Client) Restart(ctx context.Context) error {
	before, _ := c.Place.running()
	err := c.Ask(ctx, "restart", nil, nil)
	if errors.Is(err, ErrNotRunning) {
		_, err = c.Start(ctx)
		return err
	}
	if err != nil {
		return err
	}
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if now, err := c.Place.running(); err == nil && now.Started.After(before.Started) {
			_, err := c.Start(ctx)
			return err
		}
	}
	return errors.New("the background service did not come back" + c.lastWords())
}

// autostarts reports whether the person wants the entry at login. A program built by hand does not
// put itself there unasked: its file may be gone tomorrow.
func (c *Client) autostarts() bool {
	on := c.version != engine.Development
	c.config.Get(ID, autostartKey, &on)
	return on
}
