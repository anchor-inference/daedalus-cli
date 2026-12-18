package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/service"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
	"github.com/anchor-inference/daedalus-cli/internal/voice"
)

const agentsUsage = `The conversations of this machine: those open in terminals, those in the background, the runs of schedules.

  %[1]s agents                   the screen of them: look into one, answer it, start and stop one
  %[1]s agents list              the same as a list of lines, also where there is no terminal
  %[1]s --bg "prompt"            start one in the background, with any flags of a conversation
  %[1]s -r <session>             open one, also from the background

An agent in the background is a conversation without a terminal. When it needs you it waits, and every
open dae says so. Leaving one that you opened does not stop it.
`

// followed is the local backend with the conversation open to other terminals. Everything goes to the
// backend but what the hub has to see.
type followed struct {
	*local.Backend
	hub *agents.Hub
}

func (f followed) Events() <-chan tui.Event { return f.hub.Events() }
func (f followed) Start(ctx context.Context, r tui.StartRequest) (tui.Session, error) {
	return f.hub.Start(ctx, r)
}
func (f followed) Clear(ctx context.Context) (tui.Session, error) { return f.hub.Clear(ctx) }
func (f followed) Decide(ctx context.Context, id string, d tui.Decision) error {
	return f.hub.Decide(ctx, id, d)
}
func (f followed) Answer(ctx context.Context, id string, answers []tui.Answer) error {
	return f.hub.Answer(ctx, id, answers)
}
func (f followed) DecidePlan(ctx context.Context, id string, d tui.PlanDecision) error {
	return f.hub.DecidePlan(ctx, id, d)
}
func (f followed) SetGuard(ctx context.Context, g tui.Guard) error {
	defer f.hub.Look()
	return f.Backend.SetGuard(ctx, g)
}
func (f followed) AddRule(ctx context.Context, r tui.PermissionRule) error {
	defer f.hub.Look()
	return f.Backend.AddRule(ctx, r)
}
func (f followed) RemoveRule(ctx context.Context, r tui.PermissionRule) error {
	defer f.hub.Look()
	return f.Backend.RemoveRule(ctx, r)
}
func (f followed) AddFolder(ctx context.Context, path string) error {
	defer f.hub.Look()
	return f.Backend.AddFolder(ctx, path)
}

// follow lets other terminals look into the conversation, until ctx ends. It comes before the
// conversation is opened.
func (s *session) follow(ctx context.Context, kind tui.AgentKind, title string) {
	s.hub = agents.NewHub(s.local, s.local.Grants, true)
	s.Backend = followed{s.local, s.hub}
	if os.Getenv("CI") != "" && kind == agents.Terminal {
		return
	}
	station, err := s.station(agents.StationOptions{Kind: kind, Title: title})
	if err != nil {
		logger().Warn("other terminals cannot look into this conversation", "err", err)
		return
	}
	s.own = station.Row().ID
	context.AfterFunc(ctx, station.Close)
	s.background.station = station
	if kind != agents.Terminal {
		s.background.host(ctx, station)
	}
}

func (s *session) station(opt agents.StationOptions) (*agents.Station, error) {
	opt.Place, opt.Hub = s.background.client.Place, s.hub
	if s.tree != nil {
		opt.Branch, opt.Origin = s.tree.branch, s.tree.origin
	}
	return agents.Open(opt)
}

// host makes a conversation without a terminal known to the service.
func (bg *background) host(ctx context.Context, station *agents.Station) {
	log := logger()
	bg.client.Attach(ctx, service.Terminal{Hosted: true, News: func([]service.News) {}, Take: bg.take, Joined: station.Report}, func(err error) {
		log.Warn("no background service", "err", err)
	})
}

// forgotten is how long an agent in the background that is done keeps its process, so that a word to it
// is answered at once. After that the conversation is opened again when it is needed.
const forgotten = 30 * time.Minute

// live is an agent in the background: the conversation alone. It begins what came on its input and goes
// on until it is stopped or forgotten.
func (s *session) live(ctx context.Context, id string, request tui.StartRequest, in io.Reader) error {
	ctx, leave := context.WithCancel(ctx)
	defer leave()
	var errand agents.Errand
	if err := json.NewDecoder(in).Decode(&errand); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if errand.Grants != nil {
		if err := s.local.Regrant(*errand.Grants); err != nil {
			return err
		}
	}
	control, err := remoteControl(s.Backend, s.globals)
	if err != nil {
		return err
	}
	defer control.Close()
	s.hub = agents.NewHub(control, s.local.Grants, false)
	opened, err := s.hub.Start(ctx, request)
	if err != nil {
		return err
	}
	if err := errand.Task.Begin(ctx, control, opened); err != nil {
		return err
	}
	station, err := s.station(agents.StationOptions{ID: id, Kind: agents.Background})
	if err != nil {
		return err
	}
	defer station.Close()
	s.background.host(ctx, station)
	quiet := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-station.Dismissed:
			return nil
		case <-time.After(forgotten / 60):
		}
		if !s.quiet() {
			quiet = time.Now()
		}
		if time.Since(quiet) > forgotten {
			return nil
		}
	}
}

// quiet reports a conversation that nothing more comes of by itself. Between two passes of a loop it only
// looks so, and a loop ends with the process.
func (s *session) quiet() bool {
	return s.hub.Quiet() && !s.background.loops()
}

// notBehind are the flags that mean a run with somebody or something waiting for it.
var notBehind = []string{"p", "print", "output-format", "input-format", "timeout", "plain", "json-schema", "no-session-persistence", "remote-control", "rc", "fake-backend", "agent-host",
	"server", "profile", "token"}

// passedOn are the flags a conversation was started with, for the process that has it in the background;
// first are those that say which conversation it is.
func (c *chat) passedOn(fs *flag.FlagSet) (args, first []string, err error) {
	each := map[string]list{"add-dir": c.folders, "allowedTools": c.allow, "allowed-tools": c.allow, "disallowedTools": c.deny, "disallowed-tools": c.deny, "mcp-config": c.mcpConfig}
	fs.Visit(func(f *flag.Flag) {
		given := "--" + f.Name + "="
		switch {
		case slices.Contains(notBehind, f.Name):
			err = cmp.Or(err, error(usageError{fmt.Errorf("--%s does not go with --bg", f.Name)}))
		case f.Name == "bg" || f.Name == "goal" || f.Name == "worktree" || f.Name == "w":
		case each[f.Name] != nil:
			for _, one := range each[f.Name] {
				args = append(args, given+one)
			}
		case f.Name == "c" || f.Name == "continue" || f.Name == "r" || f.Name == "resume" || f.Name == "fork-session":
			first = append(first, given+f.Value.String())
		default:
			args = append(args, given+f.Value.String())
		}
	})
	return args, first, err
}

var notInName = regexp.MustCompile(`[^a-z0-9]+`)

// treeName names the worktree of an agent by what it shall do.
func treeName(prompt string) string {
	words := strings.Trim(notInName.ReplaceAllString(strings.ToLower(prompt), "-"), "-")
	if len(words) > 24 {
		words = strings.Trim(words[:24], "-")
	}
	return strings.TrimPrefix(words+"-"+agents.NewID()[:4], "-")
}

// sendOff starts an agent for `dae --bg`.
func (c *chat) sendOff(ctx context.Context, fs *flag.FlagSet, prompt string, stdout io.Writer) error {
	args, first, err := c.passedOn(fs)
	if err != nil {
		return err
	}
	if c.resume == pick {
		return usageError{errors.New("--bg with --resume needs the conversation's id or title")}
	}
	if strings.TrimSpace(prompt) == "" {
		return usageError{errors.New("--bg needs a prompt: what it shall do")}
	}
	n := agents.New{Args: args, First: first, Title: c.title, Task: agents.Task{Prompt: prompt, Goal: c.goal != ""}}
	if c.worktree.value != nil {
		n.Args = append(n.Args, "--worktree="+cmp.Or(*c.worktree.value, treeName(prompt)))
	}
	r, err := begin(ctx, n)
	if err != nil {
		return err
	}
	if r.State == agents.Queued {
		fmt.Fprintf(stdout, "%s waits until one of the others is done.\n", r.Name())
	} else {
		fmt.Fprintf(stdout, "%s works in the background.\n", r.Name())
	}
	fmt.Fprintf(stdout, "  %[1]s agents          all of them\n", name())
	if r.Session != "" {
		fmt.Fprintf(stdout, "  %s -r %s   open this one\n", name(), r.Session)
	}
	return nil
}

// begin starts an agent in the folder it names, or in this one.
func begin(ctx context.Context, n agents.New) (agents.Row, error) {
	client, err := backgroundClient()
	if err != nil {
		return agents.Row{}, err
	}
	if n.Folder == "" {
		if n.Folder, err = os.Getwd(); err != nil {
			return agents.Row{}, err
		}
	}
	n.Env = os.Environ()
	return agents.Begin(ctx, client, n)
}

