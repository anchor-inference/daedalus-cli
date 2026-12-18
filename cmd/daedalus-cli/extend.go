package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/packages"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

const skillsUsage = `Skills are instructions the agent reads when a task needs them.

  %[1]s skills [list]                  the skills of this folder and yours, with where they come from
  %[1]s skills add [--yes] <source>    install one: a folder, owner/repo[/path][@version], the address of a
                                       repository, a .zip or a .tar.gz, or the name of one that comes with dae
  %[1]s skills update [--yes] [name]   fetch it again; without a name, all that came from somewhere
  %[1]s skills remove <name>
  %[1]s skills on|off <name>           for every folder, or for this one when it belongs to the project

Before it installs one it says what the skill brings, and asks; --yes answers.
`

const packagesUsage = `A package brings skills, agents, commands, hooks and MCP servers: a git repository or a folder, such as
a plugin for Claude Code.

  %[1]s add [--yes] <source> [name...]   install: a folder, owner/repo[/path][@version] at GitHub, or an address;
                                         the names choose from a repository that lists several
  %[1]s packages [list]
  %[1]s packages update [--yes] [name]   fetch it again; without a name, all
  %[1]s packages remove <name>           with whatever it has kept
  %[1]s packages on|off <name>

Before it installs one it says what the package brings and what of it runs on this machine, and asks;
--yes answers. An update asks again when something new would run.
`

// extender is what the commands for skills and packages share.
type extender struct {
	local.Options
	skills   skills.Store
	packages packages.Store
	ctx      context.Context
	out      io.Writer
	terminal terminal
	yes      bool
}

func newExtender(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) (*extender, error) {
	o, err := localOptions()
	if err != nil {
		return nil, err
	}
	x := &extender{Options: o, skills: skills.Store{ConfigDir: o.ConfigDir, DataDir: o.DataDir}, packages: packages.Store{DataDir: o.DataDir}, ctx: ctx, out: stdout}
	x.terminal = terminal{in: stdin, out: stdout, err: stderr, ctx: ctx}
	return x, x.skills.Sync(ctx)
}

