package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// chat is the command line of a conversation.
type chat struct {
	globals
	print, verbose, plain, cont, fork, version, help bool
	output, input, resume, title                     string
	timeout                                          time.Duration

	// What follows is for the agent on this machine.
	model, effort, mode, system, systemFile, settings, schema, goal string
	bypass, ephemeral                                               bool
	folders, allow, deny, mcpConfig                                 list
	maxTurns                                                        int
	maxCost                                                         float64
	remote, worktree                                                optional
	scripted                                                        bool
	// called names the run of a schedule, and display is what its prompt is shown as.
	called, display string
	// behind is --bg, host the agent in the background this process is to be.
	behind bool
	host   string
}

// list is a flag that may be given more than once.
type list []string

func (l *list) String() string { return strings.Join(*l, " ") }

func (l *list) Set(s string) error {
	*l = append(*l, s)
	return nil
}

// pick is the value of --resume when none was given: choose from a list.
const pick = "?"

// localOnly are the flags a conversation on a server has no use for.
var localOnly = []string{"effort", "dangerously-skip-permissions", "no-session-persistence", "add-dir", "allowedTools", "allowed-tools", "disallowedTools", "disallowed-tools",
	"append-system-prompt", "append-system-prompt-file", "settings", "mcp-config", "max-turns", "max-cost-usd", "max-budget-usd", "model", "fork-session", "input-format", "json-schema", "goal", "worktree", "w"}

func (c *chat) register(fs *flag.FlagSet) {
	c.globals.register(fs)
	fs.BoolVar(&c.print, "p", false, "")
	fs.BoolVar(&c.print, "print", false, "")
	fs.BoolVar(&c.verbose, "verbose", false, "")
	fs.BoolVar(&c.plain, "plain", false, "")
	fs.BoolVar(&c.cont, "c", false, "")
	fs.BoolVar(&c.cont, "continue", false, "")
	fs.BoolVar(&c.fork, "fork-session", false, "")
	fs.BoolVar(&c.version, "v", false, "")
	fs.BoolVar(&c.version, "version", false, "")
	fs.BoolVar(&c.help, "h", false, "")
	fs.BoolVar(&c.help, "help", false, "")
	fs.StringVar(&c.output, "output-format", "text", "")
	fs.StringVar(&c.input, "input-format", "text", "")
	fs.StringVar(&c.resume, "r", "", "")
	fs.StringVar(&c.resume, "resume", "", "")
	fs.StringVar(&c.title, "n", "", "")
	fs.StringVar(&c.title, "name", "", "")
	fs.Var(&c.remote, "remote-control", "")
	fs.Var(&c.remote, "rc", "")
	c.worktree.word = true
	fs.Var(&c.worktree, "worktree", "")
	fs.Var(&c.worktree, "w", "")
	// Not in the help: the scripted agent of the tests, for trying the interface without a model.
	fs.BoolVar(&c.scripted, "fake-backend", false, "")
	// Nor this one: it is how the background service starts an agent.
	fs.StringVar(&c.host, "agent-host", "", "")
	fs.BoolVar(&c.behind, "bg", false, "")
	fs.BoolVar(&c.behind, "background", false, "")
	fs.DurationVar(&c.timeout, "timeout", 0, "")
	fs.StringVar(&c.model, "model", "", "")
	fs.StringVar(&c.effort, "effort", "", "")
	fs.StringVar(&c.mode, "permission-mode", "", "")
	fs.StringVar(&c.system, "append-system-prompt", "", "")
	fs.StringVar(&c.systemFile, "append-system-prompt-file", "", "")
	fs.StringVar(&c.settings, "settings", "", "")
	fs.StringVar(&c.schema, "json-schema", "", "")
	fs.StringVar(&c.goal, "goal", "", "")
	fs.Var(&c.mcpConfig, "mcp-config", "")
	fs.BoolVar(&c.bypass, "dangerously-skip-permissions", false, "")
	fs.BoolVar(&c.ephemeral, "no-session-persistence", false, "")
	fs.Var(&c.folders, "add-dir", "")
	fs.Var(&c.allow, "allowedTools", "")
	fs.Var(&c.allow, "allowed-tools", "")
	fs.Var(&c.deny, "disallowedTools", "")
	fs.Var(&c.deny, "disallowed-tools", "")
	fs.IntVar(&c.maxTurns, "max-turns", 0, "")
	fs.Float64Var(&c.maxCost, "max-cost-usd", 0, "")
	fs.Float64Var(&c.maxCost, "max-budget-usd", 0, "")
}

// resumeValue lets --resume stand without a value, which the flag package does not know.
func resumeValue(args []string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		if (a == "-r" || a == "--resume" || a == "-resume") && (i+1 == len(args) || strings.HasPrefix(args[i+1], "-")) {
			a += "=" + pick
		}
		out = append(out, a)
	}
	return out
}

