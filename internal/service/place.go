// Package service is the background service of dae: one process per person that stays when the last
// terminal is closed. It keeps programs running that the agent started, runs what is scheduled, and
// is where anything else belongs that must not end with a conversation.
//
// Every dae that needs it starts it, and it is kept across logins by an entry of its own (autostart_*).
// It can be killed at any moment: what its parts know is written down as it happens, and whatever they
// started goes on and is found again by the next service.
package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
)

// Protocol is the version of what is said over the socket. Both ends come from one program, so there
// is nothing to be compatible with: a service of another version is replaced.
const Protocol = 1

// Place is the folder one person's service keeps its files in. There is one service for one place.
type Place struct{ Dir string }

// At is the place below a data folder.
func At(dataDir string) Place { return Place{Dir: filepath.Join(dataDir, "service")} }

// File is the path of one of its files.
func (p Place) File(name string) string { return filepath.Join(p.Dir, name) }

// LogFile is what the service says of itself.
func (p Place) LogFile() string { return p.File("service.log") }

// Running is what a running service writes down of itself. The lock says whether it is there; this
// says where to reach it.
type Running struct {
	Pid      int       `json:"pid"`
	Version  string    `json:"version"`
	Protocol int       `json:"protocol"`
	Exe      string    `json:"exe"`
	Socket   string    `json:"socket"`
	Started  time.Time `json:"started"`
}

func (p Place) running() (Running, error) {
	var r Running
	err := p.Load("running.json", &r)
	return r, err
}

// Load reads one of the files into v, which stays as it is while there is none.
func (p Place) Load(name string, v any) error {
	raw, err := os.ReadFile(p.File(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", p.File(name), err)
	}
	return nil
}

// Save writes one whole, so that a service killed in the middle leaves the one before.
func (p Place) Save(name string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFile(p.File(name), append(raw, '\n'), 0o600)
}

var names = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`)

// IsName reports whether something may have this name in the service: it becomes part of a path.
func IsName(s string) bool { return names.MatchString(s) }
