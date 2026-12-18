package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/client"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/remote"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
	"github.com/anchor-inference/daedalus-cli/internal/voice"
)

func startRequest(resume string, cont bool, prompt string) tui.StartRequest {
	return tui.StartRequest{Resume: resume, Continue: cont, Prompt: prompt}
}

// show shows a session: the full interface on a terminal, line mode with --plain or when stdin or
// stdout is not one (a pipe, an editor's shell), since the interface needs cursor control.
func (s *session) show(ctx context.Context, request tui.StartRequest, plain bool, in io.Reader, out io.Writer) error {
	ctx, leave := context.WithCancel(ctx)
	defer leave()
	if s.local != nil {
		s.follow(ctx, agents.Terminal, "")
	}
	shown := tui.Backend(s.Backend)
	var newer <-chan string
	if isTerminalWriter(out) {
		newer = newRelease(ctx)
	}
	if s.background != nil && isTerminal(in) {
		s.background.attach(ctx)
	}
	if plain {
		p := &app.Plain{Backend: shown, Cwd: s.cwd, In: in, Out: app.Safe(out)}
		if err := p.Run(ctx, request); err != nil {
			return err
		}
	} else {
		// The interface's prefs and prompt history live beside the configuration.
		dir, _ := config.Dir()
		options := tui.Options{Cwd: s.cwd, Trusted: s.trusted, AgentName: "Daedalus", Version: version, Start: request, Guard: s.guard, Remote: s.remote, Store: &tui.FileStore{Dir: dir}}
		if data, err := config.DataDir(); err == nil {
			options.Voice = voice.New(dir, data)
		}
		if s.local == nil {
			options.Command = name()
		} else {
			control, err := remoteControl(shown, s.globals)
			if err != nil {
				return err
			}
			defer control.Close()
			shown = control
			options.Background = s.background
			options.Agents = &allAgents{client: s.background.client, own: s.own, models: s.local.Models}
			if s.background.client.On() {
				options.Leave = s.leaveBehind
			}
		}
		if err := tui.Run(ctx, shown, options); err != nil {
			return err
		}
	}
	// Said on leaving, and only if the answer is there: an update is never worth a wait, nor a line
	// in the conversation.
	select {
	case v, ok := <-newer:
		if !ok {
			break
		}
		fmt.Fprintf(out, "dae %s is out; `%s update` installs it.\n", v, name())
	default:
	}
	return nil
}

// farewell looks after the worktree and says how to come back to the conversation. A headless run says
// the first only, and where it does not mix with the answer.
func (s *session) farewell(headless bool, stdout, stderr io.Writer) {
	out := stdout
	if headless {
		out = stderr
	}
	back := name()
	if s.tree != nil {
		if s.tree.leave(out) {
			back = "cd " + local.ShellQuote(s.cwd) + " && " + back
		} else {
			// The same name makes the same folder, which is where the conversation belongs.
			back += " --worktree " + s.tree.name
		}
	}
	if !headless && s.local != nil && s.local.Resumable() {
		fmt.Fprintf(out, "Go on with this conversation:\n  %s --resume %s\n", back, s.local.SessionID())
	}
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
	// The screen and the connection both come here.
	var mu sync.Mutex
	token := func(server string) string {
		// The stored token belongs to the server the profile was paired with, and is told to no other.
		if server == "" || server != cfg.Profiles[sel.Name].Server {
			return ""
		}
		token, _, err := auth.Token(store, sel.Name)
		if err != nil || !client.IsDeviceToken(token) {
			return ""
		}
		return token
	}
	return remote.Wrap(inner, remote.Options{
		Version: version, Server: sel.Profile.Server, Log: logger(),
		Token: func(server string) string {
			mu.Lock()
			defer mu.Unlock()
			return token(server)
		},
		Paired: func() string {
			mu.Lock()
			defer mu.Unlock()
			if _, err := store.Get(sel.Name); err != nil {
				return "" // one from the environment is not ours to forget
			}
			return cfg.Profiles[sel.Name].Server
		},
		Save: func(server string, approved auth.Approved) error {
			mu.Lock()
			defer mu.Unlock()
			return app.SaveLogin(store, cfg, sel.Name, server, approved)
		},
		Forget: func() error {
			mu.Lock()
			defer mu.Unlock()
			return app.ForgetLogin(store, cfg, sel.Name)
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
