package feature

import (
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
)

// Config keeps the settings of the features: `components.<id>.<key>` in the person's config.json. It
// is the person's own file alone, because a project that could switch on a component, or point one at
// another server, would be acting for them.
type Config struct{ Dir string }

// section is the key all of them are below.
const section = "components"

// Get reads one setting into v and reports whether it is there and fits.
func (c Config) Get(id, key string, v any) bool {
	path, err := settings.Places{ConfigDir: c.Dir}.File(permission.ScopeUser)
	if err != nil {
		return false
	}
	o, err := config.ReadObject(path)
	if err != nil {
		return false
	}
	all, err := o.Object(section)
	if err != nil {
		return false
	}
	own, err := all.Object(id)
	return err == nil && own.Get(key, v)
}

// Set writes one; nil takes it out, so that the default counts again.
func (c Config) Set(id, key string, v any) error {
	return settings.Places{ConfigDir: c.Dir}.Edit(permission.ScopeUser, func(o *config.Object) error {
		all, err := o.Object(section)
		if err != nil {
			return err
		}
		own, err := all.Object(id)
		if err != nil {
			return err
		}
		if v == nil {
			own.Delete(key)
		} else if err := own.Set(key, v); err != nil {
			return err
		}
		if err := all.Set(id, own); err != nil {
			return err
		}
		return o.Set(section, all)
	})
}

// Enabled is the key of the switch a feature has that needs no installation, or that can be left
// installed and not used. A feature with one has a Toggle of this key among its settings, also while it
// is off: that is how the components screen and the setup know that it can be switched.
const Enabled = "enabled"

// On reports whether a feature is switched on; byDefault counts until the person said something.
func (c Config) On(id string, byDefault bool) bool {
	on := byDefault
	c.Get(id, Enabled, &on)
	return on
}
