package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
)

const secretsUsage = `Secrets are passwords and tokens the agent can use in a command and does not see.

  %[1]s secrets list                                     names and descriptions, never values
  %[1]s secrets add [--here] [--description TEXT] <name>   asks for the value, or reads it from stdin
  %[1]s secrets remove [--here] <name>

  --here                for this project only; without it, for every folder
  -d, --description     what it is for: the agent reads this

A value is never an argument, where other programs and the shell's history would see it:

  pass show router | %[1]s secrets add -d "the router at 192.0.2.1" router_admin
`

func cmdSecrets(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintf(stdout, secretsUsage, name())
		return 0
	}
	o, err := localOptions()
	if err != nil {
		return fail(stderr, err)
	}
	fs := flag.NewFlagSet("secrets", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	here, description := false, ""
	fs.BoolVar(&here, "here", false, "")
	fs.StringVar(&description, "description", "", "")
	fs.StringVar(&description, "d", "", "")
	if err := fs.Parse(permute(fs, args[1:])); err != nil {
		return fail(stderr, usageError{fmt.Errorf("secrets %s: %w", args[0], err)})
	}
	rest := fs.Args()
	project := settings.Repository(o.Cwd)
	if args[0] == "list" {
		return listSecrets(o.Secrets, project, stdout, stderr)
	}
	if args[0] != "add" && args[0] != "remove" && args[0] != "rm" {
		fmt.Fprintf(stderr, "%s secrets: there is no %q; add, list and remove there are\n", name(), args[0])
		return app.ExitUsage
	}
	if len(rest) != 1 {
		text := "secrets " + args[0] + ": one name is needed"
		if args[0] == "add" && len(rest) > 1 {
			text += ". The value is no argument: it is asked for, or read from stdin"
		}
		return fail(stderr, usageError{errors.New(text)})
	}
	s := secrets.Secret{Name: rest[0], Description: description}
	if s.Name, err = secrets.CleanName(s.Name); err != nil {
		return fail(stderr, usageError{err})
	}
	if here {
		s.Folder = project
	}
	if args[0] != "add" {
		if err := o.Secrets.Remove(s); err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintf(stdout, "%s is deleted\n", s.Name)
		return 0
	}
	value, err := secretValue(s.Name, stdin, stdout)
	if err != nil {
		if errors.Is(err, errLeft) {
			fmt.Fprintln(stderr, "nothing was stored")
			return app.ExitFailed
		}
		return fail(stderr, err)
	}
	if s.Description == "" {
		// A new value for one that is there keeps what was said of it.
		list, _ := o.Secrets.List()
		if i := slices.IndexFunc(list, func(o secrets.Secret) bool { return o.Name == s.Name && o.Folder == s.Folder }); i >= 0 {
			s.Description = list[i].Description
		}
	}
	if strings.TrimSpace(value) == "" {
		return fail(stderr, usageError{errors.New("the value is empty; nothing was stored")})
	}
	if s, err = o.Secrets.Set(s, value); err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintf(stdout, "%s is kept in the %s. The agent uses it as $%s\n", s.Name, o.Store.Backend(), s.Variable())
	return 0
}

// secretValue asks for the value without showing it, or takes all of stdin.
func secretValue(name string, stdin io.Reader, stdout io.Writer) (string, error) {
	if !isTerminal(stdin) {
		raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		return string(raw), err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	t := &terminal{in: stdin, out: stdout, ctx: ctx}
	return t.secret("Value of " + name + " (it is not shown): ")
}

func listSecrets(k *secrets.Keeper, project string, stdout, stderr io.Writer) int {
	list, err := k.List()
	if err != nil {
		return fail(stderr, err)
	}
	if len(list) == 0 {
		fmt.Fprintf(stdout, "No secrets are kept. Add one with: %s secrets add <name>\n", name())
		return 0
	}
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	for _, s := range list {
		where := "everywhere"
		switch s.Folder {
		case "":
		case project:
			where = "this project"
		default:
			where = s.Folder
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Name, where, s.Updated.Local().Format("2006-01-02"), s.Description)
	}
	_ = w.Flush()
	return 0
}
