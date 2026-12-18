package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tether"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// session is a backend ready for a conversation, here or on a server, and how to show it.
type session struct {
	tui.Backend
	cwd, guard string
	// local is the same backend when the agent runs on this machine.
	local *local.Backend
	end   func()
	// tree is the worktree it runs in, nil without one.
	tree *worktree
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

// choose asks for a number from 1 to n; empty is def, when that is not zero.
func (t *terminal) choose(prompt string, n, def int) (int, error) {
	for {
		s, err := t.line(prompt)
		if err != nil {
			return 0, err
		}
		if s == "" && def > 0 {
			return def, nil
		}
		if i, err := strconv.Atoi(s); err == nil && i >= 1 && i <= n {
			return i, nil
		}
		fmt.Fprintf(t.out, "  a number from 1 to %d, please\n", n)
	}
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
	return o, nil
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
		mode, err := permission.ParseMode(c.mode)
		if err != nil {
			return nil, usageError{err}
		}
		o.Mode = &mode
	}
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
	s := &session{Backend: b, local: b, cwd: o.Cwd, guard: b.GuardName(), end: b.Close, tree: tree}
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
	fmt.Fprintf(t.out, "\n  Is this a project you created or trust?\n\n    %s\n\n  The agent will read, change and run what is in it.", o.Cwd)
	if places.HasProjectSettings() {
		fmt.Fprint(t.out, " It brings settings of its own, which may\n  allow commands, run hooks and start MCP servers.")
	}
	fmt.Fprint(t.out, "\n\n  1. Yes, I trust it\n  2. Go on without the project's own settings\n  3. No, leave\n\n")
	n, err := t.choose("  > ", 3, 0)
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
	if c.print || !t.interactive() {
		if !ready {
			return errNoProvider
		}
		return nil
	}
	if ready && !slices.ContainsFunc(providers, func(p tui.ProviderInfo) bool { return p.NeedsKey || p.KeyURL != "" }) && len(providers) == 1 {
		return nil
	}
	fmt.Fprint(t.out, "\n  Welcome. The agent runs on this machine and needs a model: choose who provides it.\n")
	return addProvider(ctx, t, b, providers, "")
}

// addProvider lets a person choose a provider, or takes the one named, gets its key and checks it.
func addProvider(ctx context.Context, t *terminal, b *local.Backend, providers []tui.ProviderInfo, id string) error {
	// Those that are ready come first: a key in the environment, a server on this machine.
	slices.SortStableFunc(providers, func(a, b tui.ProviderInfo) int {
		rank := func(p tui.ProviderInfo) int {
			switch {
			case p.Ready:
				return 0
			case p.KeyURL != "":
				return 1
			}
			return 2
		}
		return rank(a) - rank(b)
	})
	for {
		at := slices.IndexFunc(providers, func(p tui.ProviderInfo) bool { return p.ID == id })
		if id != "" && at < 0 {
			var names []string
			for _, p := range providers {
				names = append(names, p.ID)
			}
			return usageError{fmt.Errorf("there is no provider %q; the known ones are %s. Others are written into config.json under `providers`", id, strings.Join(names, ", "))}
		}
		if id == "" {
			fmt.Fprintln(t.out)
			for i, p := range providers {
				fmt.Fprintf(t.out, "  %2d. %-22s %s\n", i+1, p.Label, providerState(p))
			}
			n, err := t.choose("\n  > ", len(providers), 0)
			if err != nil {
				return err
			}
			at = n - 1
		}
		p := providers[at]
		err := connect(ctx, t, b, p)
		if err == nil {
			return chooseModel(ctx, t, b, p)
		}
		if errors.Is(err, errLeft) || ctx.Err() != nil || id != "" {
			return err
		}
		fmt.Fprintf(t.out, "\n  That did not work: %v\n", err)
	}
}

func providerState(p tui.ProviderInfo) string {
	switch {
	case p.Variable != "":
		return "uses " + p.Variable + " from the environment"
	case p.Stored:
		return "its key is stored"
	case p.Ready:
		return "runs on this machine"
	case !p.NeedsKey:
		return "does not answer on this machine"
	}
	return ""
}