// extend runs one of the commands: verb is its name, args what follows it.
func extend(usage string, stdin io.Reader, stdout, stderr io.Writer, args []string, do func(x *extender, args []string) error) int {
	fs := flag.NewFlagSet("extend", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	yes := fs.Bool("yes", false, "")
	fs.BoolVar(yes, "y", false, "")
	err := fs.Parse(permute(fs, args))
	if errors.Is(err, flag.ErrHelp) || fs.NArg() > 0 && fs.Arg(0) == "help" {
		fmt.Fprintf(stdout, usage, name())
		return 0
	}
	if err != nil {
		return fail(stderr, usageError{err})
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	x, err := newExtender(ctx, stdin, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	x.yes = *yes
	if err := do(x, fs.Args()); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func cmdAdd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return extend(packagesUsage, stdin, stdout, stderr, args, (*extender).addPackages)
}

func cmdPackages(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return extend(packagesUsage, stdin, stdout, stderr, args, func(x *extender, args []string) error {
		verb, rest := verbOf(args)
		switch verb {
		case "list":
			return x.listPackages()
		case "add":
			return x.addPackages(rest)
		case "update":
			return x.updatePackages(rest)
		case "remove", "rm":
			return one("packages "+verb, rest, func(name string) error {
				if err := x.packages.Remove(x.ctx, name); err != nil {
					return err
				}
				return x.say("Removed the package %s.", name)
			})
		case "on", "off":
			return one("packages "+verb, rest, func(name string) error {
				if err := x.packages.Enable(x.ctx, name, verb == "on"); err != nil {
					return err
				}
				return x.say("The package %s is %s, from the next conversation on.", name, verb)
			})
		}
		return usageError{fmt.Errorf("packages: there is no %q; list, add, update, remove, on and off there are", verb)}
	})
}

func cmdSkills(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return extend(skillsUsage, stdin, stdout, stderr, args, func(x *extender, args []string) error {
		verb, rest := verbOf(args)
		switch verb {
		case "list":
			return x.listSkills()
		case "add":
			return one("skills add", rest, x.addSkill)
		case "update":
			return x.updateSkills(rest)
		case "remove", "rm":
			return one("skills "+verb, rest, x.removeSkill)
		case "on", "off":
			return one("skills "+verb, rest, func(name string) error {
				if err := x.ask("skills.set_enabled", map[string]any{"name": name, "enabled": verb == "on"}, nil); err != nil {
					return err
				}
				return x.say("The skill %s is %s, from the next conversation on.", name, verb)
			})
		}
		return usageError{fmt.Errorf("skills: there is no %q; list, add, update, remove, on and off there are", verb)}
	})
}

// called is the program's name, where a parameter takes the word.
func called() string { return name() }

func verbOf(args []string) (string, []string) {
	if len(args) == 0 {
		return "list", nil
	}
	return args[0], args[1:]
}

func one(what string, args []string, do func(string) error) error {
	if len(args) != 1 {
		return usageError{fmt.Errorf("%s takes one name", what)}
	}
	return do(args[0])
}

func (x *extender) say(format string, a ...any) error {
	_, err := fmt.Fprintf(x.out, format+"\n", a...)
	return err
}

// ask puts a question about this folder to the engine, which reads the skills.
func (x *extender) ask(method string, params map[string]any, result any) error {
	p, err := engine.Start(x.ctx, engine.Options{Path: x.EnginePath, Args: x.EngineArgs, Initialize: engine.Initialize{
		Client: engine.ClientInfo{Name: "dae", Version: version}, ConfigDir: x.ConfigDir, DataDir: x.DataDir, LogFile: filepath.Join(x.DataDir, "engine.log"),
		Credentials: map[string]string{},
	}})
	if err != nil {
		return err
	}
	defer p.Close()
	params["cwd"], params["trusted"] = x.Cwd, x.Trusted
	return p.Call(x.ctx, method, params, result)
}

func (x *extender) found() ([]tui.SkillInfo, error) {
	var found struct {
		Skills []engine.SkillInfo `json:"skills"`
	}
	if err := x.ask("skills.list", map[string]any{}, &found); err != nil {
		return nil, err
	}
	return local.SkillInfos(x.skills, found.Skills), nil
}

func (x *extender) listSkills() error {
	found, err := x.found()
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(x.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tSCOPE\tFROM")
	for _, s := range found {
		state, scope, from := "on", "yours", s.From
		if !s.Enabled {
			state = "off"
		}
		switch {
		case s.Package != "":
			scope = "package"
		case s.Scope == "project" || s.Scope == "local":
			scope = "project"
		}
		if from == "" {
			from = s.Source
		}
		if s.Edited {
			from += ", changed by you"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", tui.Visible(s.Name), state, scope, tui.Visible(from))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if !x.Trusted {
		return x.say("\nThis folder is not trusted yet, so its own skills are not listed. `%s` asks about it.", name())
	}
	return nil
}

func (x *extender) source(text string) (sources.Source, error) {
	home, _ := os.UserHomeDir()
	source, err := sources.Parse(text, x.Cwd, home)
	if err != nil {
		return source, usageError{err}
	}
	return source, nil
}

// confirm shows what an offer brings and asks. Without a person to ask it says no.
func (x *extender) confirm(summary, question string) (bool, error) {
	fmt.Fprintln(x.out, tui.Visible(summary))
	fmt.Fprintln(x.out)
	if x.yes {
		return true, nil
	}
	if !x.terminal.interactive() {
		return false, errors.New("nothing was installed: there is nobody to ask here. Say --yes when that is what you want")
	}
	answer, err := x.terminal.line(question + " [y/N] ")
	if err != nil {
		return false, err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

func (x *extender) addSkill(text string) error {
	if skills.Bundled(text) {
		if err := x.skills.Restore(x.ctx, text); err != nil {
			return err
		}
		return x.say("The skill %s, which comes with dae, is there.", text)
	}
	source, err := x.source(text)
	if err != nil {
		return err
	}
	o, err := x.skills.Fetch(x.ctx, source)
	if err != nil {
		return err
	}
	defer o.Close()
	if o.Same() {
		return x.say("The skill %s is there already, in this version.", o.Name)
	}
	return x.putSkill(o, true)
}

func (x *extender) putSkill(o *skills.Offer, ask bool) error {
	if ask {
		text := strings.TrimRight(o.Text, "\n")
		if ok, err := x.confirm(o.Summary()+"\n\nSKILL.md:\n\n"+text, "Install it, for all your projects?"); !ok {
			return err
		}
	}
	if err := x.skills.Put(x.ctx, o); err != nil {
		return err
	}
	return x.say("The skill %s is installed in %s.", o.Name, x.skills.Place(o))
}

func (x *extender) updateSkills(names []string) error {
	all := len(names) == 0
	if all {
		var err error
		if names, err = x.skills.Updatable(); err != nil {
			return err
		}
		if len(names) == 0 {
			return x.say("There is nothing to update: no skill came from somewhere else. Those of dae come with dae.")
		}
	}
	var wrong []error
	for _, name := range names {
		o, err := x.skills.Update(x.ctx, name)
		switch {
		case err != nil:
			wrong = append(wrong, fmt.Errorf("%s: %w", name, err))
		case o == nil:
			_ = x.say("%s is up to date.", name)
		case o.Changed && x.yes:
			// What a person wrote is lost only when they have read that it would be.
			_ = x.say("%s was changed by you and is left as it is. `%s skills update %s` without --yes asks about it.", name, called(), name)
		default:
			if err := x.putSkill(o, o.Changed || o.Asks()); err != nil {
				wrong = append(wrong, fmt.Errorf("%s: %w", name, err))
			}
		}
		o.Close()
	}
	return errors.Join(wrong...)
}

func (x *extender) removeSkill(name string) error {
	found, err := x.found()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(found, func(s tui.SkillInfo) bool { return s.Name == name && s.Removes })
	if i < 0 {
		return fmt.Errorf("there is no skill %s among yours", name)
	}
	if err := x.skills.Remove(x.ctx, filepath.Base(filepath.Dir(found[i].Source))); err != nil {
		return err
	}
	return x.say("Removed the skill %s.", name)
}

func (x *extender) listPackages() error {
	found, err := x.packages.List()
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return x.say("No packages are installed. `%s add owner/repo` installs one.", called())
	}
	for i, p := range found {
		if i > 0 {
			fmt.Fprintln(x.out)
		}
		it := local.PackageInfo(p)
		state := ""
		if !it.Enabled {
			state = "  (off)"
		}
		lines := []string{strings.TrimSpace(it.Name+" "+it.Version) + state, "  " + it.Contents, "  from " + it.From}
		for _, part := range []struct {
			label string
			lines []string
		}{{"runs, or has rights:", it.Runs}, {"reads from `env` of config.json:", it.Settings}} {
			if len(part.lines) > 0 {
				lines = append(lines, "  "+part.label)
			}
			for _, line := range part.lines {
				lines = append(lines, "    "+strings.ReplaceAll(line, "\n", " "))
			}
		}
		fmt.Fprintln(x.out, tui.Visible(strings.Join(lines, "\n")))
	}
	return nil
}

func (x *extender) addPackages(args []string) error {
	if len(args) == 0 {
		return usageError{errors.New("add: name what to install, as in `dae add owner/repo`")}
	}
	source, err := x.source(args[0])
	if err != nil {
		return fmt.Errorf("%w. To tell the agent to add something, put the prompt in quotes", err)
	}
	offers, err := x.packages.Fetch(x.ctx, source, args[1:])
	if err != nil {
		return err
	}
	defer packages.CloseAll(offers)
	for _, o := range offers {
		if o.Same() {
			_ = x.say("The package %s is there already, in this version.", o.Name)
			continue
		}
		if err := x.putPackage(o, true); err != nil {
			return err
		}
	}
	return nil
}

func (x *extender) putPackage(o *packages.Offer, ask bool) error {
	if ask {
		if ok, err := x.confirm(o.Summary(), "Install it?"); !ok {
			return err
		}
	}
	if err := x.packages.Install(x.ctx, o); err != nil {
		return err
	}
	return x.say("The package %s is installed: %s. It is used from the next conversation on.", strings.TrimSpace(o.Name+" "+o.Ref()), o.Contents())
}

func (x *extender) updatePackages(names []string) error {
	if len(names) == 0 {
		found, err := x.packages.List()
		if err != nil {
			return err
		}
		for _, p := range found {
			names = append(names, p.Name)
		}
		if len(names) == 0 {
			return x.say("No packages are installed.")
		}
	}
	var wrong []error
	for _, name := range names {
		o, err := x.packages.Update(x.ctx, name)
		switch {
		case err != nil:
			wrong = append(wrong, fmt.Errorf("%s: %w", name, err))
		case o == nil:
			_ = x.say("%s is up to date.", name)
		default:
			asks := len(o.New()) > 0
			if !asks {
				_ = x.say("%s: nothing new runs.\n%s", name, tui.Visible(strings.Join(skills.Changes(o.Before, o.Files), "\n")))
			}
			if err := x.putPackage(o, asks); err != nil {
				wrong = append(wrong, fmt.Errorf("%s: %w", name, err))
			}
		}
		o.Close()
	}
	return errors.Join(wrong...)
}