// behind is a conversation that goes to the background when its screen has closed.
type behind struct {
	prompt string
	row    agents.Row
	cut    bool
}

// leaveBehind is called by the screen that closes.
func (s *session) leaveBehind(prompt string) {
	b := &behind{prompt: prompt, row: s.hub.Row()}
	var queued []string
	b.cut, queued = s.hub.Cut()
	if b.cut && len(queued) > 0 {
		// What was typed and not read yet goes with it.
		b.prompt = strings.TrimSpace(strings.Join(append(queued, prompt), "\n\n"))
	}
	s.behind = b
}

// handOver gives the conversation, which is closed here now, to the background. The worktree goes with it.
func (s *session) handOver(args []string, out io.Writer) error {
	b := s.behind
	n := agents.New{Args: args, Session: b.row.Session, Title: b.row.Title, Folder: s.cwd, Task: agents.Task{Prompt: b.prompt, GoOn: b.cut}, Last: b.row}
	if s.tree != nil {
		n.Folder, n.Last.Branch, n.Last.Origin = s.tree.origin, s.tree.branch, s.tree.origin
		n.Args = append(n.Args, "--worktree="+s.tree.name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r, err := begin(ctx, n)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s goes on in the background.\n  %s agents\n  %s -r %s\n", r.Name(), name(), name(), b.row.Session)
	return nil
}

// discardTree removes the worktree of an agent that was deleted, if nothing is in it that is nowhere else.
func discardTree(r agents.Row) string {
	root, err := runGit(r.Folder, false, "rev-parse", "--show-toplevel")
	if err != nil || r.Origin == "" {
		return ""
	}
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	var said bytes.Buffer
	w := &worktree{origin: r.Origin, root: filepath.FromSlash(root), branch: r.Branch, trusted: settings.LoadState(dir).Trusts(r.Origin)}
	w.remove(&said)
	return strings.Join(strings.Fields(said.String()), " ")
}

// allAgents is tui.Agents: the conversations of this machine.
type allAgents struct {
	client *service.Client
	own    string
	models func(ctx context.Context) ([]tui.ModelOption, error)
}

func (a *allAgents) Own() string { return a.own }

func (a *allAgents) Watch(ctx context.Context) <-chan tui.AgentRows {
	out := make(chan tui.AgentRows)
	go func() {
		defer close(out)
		agents.Watch(ctx, a.client, func(rows []agents.Row, err error) {
			if errors.Is(err, service.ErrOff) {
				err = agents.ErrNeedsService
			}
			select {
			case out <- tui.AgentRows{Rows: rows, Err: err}:
			case <-ctx.Done():
			}
		})
	}()
	return out
}

func (a *allAgents) Open(ctx context.Context, row tui.AgentRow, whole bool) (tui.AgentView, error) {
	if row.Address == "" {
		woken, err := agents.Wake(ctx, a.client, agents.Which{ID: row.ID, Env: os.Environ()})
		if err != nil {
			return nil, err
		}
		row = woken
	}
	return agents.Reach(ctx, row.Address, whole)
}

func (a *allAgents) Begin(ctx context.Context, n tui.NewAgent) (tui.AgentRow, error) {
	var none tui.AgentRow
	folder, err := filepath.Abs(n.Folder)
	if err != nil {
		return none, err
	}
	if st, err := os.Stat(folder); err != nil || !st.IsDir() {
		return none, fmt.Errorf("there is no folder %s", n.Folder)
	}
	var args []string
	if n.Model != "" {
		args = append(args, "--model="+n.Model)
	}
	if n.Mode != "" {
		args = append(args, "--permission-mode="+n.Mode)
	}
	if n.Worktree {
		if _, err := runGit(folder, false, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
			return none, fmt.Errorf("a worktree needs a git repository with a commit, and %s has none", n.Folder)
		}
		args = append(args, "--worktree="+treeName(n.Prompt))
	}
	return begin(ctx, agents.New{Args: args, Folder: folder, Task: agents.Task{Prompt: n.Prompt}})
}

// with does something in a conversation that has a process.
func with(ctx context.Context, row tui.AgentRow, do func(f *agents.Far, s tui.Session) error) error {
	f, err := agents.Reach(ctx, row.Address, false)
	if err != nil {
		return err
	}
	defer f.Close()
	s, err := f.Start(ctx, tui.StartRequest{})
	if err != nil {
		return err
	}
	return do(f, s)
}

func (a *allAgents) GoOn(ctx context.Context, row tui.AgentRow) error {
	task := agents.Task{GoOn: true}
	if row.Address != "" {
		return with(ctx, row, func(f *agents.Far, s tui.Session) error { return task.Begin(ctx, f, s) })
	}
	_, err := agents.Wake(ctx, a.client, agents.Which{ID: row.ID, Task: task, Env: os.Environ()})
	return err
}

func (a *allAgents) Interrupt(ctx context.Context, row tui.AgentRow) error {
	return with(ctx, row, func(f *agents.Far, _ tui.Session) error { return f.Interrupt(ctx) })
}

func (a *allAgents) Stop(ctx context.Context, row tui.AgentRow) error {
	return agents.Stop(ctx, a.client, row.ID)
}

func (a *allAgents) Remove(ctx context.Context, row tui.AgentRow) (string, error) {
	removed, err := agents.Remove(ctx, a.client, row.ID)
	return removed.Note, err
}

func (a *allAgents) Models(ctx context.Context) ([]tui.ModelOption, error) { return a.models(ctx) }

// onlyAgents is the backend of `dae agents`, where the screen has no conversation behind it. The screen of
// the agents asks it for nothing more than this.
type onlyAgents struct {
	tui.Backend
	events chan tui.Event
}

func (o onlyAgents) Events() <-chan tui.Event { return o.events }

// showAgents is the screen of the agents as a program of its own, with one of them open if open names it.
func showAgents(ctx context.Context, client *service.Client, open string) error {
	ctx, leave := context.WithCancel(ctx)
	defer leave()
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	data, err := config.DataDir()
	if err != nil {
		return err
	}
	shown := onlyAgents{events: make(chan tui.Event, 64)}
	if client.On() {
		client.Attach(ctx, service.Terminal{Take: func(string, json.RawMessage) bool { return false }, News: func(all []service.News) {
			for _, n := range all {
				// A full queue belongs to a screen that stands still.
				select {
				case shown.events <- tui.Notice{Text: n.Title + " " + n.Text, Call: n.See == agentsCommand}:
				default:
				}
			}
		}}, func(error) {})
	}
	all := &allAgents{client: client, models: func(ctx context.Context) ([]tui.ModelOption, error) {
		b, err := openBackend()
		if err != nil {
			return nil, err
		}
		defer b.Close()
		return b.Models(ctx)
	}}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	return tui.Run(ctx, shown, tui.Options{Cwd: cwd, AgentName: "Daedalus", Version: version, Store: &tui.FileStore{Dir: dir}, Agents: all, AgentsOnly: true, OpenAgent: open, Voice: voice.New(dir, data)})
}

// agentsCommand is where news of an agent leads.
const agentsCommand = "/agents"

func cmdAgents(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintf(stdout, agentsUsage, name())
		return 0
	}
	listed := len(args) == 1 && args[0] == "list"
	if len(args) > 0 && !listed {
		return fail(stderr, usageError{fmt.Errorf("agents has no %q; `%s agents --help` lists what it has", args[0], name())})
	}
	client, err := backgroundClient()
	if err != nil {
		return fail(stderr, err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	if !listed && isTerminal(stdin) && isTerminalWriter(stdout) {
		if err := showAgents(ctx, client, ""); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	rows, err := agents.List(ctx, client)
	if err != nil {
		return fail(stderr, err)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "No conversation is open, and no agent is in the background.")
		return 0
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, r := range rows {
		state := string(r.State)
		if r.State.Waits() {
			state = "waits for you (" + state + ")"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", cmp.Or(r.Session, r.ID), state, r.Kind, r.Name(), r.Folder)
	}
	_ = w.Flush()
	return 0
}

// held finds the agent in the background whose conversation somebody wants to go on with. One that has a
// process is opened where it is, since only one can have the conversation.
func (s *session) held(ctx context.Context, request tui.StartRequest) (agents.Row, bool) {
	if s.local == nil || request.Fork || request.Resume == "" && !request.Continue {
		return agents.Row{}, false
	}
	id := request.Resume
	if id == "" {
		latest, err := s.local.Sessions(ctx, 1)
		if err != nil || len(latest) == 0 {
			return agents.Row{}, false
		}
		id = latest[0].ID
	}
	return agents.Holder(ctx, s.background.client, id)
}