func connect(ctx context.Context, t *terminal, b *local.Backend, p tui.ProviderInfo) error {
	key := ""
	if p.Variable != "" {
		answer, err := t.line(fmt.Sprintf("\n  Use the key in %s? [Y/n] ", p.Variable))
		if err != nil {
			return err
		}
		if a := strings.ToLower(answer); a != "" && a != "y" && a != "yes" {
			p.Variable = ""
		}
	}
	if p.NeedsKey && p.Variable == "" {
		if p.KeyURL != "" {
			fmt.Fprintf(t.out, "\n  A key for %s is made at %s\n", p.Label, p.KeyURL)
		}
		var err error
		if key, err = t.secret("  Key (not shown while you type): "); err != nil {
			return err
		}
		if key == "" {
			return errors.New("no key was given")
		}
	}
	fmt.Fprintln(t.out, "  Checking…")
	if err := b.AddProvider(ctx, p.ID, key); err != nil {
		return err
	}
	fmt.Fprintf(t.out, "  %s is ready.\n", p.Label)
	return nil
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
		shown := own[:min(len(own), 12)]
		fmt.Fprint(t.out, "\n  Which model? /model changes it later.\n\n")
		for i, m := range shown {
			fmt.Fprintf(t.out, "  %2d. %s\n", i+1, orID(m))
		}
		if n, err = t.choose("\n  [1] > ", len(shown), 1); err != nil {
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
		for i, r := range rows {
			fmt.Fprintf(out, "%3d  %-8s %s\n", i+1, since(r.Updated), titleOf(r))
		}
		t := terminal{in: in, out: out, ctx: ctx}
		n, err := t.choose("\nResume which? ", len(rows), 0)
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

func localSessions(ctx context.Context, limit int, all bool, stdout, stderr io.Writer) int {
	b, err := openBackend()
	if err != nil {
		return fail(stderr, err)
	}
	defer b.Close()
	list := b.Sessions
	if all {
		list = b.AllSessions
	}
	rows, err := list(ctx, limit)
	if err != nil {
		return fail(stderr, err)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "There is no conversation yet.")
		return 0
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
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
	if err := local.ForgetProvider(o.Store, o.State, id); err != nil {
		return fail(stderr, err)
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
			fmt.Fprintf(w, "Provider\t%s (%s)\n", p.Label, providerState(p))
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

// localDoctor checks what a conversation here needs, in order.
func localDoctor(ctx context.Context, stdout io.Writer) int {
	failed := false
	check := func(label string, err error, ok string) bool {
		if err != nil {
			failed = true
			fmt.Fprintf(stdout, "✗ %-18s %v\n", label, err)
			return false
		}
		fmt.Fprintf(stdout, "✓ %-18s %s\n", label, ok)
		return true
	}
	result := func() int {
		if failed {
			return app.ExitFailed
		}
		return 0
	}
	fmt.Fprintf(stdout, "  %-18s dae %s (%s/%s)\n", "version", version, runtime.GOOS, runtime.GOARCH)
	o, err := localOptions()
	if !check("configuration", err, o.ConfigDir) {
		return result()
	}
	sealed := o.Store.Backend()
	if !o.Store.Sealed() {
		sealed += " (a file only you can read, not sealed by the system)"
	}
	check("keys", nil, sealed)
	check("data", writable(o.DataDir), o.DataDir)
	loaded := settings.Load(settings.Places{Cwd: o.Cwd, ConfigDir: o.ConfigDir, Trusted: o.Trusted})
	for _, n := range loaded.Notices {
		check("settings", errors.New(n), "")
	}
	if len(loaded.Notices) == 0 {
		check("settings", nil, fmt.Sprintf("%d permission rules", len(loaded.Rules)))
	}
	trust := "trusted"
	if !o.Trusted {
		trust = "not trusted yet: its own settings are left out until you say so at the start"
	}
	check("folder", nil, o.Cwd+", "+trust)
	path, err := engine.Find()
	if !check("engine", err, path) {
		return result()
	}
	o.Headless = true
	b, err := local.New(o)
	if err != nil {
		check("shell", err, "")
		return result()
	}
	defer b.Close()
	providers, err := b.Providers(ctx)
	st, _ := b.Status(ctx)
	for _, item := range st.Items {
		if item.Label == "Engine" || item.Label == "Shell" {
			check(strings.ToLower(item.Label), err, item.Value)
		}
	}
	if err != nil {
		return result()
	}
	any := false
	for _, p := range providers {
		if !p.Ready {
			continue
		}
		any = true
		check(p.ID, b.CheckProvider(ctx, p.ID), "answers; "+providerState(p))
	}
	if !any {
		check("provider", errNoProvider, "")
	}
	return result()
}

func writable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".check-")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}

// usageError is a command line that asks for something that cannot be.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }
