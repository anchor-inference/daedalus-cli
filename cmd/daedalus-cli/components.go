package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
	"github.com/anchor-inference/daedalus-cli/internal/features"
	"github.com/anchor-inference/daedalus-cli/internal/local"
)

const componentsUsage = `Components are what dae can do beyond the plain agent. /components in a conversation is the same on a
screen.

  %[1]s components [list]                        what there is and how it stands
  %[1]s components status <id>                   one of them with its settings
  %[1]s components install [--background] <id>   download it and set it up
  %[1]s components cancel <id>                   stop an installation; the next one goes on from there
  %[1]s components remove [--yes] <id>           delete it again; its settings stay
  %[1]s components set [--yes] <id> <key> [value]

  --json         with list and status: for a script
  --background   come back at once; the installation goes on when the terminal is closed
  --yes          do not ask

A secret is never an argument, which other programs of this machine can read: without a value, set
asks for it or reads it from the standard input.

Exit codes: 0 done; status: it is ready. 1 it failed; status: it is not ready. 2 usage. 130 interrupted.
`

// makeFeatures is another list in the tests.
var makeFeatures = features.All

// installsOf are the installations of this machine: this program again, in a process of its own.
func installsOf(configDir, dataDir string) (*installs.Installs, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// It runs in another folder, where a relative path would lead elsewhere.
	if configDir, err = filepath.Abs(configDir); err != nil {
		return nil, err
	}
	if dataDir, err = filepath.Abs(dataDir); err != nil {
		return nil, err
	}
	return installs.New(filepath.Join(dataDir, "installs"), []string{self, "components", "install", "--detached"},
		[]string{config.EnvConfigDir + "=" + configDir, config.EnvDataDir + "=" + dataDir}), nil
}

func keeperOf(o local.Options) *components.Keeper {
	return components.New(o.Features, feature.Config{Dir: o.ConfigDir}, o.Installs)
}

// componentsCommand is one call of dae components.
type componentsCommand struct {
	keeper                *components.Keeper
	t                     *terminal
	json, background, yes bool
	// detached is the process an installation in the background has to itself.
	detached bool
}

