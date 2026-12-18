package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// Feature is the background agents' row of the components screen.
type Feature struct {
	client *service.Client
	config feature.Config
}

// NewFeature makes it.
func NewFeature(client *service.Client, configDir string) *Feature {
	return &Feature{client: client, config: feature.Config{Dir: configDir}}
}

func (*Feature) Info() feature.Info {
	return feature.Info{ID: ID, Title: "Agents in the background",
		Summary: "Conversations that work on without a terminal",
		Description: "`dae --bg \"prompt\"`, /background in a conversation, or n in the list of agents. Each is a conversation like any other: it may ask you for permission and waits for your answer, you can open it in any terminal and leave it again, and you are told when it is done. " +
			"`dae agents` or /agents lists them, with all conversations that are open on this machine.\n\n" +
			"After the machine or the service was off, none goes on by itself: they wait for you to say so.\n\n" +
			"Each costs what any conversation costs.",
		Background: "the agents in the background: those at work are stopped where they are, and none can be started. Their conversations are kept"}
}

func (f *Feature) State(ctx context.Context) feature.State {
	if !f.client.On() {
		return feature.State{Condition: feature.Off, Text: "needs the background service, which is switched off"}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	all, err := List(ctx, f.client)
	if err != nil {
		return feature.State{Condition: feature.Broken, Text: err.Error()}
	}
	n := 0
	for _, r := range all {
		if r.Kind == Background {
			n++
		}
	}
	text := "none in the list"
	if n > 0 {
		text = fmt.Sprintf("%d in the list", n)
	}
	return feature.State{Condition: feature.Ready, Text: text}
}

func (f *Feature) Settings(context.Context) []feature.Setting {
	return []feature.Setting{
		{Key: togetherKey, Label: "How many work at once", Kind: feature.Number, Value: float64(together(f.config)), Min: 1, Max: 32,
			Help: "One more waits until another is done or needs you."},
		{Key: "open", Label: "All agents", Kind: feature.Open, Value: "/agents"},
	}
}

func (f *Feature) Set(ctx context.Context, key string, value any) error {
	n, ok := value.(float64)
	if key != togetherKey || !ok || n < 1 {
		return fmt.Errorf("the agents have no setting %s = %v", key, value)
	}
	if err := f.config.Set(ID, togetherKey, int(n)); err != nil {
		return err
	}
	// More may start now. A service that is not there reads the setting when it starts.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_ = f.client.Ask(ctx, ID+".look", nil, nil)
	return nil
}

// ErrNeedsService is said where an agent is started with the service switched off.
var ErrNeedsService = errors.New("an agent in the background needs the background service, which is switched off. `dae service enable` switches it on")

// List are all conversations there are, and while the service does not run those it kept: as
// interrupted, since nothing of them goes on.
func List(ctx context.Context, c *service.Client) ([]Row, error) {
	var rows []Row
	err := c.Ask(ctx, ID+".list", nil, &rows)
	if errors.Is(err, service.ErrNotRunning) {
		var kept []Agent
		err = c.Place.Load(file, &kept)
		for _, a := range kept {
			if (a.State == Works || a.State == Queued || a.State.Waits()) && !a.Run.Alive() {
				a.State = Interrupted
			}
			rows = append(rows, a.Row)
		}
	}
	return rows, err
}

// Watch gives the rows, now and after each change, until ctx ends. It starts the service once, and finds
// it again when that is replaced; one the person stops meanwhile stays stopped.
func Watch(ctx context.Context, c *service.Client, heard func([]Row, error)) {
	_, err := c.Start(ctx)
	for ctx.Err() == nil {
		if err == nil {
			err = c.Listen(ctx, ID+".watch", nil, func(method string, params json.RawMessage) {
				var rows []Row
				if method == ID+".rows" && json.Unmarshal(params, &rows) == nil {
					heard(rows, nil)
				}
			})
		}
		if ctx.Err() != nil {
			return
		}
		rows, _ := List(ctx, c)
		heard(rows, err)
		err = nil
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
}

// Begin starts an agent, and comes back when it can be reached, or is queued.
func Begin(ctx context.Context, c *service.Client, n New) (Row, error) {
	var r Row
	if !c.On() {
		return r, ErrNeedsService
	}
	err := c.Call(ctx, ID+".begin", n, &r)
	return r, err
}

// Wake starts the process of an agent again, for a task or to be looked at.
func Wake(ctx context.Context, c *service.Client, w Which) (Row, error) {
	var r Row
	if !c.On() {
		return r, ErrNeedsService
	}
	err := c.Call(ctx, ID+".wake", w, &r)
	return r, err
}

// Stop ends an agent's process. Its conversation is kept and can go on.
func Stop(ctx context.Context, c *service.Client, id string) error {
	return c.Call(ctx, ID+".stop", Which{ID: id}, nil)
}

// Remove ends an agent and takes it off the list. Its conversation stays among the saved ones.
func Remove(ctx context.Context, c *service.Client, id string) (Removed, error) {
	var out Removed
	err := c.Call(ctx, ID+".remove", Which{ID: id}, &out)
	return out, err
}

// Holder is the background agent whose conversation this is, if it is one's. It may have no process.
func Holder(ctx context.Context, c *service.Client, session string) (Row, bool) {
	if session == "" || !c.On() {
		return Row{}, false
	}
	var rows []Row
	if c.Ask(ctx, ID+".list", nil, &rows) != nil {
		return Row{}, false
	}
	i := slices.IndexFunc(rows, func(r Row) bool { return r.Session == session && r.Kind == Background })
	if i < 0 {
		return Row{}, false
	}
	return rows[i], true
}
