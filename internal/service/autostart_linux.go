package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/config"
)

const unit = "dae.service"

// unitFolder is where the person's own systemd looks for units.
func unitFolder() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "systemd", "user"), err
}

func supported() error {
	// What sd_booted(3) looks at.
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("this system does not run systemd")
	}
	return nil
}

func enter(exe string) error {
	dir, err := unitFolder()
	if err != nil {
		return err
	}
	// A specifier or a variable in a path is none. Only the service itself is ended with its unit: the
	// programs it keeps running it ends itself, and they outlive one that was killed.
	quoted := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(exe) + `"`
	text := `# Written by dae. ` + "`dae service disable`" + ` removes it, and ` + "`dae service`" + ` shows it.
[Unit]
Description=The background service of dae

[Service]
ExecStart=` + quoted + ` service run
Restart=on-failure
RestartSec=5
KillMode=process

[Install]
WantedBy=default.target
`
	path := filepath.Join(dir, unit)
	if now, err := os.ReadFile(path); err != nil || string(now) != text {
		if err := config.WriteFile(path, []byte(text), 0o644); err != nil {
			return err
		}
	}
	// What `systemctl --user enable` does.
	link := filepath.Join(dir, "default.target.wants", unit)
	if _, err := os.Lstat(link); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	return os.Symlink(path, link)
}

func withdraw() error {
	dir, err := unitFolder()
	if err != nil {
		return err
	}
	link := filepath.Join(dir, "default.target.wants", unit)
	return errors.Join(gone(os.Remove(link)), gone(os.Remove(filepath.Join(dir, unit))))
}

func entered() string {
	dir, err := unitFolder()
	if err != nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(dir, "default.target.wants", unit)); err != nil {
		return ""
	}
	return filepath.Join(dir, unit)
}
