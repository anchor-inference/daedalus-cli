package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/programs"
	"github.com/anchor-inference/daedalus-cli/internal/schedules"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

const serviceUsage = `The background service: one small process of yours that stays when the last terminal is closed.
It keeps programs running, runs what is scheduled and has the agents in the background. Any dae that needs it starts it.

  %[1]s service [status]     whether it runs, what it has, and how it starts
  %[1]s service start        start it now
  %[1]s service stop         end it and what runs in it; the next dae starts it again
  %[1]s service restart      put the installed program in its place; what runs in it goes on
  %[1]s service enable       use it, and start it when you log in (the default)
  %[1]s service disable      end it, and start it no more
  %[1]s service logs [-n N]  the end of its log
`

const servicesUsage = `Programs the agent keeps running after its conversation, such as a development server.

  %[1]s services [list]
  %[1]s services logs [-n N] <name>
  %[1]s services stop|restart|remove <name>

Starting one is the agent's: ask for it in a conversation.
`

const scheduleUsage = `Prompts that run at a set time, also while no terminal is open.

  %[1]s schedule [list]
  %[1]s schedule add [flags] <when> <prompt>
  %[1]s schedule show <name>              all about it, with its latest runs
  %[1]s schedule change [flags] <name>    --when WHEN, --prompt TEXT, --late=BOOL
  %[1]s schedule run|off|on|cancel <name>

When: %[2]s.

  --name NAME               what it is called (default: made from the prompt)
  --model PROVIDER/MODEL, --effort LEVEL
  --permission-mode MODE    auto, ask, accept-edits or plan (default: that of your settings). Nobody
                            is there to approve anything: what needs you is refused, and named
  --zone ZONE               another time zone than this machine's, such as Europe/Berlin
  --late=false              leave out a moment that was missed, instead of running it once, late

Every run works in this folder and is a conversation of its own. One made with /schedule in a
conversation goes on with that one.
`

// backgroundClient is the service of this person.
func backgroundClient() (*service.Client, error) {
	configDir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	dataDir, err := config.DataDir()
	if err != nil {
		return nil, err
	}
	return service.NewClient(configDir, dataDir, version), nil
}

// wantsHelp is true for a command asked how it is used.
func wantsHelp(args []string) bool {
	return len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help")
}

func cmdService(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintf(stdout, serviceUsage, name())
		return 0
	}
	c, err := backgroundClient()
	if err != nil {
		return fail(stderr, err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	action := "status"
	if len(args) > 0 {
		action = args[0]
	}
	if len(args) > 1 && action != "logs" {
		return fail(stderr, usageError{fmt.Errorf("service %s takes nothing after it", action)})
	}
	switch action {
	case "run":
		// What start starts, and the entry at the login.
		if err := runService(c); err != nil && !errors.Is(err, service.ErrRunning) {
			return fail(stderr, err)
		}
		return 0
	case "status":
		text, err := serviceState(ctx, c)
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, text)
		return 0
	case "start":
		r, err := c.Start(ctx)
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintf(stdout, "The background service runs (process %d).\n", r.Pid)
	case "stop":
		switch err := c.Stop(ctx); {
		case errors.Is(err, service.ErrNotRunning):
			fmt.Fprintln(stdout, "The background service is not running.")
		case err != nil:
			return fail(stderr, err)
		default:
			fmt.Fprintf(stdout, "The background service has ended. The next dae starts it again; `%s service disable` switches it off.\n", name())
		}
	case "restart":
		if err := c.Restart(ctx); err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, "The background service was started anew.")
	case "enable", "disable":
		if err := c.Switch(ctx, action == "enable"); err != nil {
			return fail(stderr, err)
		}
		if action == "disable" {
			fmt.Fprintln(stdout, "The background service is switched off. No schedule runs, no program is kept running, and no agent works in the background.")
			return 0
		}
		text, err := serviceState(ctx, c)
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, text)
	case "logs", "log":
		n, rest, err := logLines("service logs", args[1:])
		if err != nil || len(rest) > 0 {
			return fail(stderr, usageError{errors.Join(err, leftOver("service logs", rest))})
		}
		for _, line := range c.LastLog(n) {
			fmt.Fprintln(stdout, line)
		}
	default:
		return fail(stderr, usageError{fmt.Errorf("service has no %q; `%s service --help` lists what it has", action, name())})
	}
	return 0
}

