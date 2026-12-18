// Package components is what the components screen, `dae components` and the setup have in common: the
// features as they are now, with their installations, and what can be done to them.
package components

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
)

// Component is one feature as it is now.
type Component struct {
	feature.Info
	State feature.State
	// Settings are there while the feature is.
	Settings []feature.Setting
	// Installable is a feature that is fetched, and can be removed again.
	Installable bool
	// Install is its last installation, the zero Record when there was none.
	Install installs.Record
}

// Here reports a feature that can be set up, whether it is on, off or broken.
func (c Component) Here() bool {
	return c.State.Condition == feature.Ready || c.State.Condition == feature.Off || c.State.Condition == feature.Broken
}

// Installing reports an installation under way.
func (c Component) Installing() bool { return c.Install.State == installs.Running }

// Switch says whether the feature is on, and whether it can be switched at all.
func (c Component) Switch() (on, switched bool) {
	for _, s := range c.Settings {
		if s.Key == feature.Enabled && s.Kind == feature.Toggle {
			on, _ = s.Value.(bool)
			return on, true
		}
	}
	return false, false
}

// Keeper knows all components of this machine.
type Keeper struct {
	features []feature.Feature
	config   feature.Config
	installs *installs.Installs
}

// New takes the features, the settings they are kept in, and where the installations are kept.
func New(features []feature.Feature, config feature.Config, i *installs.Installs) *Keeper {
	return &Keeper{features: features, config: config, installs: i}
}

// Unknown is the id of no component.
type Unknown struct {
	ID    string
	Known []string
}

func (u Unknown) Error() string {
	if len(u.Known) == 0 {
		return fmt.Sprintf("there is no component %q", u.ID)
	}
	return fmt.Sprintf("there is no component %q; there are %s", u.ID, strings.Join(u.Known, ", "))
}

// Feature is the one with this id.
func (k *Keeper) Feature(id string) (feature.Feature, error) {
	var known []string
	for _, f := range k.features {
		if known = append(known, f.Info().ID); f.Info().ID == id {
			return f, nil
		}
	}
	return nil, Unknown{ID: id, Known: known}
}

// All are the components in their order.
func (k *Keeper) All(ctx context.Context) []Component {
	out := make([]Component, len(k.features))
	var wait sync.WaitGroup
	for i, f := range k.features {
		wait.Go(func() { out[i] = k.look(ctx, f) })
	}
	wait.Wait()
	return out
}

// One is a single component.
func (k *Keeper) One(ctx context.Context, id string) (Component, error) {
	f, err := k.Feature(id)
	if err != nil {
		return Component{}, err
	}
	return k.look(ctx, f), nil
}

func (k *Keeper) look(ctx context.Context, f feature.Feature) Component {
	// One that does not answer must not keep the others from being shown.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c := Component{Info: f.Info()}
	_, c.Installable = f.(feature.Installer)
	if c.Installable && k.installs != nil {
		c.Install = k.installs.Look(c.ID)
	}
	if c.State = f.State(ctx); c.Here() && !c.Installing() {
		c.Settings = f.Settings(ctx)
	}
	return c
}

// Set changes a setting. The value is of the kind's type, as Read gives it. What the new value needs
// is fetched in the background.
func (k *Keeper) Set(ctx context.Context, id, key string, value any) error {
	f, err := k.Feature(id)
	if err != nil {
		return err
	}
	if err = f.Set(ctx, key, value); errors.Is(err, feature.ErrToFetch) {
		return k.Install(ctx, id)
	}
	return err
}

// Install begins an installation that goes on by itself.
func (k *Keeper) Install(ctx context.Context, id string) error {
	f, err := k.Feature(id)
	if err != nil {
		return err
	}
	if _, ok := f.(feature.Installer); !ok {
		return errors.New("it is a part of dae and needs no installation")
	}
	if k.installs == nil {
		return errors.New("nothing can be installed here")
	}
	return k.installs.Start(ctx, id)
}

// Installs are the installations themselves; nil where there are none.
func (k *Keeper) Installs() *installs.Installs { return k.installs }

// Cancel ends an installation.
func (k *Keeper) Cancel(id string) error {
	if k.installs == nil {
		return errors.New("nothing is being installed")
	}
	return k.installs.Cancel(id)
}

// Remove takes a component away. Its settings stay.
func (k *Keeper) Remove(ctx context.Context, id string) error {
	f, err := k.Feature(id)
	if err != nil {
		return err
	}
	if k.installs == nil {
		return errors.New("nothing can be removed here")
	}
	return k.installs.Remove(ctx, f)
}

// Loss is what stops working when a setting is changed: one line for each feature that needs the
// background service, when that is what is switched off.
func (k *Keeper) Loss(id, key string, value any) []string {
	if on, isBool := value.(bool); id != feature.Service || key != feature.Enabled || !isBool || on {
		return nil
	}
	var out []string
	for _, f := range k.features {
		if info := f.Info(); info.Background != "" {
			out = append(out, strings.TrimSuffix(info.Background, "."))
		}
	}
	return out
}

// Standard puts every switch the person has moved back to where it is at first.
func (k *Keeper) Standard(ctx context.Context) error {
	var failed []error
	for _, c := range k.All(ctx) {
		var said bool
		on, switched := c.Switch()
		if !switched || on == !c.OffAtFirst || !k.config.Get(c.ID, feature.Enabled, &said) {
			continue
		}
		if err := k.Set(ctx, c.ID, feature.Enabled, !c.OffAtFirst); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", c.Title, err))
		}
	}
	return errors.Join(failed...)
}

// Read turns what a person typed for a setting into its value, or says what would fit.
func Read(s feature.Setting, text string) (any, error) {
	text = strings.TrimSpace(text)
	switch s.Kind {
	case feature.Toggle:
		switch strings.ToLower(text) {
		case "on", "true", "yes", "1":
			return true, nil
		case "off", "false", "no", "0":
			return false, nil
		}
		return nil, errors.New("on or off, please")
	case feature.Choice:
		for _, o := range s.Options {
			if strings.EqualFold(o.Value, text) || strings.EqualFold(o.Label, text) {
				return o.Value, nil
			}
		}
		var names []string
		for _, o := range s.Options {
			names = append(names, o.Value)
		}
		return nil, fmt.Errorf("one of %s, please", strings.Join(names, ", "))
	case feature.Number:
		n, err := strconv.ParseFloat(text, 64)
		within := err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
		if bounded := s.Max > s.Min; bounded && (!within || n < s.Min || n > s.Max) {
			return nil, fmt.Errorf("a number from %s to %s, please", Show(s.Min), Show(s.Max))
		}
		if !within {
			return nil, errors.New("a number, please")
		}
		return n, nil
	case feature.Action:
		return nil, nil
	case feature.Open:
		return nil, fmt.Errorf("it has a screen of its own: %v in a conversation", s.Value)
	}
	return text, nil
}

// Show is a value of a setting in words. Of a secret there is only whether one is kept.
func Show(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case bool:
		if v {
			return "on"
		}
		return "off"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return fmt.Sprint(value)
}

// Label is the value of a setting as a person reads it.
func Label(s feature.Setting) string {
	switch s.Kind {
	case feature.Secret:
		if kept, _ := s.Value.(bool); kept {
			return "stored"
		}
		return "none"
	case feature.Choice:
		if i := slices.IndexFunc(s.Options, func(o feature.Option) bool { return o.Value == s.Value }); i >= 0 && s.Options[i].Label != "" {
			return s.Options[i].Label
		}
	case feature.Action, feature.Open:
		return ""
	}
	return Show(s.Value)
}
