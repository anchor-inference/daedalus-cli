package app

import (
	"errors"
	"net"
	"net/url"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/client"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
)

// ErrNotPaired is a profile with no token: the device was never paired, or logged out.
var ErrNotPaired = errors.New("this machine is not paired with the server: run dae login <server>")

// ErrNoCredential is a start without any provider of models.
var ErrNoCredential = errors.New("nothing to answer with")

// ExitCodeFor is the headless exit code for a failure before or outside a turn.
func ExitCodeFor(err error) int {
	var netErr net.Error
	var urlErr *url.Error
	var opErr *net.OpError
	switch {
	case err == nil:
		return ExitOK
	case engine.Reason(err) != "":
		return exitFor(engine.Reason(err))
	case errors.Is(err, ErrNotPaired), errors.Is(err, ErrNoCredential), errors.Is(err, auth.ErrNotFound), client.IsUnauthorized(err):
		return ExitAuth
	case errors.As(err, &opErr), errors.As(err, &netErr), errors.As(err, &urlErr):
		return ExitUnreachable
	}
	return ExitFailed
}

// exitFor is the exit code for a failure the engine named.
func exitFor(reason string) int {
	switch reason {
	case engine.ReasonUnauthorized:
		return ExitAuth
	case engine.ReasonUnreachable:
		return ExitUnreachable
	case engine.ReasonInvalid, engine.ReasonUnknownModel, engine.ReasonUnknownSession:
		return ExitUsage
	}
	return ExitFailed
}
