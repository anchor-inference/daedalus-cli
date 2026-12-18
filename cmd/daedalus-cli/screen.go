package main

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/client"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/remote"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

func startRequest(resume string, cont bool, prompt string) tui.StartRequest {
	return tui.StartRequest{Resume: resume, Continue: cont, Prompt: prompt}
}

// runScreen shows a session: the full interface on a terminal, line mode with --plain or when stdin
// or stdout is not one (a pipe, an editor's shell), since the interface needs cursor control.
func runScreen(ctx context.Context, b *app.Backend, e *env, req tui.StartRequest, remoteName *string, plain bool, in io.Reader, out io.Writer) error {
	if plain {
		p := &app.Plain{Backend: b, In: in, Out: out}
		return p.Run(ctx, req)
	}
	// The interface's prefs and prompt history live beside the configuration.
	dir, _ := config.Dir()
	options := tui.Options{Cwd: e.cwd, AgentName: "Daedalus", Version: version, Start: req, Remote: remoteName, Store: &tui.FileStore{Dir: dir}}
	if e.guardChosen {
		options.Guard = e.guard.String()
	}
	return tui.Run(ctx, b, options)
}

// remoteControl puts remote control over a backend whose agent runs on this machine. The server it
// offers first, and the token for it, are the profile's: pairing for remote control and `login` are
// one thing.
func remoteControl(inner tui.Backend, g globals) (remote.Controller, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	sel, err := cfg.Select(g.profile, g.server)
	if err != nil {
		return nil, err
	}
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	store, err := auth.OpenStore(dir)
	if err != nil {
		return nil, err
	}
	return remote.Wrap(inner, remote.Options{
		Version: version, Server: sel.Profile.Server, Log: logger(),
		Token: func(server string) string {
			// The stored token belongs to the server the profile was paired with, and is told to no other.
			if server != cfg.Profiles[sel.Name].Server {
				return ""
			}
			token, _, err := auth.Token(store, sel.Name)
			if err != nil || !client.IsDeviceToken(token) {
				return ""
			}
			return token
		},
		Save: func(server string, approved auth.Approved) error {
			return app.SaveLogin(store, cfg, sel.Name, server, approved)
		},
	}), nil
}

// runFake shows the scripted agent of the interface's tests, with remote control over it. It is how
// remote control is tried against a real server without a model.
func runFake(ctx context.Context, g globals, req tui.StartRequest, remoteName *string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	fake := tui.NewFake(cwd)
	fake.Delay = 40 * time.Millisecond
	b, err := remoteControl(fake, g)
	if err != nil {
		return err
	}
	defer b.Close()
	dir, _ := config.Dir()
	return tui.Run(ctx, b, tui.Options{Cwd: cwd, AgentName: "Daedalus", Version: version, Start: req, Remote: remoteName, Store: &tui.FileStore{Dir: dir}, Guard: g.guard})
}
