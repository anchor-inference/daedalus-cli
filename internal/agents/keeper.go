package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/detached"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/service"
)

// file is where the background agents are kept.
const file = "agents.json"

// Agent is a conversation in the background, as it is kept.
type Agent struct {
	Row
	// Args are the flags of the command line it was started with, without the prompt; First those that
	// name the conversation to go on with, until it is known by its id.
	Args  []string `json:"args,omitempty"`
	First []string `json:"first,omitempty"`
	// Path is the PATH of the terminal it was started in.
	Path string `json:"path,omitempty"`
	// Task is what it still has to begin: it is queued, or was when the service ended.
	Task Task `json:"task,omitzero"`
	// Unseen is an end nobody was told of.
	Unseen bool             `json:"unseen,omitempty"`
	Made   time.Time        `json:"made"`
	Run    detached.Process `json:"run,omitzero"`

	// env is the environment of the terminal. It may hold keys, so it is not kept.
	env []string
	// heard is whether the process has reported since it was started.
	heard bool
	// stopped is whether its process was ended on purpose.
	stopped bool
}

// Keeper is the part of the service that knows all conversations and keeps those in the background.
type Keeper struct {
	config feature.Config
	// discard removes the worktree of an agent that is deleted, and says what became of it.
	discard func(Row) string

	d *service.Daemon

	mu       sync.Mutex
	agents   []*Agent
	open     map[string]*station
	watchers map[chan struct{}]struct{}
	stopping bool
}

// station is a conversation somebody else has: a terminal, or the run of a schedule.
type station struct {
	row  Row
	peer *service.Peer
}

// NewKeeper makes the part. discard may be nil.
func NewKeeper(configDir string, discard func(Row) string) *Keeper {
	return &Keeper{config: feature.Config{Dir: configDir}, discard: discard, open: map[string]*station{}, watchers: map[chan struct{}]struct{}{}}
}

func (*Keeper) Name() string { return ID }

func (k *Keeper) Summary() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var works, waits int
	for _, a := range k.agents {
		if a.State == Works {
			works++
		}
		if a.State.Waits() {
			waits++
		}
	}
	var out []string
	if works > 0 {
		out = append(out, fmt.Sprintf("%d %s in the background", works, plural(works, "agent works", "agents work")))
	}
	if waits > 0 {
		out = append(out, fmt.Sprintf("%d %s for you", waits, plural(waits, "agent waits", "agents wait")))
	}
	return strings.Join(out, ", ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Start finds the agents again. Those whose process is there go on; those that were at work and have none
// are interrupted, and stay so until the person wants them to go on.
func (k *Keeper) Start(d *service.Daemon) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.d = d
	if err := d.Place().Load(file, &k.agents); err != nil {
		return err
	}
	for _, a := range k.agents {
		if a.Run.Alive() {
			a.heard = true
			k.follow(a)
			continue
		}
		k.cut(a)
	}
	k.save()
	return nil
}

// cut takes an agent as it is without its process.
func (k *Keeper) cut(a *Agent) {
	if a.Address != "" {
		k.d.Place().Unlink(a.Address)
	}
	a.Address, a.Viewers, a.Pid, a.Run = "", 0, 0, detached.Process{}
	if a.State == Works || a.State == Queued || a.State.Waits() {
		if a.State, a.Since = Interrupted, time.Now(); a.Doing != "" {
			a.Doing = "Interrupted at: " + a.Doing
		}
	}
}

// Stop ends those that run.
func (k *Keeper) Stop() {
	k.mu.Lock()
	k.stopping = true
	var running []detached.Process
	for _, a := range k.agents {
		if a.Run.Pid != 0 {
			running = append(running, a.Run)
		}
	}
	k.mu.Unlock()
	var ending sync.WaitGroup
	for _, p := range running {
		ending.Go(func() { p.End(grace) })
	}
	ending.Wait()
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, a := range k.agents {
		k.cut(a)
	}
	k.save()
}

// grace is how long an agent may take to write down what it has and end its commands.
const grace = 5 * time.Second

// save is called with the lock held.
func (k *Keeper) save() {
	if err := k.d.Place().Save(file, k.agents); err != nil {
		k.d.Log.Error("the agents cannot be kept", "err", err)
	}
	k.tell()
}

