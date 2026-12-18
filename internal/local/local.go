// Package local is the agent on this machine: a tui.Backend whose other side is dae-engine. The
// engine runs the loop and keeps the conversation; this package starts it, gives it hands, asks the
// person where the rules say so, and turns its events into the screen's.
package local

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/chatgpt"
	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
	"github.com/anchor-inference/daedalus-cli/internal/foreign"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/packages"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
	"github.com/anchor-inference/daedalus-cli/internal/snapshot"
	"github.com/anchor-inference/daedalus-cli/internal/tether"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// Options configure a Backend.
type Options struct {
	Cwd       string
	ConfigDir string
	DataDir   string
	Version   string
	Store     auth.Store
	State     *settings.State
	// Trusted says whether the person vouched for the folder.
	Trusted bool

	// Mode is the permission mode to start in; nil is the settings' or auto.
	Mode *permission.Mode
	// Bypass was switched on by its flag.
	Bypass bool
	// Allow and Deny are rules from the command line, Folders additional working folders.
	Allow, Deny []string
	Folders     []string
	// Settings are laid over the files, for this run, and MCPServers added to those of the files, in
	// the shape of .mcp.json.
	Settings   *config.Object
	MCPServers map[string]any

	Model, Effort      string
	AppendSystemPrompt string
	MaxTurns           int
	MaxCostUSD         float64
	Deadline           time.Time
	// AnswerSchema is the JSON schema the answer of every turn must fit.
	AnswerSchema *config.Object
	// Title names the conversation.
	Title string
	// Called is what a run nobody sits at is called to another dae that wants its conversation; empty
	// is dae.
	Called string
	// Headless is a run with nobody to ask.
	Headless  bool
	Ephemeral bool

	// Secrets are what the person lets the agent's commands use. Nil is none.
	Secrets *secrets.Keeper
	// Features are the components whose tools this conversation has.
	Features []feature.Feature
	// Installs are the installations of components; nil where there are none.
	Installs *installs.Installs
	Tether   *tether.Tether
	Log      *slog.Logger
	// EnginePath and EngineArgs are for tests; empty finds the engine.
	EnginePath string
	EngineArgs []string
	// Home is for tests; empty is the person's.
	Home string
}

// Backend is the agent on this machine. It implements tui.Everything and tui.ProviderKeeper.
type Backend struct {
	opt      Options
	places   settings.Places
	settings settings.Settings
	chatgpt  *signIn
	policy   *permission.Policy
	hands    *hands.Hands
	tools    *toolset
	foreign  *foreign.Library
	keeper   *components.Keeper
	temp     string
	pump     *pump
	extend   extensions

	// starting makes one engine at a time, opening one session.
	starting sync.Mutex
	opening  sync.Mutex
	// asking holds back every question but one: the screen has room for one, and the answer to the
	// first often settles the next.
	asking chan struct{}

	mu      sync.Mutex
	proc    *engine.Process
	starts  []time.Time
	closed  bool
	session engine.SessionInfo
	// live is false when the engine that held the session is gone: the next use opens it again.
	live    bool
	stash   []engine.Event
	holding bool
	running string // the run id, empty when idle
	stream  map[string]bool
	usage   tui.Usage
	goal    *engine.Goal
	// usual are the limits of a goal set from now on.
	usual   engine.GoalLimits
	snap    *snapshot.Store
	pending map[string]*ask
	blocked []tui.Blocked
	calls   map[string]permission.Call // of the blocked ones
	once    map[string]int
	// notes go to the model with the next prompt.
	notes   []engine.ContextItem
	denials []Denial
	// awaited are the prompts of components by their client id.
	awaited map[string]*awaited
	nextID  int
	// jobOf says in which session a background job was started: only that one hears of its end.
	jobOf map[string]string
	// opened is closed once the first session is open, done once this is closed: the screen asks for
	// commands and servers while the session is still being opened.
	opened, done chan struct{}
	// installing makes the watcher of the installations look at once.
	installing chan struct{}
	// shut says why no session could be opened yet, so that nobody goes on waiting for one.
	shut error
}

// Denial is a call that was refused, for the result of a headless run.
type Denial struct {
	Tool   string         `json:"tool_name"`
	Input  map[string]any `json:"tool_input"`
	Reason string         `json:"reason"`
}

// New prepares a backend. The engine starts with the first use.
func New(opt Options) (*Backend, error) {
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	opt.Cwd = permission.Real(opt.Cwd)
	b := &Backend{opt: opt, pump: newPump(), asking: make(chan struct{}, 1), stream: map[string]bool{},
		pending: map[string]*ask{}, calls: map[string]permission.Call{}, once: map[string]int{}, jobOf: map[string]string{}, opened: make(chan struct{}), done: make(chan struct{}), installing: make(chan struct{}, 1)}
	b.places = settings.Places{Cwd: opt.Cwd, ConfigDir: opt.ConfigDir, Home: opt.Home, Trusted: opt.Trusted, Extra: opt.Settings}
	b.settings = settings.Load(b.places)
	alone := engine.Alone(opt.ConfigDir, opt.DataDir, opt.Version)
	alone.Path = opt.EnginePath
	b.extend.skills = skills.Store{ConfigDir: opt.ConfigDir, DataDir: opt.DataDir, Engine: alone}
	b.extend.packages = packages.Store{DataDir: opt.DataDir, Engine: alone}
	if err := b.extend.skills.Sync(context.Background()); err != nil {
		b.settings.Notices = append(b.settings.Notices, "the skills that come with dae are not up to date: "+err.Error())
	}
	b.chatgpt = newSignIn(opt.Store, opt.State, opt.ConfigDir, opt.Version)

	mode := permission.Auto
	if b.settings.Mode != "" {
		m, err := permission.ParseMode(b.settings.Mode, false)
		if err != nil {
			b.settings.Notices = append(b.settings.Notices, "default_mode in the settings: "+err.Error())
		}
		mode = m
	}
	if opt.Bypass {
		mode = permission.Bypass
	}
	if opt.Mode != nil {
		// Also over the flag, which allows bypass: whoever names both wants to begin with less.
		mode = *opt.Mode
	}
	rules := b.settings.Rules
	for kind, texts := range map[permission.Kind][]string{permission.KindAllow: opt.Allow, permission.KindDeny: opt.Deny} {
		for _, text := range texts {
			r, ok := permission.Parse(kind, text, permission.ScopeFlag, opt.Cwd)
			if !ok {
				return nil, fmt.Errorf("%q is not a permission rule, such as Bash(npm test *)", text)
			}
			rules = append(rules, r)
		}
	}

	outputs := filepath.Join(opt.DataDir, "tool-output")
	go hands.Prune(outputs)
	go snapshot.Prune(filepath.Join(opt.DataDir, "snapshots"))
	// A folder of its own in the system's temporary one, so that scratch files need no question and
	// the files of others there are still outside.
	temp, err := os.MkdirTemp("", "dae-")
	if err != nil {
		return nil, err
	}
	b.temp = permission.Real(temp)
	outputs = filepath.Join(outputs, slug(opt.Cwd))
	handOptions := hands.Options{Cwd: opt.Cwd, Outputs: outputs, Temp: b.temp, Env: b.settings.Env, Record: recorder{b}, OnJobs: b.onJob, OnOutput: b.onOutput, Log: opt.Log, Secrets: opt.Secrets,
		Unread: func() func(string) bool { return b.policy.Unread() }}
	if opt.Tether != nil {
		handOptions.Tether = opt.Tether
	}
	if b.hands, err = hands.New(handOptions); err != nil {
		_ = os.RemoveAll(b.temp)
		return nil, err
	}
	home := opt.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	b.foreign = foreign.New(home)
	b.policy = permission.New(permission.Config{
		Cwd: opt.Cwd, Folders: append(b.ownFolders(), opt.Folders...), Posix: b.hands.Posix(), Mode: mode, Rules: rules, Home: opt.Home,
		Readable: []string{outputs, filepath.Join(opt.DataDir, "sessions"), filepath.Join(opt.ConfigDir, "skills"), filepath.Join(opt.DataDir, "skills", "set"), filepath.Join(opt.DataDir, "packages"), filepath.Join(home, ".claude", "skills"), filepath.Join(home, ".agents", "skills")},
		Sealed:   []string{filepath.Join(opt.ConfigDir, "credentials.json")},
		Env: func(name string) string {
			if name == "TMPDIR" {
				return b.temp
			}
			if v, ok := b.settings.Env[name]; ok {
				return v
			}
			return os.Getenv(name)
		},
	})
	b.tools = newToolset(opt.Features, feature.Session{ID: b.SessionID, Cwd: opt.Cwd, ConfigDir: opt.ConfigDir, DataDir: opt.DataDir,
		Outputs: outputs, Temp: b.temp, Env: b.settings.Env, Tether: opt.Tether, Headless: opt.Headless, Ephemeral: opt.Ephemeral, Tell: b.tell, Turn: b.turn, Reload: b.reload, Log: opt.Log,
		Notice: func(text string) { b.emit(tui.Notice{Level: tui.NoticeInfo, Text: text}) }})
	for _, n := range b.settings.Notices {
		b.emit(tui.Notice{Level: tui.NoticeWarning, Text: n})
	}
	go b.keepSignedIn()
	for _, f := range opt.Features {
		if e, ok := f.(feature.Engined); ok {
			e.Attach(b.global)
		}
	}
	b.keeper = components.New(opt.Features, feature.Config{Dir: opt.ConfigDir}, opt.Installs)
	if opt.Installs != nil && !opt.Headless {
		go b.watchInstalls(opt.Installs.All())
	}
	return b, nil
}

var notPlain = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// slug is a folder's path as one name.
func slug(path string) string {
	s := strings.Trim(notPlain.ReplaceAllString(path, "-"), "-")
	if len(s) > 150 {
		s = s[len(s)-150:]
	}
	return s
}

// Events is the screen's stream.
func (b *Backend) Events() <-chan tui.Event { return b.pump.out }

// emit is the one way to the screen, and from there to a phone that looks on. No secret goes along.
func (b *Backend) emit(e tui.Event) { b.pump.add(secrets.Everywhere(b.opt.Secrets, e)) }

// Close ends the commands and the engine.
func (b *Backend) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	close(b.done)
	proc := b.proc
	b.extend.skill.Close()
	b.extend.pack.Close()
	b.mu.Unlock()
	b.settleAll()
	b.hands.Close()
	b.tools.close()
	if proc != nil {
		proc.Close()
	}
	_ = os.RemoveAll(b.temp)
	b.pump.close()
}

// SessionID is the session being shown, empty before one is open.
func (b *Backend) SessionID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.session.ID
}

// Denials are the calls refused so far.
func (b *Backend) Denials() []Denial {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Denial(nil), b.denials...)
}

// LastUsage is the session's usage as last reported.
func (b *Backend) LastUsage() tui.Usage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usage
}

// recorder sends the hands' changes to the snapshots of the session that is open.
type recorder struct{ b *Backend }

func (r recorder) store() *snapshot.Store {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	return r.b.snap
}

func (r recorder) Before(path string) error {
	if s := r.store(); s != nil {
		return s.Before(path)
	}
	return nil
}

func (r recorder) After(path string) {
	if s := r.store(); s != nil {
		s.After(path)
	}
}

// credentials are the keys in the store, by provider.
func (b *Backend) credentials() map[string]string {
	keys := map[string]string{}
	for _, id := range slices.Clone(b.opt.State.Providers) {
		if id == chatGPT {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			token, err := b.chatgpt.token(ctx)
			cancel()
			if errors.Is(err, chatgpt.ErrSignInAgain) {
				b.signedOut(err)
				continue
			}
			if token != "" {
				keys[id] = token
				continue
			}
		}
		key, err := b.opt.Store.Get(account(id))
		if err != nil {
			b.emit(tui.Notice{Level: tui.NoticeWarning, Text: fmt.Sprintf("The key of %s could not be read from the %s: %v", id, b.opt.Store.Backend(), err)})
			continue
		}
		keys[id] = key
	}
	for _, f := range b.opt.Features {
		if e, ok := f.(feature.Engined); ok {
			maps.Copy(keys, e.Keys())
		}
	}
	return keys
}

// account is the name a provider's key is stored under, apart from the profiles of servers.
func account(provider string) string { return "provider:" + provider }

// maxStarts is how often an engine that dies is started again within a minute: more would only be a
// loop that prints the same panic.
const maxStarts = 3

// engine is the running engine, started when there is none.
func (b *Backend) engine(ctx context.Context) (*engine.Process, error) {
	b.starting.Lock()
	defer b.starting.Unlock()
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, errors.New("this is closed")
	}
	if b.proc != nil {
		p := b.proc
		b.mu.Unlock()
		return p, nil
	}
	recent := b.starts[:0]
	for _, t := range b.starts {
		if time.Since(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	b.starts = recent
	if len(recent) >= maxStarts {
		b.mu.Unlock()
		return nil, fmt.Errorf("the agent engine stopped %d times within a minute and is not started again. The conversation is kept: dae --resume %s", maxStarts, b.session.ID)
	}
	b.starts = append(b.starts, time.Now())
	b.mu.Unlock()

	if err := os.MkdirAll(b.opt.DataDir, 0o700); err != nil {
		return nil, err
	}
	opt := engine.Options{Path: b.opt.EnginePath, Args: b.opt.EngineArgs, Handler: handler{b}, Initialize: engine.Initialize{
		Client: engine.ClientInfo{Name: cmp.Or(b.opt.Called, "dae"), Version: b.opt.Version, Pid: os.Getpid()}, ConfigDir: b.opt.ConfigDir, DataDir: b.opt.DataDir,
		LogFile: filepath.Join(b.opt.DataDir, "engine.log"), Credentials: b.credentials(),
	}}
	if b.opt.Tether != nil {
		opt.Tether = b.opt.Tether
	}
	p, err := engine.Start(ctx, opt)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.proc = p
	closed := b.closed
	b.mu.Unlock()
	if closed {
		p.Close()
		return nil, errors.New("this is closed")
	}
	go b.watch(p)
	return p, nil
}

// watch tells the person when the engine ends by itself.
func (b *Backend) watch(p *engine.Process) {
	<-p.Done()
	b.mu.Lock()
	if b.proc != p {
		// It was ended here, to start another.
		b.mu.Unlock()
		return
	}
	b.proc, b.live = nil, false
	closed, run, id := b.closed, b.running, b.session.ID
	b.running = ""
	b.settleTurns(func(*awaited) bool { return true }, "failed")
	b.mu.Unlock()
	if closed {
		return
	}
	death := p.Death()
	b.opt.Log.Error("the engine ended", "err", death)
	b.settleAll()
	b.orphaned()
	text := death.Error()
	if id != "" {
		text += "\nThe conversation is kept; your next message goes on with it."
	}
	if run != "" {
		b.emit(tui.TurnEnded{RunID: run, Outcome: tui.TurnFailed, Err: text, Reason: engine.ReasonInternal, At: time.Now()})
		return
	}
	b.emit(tui.Notice{Level: tui.NoticeError, Text: text})
}

// ready is the engine with the session open in it: after the engine died, a new one that has taken
// the session up again.
func (b *Backend) ready(ctx context.Context) (*engine.Process, string, error) {
	b.mu.Lock()
	shut := b.shut
	b.mu.Unlock()
	if shut != nil {
		return nil, "", fmt.Errorf("no conversation is open: %w", shut)
	}
	select {
	case <-b.opened:
	case <-b.done:
		return nil, "", errors.New("this is closed")
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	p, err := b.engine(ctx)
	if err != nil {
		return nil, "", err
	}
	b.mu.Lock()
	id, live := b.session.ID, b.live
	b.mu.Unlock()
	if live {
		return p, id, nil
	}
	if b.opt.Ephemeral || b.transcript(id) != "" {
		if _, err := b.open(ctx, engine.OpenSession{Resume: id}); err != nil {
			return nil, "", fmt.Errorf("take the conversation up again: %w", err)
		}
		b.mu.Lock()
		goal := goalOf(b.goal)
		b.mu.Unlock()
		b.emit(tui.GoalChanged{Goal: goal})
		return p, id, nil
	}
	// Nothing was said in it yet, so there is nothing to take up: a new one in its place.
	b.mu.Lock()
	fresh := engine.OpenSession{Model: b.session.Model, Effort: b.session.Effort}
	b.mu.Unlock()
	opened, err := b.open(ctx, fresh)
	if err != nil {
		return nil, "", err
	}
	b.emit(tui.SessionUpdated{Info: b.info(opened.Session)})
	return p, opened.Session.ID, nil
}

// call asks the engine something about the open session.
func (b *Backend) call(ctx context.Context, method string, params map[string]any, result any) error {
	p, id, err := b.ready(ctx)
	if err != nil {
		return err
	}
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = id
	return died(p, p.Call(ctx, method, params, result))
}

// died says why the engine stopped, when that is what went wrong.
func died(p *engine.Process, err error) error {
	if errors.Is(err, engine.ErrClosed) {
		return p.Death()
	}
	return err
}

// open opens a session in the engine and makes it the one that is shown.
func (b *Backend) open(ctx context.Context, request engine.OpenSession) (engine.OpenedSession, error) {
	b.opening.Lock()
	defer b.opening.Unlock()
	var opened engine.OpenedSession
	p, err := b.engine(ctx)
	if err != nil {
		return opened, err
	}
	request.Cwd, request.Trusted, request.Tools = b.opt.Cwd, b.opt.Trusted, b.specs()
	request.Clean = b.opt.Secrets != nil
	request.AppendSystemPrompt, request.Headless, request.Ephemeral = b.opt.AppendSystemPrompt, b.opt.Headless, b.opt.Ephemeral
	request.MaxTurns, request.MaxCostUSD = b.opt.MaxTurns, b.opt.MaxCostUSD
	if b.opt.Settings != nil {
		request.Settings = b.opt.Settings
	}
	if b.opt.AnswerSchema != nil {
		request.AnswerSchema = b.opt.AnswerSchema
	}
	if len(b.opt.MCPServers) > 0 {
		request.MCPServers = map[string]any{"mcpServers": b.opt.MCPServers}
	}
	if !b.opt.Deadline.IsZero() {
		request.DeadlineMs = b.opt.Deadline.UnixMilli()
	}
	b.mu.Lock()
	first := b.session.ID == ""
	if first {
		request.Model, request.Effort = b.opt.Model, b.opt.Effort
	}
	b.holding = true
	b.mu.Unlock()
	err = died(p, p.Call(ctx, "session.open", request, &opened))
	if err == nil && permission.Real(opened.Session.Cwd) != b.opt.Cwd {
		_ = p.Call(ctx, "session.close", map[string]any{"session_id": opened.Session.ID}, nil)
		err = fmt.Errorf("this conversation belongs to another folder. Go on with it there:\n  cd %s && dae --resume %s", ShellQuote(opened.Session.Cwd), opened.Session.ID)
	}
	b.adopt(p, opened, request.Tools, err)
	return opened, err
}

// ShellQuote writes a path as a shell reads it back.
func ShellQuote(s string) string {
	if !strings.ContainsAny(s, " '\"$&()[]{}*?;<>|`\\!#~\t") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// adopt makes an opened session the shown one, and then lets the events through that came before its
// answer was read.
func (b *Backend) adopt(p *engine.Process, opened engine.OpenedSession, offered []engine.ToolSpec, err error) {
	b.mu.Lock()
	b.shut = nil
	if err != nil && b.session.ID == "" {
		b.shut = err
	}
	if err == nil {
		if b.session.ID != opened.Session.ID {
			b.snap = nil
			if !b.opt.Ephemeral {
				b.snap = snapshot.Open(b.snapshotDir(opened.Session.ID))
			}
		}
		// It may have died between its answer and here.
		b.session, b.live = opened.Session, b.proc == p
		// Who waits in a conversation that is left waits for nothing.
		b.settleTurns(func(a *awaited) bool { return a.session != opened.Session.ID }, "interrupted")
		b.running = ""
		b.goal = opened.Goal
		if opened.GoalLimits != nil {
			b.usual = *opened.GoalLimits
		}
		b.stream = map[string]bool{}
		b.usage = usageOf(opened.Usage, opened.Context.Used, opened.Context.Window)
		select {
		case <-b.opened:
		default:
			close(b.opened)
		}
	}
	for len(b.stash) > 0 {
		stash, id := b.stash, b.session.ID
		b.stash = nil
		b.mu.Unlock()
		for _, e := range stash {
			if e.SessionID == id {
				b.event(e)
			}
		}
		b.mu.Lock()
	}
	b.holding = false
	b.mu.Unlock()
	if err == nil {
		b.tellMode(p, opened.Session.ID)
		b.equip(p, opened.Session.ID, offered)
	}
}

// tellMode tells the engine the permission mode. The mode is the client's; the engine only lets the
// model know when it is plan.
func (b *Backend) tellMode(p *engine.Process, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = p.Call(ctx, "session.set_guard", map[string]any{"session_id": id, "guard": b.policy.Mode().String()}, nil)
}

func (b *Backend) snapshotDir(id string) string { return filepath.Join(b.opt.DataDir, "snapshots", id) }

// Resumable reports a conversation worth coming back to: one that is kept and in which something was
// said.
func (b *Backend) Resumable() bool { return b.transcript(b.SessionID()) != "" }
