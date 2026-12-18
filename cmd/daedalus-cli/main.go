// daedalus-cli is an agent for the terminal. By itself it runs on this machine: dae-engine, which lies
// beside it, talks to the models, and this program is its hands and its screen. With a Daedalus
// server named, the agent and its memory are there and only the tools run here. The install also
// names it `dae`; both names are the same binary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/client"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/device"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/exec"
	"github.com/anchor-inference/daedalus-cli/internal/guard"
	"github.com/anchor-inference/daedalus-cli/internal/tether"
)

// version is the one number of this program and its engine, the one in engine/Cargo.toml. The scripts
// set it with -ldflags "-X main.version=<v>"; a plain `go build` has none and takes any engine.
var version = engine.Development

func main() {
	// The watchdog is this same program started again by tether.Start: it does nothing else, and
	// must be told apart before anything reads the arguments or the configuration.
	if tether.Child() {
		os.Exit(tether.Watch(os.Stdin))
	}
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// globals are the flags every command takes.
type globals struct {
	server  string
	profile string
	token   string
	guard   string
}

func (g *globals) register(fs *flag.FlagSet) {
	fs.StringVar(&g.server, "server", "", "the server's address (default: the profile's)")
	fs.StringVar(&g.profile, "profile", "", "the profile to use (default: the configuration's default)")
	fs.StringVar(&g.token, "token", "", "use the server's API token instead of this device's (development; never stored)")
	fs.StringVar(&g.guard, "guard", "", "the permission mode to start in")
}

func name() string {
	n := filepath.Base(os.Args[0])
	n = strings.TrimSuffix(n, ".exe")
	if n == "" || n == "." {
		return "daedalus-cli"
	}
	return n
}

// commandNames are what the first argument may be besides a prompt.
var commandNames = []string{"login", "logout", "status", "sessions", "resume", "import", "doctor", "mcp", "secrets", "skills", "add", "packages", "components", "websearch", "config", "service", "services", "schedule", "agents", "setup", "update", "version", "help"}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 1 && (args[1] == "-h" || args[1] == "--help") {
		switch args[0] {
		case "login", "logout", "status", "sessions", "resume", "doctor", "version":
			// These have no page of their own; import, mcp, secrets, components, websearch, config, setup and update do.
			usage(stdout)
			return 0
		}
	}
	if len(args) > 0 {
		switch args[0] {
		case "login":
			return cmdLogin(args[1:], stdin, stdout, stderr)
		case "logout":
			return cmdLogout(args[1:], stdout, stderr)
		case "status":
			return cmdStatus(args[1:], stdout, stderr)
		case "sessions":
			return cmdSessions(args[1:], stdout, stderr)
		case "resume":
			return cmdResume(args[1:], stdin, stdout, stderr)
		case "doctor":
			return cmdDoctor(args[1:], stdout, stderr)
		case "import":
			return cmdImport(args[1:], stdin, stdout, stderr)
		case "mcp":
			return cmdMCP(args[1:], stdout, stderr)
		case "skills":
			return cmdSkills(args[1:], stdin, stdout, stderr)
		case "add":
			return cmdAdd(args[1:], stdin, stdout, stderr)
		case "packages":
			return cmdPackages(args[1:], stdin, stdout, stderr)
		case "secrets":
			return cmdSecrets(args[1:], stdin, stdout, stderr)
		case "components":
			return cmdComponents(args[1:], stdin, stdout, stderr)
		case "websearch":
			return cmdWebSearch(args[1:], stdout, stderr)
		case "setup":
			return cmdSetup(args[1:], stdin, stdout, stderr)
		case "config":
			return cmdConfig(args[1:], stdout, stderr)
		case "service":
			return cmdService(args[1:], stdout, stderr)
		case "services":
			return cmdServices(args[1:], stdout, stderr)
		case "schedule":
			return cmdSchedule(args[1:], stdout, stderr)
		case "agents":
			return cmdAgents(args[1:], stdin, stdout, stderr)
		case "update":
			return cmdUpdate(args[1:], stdout, stderr)
		case "version":
			fmt.Fprintf(stdout, "dae %s\n", version)
			return 0
		case "help":
			usage(stdout)
			return 0
		}
	}
	return cmdMain(args, stdin, stdout, stderr)
}