// tell lets the lists that are open look again.
func (k *Keeper) tell() {
	for w := range k.watchers {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// defaultTogether is how many agents work at once, as long as nobody says otherwise.
const defaultTogether = 4

const togetherKey = "at_once"

func together(c feature.Config) int {
	n := defaultTogether
	c.Get(ID, togetherKey, &n)
	return max(n, 1)
}

// next starts what is queued while there is room. One that waits for the person does not count: it costs
// nothing meanwhile.
func (k *Keeper) next() {
	if k.stopping {
		return
	}
	room := together(k.config)
	for _, a := range k.agents {
		if a.State == Works {
			room--
		}
	}
	for _, a := range k.agents {
		if room <= 0 {
			return
		}
		if a.State == Queued {
			k.launch(a)
			room--
		}
	}
}

// launch starts the process of an agent for its task, which it has then. It is called with the lock held.
func (k *Keeper) launch(a *Agent) {
	task := a.Task
	a.Task, a.heard, a.stopped, a.Unseen = Task{}, false, false, false
	if !task.Empty() {
		a.State, a.Since, a.Doing, a.Said = Works, time.Now(), "Starting", ""
	}
	if err := k.start(a, task); err != nil {
		a.State, a.Since, a.Said = Failed, time.Now(), "it could not be started: "+err.Error()
		a.heard = true
		k.d.Log.Error("an agent did not start", "agent", a.ID, "err", err)
		return
	}
	k.d.Log.Info("an agent runs", "agent", a.ID, "pid", a.Run.Pid)
	k.follow(a)
}

func (k *Keeper) start(a *Agent, task Task) error {
	folder := a.folder()
	if st, err := os.Stat(folder); err != nil || !st.IsDir() {
		return fmt.Errorf("there is no folder %s", folder)
	}
	path := k.d.Place().File(filepath.Join(ID, a.ID))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	argv := append([]string{k.d.Exe(), "--agent-host=" + a.ID}, a.Args...)
	errand := Errand{Task: task}
	if a.Session == "" {
		argv = append(argv, a.First...)
	} else {
		// What was changed in the conversation counts, not what it began with. It has a name of its own by
		// now, too.
		argv = append(argv, "--resume="+a.Session, "--model="+a.Model, "--effort="+a.Effort, "--name=")
		errand.Grants = &a.AgentGrants
	}
	raw, _ := json.Marshal(errand)
	if err := os.WriteFile(path+".task", raw, 0o600); err != nil {
		return err
	}
	in, err := os.Open(path + ".task")
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(path+".out", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	env := a.env
	if env == nil {
		if env = os.Environ(); a.Path != "" {
			env = append(env, "PATH="+a.Path)
		}
	}
	a.Run, err = detached.Start(detached.Spec{Argv: argv, Dir: folder, Env: env, In: in, Out: out})
	return err
}

// folder is where an agent is started: the folder its worktree was made from if the name of that is among
// its flags, which finds it again. One that was opened in its worktree in between has no such flag any more.
func (a *Agent) folder() string {
	if a.Origin != "" && slices.ContainsFunc(a.Args, func(arg string) bool { return strings.HasPrefix(arg, "--worktree=") }) {
		return a.Origin
	}
	return a.Folder
}

// follow waits for the end of an agent's process.
func (k *Keeper) follow(a *Agent) {
	run := a.Run
	go func() {
		exit, _ := run.Wait(context.Background())
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.stopping || a.Run != run {
			return
		}
		path := k.d.Place().File(filepath.Join(ID, a.ID))
		raw, _ := os.ReadFile(path + ".out")
		_ = os.Remove(path + ".out")
		_ = os.Remove(path + ".task")
		k.d.Log.Info("an agent's process has ended", "agent", a.ID, "how", exit.String(), "state", a.State)
		before, heard, stopped := a.State, a.heard, a.stopped
		k.cut(a)
		switch {
		case stopped && a.State != before:
			a.Doing = "You stopped it"
		case !heard:
			a.State, a.Since = Failed, time.Now()
			if a.Said = clip(strings.TrimSpace(string(raw)), 2000); a.Said == "" {
				a.Said = "its process " + exit.String()
			}
			a.heard = true
			k.news(a, "could not go on: "+cut(a.Said, 200), true)
		case a.State != before:
			a.Doing = "Its process " + exit.String()
			k.news(a, "was interrupted", true)
		}
		k.next()
		k.save()
	}()
}

// news tells of an agent in the terminals that are open. What was an end and reached nobody is told to the
// next one.
func (k *Keeper) news(a *Agent, text string, bad bool) {
	if a.Viewers > 0 {
		return
	}
	// Not from under the lock: a terminal that hangs would hold all the others.
	n := service.News{At: time.Now(), Title: "The agent “" + cut(a.Name(), 60) + "”", Text: text, Bad: bad, See: "/agents"}
	go func() {
		if !k.d.TellNow(n) {
			k.mu.Lock()
			a.Unseen = !a.State.Waits()
			k.save()
			k.mu.Unlock()
		}
	}()
}

func (k *Keeper) Call(ctx context.Context, method string, params json.RawMessage) (any, error) {
	peer := service.Caller(ctx)
	switch method {
	case "report":
		var r Row
		if err := json.Unmarshal(params, &r); err != nil {
			return nil, err
		}
		return map[string]bool{"unknown": !k.report(r, peer)}, nil
	case "watch":
		k.watch(peer)
		return nil, nil
	case "list":
		k.mu.Lock()
		defer k.mu.Unlock()
		return k.rows(), nil
	case "look":
		// The settings have changed.
		k.mu.Lock()
		defer k.mu.Unlock()
		k.next()
		k.save()
		return nil, nil
	case "begin":
		var n New
		if err := json.Unmarshal(params, &n); err != nil {
			return nil, err
		}
		return k.begin(ctx, n)
	}
	var w Which
	if err := json.Unmarshal(params, &w); err != nil {
		return nil, err
	}
	k.mu.Lock()
	i := slices.IndexFunc(k.agents, func(a *Agent) bool { return a.ID == w.ID })
	if i < 0 {
		k.mu.Unlock()
		return nil, errNotThere
	}
	a := k.agents[i]
	switch method {
	case "wake":
		return k.wake(ctx, a, w)
	case "stop":
		run := a.Run
		a.stopped = true
		if run.Pid == 0 {
			k.cut(a)
			a.Doing = "You stopped it"
			k.save()
		}
		k.mu.Unlock()
		run.End(grace)
		return nil, nil
	case "remove":
		k.agents = slices.Delete(slices.Clone(k.agents), i, i+1)
		run := a.Run
		a.Run = detached.Process{}
		k.next()
		k.save()
		k.mu.Unlock()
		run.End(grace)
		if a.Address != "" {
			k.d.Place().Unlink(a.Address)
		}
		path := k.d.Place().File(filepath.Join(ID, a.ID))
		_ = os.Remove(path + ".out")
		_ = os.Remove(path + ".task")
		note := ""
		if a.Branch != "" && k.discard != nil {
			note = k.discard(a.Row)
		}
		return Removed{Note: note}, nil
	}
	k.mu.Unlock()
	return nil, fmt.Errorf("agents have no method %s", method)
}

// New is an agent to be started.
type New struct {
	// Args are the flags of a conversation, as on the command line.
	Args   []string `json:"args"`
	Folder string   `json:"folder"`
	Title  string   `json:"title,omitempty"`
	// First are the flags that name a conversation to go on with, Session is one whose id is known.
	First   []string `json:"first,omitempty"`
	Session string   `json:"session,omitempty"`
	Task    Task     `json:"task"`
	Env     []string `json:"env"`
	// Last is how the conversation stood in the terminal it comes from.
	Last Row `json:"last"`
}

// Which names an agent, with a task when it is to be started again for one.
type Which struct {
	ID   string   `json:"id"`
	Task Task     `json:"task"`
	Env  []string `json:"env,omitempty"`
}

// Removed is what became of a deleted agent's worktree, empty without one.
type Removed struct {
	Note string `json:"note"`
}

func (k *Keeper) begin(ctx context.Context, n New) (Row, error) {
	if !filepath.IsAbs(n.Folder) {
		return Row{}, errors.New("the folder is missing")
	}
	a := &Agent{Row: Row{ID: NewID(), Kind: Background, Session: n.Session, Title: n.Title, Folder: n.Folder, Prompt: clip(n.Task.Prompt, 500), State: Idle, Since: time.Now()},
		Args: n.Args, First: n.First, Made: time.Now(), env: n.Env, Path: pathOf(n.Env)}
	if a.Title == "" {
		a.Title = cut(n.Task.Prompt, 80)
	}
	if l := n.Last; l.Session != "" {
		a.Model, a.Effort, a.AgentGrants, a.Prompt, a.Said, a.CostUSD, a.CostUnknown, a.Goal = l.Model, l.Effort, l.AgentGrants, l.Prompt, l.Said, l.CostUSD, l.CostUnknown, l.Goal
		a.Branch, a.Origin = l.Branch, l.Origin
		if l.Folder != "" {
			a.Folder = l.Folder
		}
		if l.State != Works && !l.State.Waits() {
			a.State = l.State
		}
	}
	k.mu.Lock()
	if n.Session != "" {
		// It was in the background before, and went to a terminal from there.
		k.agents = slices.DeleteFunc(slices.Clone(k.agents), func(old *Agent) bool {
			if old.Session != n.Session || old.Run.Pid != 0 {
				return false
			}
			if a.Origin == "" {
				// The worktree is still its own, and goes when it is deleted.
				a.Branch, a.Origin = old.Branch, old.Origin
			}
			return true
		})
	}
	k.agents = append(k.agents, a)
	if n.Task.Empty() {
		// Nothing to do yet: it lies there until somebody opens it.
		k.save()
		r := a.Row
		k.mu.Unlock()
		return r, nil
	}
	return k.wakeFor(ctx, a, n.Task)
}

func pathOf(env []string) string {
	for _, one := range env {
		if name, value, _ := strings.Cut(one, "="); strings.EqualFold(name, "PATH") {
			return value
		}
	}
	return ""
}

func (k *Keeper) wake(ctx context.Context, a *Agent, w Which) (Row, error) {
	if w.Env != nil {
		a.env, a.Path = w.Env, pathOf(w.Env)
	}
	if a.Run.Pid != 0 {
		k.mu.Unlock()
		return k.ready(ctx, a)
	}
	task := w.Task
	if task.GoOn && !a.Task.Empty() {
		task = a.Task // it had not begun
	}
	if task.Empty() {
		// To be looked at it needs no room, and keeps what it has to do.
		kept := a.Task
		a.Task = Task{}
		k.launch(a)
		a.Task = kept
		k.save()
		k.mu.Unlock()
		return k.ready(ctx, a)
	}
	return k.wakeFor(ctx, a, task)
}

// wakeFor gives an agent a task, now or when there is room. It is called with the lock held, and gives it
// back.
func (k *Keeper) wakeFor(ctx context.Context, a *Agent, task Task) (Row, error) {
	a.Task, a.State, a.Since, a.Doing = task, Queued, time.Now(), ""
	if task.Prompt != "" {
		a.Prompt = clip(task.Prompt, 500)
	}
	k.next()
	k.save()
	queued := a.State == Queued
	r := a.Row
	k.mu.Unlock()
	if queued {
		return r, nil
	}
	return k.ready(ctx, a)
}

// ready waits until an agent that was started can be reached, or says why it cannot.
func (k *Keeper) ready(ctx context.Context, a *Agent) (Row, error) {
	const patience = 30 * time.Second
	for end := time.Now().Add(patience); ctx.Err() == nil && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		k.mu.Lock()
		r, heard, gone := a.Row, a.heard, a.Run.Pid == 0
		k.mu.Unlock()
		switch {
		case gone && r.State == Failed:
			return r, errors.New(r.Said)
		case gone:
			return r, errors.New("its process has ended")
		case heard && r.Address != "":
			return r, nil
		}
	}
	return Row{}, errors.New("the agent does not answer")
}

// report takes what a station says of itself, and reports whether it is known.
func (k *Keeper) report(r Row, peer *service.Peer) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.Kind != Background {
		if old := k.open[r.ID]; old == nil || old.peer != peer {
			k.open[r.ID] = &station{row: r, peer: peer}
			go func() {
				<-peer.Gone()
				k.mu.Lock()
				defer k.mu.Unlock()
				if s := k.open[r.ID]; s != nil && s.peer == peer {
					delete(k.open, r.ID)
					k.back(s.row)
					k.save()
				}
			}()
			if old == nil && r.Kind == Terminal {
				k.welcome(peer)
			}
		} else {
			old.row = r
		}
		k.tell()
		return true
	}
	i := slices.IndexFunc(k.agents, func(a *Agent) bool { return a.ID == r.ID })
	if i < 0 {
		return false
	}
	a := k.agents[i]
	if a.stopped || r.Pid != a.Run.Pid {
		return true // it is on its way out, and what it says comes late
	}
	before := a.Row
	a.heard = true
	if r.State == Idle && (before.Session == "" || before.Session == r.Session) {
		// Opened again and nothing asked: how it ended before still counts.
		r.State, r.Since = before.State, before.Since
		if r.State != Works {
			r.Doing = before.Doing
		}
		if before.State == Failed {
			r.Said = before.Said
		}
	}
	if r.Title == "" {
		r.Title = before.Title
	}
	if r.Origin == "" {
		r.Branch, r.Origin = before.Branch, before.Origin
	}
	if r.Prompt == "" {
		r.Prompt = before.Prompt
	}
	a.Row = r
	if r.State != before.State {
		switch {
		case r.State.Waits():
			k.news(a, "waits for you: "+cut(r.Doing, 160), true)
		case r.State == Done:
			k.news(a, "is done: "+cut(r.Said, 160), false)
		case r.State == Failed:
			k.news(a, "failed: "+cut(r.Said, 160), true)
		}
		k.next()
	}
	if r.State != before.State || r.Session != before.Session || r.Title != before.Title || r.Address != before.Address || !reflect.DeepEqual(r.AgentGrants, before.AgentGrants) || r.Folder != before.Folder {
		k.save()
	} else {
		k.tell()
	}
	return true
}

// back takes over how a conversation was left that was in the background before: it was gone on with in a
// terminal, and that is closed now.
func (k *Keeper) back(r Row) {
	for _, a := range k.agents {
		if a.Session == r.Session && r.Session != "" && a.Run.Pid == 0 {
			id, origin, branch := a.ID, a.Origin, a.Branch
			a.Row = r
			a.ID, a.Kind, a.Origin, a.Branch = id, Background, origin, branch
			a.Address = ""
			k.cut(a)
		}
	}
}

// welcome tells a terminal that has just opened how the agents stand, where that is of interest.
func (k *Keeper) welcome(peer *service.Peer) {
	var waits, over []string
	for _, a := range k.agents {
		if a.State.Waits() {
			waits = append(waits, cut(a.Name(), 40))
		}
		if a.Unseen {
			over = append(over, cut(a.Name(), 40)+map[State]string{Failed: " (failed)", Interrupted: " (interrupted)"}[a.State])
			a.Unseen = false
		}
	}
	var parts []string
	if n := len(waits); n > 0 {
		parts = append(parts, fmt.Sprintf("%d %s for you: %s", n, plural(n, "agent in the background waits", "agents in the background wait"), some(waits)))
	}
	if n := len(over); n > 0 {
		parts = append(parts, "ended while no terminal was open: "+some(over))
		k.save()
	}
	if len(parts) > 0 {
		n := service.News{At: time.Now(), Text: capital(strings.Join(parts, "; ")), Bad: len(waits) > 0, See: "/agents"}
		go func() { _ = peer.Say("news", []service.News{n}) }()
	}
}

func some(names []string) string {
	const most = 3
	if n := len(names) - most; n > 0 {
		return strings.Join(names[:most], ", ") + fmt.Sprintf(" and %d more", n)
	}
	return strings.Join(names, ", ")
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// rows are all conversations. An agent without a process whose conversation is open in a terminal is that
// terminal's: it went there.
func (k *Keeper) rows() []Row {
	out := make([]Row, 0, len(k.agents)+len(k.open))
	elsewhere := map[string]bool{}
	for _, s := range k.open {
		out = append(out, s.row)
		elsewhere[s.row.Session] = true
	}
	for _, a := range k.agents {
		if a.Run.Pid != 0 || a.Session == "" || !elsewhere[a.Session] {
			out = append(out, a.Row)
		}
	}
	return out
}

// watch sends a screen the rows, now and after each change, until it has gone. Whoever is slow gets the
// latest and not all that was between.
func (k *Keeper) watch(peer *service.Peer) {
	look := make(chan struct{}, 1)
	look <- struct{}{}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.watchers[look] = struct{}{}
	for _, a := range k.agents {
		a.Unseen = false
	}
	go func() {
		defer func() {
			k.mu.Lock()
			delete(k.watchers, look)
			k.mu.Unlock()
		}()
		for {
			select {
			case <-look:
			case <-peer.Gone():
				return
			}
			k.mu.Lock()
			rows := k.rows()
			k.mu.Unlock()
			if peer.Say(ID+".rows", rows) != nil {
				return
			}
			select {
			case <-time.After(rhythm):
			case <-peer.Gone():
				return
			}
		}
	}()
}