func leftOver(command string, rest []string) error {
	if len(rest) == 0 {
		return nil
	}
	return fmt.Errorf("%s: %q is too much", command, strings.Join(rest, " "))
}

func logLines(command string, args []string) (int, []string, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	n := fs.Int("n", 50, "")
	if err := fs.Parse(permute(fs, args)); err != nil {
		return 0, nil, fmt.Errorf("%s: %w", command, err)
	}
	return max(*n, 1), fs.Args(), nil
}

// runService is the service itself.
func runService(c *service.Client) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	o, err := localOptions()
	if err != nil {
		return err
	}
	return service.Run(ctx, service.Options{Place: c.Place, Version: version, Exe: c.Exe, Autostart: c.KeepAutostart,
		Parts: []service.Part{programs.NewKeeper(o.Secrets), schedules.NewKeeper(o.DataDir), agents.NewKeeper(o.ConfigDir, discardTree)}})
}

// serviceState is what `dae service` says.
func serviceState(ctx context.Context, c *service.Client) (string, error) {
	state, login := "switched off", "switched off"
	if c.On() {
		var s service.Status
		switch err := c.Ask(ctx, "status", nil, &s); {
		case errors.Is(err, service.ErrNotRunning):
			state = "not running; it starts when something needs it"
		case err != nil:
			return "", err
		default:
			state = s.String()
		}
		on, text := c.Autostart()
		if login = "no: " + text; on {
			login = "yes, by " + text
		}
	}
	var out strings.Builder
	w := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "Background service\t%s\nStarts at login\t%s\nLog\t%s\n", state, login, c.Place.LogFile())
	_ = w.Flush()
	return strings.TrimRight(out.String(), "\n"), nil
}

func cmdServices(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintf(stdout, servicesUsage, name())
		return 0
	}
	c, err := backgroundClient()
	if err != nil {
		return fail(stderr, err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	action := "list"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	switch action {
	case "list":
		all, err := programs.List(ctx, c)
		if err != nil {
			return fail(stderr, err)
		}
		if len(all) == 0 {
			fmt.Fprintln(stdout, "No program is kept running.")
			return 0
		}
		w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		for _, p := range all {
			fmt.Fprintf(w, "%s\t%s\t%s\n", p.Name, programs.Standing(p), p.Command)
		}
		_ = w.Flush()
		return 0
	case "logs", "log":
		n, rest, err := logLines("services logs", args)
		if err == nil && len(rest) != 1 {
			err = errors.New("services logs: name one program")
		}
		if err != nil {
			return fail(stderr, usageError{err})
		}
		text, err := programs.Log(ctx, c, rest[0], n)
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, text)
		return 0
	case "stop", "restart", "remove":
		if len(args) != 1 {
			return fail(stderr, usageError{fmt.Errorf("services %s: name one program", action)})
		}
		p, err := programs.Change(ctx, c, action, args[0])
		if err != nil {
			return fail(stderr, err)
		}
		if action == "remove" {
			fmt.Fprintf(stdout, "%s is stopped and forgotten.\n", p.Name)
		} else {
			fmt.Fprintln(stdout, programs.Line(p))
		}
		return 0
	}
	return fail(stderr, usageError{fmt.Errorf("services has no %q; `%s services --help` lists what it has", action, name())})
}