func cmdComponents(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("components", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var c componentsCommand
	help := false
	fs.BoolVar(&c.json, "json", false, "")
	fs.BoolVar(&c.background, "background", false, "")
	fs.BoolVar(&c.yes, "yes", false, "")
	fs.BoolVar(&c.yes, "y", false, "")
	fs.BoolVar(&c.detached, "detached", false, "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	// A negative number is the value of a setting and no flag.
	if last := len(args) - 1; last > 2 && args[0] == "set" {
		if _, err := strconv.ParseFloat(args[last], 64); err == nil {
			args = slices.Insert(slices.Clone(args), last, "--")
		}
	}
	if err := fs.Parse(permute(fs, args)); err != nil {
		return fail(stderr, usageError{fmt.Errorf("components: %w", err)})
	}
	verb := fs.Arg(0)
	if help || verb == "help" {
		fmt.Fprintf(stdout, componentsUsage, name())
		return 0
	}
	o, err := localOptions()
	if err != nil {
		return fail(stderr, err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	c.keeper = keeperOf(o)
	c.t = &terminal{in: stdin, out: stdout, err: stderr, ctx: ctx}
	code, rest := 0, fs.Args()
	if len(rest) > 0 {
		rest = rest[1:]
	}
	one := func(do func(ctx context.Context, f feature.Feature) error) error {
		if len(rest) != 1 {
			return usageError{fmt.Errorf("components %s: the id of one component is needed; `%s components` lists them", verb, name())}
		}
		f, err := c.feature(rest[0])
		if err != nil {
			return err
		}
		return do(ctx, f)
	}
	switch verb {
	case "", "list", "ls":
		if len(rest) > 0 {
			err = usageError{errors.New("components list: no argument is needed; `status <id>` shows one")}
			break
		}
		err = c.list(ctx)
	case "status":
		if len(rest) == 0 {
			err = c.list(ctx)
			break
		}
		err = one(func(ctx context.Context, f feature.Feature) error {
			ready, err := c.status(ctx, f.Info().ID)
			if err == nil && !ready {
				code = app.ExitFailed
			}
			return err
		})
	case "install":
		err = one(c.install)
	case "cancel":
		err = one(func(_ context.Context, f feature.Feature) error { return c.keeper.Cancel(f.Info().ID) })
	case "remove", "rm", "uninstall":
		err = one(c.remove)
	case "set":
		err = c.set(ctx, rest)
	default:
		err = usageError{fmt.Errorf("components: there is no %q; list, status, install, cancel, remove and set there are", verb)}
	}
	switch {
	case ctx.Err() != nil:
		return app.ExitInterrupted
	case errors.Is(err, errLeft):
		return app.ExitFailed
	case err != nil:
		return fail(stderr, err)
	}
	return code
}

func (c *componentsCommand) feature(id string) (feature.Feature, error) {
	f, err := c.keeper.Feature(id)
	if err != nil {
		return nil, usageError{err}
	}
	return f, nil
}

// componentRow is a component for a script.
type componentRow struct {
	ID          string           `json:"id"`
	Title       string           `json:"title"`
	State       string           `json:"state"`
	Text        string           `json:"text"`
	Installable bool             `json:"installable"`
	Size        int64            `json:"size,omitempty"`
	Install     *installs.Record `json:"install,omitempty"`
	Settings    []settingRow     `json:"settings,omitempty"`
}

type settingRow struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	// Value of a secret is whether there is one.
	Value   any      `json:"value"`
	Options []string `json:"options,omitempty"`
}

// word is how a component stands, as one word.
func word(c components.Component) string {
	if c.Installing() {
		return "installing"
	}
	return string(c.State.Condition)
}

func rowOf(c components.Component) componentRow {
	r := componentRow{ID: c.ID, Title: c.Title, State: word(c), Text: c.State.Text, Installable: c.Installable, Size: c.Size}
	if c.Install.State != "" {
		r.Install = &c.Install
	}
	for _, s := range c.Settings {
		row := settingRow{Key: s.Key, Label: s.Label, Kind: string(s.Kind), Value: s.Value}
		for _, o := range s.Options {
			row.Options = append(row.Options, o.Value)
		}
		r.Settings = append(r.Settings, row)
	}
	return r
}

func (c *componentsCommand) encode(v any) error {
	e := json.NewEncoder(c.t.out)
	e.SetIndent("", "  ")
	e.SetEscapeHTML(false)
	return e.Encode(v)
}

func (c *componentsCommand) list(ctx context.Context) error {
	all := c.keeper.All(ctx)
	if c.json {
		rows := []componentRow{}
		for _, one := range all {
			rows = append(rows, rowOf(one))
		}
		return c.encode(rows)
	}
	if len(all) == 0 {
		fmt.Fprintln(c.t.out, "This build has no components.")
		return nil
	}
	w := tabwriter.NewWriter(c.t.out, 0, 0, 2, ' ', 0)
	for _, one := range all {
		state := word(one)
		if p := one.Install.Progress; one.Installing() && p.Total > 0 {
			state += fmt.Sprintf(" %d%%", 100*p.Done/p.Total)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", one.ID, state, one.Title+": "+one.Summary)
	}
	return w.Flush()
}

func (c *componentsCommand) status(ctx context.Context, id string) (ready bool, err error) {
	one, err := c.keeper.One(ctx, id)
	if err != nil {
		return false, err
	}
	ready = one.State.Condition == feature.Ready
	if c.json {
		return ready, c.encode(rowOf(one))
	}
	fmt.Fprintf(c.t.out, "%s: %s", one.Title, word(one))
	if one.State.Text != "" && !one.Installing() && one.State.Text != "not installed" {
		fmt.Fprintf(c.t.out, " (%s)", one.State.Text)
	}
	fmt.Fprintln(c.t.out)
	if one.Installing() {
		fmt.Fprintln(c.t.out, "  "+progressLine(one.Install))
	}
	if one.Install.State == installs.Failed {
		fmt.Fprintf(c.t.out, "  the last installation failed: %s\n  what it said is in %s\n", one.Install.Error, one.Install.Log)
	}
	w := tabwriter.NewWriter(c.t.out, 0, 0, 2, ' ', 0)
	for _, s := range one.Settings {
		switch s.Kind {
		case feature.Open:
		case feature.Action:
			fmt.Fprintf(w, "  %s\t\t%s (set it without a value to do it)\n", s.Key, s.Label)
		case feature.Secret:
			fmt.Fprintf(w, "  %s\t%s\t%s\n", s.Key, components.Label(s), s.Label)
		default:
			fmt.Fprintf(w, "  %s\t%s\t%s\n", s.Key, components.Show(s.Value), s.Label)
		}
	}
	return ready, w.Flush()
}

// install runs an installation here, starts one that goes on by itself, or is the one that goes on.
func (c *componentsCommand) install(ctx context.Context, f feature.Feature) error {
	id, title, all := f.Info().ID, f.Info().Title, c.keeper.Installs()
	engine.UseRoots()
	if c.detached {
		return all.Run(ctx, f)
	}
	if f.State(ctx).Condition == feature.Unavailable {
		return fmt.Errorf("%s cannot be used here: %s", title, f.State(ctx).Text)
	}
	if c.background {
		if err := c.keeper.Install(ctx, id); err != nil && !errors.Is(err, installs.ErrRunning) {
			return err
		}
		fmt.Fprintf(c.t.out, "%s is being installed; `%s components status %s` says how far it is.\n", title, name(), id)
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- all.Run(ctx, f) }()
	show := c.shower()
	mine, stop := true, ctx.Done()
	for {
		select {
		case err := <-done:
			if errors.Is(err, installs.ErrRunning) && mine {
				// Somebody else is at it. This one looks on, and its end stops nothing.
				mine, done = false, nil
				fmt.Fprintln(c.t.out, "It is being installed already.")
				continue
			}
			show(all.Look(id), true)
			if err != nil {
				return fmt.Errorf("%s was not installed: %w", title, err)
			}
		case <-stop:
			if mine {
				stop = nil // Run ends as well, and says so
				continue
			}
			show(installs.Record{}, true)
			fmt.Fprintln(c.t.out, "The installation goes on.")
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
			r := all.Look(id)
			if mine || r.State == installs.Running {
				show(r, false)
				continue
			}
			show(r, true)
			if r.State != installs.Done {
				return fmt.Errorf("%s was not installed: %s", title, firstText(r.Error, "it was cancelled"))
			}
		}
		fmt.Fprintf(c.t.out, "%s is installed.\n", title)
		return nil
	}
}

func firstText(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}

// shower draws the progress over one line of a terminal, and elsewhere writes a line for each step.
func (c *componentsCommand) shower() func(r installs.Record, last bool) {
	step, drawn := "", false
	return func(r installs.Record, last bool) {
		if !c.t.draws() {
			if r.Progress.Step != "" && r.Progress.Step != step {
				step = r.Progress.Step
				fmt.Fprintln(c.t.out, step+"…")
			}
			return
		}
		if last {
			if drawn {
				fmt.Fprint(c.t.out, "\r"+ansi.EraseLineRight)
			}
			return
		}
		if r.State != installs.Running || r.Progress.Step == "" {
			return
		}
		drawn = true
		// Cut to the usual width: a line that wraps is not drawn over.
		fmt.Fprint(c.t.out, "\r"+ansi.Truncate(progressLine(r), 79, "…")+ansi.EraseLineRight)
	}
}

// progressLine is how far an installation is, on one line.
func progressLine(r installs.Record) string {
	p := r.Progress
	line := firstText(p.Step, "Starting")
	switch {
	case p.Unit != "" && p.Total > 0:
		line += fmt.Sprintf("  %d of %d %s", p.Done, p.Total, p.Unit)
	case p.Total > 0:
		line += fmt.Sprintf("  %3d%%  %s of %s", 100*p.Done/p.Total, megabytes(p.Done), megabytes(p.Total))
	case p.Done > 0 && p.Unit == "":
		line += "  " + megabytes(p.Done)
	}
	if r.Rate > 0 {
		line += "  " + megabytes(r.Rate) + "/s"
	}
	return line
}

func megabytes(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/(1<<20)) }

// sure asks before something is lost. Where nobody can be asked, --yes has to say it.
func (c *componentsCommand) sure(question string) error {
	if c.yes {
		return nil
	}
	if !c.t.interactive() {
		return usageError{errors.New("there is nobody to ask whether that is meant; --yes says so")}
	}
	answer, err := c.t.line(question + " [y/N] ")
	if err != nil {
		return err
	}
	if a := strings.ToLower(answer); a != "y" && a != "yes" {
		fmt.Fprintln(c.t.out, "Nothing was changed.")
		return errLeft
	}
	return nil
}

func (c *componentsCommand) remove(ctx context.Context, f feature.Feature) error {
	one, err := c.keeper.One(ctx, f.Info().ID)
	if err != nil {
		return err
	}
	switch {
	case !one.Installable:
		return usageError{fmt.Errorf("%s is a part of dae and cannot be removed; `set %s %s off` switches it off", one.Title, one.ID, feature.Enabled)}
	case one.State.Condition == feature.Missing && !one.Installing():
		fmt.Fprintf(c.t.out, "%s is not installed.\n", one.Title)
		return nil
	}
	if err := c.sure("Remove " + one.Title + " from this machine?"); err != nil {
		return err
	}
	if err := c.keeper.Remove(ctx, one.ID); err != nil {
		return err
	}
	fmt.Fprintf(c.t.out, "%s is removed.\n", one.Title)
	return nil
}

func (c *componentsCommand) set(ctx context.Context, args []string) error {
	if len(args) < 2 || len(args) > 3 {
		return usageError{errors.New("components set: a component, a key and a value are needed, as in `set browser enabled off`")}
	}
	if _, err := c.feature(args[0]); err != nil {
		return err
	}
	one, err := c.keeper.One(ctx, args[0])
	if err != nil {
		return err
	}
	var s *feature.Setting
	var keys []string
	for i := range one.Settings {
		if keys = append(keys, one.Settings[i].Key); one.Settings[i].Key == args[1] {
			s = &one.Settings[i]
		}
	}
	switch {
	case !one.Here():
		return fmt.Errorf("%s has no settings now: %s", one.Title, firstText(one.State.Text, word(one)))
	case one.Installing():
		return fmt.Errorf("%s is being installed", one.Title)
	case s == nil:
		return usageError{fmt.Errorf("%s has no setting %q; it has %s", one.Title, args[1], orNone(strings.Join(keys, ", ")))}
	}
	var text string
	switch {
	case s.Kind == feature.Secret && len(args) == 3 && args[2] != "":
		return usageError{fmt.Errorf("%s is a secret, and other programs of this machine can read the arguments of a command: leave it out to be asked for it, or give it on the standard input", s.Key)}
	case s.Kind == feature.Action:
	case len(args) == 3:
		text = args[2]
	case s.Kind == feature.Secret:
		prompt := ""
		if c.t.interactive() {
			prompt = s.Label + " (not shown while you type): "
		}
		if text, err = c.t.secret(prompt); err != nil {
			return err
		}
		if text == "" {
			return errors.New(`nothing was given; set it to "" to forget what is stored`)
		}
	default:
		return usageError{fmt.Errorf("components set: a value for %s is needed", s.Key)}
	}
	value, err := components.Read(*s, text)
	if err != nil {
		return usageError{fmt.Errorf("%s: %w", s.Key, err)}
	}
	if loss := c.keeper.Loss(one.ID, s.Key, value); len(loss) > 0 {
		fmt.Fprintln(c.t.err, "Without "+strings.ToLower(one.Title[:1])+one.Title[1:]+" you lose:")
		for _, l := range loss {
			fmt.Fprintln(c.t.err, "  - "+l)
		}
		if err := c.sure("Switch it off?"); err != nil {
			return err
		}
	}
	if err := c.keeper.Set(ctx, one.ID, s.Key, value); err != nil {
		return err
	}
	if i := c.keeper.Installs(); i != nil && i.Look(one.ID).State == installs.Running {
		fmt.Fprintf(c.t.out, "What it needs is being downloaded. `%s components status %s` shows how far it is.\n", name(), one.ID)
	}
	return nil
}
