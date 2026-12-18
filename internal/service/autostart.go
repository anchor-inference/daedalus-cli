package service

import (
	"errors"
	"os"

	"github.com/anchor-inference/daedalus-cli/internal/config"
)

// KeepAutostart makes the entry that starts the service at login what the person wants: there, with
// the program as it lies now, or gone. The entry is only a file, or a value in the registry: nothing
// is asked of systemd or launchd, which read it at the next login, and no rights are needed.
func (c *Client) KeepAutostart() error {
	on := c.On() && c.autostarts()
	if err := ownFolder(); err != nil {
		if on {
			return err
		}
		return nil // the entry there is another installation's
	}
	if !on {
		return withdraw()
	}
	if err := supported(); err != nil {
		return err
	}
	return enter(c.Exe)
}

// possible says why the service cannot be started at login here, or nil.
func possible() error { return errors.Join(ownFolder(), supported()) }

// ownFolder is an error for a dae with folders named for it alone, such as one that is being tried
// out: at the login nobody would name them, and the entry would be that of another service.
func ownFolder() error {
	for _, name := range []string{config.EnvConfigDir, config.EnvDataDir} {
		if os.Getenv(name) != "" {
			return errors.New(name + " is set, which a login does not know")
		}
	}
	return nil
}

// Autostart says how the service starts at login, for the status: where the entry is, or why there is
// none.
func (c *Client) Autostart() (on bool, text string) {
	if where := entered(); where != "" {
		return true, where
	}
	if !c.On() || !c.autostarts() {
		return false, "switched off"
	}
	if err := possible(); err != nil {
		return false, err.Error()
	}
	return false, "not set up yet"
}

// gone takes a file that was not there for one that was removed.
func gone(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
