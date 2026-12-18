package tui

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
)

// sampleComponents is one component of every state, with every kind of setting among them.
func sampleComponents() []components.Component {
	return []components.Component{
		{Info: feature.Info{ID: feature.Service, Title: "Background service", Summary: "Work that goes on when dae is closed",
			Description: "A small process that keeps schedules, waits and goals going after you have closed the terminal. It starts with the first thing that needs it, and ends when nothing does."},
			State:    feature.State{Condition: feature.Ready, Text: "running, 2 schedules"},
			Settings: []feature.Setting{{Key: feature.Enabled, Label: "Enabled", Kind: feature.Toggle, Value: true, Help: "Whether dae may go on working in the background."}}},
		{Info: feature.Info{ID: "browser", Title: "Browser", Summary: "The agent opens pages, clicks and reads them", Size: 178 << 20,
			Description: "A Chromium of its own, apart from your browser and its sign-ins. With it the agent can open a page, click through it, fill in a form and take a picture, which helps it check what it has built."},
			State: feature.State{Condition: feature.Missing, Text: "not installed"}, Installable: true},
		{Info: feature.Info{ID: "speech", Title: "Dictation", Summary: "Say the message instead of typing it", OffAtFirst: true,
			Description: "Hold a key, say what you want, and the words appear in the prompt."},
			State: feature.State{Condition: feature.Off, Text: "the microphone is not used"},
			Settings: []feature.Setting{
				{Key: feature.Enabled, Label: "Enabled", Kind: feature.Toggle, Value: false, Help: "Whether the key for dictation does anything."},
				{Key: "language", Label: "Language", Kind: feature.Choice, Value: "auto", Help: "The language you speak. Naming it makes short messages come out better.",
					Options: []feature.Option{{Value: "auto", Label: "Automatic", Note: "heard from the first words"}, {Value: "en", Label: "English"}, {Value: "de", Label: "German"}}},
				{Key: "seconds", Label: "Longest message", Kind: feature.Number, Value: 30.0, Min: 5, Max: 300, Help: "In seconds. The recording ends by itself after that."},
				{Key: "words", Label: "Own words", Kind: feature.Text, Value: "", Help: "Names and terms it should know, separated by commas."},
				{Key: "key", Label: "Access key", Kind: feature.Secret, Value: false, Help: "Only for a transcription service. The model on this machine needs none."},
				{Key: "test", Label: "Try the microphone", Kind: feature.Action, Help: "Records a second and says how loud it was."},
				{Key: "more", Label: "Shortcuts", Kind: feature.Open, Value: "/help", Help: "The keys of the screen."},
			}},
		{Info: feature.Info{ID: "desktop", Title: "Computer control", Summary: "The agent uses your mouse and keyboard",
			Description: "The agent looks at the screen and works programs that have no command line."},
			State: feature.State{Condition: feature.Unavailable, Text: "there is no screen here: neither X11 nor Wayland answers"}},
	}
}

func (f *FakeLocal) Components(context.Context) []components.Component {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.components)
	for i := range out {
		out[i].Settings = slices.Clone(out[i].Settings)
	}
	return out
}

// component is one of them, to be changed under the lock.
func (f *FakeLocal) component(id string, change func(c *components.Component)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.components {
		if f.components[i].ID == id {
			change(&f.components[i])
			return nil
		}
	}
	return components.Unknown{ID: id}
}

func (f *FakeLocal) SetComponent(ctx context.Context, id, key string, value any) error {
	if key == "test" {
		f.sleep(ctx, 10)
		return errors.New("no microphone answered; plug one in and try again")
	}
	return f.component(id, func(c *components.Component) {
		for i := range c.Settings {
			s := &c.Settings[i]
			switch {
			case s.Key != key:
			case s.Kind == feature.Secret:
				s.Value = value != ""
			default:
				s.Value = value
			}
		}
		if on, switched := c.Switch(); switched {
			c.State.Condition = map[bool]feature.Condition{true: feature.Ready, false: feature.Off}[on]
		}
	})
}

func (f *FakeLocal) ComponentLoss(id, key string, value any) []string {
	if id != feature.Service || key != feature.Enabled || value != false {
		return nil
	}
	return []string{"schedules and waits that come due while dae is closed", "a goal that goes on after the terminal"}
}

// InstallComponent begins an installation that moves by itself only when the fake takes its time.
func (f *FakeLocal) InstallComponent(_ context.Context, id string) error {
	f.installAt(id, 0)
	if f.Delay > 0 {
		go func() {
			for share := 0.02; share < 1; share += 0.02 {
				time.Sleep(5 * f.Delay)
				stopped := false
				_ = f.component(id, func(c *components.Component) { stopped = !c.Installing() })
				if stopped {
					return
				}
				f.installAt(id, share)
			}
			f.installed(id)
		}()
	}
	return nil
}

func (f *FakeLocal) installAt(id string, share float64) {
	var event InstallsChanged
	_ = f.component(id, func(c *components.Component) {
		p := feature.Progress{Step: "Downloading Chromium", Done: int64(share * float64(c.Size)), Total: c.Size}
		c.Install = installs.Record{ID: id, State: installs.Running, Progress: p, Log: "/home/you/.local/share/daedalus/installs/" + id + ".log"}
		if share > 0 {
			c.Install.Rate = 3 << 20
		}
		event.Running = []Installation{{Title: c.Title, Record: c.Install}}
	})
	f.emit(event)
}

func (f *FakeLocal) installed(id string) {
	_ = f.component(id, func(c *components.Component) {
		c.Install.State = installs.Done
		c.State = feature.State{Condition: feature.Ready, Text: "version 141"}
		c.Settings = []feature.Setting{{Key: feature.Enabled, Label: "Enabled", Kind: feature.Toggle, Value: true, Help: "Off, it stays installed and the agent does not see it."}}
	})
	f.emit(Notice{Level: NoticeInfo, Text: "Browser is installed. The agent can use it now."})
	f.emit(InstallsChanged{})
}

func (f *FakeLocal) CancelComponent(id string) error {
	err := f.component(id, func(c *components.Component) { c.Install.State = installs.Cancelled })
	f.emit(InstallsChanged{})
	return err
}

func (f *FakeLocal) RemoveComponent(_ context.Context, id string) error {
	return f.component(id, func(c *components.Component) {
		c.State, c.Settings, c.Install = feature.State{Condition: feature.Missing, Text: "not installed"}, nil, installs.Record{}
	})
}
