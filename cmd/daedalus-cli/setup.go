package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

const setupUsage = `  %[1]s setup     the questions of the first start again: the models, and what dae does beyond the
                 plain agent

Every answer can be changed later, in a conversation with /login, /model and /components.
`

// cmdSetup asks the questions of the first start again.
func cmdSetup(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	switch err := fs.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprintf(stdout, setupUsage, name())
		return 0
	case err != nil:
		return fail(stderr, usageError{fmt.Errorf("setup: %w", err)})
	case fs.NArg() > 0:
		return fail(stderr, usageError{errors.New("setup: it takes no arguments")})
	}
	ctx, cancel := signalContext()
	defer cancel()
	o, err := localOptions()
	if err != nil {
		return fail(stderr, err)
	}
	o.Headless = true // there is no conversation here to tell anything
	b, err := local.New(o)
	if err != nil {
		return fail(stderr, err)
	}
	defer b.Close()
	t := &terminal{in: stdin, out: stdout, err: stderr, ctx: ctx}
	if err = setupModels(ctx, t, b); err == nil {
		err = setupComponents(ctx, t, o)
	}
	switch {
	case ctx.Err() != nil:
		return app.ExitInterrupted
	case errors.Is(err, errLeft):
		fmt.Fprintln(stderr, "The setup was left. What was answered before is kept.")
		return app.ExitFailed
	case err != nil:
		return fail(stderr, err)
	}
	fmt.Fprintf(stdout, "\n  That is all. `%s` begins a conversation.\n", name())
	return 0
}

// setupModels offers to keep the model there is.
func setupModels(ctx context.Context, t *terminal, b *local.Backend) error {
	providers, err := b.Providers(ctx)
	if err != nil {
		return err
	}
	models, err := b.Models(ctx)
	if err != nil {
		return err
	}
	for _, m := range models {
		if !m.Default {
			continue
		}
		n, err := t.pick(tui.StartQuestion{Title: "Which models do you want to use?", Choices: []tui.Choice{
			{Label: "Keep " + orID(m), Note: m.Provider}, {Label: "Add another provider, or change the key of one"}}})
		if err != nil || n == 1 {
			return err
		}
	}
	return addProvider(ctx, t, b, providers, "")
}

// asks reports whether a person is there to answer the questions of a first start. A build server may
// give its jobs a terminal, and nobody sits at it.
func (t *terminal) asks() bool {
	if ci := strings.ToLower(os.Getenv("CI")); ci != "" && ci != "false" && ci != "0" {
		return false
	}
	in, isFile := t.in.(*os.File)
	// Not /dev/null, which is a device as a terminal is.
	return t.interactive() && isFile && term.IsTerminal(in.Fd())
}

// setupComponents asks whether the standard settings will do, and goes through the components when not.
func setupComponents(ctx context.Context, t *terminal, o local.Options) error {
	k := keeperOf(o)
	all := k.All(ctx)
	if len(all) == 0 {
		return nil
	}
	for {
		n, err := t.pick(standardQuestion(all))
		if err != nil {
			return err
		}
		if n == 1 {
			return k.Standard(ctx)
		}
		if err = chooseComponents(ctx, t, k, all); !errors.Is(err, tui.ErrBack) {
			return err
		}
	}
}

// standardQuestion says what the standard settings are.
func standardQuestion(all []components.Component) tui.StartQuestion {
	q := tui.StartQuestion{Title: "How do you want it set up?", Choices: []tui.Choice{
		{Label: "Standard settings", Note: "recommended"}, {Label: "Choose yourself", Note: "what is on, and what to install"}}}
	var on, more []string
	for _, c := range all {
		_, switched := c.Switch()
		switch {
		case c.State.Condition == feature.Unavailable:
		case c.State.Condition == feature.Missing:
			more = append(more, c.Title)
		case switched && c.OffAtFirst:
			more = append(more, c.Title)
		default:
			on = append(on, c.Title+": "+lower(c.Summary))
		}
	}
	if len(on) > 0 {
		q.Body = append(append(q.Body, "The standard settings switch on"), bullets(on)...)
	}
	if len(more) > 0 {
		if len(q.Body) > 0 {
			q.Body = append(q.Body, "")
		}
		q.Body = append(q.Body, "Left out until you want it: "+strings.Join(more, ", ")+".")
	}
	q.Body = append(q.Body, "", "/components changes all of it at any time.")
	return q
}

func lower(s string) string {
	if len(s) < 2 || s[1] >= 'A' && s[1] <= 'Z' {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func bullets(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = "· " + l
	}
	return out
}

// chooseComponents asks about the background service, which others need, and then about all others at
// once. Nothing is changed before the last answer.
func chooseComponents(ctx context.Context, t *terminal, k *components.Keeper, all []components.Component) error {
	service, hasService := -1, false
	var q tui.StartQuestion
	var rows []components.Component
	var on []bool
	for i, c := range all {
		is, switched := c.Switch()
		switch {
		case c.ID == feature.Service && switched:
			service = i
		case c.State.Condition == feature.Missing && c.Installable:
			note := lower(c.Summary)
			if c.Size > 0 {
				note = strings.TrimSuffix(megabytes(c.Size), " MB") + " MB to download; " + note
			}
			if c.Installing() {
				continue
			}
			rows, on, q.Choices = append(rows, c), append(on, false), append(q.Choices, tui.Choice{Label: c.Title, Note: note})
		case switched && !c.Installing():
			rows, on, q.Choices = append(rows, c), append(on, is), append(q.Choices, tui.Choice{Label: c.Title, Note: lower(c.Summary)})
		}
	}
	for {
		if service >= 0 {
			var err error
			if hasService, err = askService(t, k, all[service]); err != nil {
				return err
			}
		}
		if len(rows) == 0 {
			break
		}
		q.Title, q.Back = "What do you want?", true
		q.Body = []string{"What has to be downloaded is installed in the background, while you work."}
		got, err := t.check(q, on)
		if errors.Is(err, tui.ErrBack) && service >= 0 {
			continue
		}
		if err != nil {
			return err
		}
		on = got
		break
	}
	if service >= 0 {
		if is, _ := all[service].Switch(); is != hasService {
			if err := k.Set(ctx, feature.Service, feature.Enabled, hasService); err != nil {
				return err
			}
		}
	}
	for i, c := range rows {
		is, _ := c.Switch()
		var err error
		switch {
		case c.State.Condition == feature.Missing && on[i]:
			if err = k.Install(ctx, c.ID); err == nil {
				fmt.Fprintf(t.out, "  %s is being installed in the background; /components shows how far it is.\n", c.Title)
			}
		case c.State.Condition != feature.Missing && is != on[i]:
			err = k.Set(ctx, c.ID, feature.Enabled, on[i])
		}
		// One that refuses must not keep the person from the conversation.
		if err != nil {
			fmt.Fprintf(t.out, "  %s: %v\n", c.Title, err)
		}
	}
	return nil
}

// askService is whether the background service may run, with what is lost without it.
func askService(t *terminal, k *components.Keeper, c components.Component) (bool, error) {
	q := tui.StartQuestion{Title: "May dae work in the background?", Back: true, Body: []string{firstText(c.Description, c.Summary)},
		Choices: []tui.Choice{{Label: "Yes", Note: "recommended"}, {Label: "No, only while it is open"}}}
	if loss := k.Loss(c.ID, feature.Enabled, false); len(loss) > 0 {
		q.Body = append(append(q.Body, "", "Without it you lose"), bullets(loss)...)
	}
	n, err := t.pick(q)
	return n == 1, err
}

// check asks which of several rows are wanted: with a list on a terminal, else in lines.
func (t *terminal) check(q tui.StartQuestion, on []bool) ([]bool, error) {
	if t.draws() {
		q = dressed(q)
		got, err := tui.Checklist(t.ctx, t.in, t.out, q, on)
		if errors.Is(err, tui.ErrNotChosen) {
			err = errLeft
		}
		return got, err
	}
	got := append([]bool(nil), on...)
	fmt.Fprintf(t.out, "\n  %s\n\n", q.Title)
	for _, line := range q.Body {
		fmt.Fprintf(t.out, "  %s\n", line)
	}
	for {
		fmt.Fprintln(t.out)
		for i, c := range q.Choices {
			fmt.Fprintln(t.out, strings.TrimRight(fmt.Sprintf("  %2d. %-3s %-22s %s", i+1, components.Show(got[i]), c.Label, c.Note), " "))
		}
		s, err := t.line("\n  a number switches one, enter when it is as you like it > ")
		if err != nil {
			return nil, err
		}
		if s == "" {
			return got, nil
		}
		for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' }) {
			n := 0
			if _, err := fmt.Sscanf(part, "%d", &n); err != nil || n < 1 || n > len(got) {
				fmt.Fprintf(t.out, "  a number from 1 to %d, please\n", len(got))
				break
			}
			got[n-1] = !got[n-1]
		}
	}
}