// ruleList splits what --allowedTools takes, `Bash(git *) Edit,Read`, at the commas and spaces
// outside the parentheses.
func ruleList(values []string) []string {
	var out []string
	for _, v := range values {
		depth, from := 0, 0
		add := func(to int) {
			if s := strings.TrimSpace(v[from:to]); s != "" {
				out = append(out, s)
			}
		}
		for i, r := range v {
			switch {
			case r == '(':
				depth++
			case r == ')' && depth > 0:
				depth--
			case depth == 0 && (r == ',' || r == ' '):
				add(i)
				from = i + 1
			}
		}
		add(len(v))
	}
	return out
}

func cmdMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(name(), flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var c chat
	c.register(fs)
	wrong := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", name(), err)
		return app.ExitUsage
	}
	if err := fs.Parse(permute(fs, resumeValue(args))); err != nil {
		_ = wrong(err)
		fmt.Fprintf(stderr, "`%s --help` lists the flags\n", name())
		return app.ExitUsage
	}
	if c.help {
		usage(stdout)
		return 0
	}
	if c.version {
		fmt.Fprintf(stdout, "dae %s\n", version)
		return 0
	}
	format, err := app.ParseFormat(c.output)
	if err != nil {
		return wrong(err)
	}
	prompt := strings.Join(fs.Args(), " ")
	if fs.NArg() == 1 && !strings.ContainsAny(prompt, " \n") && len(args) == 1 && looksLikeCommand(prompt) {
		return wrong(fmt.Errorf("there is no command %q. To send it as a prompt: %s -- %s", prompt, name(), prompt))
	}
	messages := false
	switch c.input {
	case "text":
	case "stream-json":
		if messages = true; !c.print || format != app.FormatStreamJSON {
			return wrong(errors.New("--input-format stream-json goes with -p and --output-format stream-json"))
		}
		if prompt != "" {
			return wrong(errors.New("with --input-format stream-json the prompts come on stdin, not as an argument"))
		}
	default:
		return wrong(fmt.Errorf("--input-format %q: want text or stream-json", c.input))
	}
	var notes []tui.ContextNote
	if c.goal = strings.TrimSpace(c.goal); c.goal != "" {
		if !c.print && !c.behind || messages {
			return wrong(errors.New("--goal goes with -p or --bg; on the screen it is /goal"))
		}
		if prompt != "" {
			return wrong(errors.New("with --goal the goal is the prompt: write it all there"))
		}
	}
	if (c.print || c.behind) && !messages && !isTerminal(stdin) {
		// Piped input is the prompt, or context for it, as `cat log | dae -p "why?"`.
		wait := time.Duration(0)
		if strings.TrimSpace(prompt+c.goal) != "" {
			wait = stdinWait
		}
		piped, heard := readPiped(stdin, wait)
		if !heard {
			fmt.Fprintf(stderr, "%s: nothing came on stdin in %s, going on without it (close it with < /dev/null)\n", name(), wait)
		}
		if text := strings.TrimSpace(piped); text != "" {
			switch {
			case c.goal != "":
				// The judge reads the goal after every turn, and a log has no place in it.
				notes = append(notes, tui.ContextNote{Title: "what was piped in", Text: text})
			case prompt == "":
				prompt = text
			default:
				prompt = prompt + "\n\n" + text
			}
		}
	}
	if c.goal != "" {
		prompt = c.goal
	}
	if c.print && !messages && strings.TrimSpace(prompt) == "" {
		return wrong(errors.New("-p needs a prompt, as an argument or on stdin"))
	}
	if c.schema != "" && !c.print {
		return wrong(errors.New("--json-schema goes with -p: it is for an answer a program reads"))
	}
	if c.resume == pick && c.print {
		return wrong(errors.New("-p with --resume needs the session's id or title"))
	}

	ctx, cancel := signalContext()
	defer cancel()
	if c.print && c.timeout > 0 {
		var cancelTimeout context.CancelFunc
		ctx, cancelTimeout = context.WithTimeout(ctx, c.timeout)
		defer cancelTimeout()
	}

	if c.scripted {
		request := startRequest(c.resume, c.cont, prompt)
		if err := runFake(ctx, c.globals, request, c.remote.value); err != nil {
			return fail(stderr, err)
		}
		return 0
	}

	server, err := usesServer(c.globals)
	if err != nil {
		return wrong(err)
	}
	if c.behind {
		if server {
			return wrong(errors.New("--bg is for the agent on this machine, and this conversation is on a server"))
		}
		for _, note := range notes {
			prompt += "\n\n" + note.Title + ":\n" + note.Text
		}
		if err := c.sendOff(ctx, fs, prompt, stdout); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	var s *session
	if server {
		var local []string
		fs.Visit(func(f *flag.Flag) {
			for _, n := range localOnly {
				if n == f.Name {
					local = append(local, "--"+n)
				}
			}
		})
		if len(local) > 0 {
			return wrong(fmt.Errorf("%s is for the agent on this machine, and this conversation is on a server", strings.Join(local, ", ")))
		}
		if c.mode != "" && c.guard == "" {
			c.guard = c.mode
		}
		s, err = openServer(ctx, &c, stdin, stdout, stderr)
	} else {
		s, err = openLocal(ctx, &c, terminal{in: stdin, out: stdout, err: stderr, ctx: ctx})
	}
	if err != nil {
		if errors.Is(err, errLeft) {
			return 0
		}
		return fail(stderr, err)
	}
	defer func() {
		// After the engine and the commands: until then something may still be written there.
		s.Close()
		if c.host != "" {
			return // the worktree stays as long as the agent is in the list
		}
		if s.behind != nil {
			args, _, _ := c.passedOn(fs)
			if err := s.handOver(args, stdout); err == nil {
				return
			} else {
				fmt.Fprintf(stderr, "%s: it does not go on in the background: %v\n", name(), err)
			}
		}
		s.farewell(c.print, stdout, stderr)
	}()

	request := startRequest(c.resume, c.cont, "")
	request.Fork = c.fork
	if c.resume != "" && !server {
		if request.Resume, err = s.find(ctx, c.resume, stdin, stdout); err != nil {
			return fail(stderr, err)
		}
	}
	if c.host != "" {
		if err := s.live(ctx, c.host, request, stdin); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	if c.print && c.called != "" && !server {
		s.follow(ctx, agents.Scheduled, c.called)
	}
	if c.print {
		stdout := stdout
		if isTerminalWriter(stdout) {
			stdout = app.Safe(stdout)
		}
		h := &app.Headless{Backend: s.Backend, Format: format, Stdout: stdout, Stderr: stderr, Verbose: c.verbose, Request: request, Goal: c.goal != "", Context: notes, Display: c.display}
		if messages {
			return h.RunStream(ctx, stdin)
		}
		return h.Run(ctx, prompt)
	}
	r, held := s.held(ctx, request)
	if held && r.Address != "" {
		if !isTerminal(stdin) || !isTerminalWriter(stdout) || c.plain {
			return fail(stderr, fmt.Errorf("an agent in the background has this conversation; `%s agents` in a terminal opens it", name()))
		}
		if prompt != "" {
			if err := with(ctx, r, func(f *agents.Far, _ tui.Session) error { return f.Send(ctx, tui.Prompt{Text: prompt}) }); err != nil {
				return fail(stderr, err)
			}
		}
		if err := showAgents(ctx, s.background.client, r.ID); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	if held && !c.grants(fs) {
		// It comes back from the background, and may do here what it might there.
		if err := s.local.Regrant(r.AgentGrants); err != nil {
			return fail(stderr, err)
		}
		s.guard = s.local.GuardName()
	}
	request.Prompt = prompt
	s.remote, s.globals = c.remote.value, c.globals
	if err := s.show(ctx, request, c.plain || !isTerminal(stdin) || !isTerminalWriter(stdout), stdin, stdout); err != nil {
		return fail(stderr, err)
	}
	return 0
}

// grants reports whether the command line says what the agent may do.
func (c *chat) grants(fs *flag.FlagSet) (said bool) {
	fs.Visit(func(f *flag.Flag) {
		said = said || slices.Contains([]string{"guard", "permission-mode", "dangerously-skip-permissions", "add-dir", "allowedTools", "allowed-tools", "disallowedTools", "disallowed-tools"}, f.Name)
	})
	return said
}

// looksLikeCommand catches a command mistyped, which would otherwise be sent to a model as a prompt.
func looksLikeCommand(word string) bool {
	for _, c := range commandNames {
		if word != c && len(word) > 3 && (strings.HasPrefix(c, word) || word == c+"s" || word+"s" == c) {
			return true
		}
	}
	return false
}

// usesServer says where a conversation runs. It is this machine unless something names a server:
// a flag, the environment, or `start: "server"` in the configuration.
func usesServer(g globals) (bool, error) {
	if g.server != "" || g.token != "" || os.Getenv(config.EnvServer) != "" {
		return true, nil
	}
	cfg, err := config.Load()
	if err != nil {
		return false, err
	}
	if g.profile != "" || os.Getenv(config.EnvProfile) != "" {
		return true, nil
	}
	return cfg.Start == "server", nil
}

// stdinWait is how long -p waits for the first byte of piped input when it already has a prompt.
const stdinWait = 3 * time.Second

// readPiped reads what is piped in, to its end. With a wait, input that has not begun by then is given
// up and heard is false: a program that starts this one often leaves it a pipe or a socket nobody will
// write to or close, and waiting for its end would hang the run for good. Input that has begun is
// always read whole. The abandoned read ends with the process.
func readPiped(stdin io.Reader, wait time.Duration) (text string, heard bool) {
	in := bufio.NewReader(io.LimitReader(stdin, 4<<20))
	if wait > 0 {
		begun := make(chan struct{})
		go func() {
			_, _ = in.Peek(1)
			close(begun)
		}()
		select {
		case <-begun:
		case <-time.After(wait):
			return "", false
		}
	}
	all, _ := io.ReadAll(in)
	return string(all), true
}
