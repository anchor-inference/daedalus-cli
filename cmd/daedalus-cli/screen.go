package main

import (
	"context"
	"fmt"
	"io"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

func startRequest(resume string, cont bool, prompt string) tui.StartRequest {
	return tui.StartRequest{Resume: resume, Continue: cont, Prompt: prompt}
}

// show shows a session: the full interface on a terminal, line mode with --plain or when stdin or
// stdout is not one (a pipe, an editor's shell), since the interface needs cursor control. Leaving a
// conversation of this machine says how to come back to it.
func (s *session) show(ctx context.Context, request tui.StartRequest, plain bool, in io.Reader, out io.Writer) error {
	shown := tui.Backend(s.Backend)
	if plain {
		p := &app.Plain{Backend: shown, Cwd: s.cwd, In: in, Out: out}
		if err := p.Run(ctx, request); err != nil {
			return err
		}
	} else {
		// The interface's prefs and prompt history live beside the configuration.
		dir, _ := config.Dir()
		options := tui.Options{Cwd: s.cwd, AgentName: "Daedalus", Version: version, Start: request, Guard: s.guard, Store: &tui.FileStore{Dir: dir}}
		if s.local == nil {
			options.Command = name()
		}
		if err := tui.Run(ctx, shown, options); err != nil {
			return err
		}
	}
	if s.local != nil && s.local.Resumable() {
		fmt.Fprintf(out, "Go on with this conversation:\n  %s --resume %s\n", name(), s.local.SessionID())
	}
	return nil
}
