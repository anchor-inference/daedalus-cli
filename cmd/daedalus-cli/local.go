package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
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
	"github.com/charmbracelet/x/term"

	"github.com/anchor-inference/daedalus-cli/internal/agents"
	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/features"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/schedules"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/service"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tether"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// session is a backend ready for a conversation, here or on a server, and how to show it.
type session struct {
	tui.Backend
	cwd, guard string
	// trusted is whether the person has vouched for the folder.
	trusted bool
	// local is the same backend when the agent runs on this machine.
	local *local.Backend
	end   func()
	// background is the service and the loops of an agent on this machine.
	background *background
	// hub lets other terminals look into the conversation, own is its row among the agents, and behind is
	// set when it goes to the background on leaving.
	hub    *agents.Hub
	own    string
	behind *behind
	// tree is the worktree it runs in, nil without one.
	tree *worktree
	// within is the lock of the worktree it goes on in, opened by its folder, nil elsewhere.
	within *os.File
	// remote is --remote-control with its name, nil without it; globals say where to connect.
	remote  *string
	globals globals
}

func (s *session) Close() { s.end() }

// errLeft is a person who answered a question of the start with "no".
var errLeft = errors.New("left")

// errNoProvider is a first start with nobody to ask for a key.
var errNoProvider = fmt.Errorf("%w: no model provider is set up. Run `dae login`, or set the variable of one, such as ANTHROPIC_API_KEY, OPENAI_API_KEY or OPENROUTER_API_KEY", app.ErrNoCredential)

// terminal is where the questions of the start are asked.
type terminal struct {
	in       io.Reader
	out, err io.Writer
	lines    *bufio.Reader
	// ctx ends a question on Ctrl+C: the signal is caught, so it does not end the program by itself.
	ctx context.Context
}

// await waits for what read gives, or for the run to be over.
func (t *terminal) await(read func() (string, error)) (string, error) {
	type answer struct {
		text string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		text, err := read()
		got <- answer{text, err}
	}()
	select {
	case a := <-got:
		return a.text, a.err
	case <-t.ctx.Done():
		fmt.Fprintln(t.out)
		return "", errLeft
	}
}

func (t *terminal) interactive() bool { return isTerminal(t.in) && isTerminalWriter(t.out) }

// line asks one question. The end of the input is errLeft.
func (t *terminal) line(prompt string) (string, error) {
	fmt.Fprint(t.out, prompt)
	if t.lines == nil {
		t.lines = bufio.NewReader(t.in)
	}
	return t.await(func() (string, error) {
		s, err := t.lines.ReadString('\n')
		if err != nil && s == "" {
			fmt.Fprintln(t.out)
			return "", errLeft
		}
		return strings.TrimSpace(s), nil
	})
}

// secret asks for a text that is not shown.
func (t *terminal) secret(prompt string) (string, error) {
	f, ok := t.in.(*os.File)
	if !ok || !term.IsTerminal(f.Fd()) {
		return t.line(prompt)
	}
	fmt.Fprint(t.out, prompt)
	if before, err := term.GetState(f.Fd()); err == nil {
		// Left by Ctrl+C, the reading goes on in its goroutine and would leave the echo off.
		defer func() { _ = term.Restore(f.Fd(), before) }()
	}
	return t.await(func() (string, error) {
		raw, err := term.ReadPassword(f.Fd())
		if err != nil {
			return "", errLeft
		}
		fmt.Fprintln(t.out)
		return strings.TrimSpace(string(raw)), nil
	})
}

// pick asks a question with a few answers and gives the number of the one chosen, from 1: with arrows
// on a terminal, in lines to a screen reader or a terminal without cursor control.
func (t *terminal) pick(q tui.StartQuestion) (int, error) {
	if t.draws() {
		n, err := tui.Choose(t.ctx, t.in, t.out, dressed(q))
		if errors.Is(err, tui.ErrNotChosen) {
			return 0, errLeft
		}
		return n + 1, err
	}
	fmt.Fprintf(t.out, "\n  %s\n\n", q.Title)
	for _, line := range q.Body {
		fmt.Fprintf(t.out, "  %s\n", line)
	}
	if len(q.Body) > 0 {
		fmt.Fprintln(t.out)
	}
	if q.Back {
		q.Choices = append(slices.Clone(q.Choices), tui.Choice{Label: "Go back"})
	}
	// A long list is not read out whole: a part of the name finds the rows.
	const most = 20
	search := ""
	for {
		shown := 0
		for i, c := range q.Choices {
			if !c.Matches(search) {
				continue
			}
			if shown++; shown <= most {
				fmt.Fprintln(t.out, strings.TrimRight(fmt.Sprintf("  %2d. %-22s %s", i+1, c.Label, c.Note), " "))
			}
		}
		prompt := "\n  a number > "
		if len(q.Choices) > most {
			if shown > most {
				fmt.Fprintf(t.out, "  … and %d more\n", shown-most)
			}
			prompt = "\n  a number, or a part of the name > "
		}
		s, err := t.line(prompt)
		if err != nil {
			return 0, err
		}
		n, err := strconv.Atoi(s)
		switch {
		case err == nil && n == len(q.Choices) && q.Back:
			return 0, tui.ErrBack
		case err == nil && n >= 1 && n <= len(q.Choices):
			return n, nil
		case s == "" && len(q.Choices) <= most:
			return 1, nil
		case err != nil && len(q.Choices) > most:
			search = s
		default:
			fmt.Fprintf(t.out, "  a number from 1 to %d, please\n", len(q.Choices))
		}
	}
}

// dressed gives a question the person's colours and the version beside the name.
func dressed(q tui.StartQuestion) tui.StartQuestion {
	q.Dir, _ = config.Dir()
	q.Version = version
	return q
}

// draws reports whether questions are asked with arrows on this terminal.
func (t *terminal) draws() bool {
	dir, _ := config.Dir()
	return t.interactive() && !strings.EqualFold(os.Getenv("TERM"), "dumb") && !(&tui.FileStore{Dir: dir}).LoadPrefs().ScreenReader
}

// localOptions are what every command about this machine's agent needs.
func localOptions() (local.Options, error) {
	var o local.Options
	var err error
	if o.Cwd, err = os.Getwd(); err != nil {
		return o, err
	}
	o.Cwd = permission.Real(o.Cwd)
	if o.ConfigDir, err = config.Dir(); err != nil {
		return o, err
	}
	if o.DataDir, err = config.DataDir(); err != nil {
		return o, err
	}
	if o.Store, err = auth.OpenStore(o.ConfigDir); err != nil {
		return o, err
	}
	o.State = settings.LoadState(o.ConfigDir)
	o.Trusted = o.State.Trusts(o.Cwd)
	o.Version, o.Log = version, logger()
	o.Secrets = secrets.New(o.ConfigDir, o.Store, o.Log)
	o.Features = makeFeatures(features.Places{ConfigDir: o.ConfigDir, DataDir: o.DataDir, Version: version, Store: o.Store, Secrets: o.Secrets})
	o.Installs, err = installsOf(o.ConfigDir, o.DataDir)
	return o, err
}

// openLocal makes the agent on this machine ready: its options, the folder's trust, a provider.
func openLocal(ctx context.Context, c *chat, t terminal) (*session, error) {
	o, err := localOptions()
	if err != nil {
		return nil, err
	}
	o.Model, o.Effort, o.Title = c.model, c.effort, c.title
	o.MaxTurns, o.MaxCostUSD = c.maxTurns, c.maxCost
	o.Folders, o.Allow, o.Deny = nil, ruleList(c.allow), ruleList(c.deny)
	o.Bypass, o.Ephemeral, o.Headless = c.bypass, c.ephemeral, c.print
	for _, text := range append(append([]string(nil), o.Allow...), o.Deny...) {
		if _, ok := permission.Parse(permission.KindAllow, text, permission.ScopeFlag, o.Cwd); !ok {
			return nil, usageError{fmt.Errorf("%q is not a permission rule, such as Bash(npm test *) or WebSearch", text)}
		}
	}
	for _, dir := range c.folders {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return nil, usageError{fmt.Errorf("--add-dir: %s is not a folder", dir)}
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		o.Folders = append(o.Folders, abs)
	}
	if c.mode == "" {
		c.mode = c.guard
	}
	if c.mode != "" {
		mode, err := permission.ParseMode(c.mode, c.bypass)
		if err != nil {
			return nil, usageError{err}
		}
		o.Mode = &mode
	}
	// What the service says to a run of a schedule is not for the commands of the run.
	c.called, c.display = os.Getenv(schedules.EnvCalled), os.Getenv(schedules.EnvDisplay)
	if o.Called = c.called; c.host != "" {
		o.Called = "an agent in the background"
	}
	_, _ = os.Unsetenv(schedules.EnvCalled), os.Unsetenv(schedules.EnvDisplay)
	o.AppendSystemPrompt = c.system
	if c.systemFile != "" {
		raw, err := os.ReadFile(c.systemFile)
		if err != nil {
			return nil, usageError{err}
		}
		o.AppendSystemPrompt = strings.TrimSpace(o.AppendSystemPrompt + "\n\n" + string(raw))
	}
	if o.MCPServers, err = oneRunServers(c.mcpConfig); err != nil {
		return nil, usageError{err}
	}
	if c.settings != "" {
		if err := oneRunSettings(&o, c.settings); err != nil {
			return nil, usageError{err}
		}
	}
	if c.schema != "" {
		if o.AnswerSchema, err = fileOrJSON(c.schema); err != nil {
			return nil, usageError{fmt.Errorf("--json-schema: %w", err)}
		}
	}
	if deadline, ok := ctx.Deadline(); ok {
		o.Deadline = deadline
	}

	places := settings.Places{Cwd: o.Cwd, ConfigDir: o.ConfigDir}
	if !o.Trusted {
		switch {
		case !c.print && t.interactive():
			if err := askTrust(&t, &o, places); err != nil {
				return nil, err
			}
		case places.HasProjectSettings():
			fmt.Fprintln(t.err, "dae: this folder is not trusted, so its own settings, hooks and MCP servers are left out; start dae here once to trust it")
		}
	}

	// A conversation that goes on in a worktree is begun in its folder, without the flag.
	var within *os.File
	if root, ok := treeOf(o.DataDir, o.Cwd); ok && c.worktree.value == nil {
		if within, err = lockTree(root, false); err != nil {
			return nil, err
		}
		if within == nil {
			return nil, fmt.Errorf("another dae is just removing the worktree %s", root)
		}
	}
	var tree *worktree
	if c.worktree.value != nil {
		// Everything the command line names was read by now, from where it was typed.
		if tree, err = openWorktree(o.Cwd, o.DataDir, *c.worktree.value, o.State, o.Trusted, t.err); err != nil {
			return nil, err
		}
		o.Cwd = permission.Real(tree.cwd)
	}
	failed := func(err error) (*session, error) {
		if tree != nil {
			tree.leave(t.err)
		}
		return nil, err
	}

	// Before any command can run: a client killed outright takes its commands with it, and the engine.
	if tie, err := tether.Start(); err != nil {
		o.Log.Warn("commands will not end with this client", "err", err)
	} else {
		o.Tether = tie
	}
	b, err := local.New(o)
	if err != nil {
		return failed(err)
	}
	s := &session{Backend: b, local: b, cwd: o.Cwd, trusted: o.Trusted, guard: b.GuardName(), end: b.Close, tree: tree, within: within,
		background: newBackground(service.NewClient(o.ConfigDir, o.DataDir, version), o.Features, b)}
	if err := firstRun(ctx, &t, b, o, c); err != nil {
		b.Close()
		return failed(err)
	}
	return s, nil
}

// oneRunSettings reads --settings: a file, or the JSON itself.
func oneRunSettings(o *local.Options, text string) error {
	object, err := fileOrJSON(text)
	if err != nil {
		return fmt.Errorf("--settings: %w", err)
	}
	o.Settings = object
	if o.Model == "" {
		object.Get("model", &o.Model)
	}
	if o.Effort == "" {
		object.Get("effort", &o.Effort)
	}
	return nil
}

func fileOrJSON(text string) (*config.Object, error) {
	raw := []byte(text)
	if !strings.HasPrefix(strings.TrimSpace(text), "{") {
		var err error
		if raw, err = os.ReadFile(text); err != nil {
			return nil, err
		}
	}
	return config.ParseObject(raw)
}

// oneRunServers reads --mcp-config: files in the form of .mcp.json, or the JSON itself. The later
// of two servers with one name counts.
func oneRunServers(given []string) (map[string]any, error) {
	all := map[string]any{}
	for _, text := range given {
		object, err := fileOrJSON(text)
		if err != nil {
			return nil, fmt.Errorf("--mcp-config: %w", err)
		}
		servers := map[string]any{}
		if !object.Get("mcpServers", &servers) {
			return nil, fmt.Errorf("--mcp-config: %.60q has no \"mcpServers\"", text)
		}
		for name, entry := range servers {
			all[name] = entry
		}
	}
	return all, nil
}

// askTrust asks about a folder nobody vouched for. What is in it acts on this machine: the agent
// reads it and follows it, and its settings start programs.
func askTrust(t *terminal, o *local.Options, places settings.Places) error {
	q := tui.StartQuestion{
		Title:   "Is this a project you created or trust?",
		Body:    []string{o.Cwd, "", "The agent will read, change and run what is in it."},
		Choices: []tui.Choice{{Label: "Yes, I trust it"}, {Label: "Go on without the project's own settings"}, {Label: "No, leave"}},
	}
	if places.HasProjectSettings() {
		q.Body = append(q.Body, "It brings settings of its own, which may allow commands, run hooks and start MCP servers.")
	}
	n, err := t.pick(q)
	if err != nil {
		return err
	}
	switch n {
	case 1:
		o.Trusted = true
		return o.State.Trust(o.Cwd)
	case 3:
		return errLeft
	}
	return nil
}

// firstRun makes sure there is a model to talk to. The first time, a person chooses the provider even
// when a key lies in the environment: it may be there for another program, and it costs money.
func firstRun(ctx context.Context, t *terminal, b *local.Backend, o local.Options, c *chat) error {
	var chosen string
	if user, err := config.ReadObject(filepath.Join(o.ConfigDir, "config.json")); err == nil {
		user.Get("model", &chosen)
	}
	if o.Model != "" || chosen != "" || len(o.State.Providers) > 0 {
		return nil
	}
	providers, err := b.Providers(ctx)
	if err != nil {
		return err
	}
	ready := slices.ContainsFunc(providers, func(p tui.ProviderInfo) bool { return p.Ready })
	if c.print || !t.asks() {
		if !ready {
			return errNoProvider
		}
		return nil
	}
	if ready && !slices.ContainsFunc(providers, func(p tui.ProviderInfo) bool { return p.NeedsKey || p.KeyURL != "" }) && len(providers) == 1 {
		return nil
	}
	if err := addProvider(ctx, t, b, providers, ""); err != nil {
		return err
	}
	return setupComponents(ctx, t, o)
}

// addProvider lets a person choose a provider, or takes the one named, gets what it needs and checks it.
func addProvider(ctx context.Context, t *terminal, b *local.Backend, providers []tui.ProviderInfo, id string) error {
	if id != "" {
		at := slices.IndexFunc(providers, func(p tui.ProviderInfo) bool { return p.ID == id })
		if at < 0 {
			return usageError{unknownProvider(providers, id)}
		}
		if err := connect(ctx, t, b, &providers[at]); err != nil {
			return err
		}
		return chooseModel(ctx, t, b, providers[at])
	}
	for {
		p, err := whichProvider(t, tui.GroupProviders(providers))
		if err != nil {
			return err
		}
		if err = connect(ctx, t, b, &p); err == nil {
			return chooseModel(ctx, t, b, p)
		}
		if errors.Is(err, errLeft) || ctx.Err() != nil {
			return err
		}
		fmt.Fprintf(t.out, "\n  That did not work: %v\n", err)
	}
}

func unknownProvider(providers []tui.ProviderInfo, id string) error {
	var lines []string
	for _, g := range tui.GroupProviders(providers) {
		var names []string
		for _, p := range g.Providers {
			if p.ID != tui.OwnServer {
				names = append(names, p.ID)
			}
		}
		lines = append(lines, "  "+g.Title+": "+strings.Join(names, ", "))
	}
	return fmt.Errorf("there is no provider %q. The known ones are:\n%s\nA server of your own is added with `dae login`, under Local models", id, strings.Join(lines, "\n"))
}

// whichProvider asks how the models are to be paid for, and then for the provider.
func whichProvider(t *terminal, groups []tui.ProviderGroup) (tui.ProviderInfo, error) {
	for {
		q := tui.StartQuestion{Title: "Where do the models come from?", Body: []string{"The agent runs on this machine. /login adds more later."}}
		for _, g := range groups {
			c := tui.Choice{Label: g.Title, Note: g.Note}
			// Those that are ready come first in a group.
			if len(g.Providers) > 0 && g.Providers[0].Ready {
				c.Note = g.Providers[0].Label + " is ready"
			}
			q.Choices = append(q.Choices, c)
		}
		n, err := t.pick(q)
		if err != nil {
			return tui.ProviderInfo{}, err
		}
		g := groups[n-1]
		q = tui.StartQuestion{Title: g.Title, Back: true}
		for _, p := range g.Providers {
			q.Choices = append(q.Choices, tui.Choice{Label: p.Label, Note: p.State()})
		}
		n, err = t.pick(q)
		if err == nil {
			return g.Providers[n-1], nil
		}
		if !errors.Is(err, tui.ErrBack) {
			return tui.ProviderInfo{}, err
		}
	}
}

// connect gets what a provider needs and tries it. A server of the person's own is known by its id
// afterwards.
func connect(ctx context.Context, t *terminal, b *local.Backend, p *tui.ProviderInfo) error {
	if p.Note != "" {
		fmt.Fprintf(t.out, "\n  %s\n", p.Note)
	}
	switch {
	case p.ID == tui.OwnServer:
		address, err := t.line("\n  Its address, such as http://127.0.0.1:8000/v1: ")
		if err != nil {
			return err
		}
		key, err := t.secret("  Key (not shown while you type; enter if it wants none): ")
		if err != nil {
			return err
		}
		fmt.Fprintln(t.out, "  Asking it for its models…")
		if p.ID, err = b.AddServer(ctx, address, key); err != nil {
			p.ID = tui.OwnServer
			return err
		}
		p.Label = p.ID
	case p.SignsIn:
		if err := signIn(ctx, t, b, *p); err != nil {
			return err
		}
	default:
		key, err := askKey(t, *p)
		if err != nil {
			return err
		}
		fmt.Fprintln(t.out, "  Checking…")
		if err := b.AddProvider(ctx, p.ID, key); err != nil {
			return err
		}
	}
	fmt.Fprintf(t.out, "  %s is ready.\n", p.Label)
	return nil
}

// askKey is the key a provider needs, or "" when it needs none or has one in the environment.
func askKey(t *terminal, p tui.ProviderInfo) (string, error) {
	if p.Variable != "" {
		answer, err := t.line(fmt.Sprintf("\n  Use the key in %s? [Y/n] ", p.Variable))
		if err != nil {
			return "", err
		}
		if a := strings.ToLower(answer); a == "" || a == "y" || a == "yes" {
			return "", nil
		}
	}
	if !p.NeedsKey {
		return "", nil
	}
	if p.KeyURL != "" {
		fmt.Fprintf(t.out, "\n  A key for %s is made at %s\n", p.Label, p.KeyURL)
	}
	key, err := t.secret("  Key (not shown while you type): ")
	if err == nil && key == "" {
		err = errors.New("no key was given")
	}
	return key, err
}

// signIn opens the browser and waits for it.
func signIn(ctx context.Context, t *terminal, b *local.Backend, p tui.ProviderInfo) error {
	attempt, err := b.SignIn(ctx, p.ID)
	if err != nil {
		return err
	}
	defer attempt.Close()
	if tui.OpenPage(ctx, attempt.URL()) == nil {
		fmt.Fprintf(t.out, "\n  Sign in to %s in the browser. If no page opened, open this one:\n\n%s\n", p.Label, attempt.URL())
	} else {
		fmt.Fprintf(t.out, "\n  Sign in to %s on this page, in any browser:\n\n%s\n", p.Label, attempt.URL())
	}
	if t.draws() {
		err := tui.AwaitSignIn(ctx, t.in, t.out, attempt)
		if errors.Is(err, tui.ErrNotChosen) {
			return errLeft
		}
		return err
	}
	for {
		address, err := t.line("\n  Press enter when the browser says it is done. If it ends at a page that does not load, paste the address of that page: ")
		if err != nil {
			return err
		}
		if address == "" {
			break
		}
		if err := attempt.Paste(address); err == nil {
			break
		} else {
			fmt.Fprintf(t.out, "  %v\n", err)
		}
	}
	return attempt.Wait(ctx)
}