func usage(w io.Writer) {
	fmt.Fprintf(w, `%[1]s: an agent that works in this folder, with the models you bring.

  %[1]s [prompt]                  open a conversation here (the prompt is its first message)
  %[1]s -p "prompt"               run one turn, print the answer and exit
  %[1]s -c                        go on with the latest conversation of this folder
  %[1]s -r [session]              go on with a conversation, by id or title; without one, choose
  %[1]s --bg "prompt"             start an agent in the background; it waits for you when it needs you
  %[1]s agents                    all conversations of this machine: look into one, answer it, stop it
  %[1]s login [provider]          add a provider of models: its key is checked and stored
  %[1]s logout <provider>         forget its key
  %[1]s sessions                  list the conversations of this folder (--all: of every folder)
  %[1]s import                    go on with a conversation of Claude Code, Codex, Grok or pi
  %[1]s mcp add|add-json|list|get|remove
  %[1]s skills [list|add|update|remove|on|off]
  %[1]s add <source>              install a package of skills, agents, commands, hooks, MCP servers
  %[1]s packages [list|update|remove|on|off]
  %[1]s secrets list|add|remove    passwords the agent can use and does not see
  %[1]s components [list|status|install|cancel|remove|set]
  %[1]s config [list|get|set|unset|path]
  %[1]s services                  the programs the agent keeps running; stop, restart, logs
  %[1]s schedule                  prompts that run at a set time: add, show, change, cancel
  %[1]s service                   the background service these need: status, start, stop, enable, disable
  %[1]s websearch <query>         search as the agent would, and say who answered
  %[1]s setup                     the questions of the first start again
  %[1]s status                    what this is set up with
  %[1]s doctor                    check the setup and say what is wrong
  %[1]s update                    install the newest release (--check: only say whether there is one)
  %[1]s version

Flags of a conversation:
  -p, --print                     run one turn of the prompt and exit
  --output-format FORMAT          with -p: text (default), json or stream-json
  --input-format FORMAT           with -p: text (default) or stream-json, one message a line
  --verbose                       with -p: tool calls on stderr (text), thinking and output (stream-json)
  --timeout DURATION              with -p: stop the turn after this long (exit 124)
  --model PROVIDER/MODEL, --effort LEVEL
  --permission-mode MODE          auto (default), ask, accept-edits or plan; Shift+Tab cycles them
  --dangerously-skip-permissions  ask nothing and check nothing but deny rules
  --allowedTools RULES            permission rules for this run, as "Bash(git *) WebSearch"
  --disallowedTools RULES
  --add-dir FOLDER                work in this folder too (may be repeated)
  --max-turns N                   model requests one turn may take
  --max-cost-usd AMOUNT           stop the conversation at this cost
  --append-system-prompt TEXT, --append-system-prompt-file FILE
  --settings FILE|JSON            settings for this run, over all files
  --mcp-config FILE|JSON          more MCP servers for this run, as in .mcp.json (may be repeated)
  -w, --worktree [NAME]           work in a git worktree of its own, removed afterwards when nothing changed
  --goal TEXT                     with -p or --bg: work until this is reached, for as many turns as it takes
  --json-schema FILE|JSON         with -p: the answer is JSON that fits this schema
  --fork-session                  with -c or -r: go on in a copy
  --no-session-persistence        keep nothing of the conversation
  -n, --name TITLE                name the conversation
  --remote-control [NAME]         show the conversation in the Daedalus app and answer it there (--rc)
  --plain                         line mode instead of the full screen

A Daedalus server instead of this machine: the agent runs there, its tools here.
  %[1]s login <server>            pair this machine with it
  %[1]s --server URL [prompt]     a conversation there; --profile NAME and --token TOKEN as well,
                                  and "start": "server" in the configuration makes it the default

Exit codes of -p: 0 done, 1 the turn failed or reached a limit, 2 usage, 3 no key or a refused one,
4 provider or server unreachable, 5 (server) waiting for an approval or an answer, 124 timeout,
130 interrupted.
`, name())
}