func cmdSchedule(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintf(stdout, scheduleUsage, name(), schedules.Forms)
		return 0
	}
	c, err := backgroundClient()
	if err != nil {
		return fail(stderr, err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	action := "list"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("schedule "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var s schedules.Schedule
	var mode, when, prompt string
	switch action {
	case "add":
		fs.StringVar(&s.Name, "name", "", "")
		fs.StringVar(&s.Model, "model", "", "")
		fs.StringVar(&s.Effort, "effort", "", "")
		fs.StringVar(&s.Zone, "zone", "", "")
		fs.StringVar(&mode, "permission-mode", "", "")
		fs.BoolVar(&s.Late, "late", true, "")
	case "change":
		fs.StringVar(&when, "when", "", "")
		fs.StringVar(&prompt, "prompt", "", "")
		fs.BoolVar(&s.Late, "late", true, "")
	}
	if err := fs.Parse(permute(fs, args)); err != nil {
		return fail(stderr, usageError{fmt.Errorf("schedule %s: %w", action, err)})
	}
	one := func() (string, error) {
		if fs.NArg() != 1 {
			return "", usageError{fmt.Errorf("schedule %s: name one schedule", action)}
		}
		return fs.Arg(0), nil
	}
	say := func(s schedules.Schedule, err error) int {
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, s.Line())
		return 0
	}
	switch action {
	case "list":
		all, err := schedules.List(ctx, c)
		if err != nil {
			return fail(stderr, err)
		}
		if len(all) == 0 {
			fmt.Fprintln(stdout, "Nothing is scheduled.")
			return 0
		}
		if !c.On() {
			fmt.Fprintf(stderr, "%s: the background service is switched off, so none of these runs; `%s service enable` switches it on\n", name(), name())
		}
		w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		for _, s := range all {
			fmt.Fprintf(w, "%s\t%s\t%s\n", s.Name, s.Words(), s.Standing())
		}
		_ = w.Flush()
		return 0
	case "add":
		// The time may stand as one argument or as several words.
		s.When, s.Prompt = splitWhen(strings.Join(fs.Args(), " "))
		if s.When == "" || s.Prompt == "" {
			return fail(stderr, usageError{fmt.Errorf("schedule add: a time and a prompt are needed, as in `%s schedule add \"weekdays 09:00\" \"run the tests\"`. A time is %s", name(), schedules.Forms)})
		}
		if s.Folder, err = os.Getwd(); err != nil {
			return fail(stderr, err)
		}
		s.Folder = permission.Real(s.Folder)
		if s.Mode, err = askedMode(mode, s.Folder); err != nil {
			return fail(stderr, usageError{err})
		}
		return say(schedules.Add(ctx, c, s))
	case "show":
		who, err := one()
		if err != nil {
			return fail(stderr, err)
		}
		all, err := schedules.List(ctx, c)
		if err != nil {
			return fail(stderr, err)
		}
		for _, s := range all {
			if s.Name == who {
				fmt.Fprintln(stdout, describe(s))
				return 0
			}
		}
		return fail(stderr, fmt.Errorf("there is no schedule %q", who))
	case "change", "on", "off", "cancel", "run":
		who, err := one()
		if err != nil {
			return fail(stderr, err)
		}
		change, do := schedules.Change{Name: who}, "change"
		switch action {
		case "on", "off":
			on := action == "on"
			change.On = &on
		case "cancel", "run":
			do = action
		default:
			fs.Visit(func(f *flag.Flag) {
				switch f.Name {
				case "when":
					change.When = &when
				case "prompt":
					change.Prompt = &prompt
				case "late":
					change.Late = &s.Late
				}
			})
			if change.When == nil && change.Prompt == nil && change.Late == nil {
				return fail(stderr, usageError{errors.New("schedule change: say what changes: --when, --prompt or --late")})
			}
		}
		s, err := schedules.Alter(ctx, c, do, change)
		if err == nil && action == "cancel" {
			fmt.Fprintf(stdout, "%s is cancelled.\n", s.Name)
			return 0
		}
		if err == nil && action == "run" {
			fmt.Fprintf(stdout, "%s runs now. `%s schedule show %s` says how it went.\n", s.Name, name(), s.Name)
			return 0
		}
		return say(s, err)
	}
	return fail(stderr, usageError{fmt.Errorf("schedule has no %q; `%s schedule --help` lists what it has", action, name())})
}

// refreshService lets a running service take over the program that was just installed.
func refreshService() {
	c, err := backgroundClient()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.Ask(ctx, "restart", nil, nil)
}
