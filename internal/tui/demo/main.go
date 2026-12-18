// Command demo runs the terminal interface against the scripted fake backend, so its screens can be
// looked at, recorded and tested without a server.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

func main() {
	delay := flag.Duration("delay", 40*time.Millisecond, "pause between streamed events")
	inline := flag.Bool("inline", false, "print into the scrollback instead of fullscreen")
	themeName := flag.String("theme", "", "dark, light, dark-safe, light-safe or ansi")
	resume := flag.Bool("resume", false, "open with a resumed session's history")
	prompt := flag.String("prompt", "", "send this prompt at start")
	cwd := flag.String("cwd", "", "working folder to show")
	realShell := flag.Bool("real-shell", false, "run ! commands for real")
	frozen := flag.String("clock", "", "fix the clock at this RFC 3339 time, for reproducible captures")
	dark := flag.String("background", "", "dark or light; empty asks the terminal")
	guard := flag.String("guard", "", "ask, edits, plan, auto or bypass")
	vim := flag.Bool("vim", false, "edit the prompt with vim's keys")
	reader := flag.Bool("screen-reader", false, "draw for a screen reader")
	still := flag.Bool("still", false, "reduce motion")
	status := flag.String("status-line", "", "a command that draws a line under the prompt")
	long := flag.Int("long", 0, "open with a conversation of this many entries")
	home := flag.String("home", "", "folder for the settings; empty keeps nothing")
	local := flag.Bool("local", false, "be an agent on this machine, whose /login keeps keys")
	script := flag.String("script", "", "use the real engine, with models that follow this file (docs/engine-testing.md)")
	engine := flag.String("engine", "", "the engine's path; empty finds it as the program does")
	flag.Parse()

	folder := *cwd
	if folder == "" {
		folder, _ = os.Getwd()
	}
	fake := tui.NewFake(folder)
	fake.Delay = *delay
	fake.RealShell = *realShell
	store := tui.Store(&tui.MemoryStore{})
	if *home != "" {
		store = &tui.FileStore{Dir: *home}
	}
	prefs := store.LoadPrefs()
	prefs.Vim, prefs.ScreenReader, prefs.ReducedMotion = prefs.Vim || *vim, prefs.ScreenReader || *reader, prefs.ReducedMotion || *still
	if *status != "" {
		prefs.StatusLine = &tui.StatusLine{Command: *status}
	}
	if err := store.SavePrefs(prefs); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fake.Suggestion = "commit this and open a pull request"
	options := tui.Options{Cwd: folder, Theme: *themeName, Guard: *guard, Store: store, Version: "demo", Background: tui.NewFakeBackground()}
	if *inline {
		options.Inline = inline
	}
	if *frozen != "" {
		at, err := time.Parse(time.RFC3339, *frozen)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		start := time.Now()
		options.Now = func() time.Time { return at.Add(time.Since(start)) }
		fake.Now = options.Now
	}
	switch *dark {
	case "dark", "light":
		d := *dark == "dark"
		options.Dark = &d
	}
	if *long > 0 {
		fake.History = tui.LongHistory(*long)
	}
	if *resume || *long > 0 {
		options.Start.Resume = "s-91c2"
	}
	options.Start.Prompt = *prompt
	var backend tui.Backend = fake
	clean := func() {}
	switch {
	case *script != "":
		b, done, err := scripted(folder, *engine, *script)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		backend, clean = b, done
	case *local:
		keeper := tui.NewFakeLocal(folder)
		keeper.Fake = fake
		backend = keeper
	}
	err := tui.Run(context.Background(), backend, options)
	clean()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// scripted is the real agent on this machine with everything of it, settings, keys and sessions, in a
// folder that goes away with the demo: what is tried here must not reach the person's own.
func scripted(folder, engine, script string) (tui.Backend, func(), error) {
	home, err := os.MkdirTemp("", "tui-demo-home-")
	if err != nil {
		return nil, nil, err
	}
	clean := func() { _ = os.RemoveAll(home) }
	config := filepath.Join(home, ".dae")
	if err := os.MkdirAll(config, 0o700); err != nil {
		clean()
		return nil, nil, err
	}
	_ = os.Setenv(auth.EnvStore, "file")
	keys, err := auth.OpenStore(config)
	if err != nil {
		clean()
		return nil, nil, err
	}
	b, err := local.New(local.Options{Cwd: folder, ConfigDir: config, DataDir: filepath.Join(home, "data"), Home: home, Version: "demo",
		Store: keys, State: settings.LoadState(config), Trusted: true, EnginePath: engine, EngineArgs: []string{"--script", script}})
	if err != nil {
		clean()
		return nil, nil, err
	}
	return b, func() { b.Close(); clean() }, nil
}