// env is everything a command that talks to the server needs.
type env struct {
	cfg      *config.File
	sel      config.Selected
	store    auth.Store
	token    string
	source   string
	client   *client.Client
	log      *slog.Logger
	cwd      string
	guard    guard.Level
	executor *exec.Executor

	// guardChosen is whether the guard came from --guard or the profile rather than the default:
	// a chosen one wins over the level the interface remembers from its last Shift+Tab.
	guardChosen bool
}

func setup(g globals, needToken bool) (*env, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	sel, err := cfg.Select(g.profile, g.server)
	if err != nil {
		return nil, err
	}
	if sel.Profile.Server == "" {
		return nil, fmt.Errorf("no server is configured: run %s login <server>", name())
	}
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	store, err := auth.OpenStore(dir)
	if err != nil {
		return nil, err
	}
	e := &env{cfg: cfg, sel: sel, store: store, log: logger()}
	switch {
	case g.token != "":
		e.token, e.source = g.token, "the --token flag"
	default:
		e.token, e.source, err = auth.Token(store, sel.Name)
		if err != nil && !errors.Is(err, auth.ErrNotFound) {
			return nil, err
		}
	}
	if needToken && e.token == "" {
		return nil, app.ErrNotPaired
	}
	e.client = client.New(sel.Profile.Server, e.token)
	e.client.UserAgent = "daedalus-cli/" + version
	if e.cwd, err = os.Getwd(); err != nil {
		return nil, err
	}
	levelName := g.guard
	if levelName == "" {
		levelName = sel.Profile.Guard
	}
	if e.guard, err = guard.ParseLevel(levelName); err != nil {
		return nil, err
	}
	e.guardChosen = levelName != ""
	return e, nil
}

// logger writes to DAEDALUS_CLI_LOG when it names a file; otherwise nowhere, since stderr belongs to
// the screen.
func logger() *slog.Logger {
	if path := os.Getenv("DAEDALUS_CLI_LOG"); path != "" {
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			return slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug}))
		}
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// backend builds the backend and, for a device token, starts the device connection.
func (e *env) backend(ctx context.Context, interactive bool) (*app.Backend, *guard.Guard, error) {
	executor, err := exec.New(e.log)
	if err != nil {
		return nil, nil, err
	}
	// Before any command can run: a client killed outright takes its commands with it. Without the
	// watchdog (it could not start) Linux still kills each command's leader; say so in the log only,
	// since the client works either way.
	if t, err := tether.Start(); err != nil {
		e.log.Warn("commands will not end with this client", "err", err)
	} else if t != nil {
		executor.Tie(t)
	}
	e.executor = executor
	g := guard.New(e.guard, nil)
	b := app.New(app.Options{Client: e.client, Executor: executor, Guard: g, Cwd: e.cwd, Version: version,
		Profile: e.sel.Name, Config: e.cfg, Store: e.store, StoreBackend: e.source, Interactive: interactive})
	if client.IsDeviceToken(e.token) {
		link := device.New(device.Options{Server: e.client.Base(), Token: e.token, Client: b.ClientID(), ClientVersion: version,
			Executor: executor, Guard: g, Sessions: b.ShownSessions, OnStatus: b.DeviceStatus, Log: e.log})
		b.AttachLink(link)
		ended := make(chan error, 1)
		go func() { ended <- link.Run(ctx) }()
		if err := waitWelcome(ctx, link, ended, 10*time.Second); err != nil {
			b.Close()
			return nil, nil, err
		}
	}
	return b, g, nil
}

// waitWelcome waits for the device connection's first welcome, so a session's first tool call does
// not race the connection. A server that does not answer in time is not fatal: the turn pauses until
// the link is up, which is the contract.
func waitWelcome(ctx context.Context, link *device.Link, ended <-chan error, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if link.Welcome() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-ended:
			// The link gave up for good (a refused token, another client of this device).
			if err == nil {
				return ctx.Err()
			}
			if errors.Is(err, device.ErrUnauthorized) || errors.Is(err, device.ErrForbidden) {
				return fmt.Errorf("%w: %v", client.ErrUnauthorized, err)
			}
			return err
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

// permute moves flags before positionals so `daedalus-cli "fix it" -p` parses as Claude Code's does.
func permute(fs *flag.FlagSet, args []string) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			rest = append(rest, a)
			continue
		}
		flags = append(flags, a)
		nameOnly := strings.TrimLeft(a, "-")
		if strings.Contains(nameOnly, "=") {
			continue
		}
		f := fs.Lookup(nameOnly)
		if f == nil {
			continue
		}
		if o, ok := f.Value.(*optional); ok {
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && !(o.word && strings.ContainsAny(args[i+1], " \t\n")) {
				flags[len(flags)-1] = a + "=" + args[i+1]
				i++
			}
			continue
		}
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			flags = append(flags, args[i+1])
			i++
		}
	}
	// What followed a `--` may look like a flag and is none.
	return append(append(flags, "--"), rest...)
}

// optional is a flag that may stand alone or take a value after it. Package flag has only one of the two,
// so permute joins the value to the flag. With word the value has no spaces: a text that has some is the
// prompt, as in `dae -w "move the settings to TOML"`.
type optional struct {
	value *string
	word  bool
}

func (o *optional) String() string { return "" }

func (o *optional) Set(s string) error {
	if s == "true" {
		s = "" // how package flag says that the flag stood alone
	}
	o.value = &s
	return nil
}

func (o *optional) IsBoolFlag() bool { return true }

// signalContext ends with the signals that end a program, the closing of its terminal among them: there is
// something to say goodbye to. Under nohup that one is ignored, and stays so.
func signalContext() (context.Context, context.CancelFunc) {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signal.NotifyContext(context.Background(), signals...)
}

// loginArgs carries the conversation's server and profile flags over to login.
func loginArgs(g globals) []string {
	var args []string
	if g.profile != "" {
		args = append(args, "--profile", g.profile)
	}
	if g.server != "" {
		args = append(args, g.server)
	}
	return args
}

func isTerminalWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && isTerminalFile(f)
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && isTerminalFile(f)
}

// isTerminalFile reports a character device: a terminal, as far as a static binary without a
// terminal library can tell.
func isTerminalFile(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// openServer makes a conversation on a server ready. A first start on a machine that knows its server
// but has no token pairs right here, with the QR code in the terminal.
func openServer(ctx context.Context, c *chat, stdin io.Reader, stdout, stderr io.Writer) (*session, error) {
	e, err := setup(c.globals, true)
	if errors.Is(err, app.ErrNotPaired) && !c.print && isTerminal(stdin) && isTerminalWriter(stdout) {
		if code := cmdPair(loginArgs(c.globals), stdout, stderr); code != 0 {
			return nil, errLeft
		}
		e, err = setup(c.globals, true)
	}
	if err != nil {
		if errors.Is(err, app.ErrNotPaired) {
			return nil, err
		}
		return nil, usageError{err}
	}
	return e.open(ctx, !c.print)
}

// open starts the backend of a server's conversation.
func (e *env) open(ctx context.Context, interactive bool) (*session, error) {
	b, _, err := e.backend(ctx, interactive)
	if err != nil {
		return nil, err
	}
	s := &session{Backend: b, cwd: e.cwd, end: b.Close}
	if e.guardChosen {
		s.guard = e.guard.String()
	}
	return s, nil
}