// chooseModel keeps a model of the provider just added as the person's, when the one that would be
// used is another's.
func chooseModel(ctx context.Context, t *terminal, b *local.Backend, p tui.ProviderInfo) error {
	models, err := b.Models(ctx)
	if err != nil {
		return err
	}
	var own []tui.ModelOption
	for _, m := range models {
		if m.Provider != p.ID {
			continue
		}
		if m.Default {
			return b.KeepModel(m.ID)
		}
		own = append(own, m)
	}
	if len(own) == 0 {
		return fmt.Errorf("%s offers no model", p.Label)
	}
	n := 1
	if len(own) > 1 {
		q := tui.StartQuestion{Title: "Which model?", Body: []string{"/model changes it later."}}
		for _, m := range own {
			q.Choices = append(q.Choices, tui.Choice{Label: orID(m), Note: m.Detail("·")})
		}
		if n, err = t.pick(q); err != nil {
			return err
		}
	}
	return b.KeepModel(own[n-1].ID)
}

func orID(m tui.ModelOption) string {
	if m.Label == "" {
		return m.ID
	}
	return m.Label
}

// find turns what was given to --resume into a session's id: the id, its beginning, or the title.
func (s *session) find(ctx context.Context, name string, in io.Reader, out io.Writer) (string, error) {
	rows, err := s.local.Sessions(ctx, 200)
	if err != nil {
		return "", err
	}
	if name == pick {
		if len(rows) == 0 {
			return "", errors.New("there is no conversation of this folder yet")
		}
		rows = rows[:min(len(rows), 15)]
		q := tui.StartQuestion{Title: "Which conversation?"}
		for _, r := range rows {
			q.Choices = append(q.Choices, tui.Choice{Label: ansi.Truncate(titleOf(r), 52, "…"), Note: since(r.Updated)})
		}
		t := terminal{in: in, out: out, ctx: ctx}
		n, err := t.pick(q)
		if err != nil {
			return "", errors.New("nothing was chosen")
		}
		return rows[n-1].ID, nil
	}
	var found []tui.SessionSummary
	for _, r := range rows {
		switch {
		case r.ID == name:
			return r.ID, nil
		case strings.EqualFold(r.Title, name), len(name) >= 6 && strings.HasPrefix(r.ID, name):
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		return name, nil // of another folder perhaps: the engine knows, and says where to go
	case 1:
		return found[0].ID, nil
	}
	return "", usageError{fmt.Errorf("%d conversations are called %q; name one by its id (`dae sessions`)", len(found), name)}
}

func titleOf(r tui.SessionSummary) string {
	text := r.Title
	if text == "" {
		text = r.LastPrompt
	}
	if text == "" {
		return "(empty)"
	}
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > 80 {
		text = string(runes[:79]) + "…"
	}
	return text
}

func since(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return ago(t.Format(time.RFC3339Nano))
}

// openBackend is the local backend for a command that only asks about things.
func openBackend() (*local.Backend, error) {
	o, err := localOptions()
	if err != nil {
		return nil, err
	}
	o.Headless = true
	return local.New(o)
}

func localSessions(ctx context.Context, limit int, all bool, search string, stdout, stderr io.Writer) int {
	b, err := openBackend()
	if err != nil {
		return fail(stderr, err)
	}
	defer b.Close()
	rows, err := b.SearchSessions(ctx, search, all, limit)
	if err != nil {
		return fail(stderr, err)
	}
	if len(rows) == 0 {
		switch {
		case search == "":
			fmt.Fprintln(stdout, "There is no conversation yet.")
		case all:
			fmt.Fprintln(stdout, "No conversation has all these words.")
		default:
			fmt.Fprintln(stdout, "No conversation of this folder has all these words; --all looks in every folder.")
		}
		return 0
	}
	var table bytes.Buffer
	w := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprint(w, "ID\tWHEN\tMESSAGES\tCOST\tTITLE")
	if all {
		fmt.Fprint(w, "\tFOLDER")
	}
	fmt.Fprintln(w)
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%d\t$%.2f\t%s", r.ID, since(r.Updated), r.Messages, r.CostUSD, titleOf(r))
		if all {
			fmt.Fprintf(w, "\t%s", r.Cwd)
		}
		fmt.Fprintln(w)
	}
	w.Flush()
	// The place that fits goes under its row: in the table it would push the columns apart.
	for i, line := range strings.Split(strings.TrimSuffix(table.String(), "\n"), "\n") {
		fmt.Fprintln(stdout, line)
		if i > 0 && rows[i-1].Said != "" {
			fmt.Fprintln(stdout, "    "+rows[i-1].Said)
		}
	}
	return 0
}

// localLogin adds a provider; localLogout forgets its key.
func localLogin(ctx context.Context, id string, stdin io.Reader, stdout, stderr io.Writer) int {
	b, err := openBackend()
	if err != nil {
		return fail(stderr, err)
	}
	defer b.Close()
	providers, err := b.Providers(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	t := &terminal{in: stdin, out: stdout, ctx: ctx}
	if err := addProvider(ctx, t, b, providers, id); err != nil {
		if errors.Is(err, errLeft) {
			fmt.Fprintln(stderr, "nothing was stored")
			return app.ExitFailed
		}
		return fail(stderr, err)
	}
	return 0
}

func localLogout(ctx context.Context, id string, stdout, stderr io.Writer) int {
	o, err := localOptions()
	if err != nil {
		return fail(stderr, err)
	}
	if !slices.Contains(o.State.Providers, id) {
		return fail(stderr, usageError{fmt.Errorf("no key of %q is stored; stored are: %s", id, orNone(strings.Join(o.State.Providers, ", ")))})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err = local.SignOut(ctx, o.Store, o.State, o.ConfigDir, version, id)
	if err != nil {
		return fail(stderr, err)
	}
	if id == "chatgpt" {
		fmt.Fprintln(stdout, "You are signed out of ChatGPT.")
		return 0
	}
	fmt.Fprintf(stdout, "The key of %s is gone from the %s. It still works until you revoke it with the provider.\n", id, o.Store.Backend())
	return 0
}

func localStatus(ctx context.Context, stdout, stderr io.Writer) int {
	b, err := openBackend()
	if err != nil {
		return fail(stderr, err)
	}
	defer b.Close()
	providers, err := b.Providers(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	st, _ := b.Status(ctx)
	for _, item := range st.Items {
		fmt.Fprintf(w, "%s\t%s\n", item.Label, item.Value)
	}
	for _, p := range providers {
		if p.Ready {
			fmt.Fprintf(w, "Provider\t%s (%s)\n", p.Label, p.State())
		}
	}
	if models, err := b.Models(ctx); err == nil {
		for _, m := range models {
			if m.Default {
				fmt.Fprintf(w, "Model\t%s\n", m.ID)
			}
		}
	}
	w.Flush()
	return 0
}

// localDoctor checks what a conversation here needs, in order. What /doctor shows in a conversation is the
// same; only what would keep one from starting is looked at here first.
func localDoctor(ctx context.Context, stdout io.Writer) int {
	code := 0
	say := func(c tui.Check) {
		mark := "✓"
		if !c.OK {
			mark, code = "✗", app.ExitFailed
		}
		fmt.Fprintf(stdout, "%s %-18s %s\n", mark, c.Label, c.Text)
	}
	o, err := localOptions()
	if err != nil {
		say(tui.Check{Label: "configuration", Text: err.Error()})
		return code
	}
	if _, err := engine.Find(); err != nil {
		say(tui.Check{Label: "engine", Text: err.Error()})
		return code
	}
	o.Headless = true
	b, err := local.New(o)
	if err != nil {
		say(tui.Check{Label: "shell", Text: err.Error()})
		return code
	}
	defer b.Close()
	checks, err := b.Checkup(ctx)
	for _, c := range checks {
		say(c)
	}
	if err != nil {
		say(tui.Check{Label: "engine", Text: err.Error()})
	}
	return code
}

// usageError is a command line that asks for something that cannot be.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }
