package voice

import (
	"context"
	"errors"
	"os"
)

// A microphone of the machine as a person chooses it. ID is what the recording program calls it.
type microphone struct{ id, name string }

// elsewhere says that the person sits at another machine: theirs has the microphone, and recording
// here would hear a room they are not in. A sound server of their own that is forwarded is fine.
func elsewhere() error {
	if os.Getenv("PULSE_SERVER") != "" || os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" {
		return nil
	}
	return errors.New("you are connected over SSH, and the microphone beside you cannot be heard from this machine. Run dae where you speak")
}

// listenTo opens a microphone; "" is the one the system uses.
func listenTo(ctx context.Context, id string) (source, error) {
	if err := elsewhere(); err != nil {
		return nil, err
	}
	sweep()
	return record(ctx, id)
}
