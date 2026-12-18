package agents

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/components"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
	"github.com/anchor-inference/daedalus-cli/internal/websearch"
)

// Far is a conversation another process has, as a backend for the screen of this one. What it is asked
// goes there, and what happens there comes here.
type Far struct {
	conn *engine.Conn
	hang func()
	line *line
	// whole is whether all of the conversation is wanted, or only its end to be looked at.
	whole bool

	mu sync.Mutex
	// started is whether the snapshot is here. Events that were faster than it wait in early: they go on
	// from it.
	started bool
	early   []tui.Event
	joined  joined
}

var (
	_ tui.Everything       = (*Far)(nil)
	_ tui.OwnAgent         = (*Far)(nil)
	_ tui.RemoteController = (*Far)(nil)
)

// Reach connects to the conversation that listens at an address. With whole false only its end is wanted,
// and nobody counts as having it open.
func Reach(ctx context.Context, address string, whole bool) (*Far, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", address)
	if err != nil {
		return nil, errors.New("this conversation does not answer")
	}
	f := &Far{hang: func() { _ = c.Close() }, line: newLine(), whole: whole}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conn = engine.NewConn(c, c, f)
	go func() {
		<-f.conn.Done()
		f.line.add(tui.ConnectionChanged{State: tui.Offline})
		f.line.end()
	}()
	return f, nil
}

// Close lets go. The conversation goes on without this screen.
func (f *Far) Close() {
	f.hang()
	f.line.drop()
}

// Gone is closed when the other process has ended.
func (f *Far) Gone() <-chan struct{} { return f.conn.Done() }

func (f *Far) Events() <-chan tui.Event { return f.line.out }

func (f *Far) Notify(method string, params json.RawMessage) {
	var w wireEvent
	if method != "event" || json.Unmarshal(params, &w) != nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := w.Event.(tui.RemoteChanged); ok {
		f.joined.Remote = r.Status
	}
	if !f.started {
		f.early = append(f.early, w.Event)
		return
	}
	f.line.add(w.Event)
}

func (f *Far) Request(context.Context, string, json.RawMessage) (any, error) {
	return nil, errors.New("nobody is here")
}

// look gives the conversation as it is, and its events from there on.
func (f *Far) look(ctx context.Context) (tui.Session, error) {
	var j joined
	if err := f.conn.Call(ctx, "join", []any{f.whole}, &j); err != nil {
		return tui.Session{}, gone(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started, f.joined = true, j
	f.line.add(f.early...)
	f.early = nil
	return j.Session.in(), nil
}

func gone(err error) error {
	if errors.Is(err, engine.ErrClosed) {
		return errors.New("the process of this conversation has ended")
	}
	return err
}

// ask asks the other process for what the method of this name gives.
func ask[T any](ctx context.Context, f *Far, method string, given ...any) (T, error) {
	var out T
	if given == nil {
		given = []any{}
	}
	err := gone(f.conn.Call(ctx, method, given, &out))
	return out, err
}

func (f *Far) tell(ctx context.Context, method string, given ...any) error {
	if given == nil {
		given = []any{}
	}
	return gone(f.conn.Call(ctx, method, given, nil))
}

// soon bounds a question the screen waits for.
func soon() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 3*time.Second)
}

// The first Start of a screen looks at what is there; only one that names another conversation opens it.
func (f *Far) Start(ctx context.Context, r tui.StartRequest) (tui.Session, error) {
	f.mu.Lock()
	first := !f.started
	f.mu.Unlock()
	if first {
		return f.look(ctx)
	}
	s, err := ask[wireSession](ctx, f, "Start", r)
	return s.in(), err
}

func (f *Far) Clear(ctx context.Context) (tui.Session, error) {
	s, err := ask[wireSession](ctx, f, "Clear")
	return s.in(), err
}

func (f *Far) PreviewSession(ctx context.Context, id string) ([]tui.Event, error) {
	events, err := ask[[]wireEvent](ctx, f, "PreviewSession", id)
	return unwired(events), err
}

func (f *Far) SignIn(ctx context.Context, id string) (tui.SignInAttempt, error) {
	got, err := ask[[2]string](ctx, f, "SignIn", id)
	if err != nil {
		return nil, err
	}
	return farSignIn{f, got[0], got[1]}, nil
}

type farSignIn struct {
	f        *Far
	key, url string
}

func (s farSignIn) URL() string { return s.url }
func (s farSignIn) Paste(address string) error {
	return s.f.tell(context.Background(), "SignIn.Paste", s.key, address)
}
func (s farSignIn) Wait(ctx context.Context) error { return s.f.tell(ctx, "SignIn.Wait", s.key) }
func (s farSignIn) Close() {
	go func() {
		ctx, cancel := soon()
		defer cancel()
		_ = s.f.tell(ctx, "SignIn.Close", s.key)
	}()
}

// These are asked while the screen draws.

func (f *Far) Guards() []tui.Guard {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.joined.Guards
}

func (f *Far) Remote() tui.RemoteStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.joined.Remote
}

func (f *Far) UsualGoalLimits() tui.GoalLimits {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.joined.Limits
}

func (f *Far) SetUsualGoalLimits(ctx context.Context, limits tui.GoalLimits) error {
	err := f.tell(ctx, "SetUsualGoalLimits", limits)
	if err == nil {
		f.mu.Lock()
		f.joined.Limits = limits
		f.mu.Unlock()
	}
	return err
}

func (f *Far) ComponentLoss(id, key string, value any) []string {
	ctx, cancel := soon()
	defer cancel()
	out, _ := ask[[]string](ctx, f, "ComponentLoss", id, key, value)
	return out
}

func (f *Far) CancelComponent(id string) error {
	ctx, cancel := soon()
	defer cancel()
	return f.tell(ctx, "CancelComponent", id)
}

// The rest goes over as it is.

func (f *Far) Sessions(ctx context.Context, limit int) ([]tui.SessionSummary, error) {
	return ask[[]tui.SessionSummary](ctx, f, "Sessions", limit)
}
func (f *Far) SearchSessions(ctx context.Context, words string, everywhere bool, limit int) ([]tui.SessionSummary, error) {
	return ask[[]tui.SessionSummary](ctx, f, "SearchSessions", words, everywhere, limit)
}
func (f *Far) ForeignSessions(ctx context.Context) ([]tui.ForeignSession, error) {
	return ask[[]tui.ForeignSession](ctx, f, "ForeignSessions")
}
func (f *Far) ImportSession(ctx context.Context, agent, id string, again bool) (tui.ImportedSession, error) {
	return ask[tui.ImportedSession](ctx, f, "ImportSession", agent, id, again)
}
func (f *Far) RenameSession(ctx context.Context, id, title string) error {
	return f.tell(ctx, "RenameSession", id, title)
}
func (f *Far) DeleteSession(ctx context.Context, id string) error {
	return f.tell(ctx, "DeleteSession", id)
}
func (f *Far) Send(ctx context.Context, p tui.Prompt) error { return f.tell(ctx, "Send", p) }
func (f *Far) Interrupt(ctx context.Context) error          { return f.tell(ctx, "Interrupt") }
func (f *Far) Withdraw(ctx context.Context, id string) (string, error) {
	return ask[string](ctx, f, "Withdraw", id)
}
func (f *Far) Decide(ctx context.Context, id string, d tui.Decision) error {
	return f.tell(ctx, "Decide", id, d)
}
func (f *Far) Answer(ctx context.Context, id string, answers []tui.Answer) error {
	return f.tell(ctx, "Answer", id, answers)
}
func (f *Far) DecidePlan(ctx context.Context, id string, d tui.PlanDecision) error {
	return f.tell(ctx, "DecidePlan", id, d)
}
func (f *Far) AnswerSideQuestions(ctx context.Context, answers []tui.SideAnswer) error {
	return f.tell(ctx, "AnswerSideQuestions", answers)
}
func (f *Far) Commands(ctx context.Context) ([]tui.Command, error) {
	return ask[[]tui.Command](ctx, f, "Commands")
}
func (f *Far) RunCommand(ctx context.Context, text string) error {
	return f.tell(ctx, "RunCommand", text)
}
func (f *Far) Models(ctx context.Context) ([]tui.ModelOption, error) {
	return ask[[]tui.ModelOption](ctx, f, "Models")
}
func (f *Far) SetModel(ctx context.Context, model, effort string) error {
	return f.tell(ctx, "SetModel", model, effort)
}
func (f *Far) Compact(ctx context.Context, focus string) error { return f.tell(ctx, "Compact", focus) }
func (f *Far) SetCompaction(ctx context.Context, chosen *tui.Compaction, always bool) (tui.ContextUsage, error) {
	return ask[tui.ContextUsage](ctx, f, "SetCompaction", chosen, always)
}
func (f *Far) Checkpoints(ctx context.Context) ([]tui.Checkpoint, error) {
	return ask[[]tui.Checkpoint](ctx, f, "Checkpoints")
}
func (f *Far) Rewind(ctx context.Context, id string, scope tui.RewindScope) error {
	return f.tell(ctx, "Rewind", id, scope)
}
func (f *Far) Shell(ctx context.Context, command string) (tui.ShellResult, error) {
	return ask[tui.ShellResult](ctx, f, "Shell", command)
}
func (f *Far) SetGuard(ctx context.Context, g tui.Guard) error { return f.tell(ctx, "SetGuard", g) }
func (f *Far) Status(ctx context.Context) (tui.Status, error) {
	return ask[tui.Status](ctx, f, "Status")
}
func (f *Far) Login(ctx context.Context) (tui.LoginChallenge, error) {
	return ask[tui.LoginChallenge](ctx, f, "Login")
}
func (f *Far) Context(ctx context.Context) (tui.ContextUsage, error) {
	return ask[tui.ContextUsage](ctx, f, "Context")
}
func (f *Far) AskAside(ctx context.Context, text string) (string, error) {
	return ask[string](ctx, f, "AskAside", text)
}
func (f *Far) Suggest(ctx context.Context) (string, error) { return ask[string](ctx, f, "Suggest") }
func (f *Far) Checkup(ctx context.Context) ([]tui.Check, error) {
	return ask[[]tui.Check](ctx, f, "Checkup")
}

func (f *Far) Background(ctx context.Context) error { return f.tell(ctx, "Background") }
func (f *Far) JobOutput(ctx context.Context, id string) (string, error) {
	return ask[string](ctx, f, "JobOutput", id)
}
func (f *Far) KillJob(ctx context.Context, id string) error { return f.tell(ctx, "KillJob", id) }

func (f *Far) MCPServers(ctx context.Context) ([]tui.MCPServer, error) {
	return ask[[]tui.MCPServer](ctx, f, "MCPServers")
}
func (f *Far) RestartMCP(ctx context.Context, name string) error {
	return f.tell(ctx, "RestartMCP", name)
}
func (f *Far) EnableMCP(ctx context.Context, name string, on bool) error {
	return f.tell(ctx, "EnableMCP", name, on)
}
func (f *Far) LoginMCP(ctx context.Context, name string) (string, error) {
	return ask[string](ctx, f, "LoginMCP", name)
}

func (f *Far) Agents(ctx context.Context) ([]tui.AgentInfo, error) {
	return ask[[]tui.AgentInfo](ctx, f, "Agents")
}
func (f *Far) Hooks(ctx context.Context) ([]tui.HookInfo, error) {
	return ask[[]tui.HookInfo](ctx, f, "Hooks")
}

func (f *Far) MemoryFiles(ctx context.Context) ([]tui.MemoryFile, error) {
	return ask[[]tui.MemoryFile](ctx, f, "MemoryFiles")
}
func (f *Far) Memory(ctx context.Context) (tui.Memory, error) {
	return ask[tui.Memory](ctx, f, "Memory")
}
func (f *Far) FactEdited(ctx context.Context, fact tui.Fact) error {
	return f.tell(ctx, "FactEdited", fact)
}
func (f *Far) ForgetFact(ctx context.Context, fact tui.Fact) error {
	return f.tell(ctx, "ForgetFact", fact)
}
func (f *Far) RestoreFact(ctx context.Context) (string, error) {
	return ask[string](ctx, f, "RestoreFact")
}
func (f *Far) SwitchMemory(ctx context.Context, on, always bool) error {
	return f.tell(ctx, "SwitchMemory", on, always)
}

func (f *Far) Secrets(ctx context.Context) ([]tui.SecretInfo, error) {
	return ask[[]tui.SecretInfo](ctx, f, "Secrets")
}
func (f *Far) SetSecret(ctx context.Context, s tui.SecretInfo, value string) error {
	return f.tell(ctx, "SetSecret", s, value)
}
func (f *Far) RemoveSecret(ctx context.Context, s tui.SecretInfo) error {
	return f.tell(ctx, "RemoveSecret", s)
}

func (f *Far) Permissions(ctx context.Context) (tui.Permissions, error) {
	return ask[tui.Permissions](ctx, f, "Permissions")
}
func (f *Far) AddRule(ctx context.Context, r tui.PermissionRule) error {
	return f.tell(ctx, "AddRule", r)
}
func (f *Far) RemoveRule(ctx context.Context, r tui.PermissionRule) error {
	return f.tell(ctx, "RemoveRule", r)
}
func (f *Far) AllowBlocked(ctx context.Context, id string, once bool) error {
	return f.tell(ctx, "AllowBlocked", id, once)
}
func (f *Far) AddFolder(ctx context.Context, path string) error {
	return f.tell(ctx, "AddFolder", path)
}

func (f *Far) Skills(ctx context.Context) ([]tui.SkillInfo, error) {
	return ask[[]tui.SkillInfo](ctx, f, "Skills")
}
func (f *Far) EnableSkill(ctx context.Context, name string, on bool) error {
	return f.tell(ctx, "EnableSkill", name, on)
}
func (f *Far) Packages(ctx context.Context) ([]tui.PackageInfo, error) {
	return ask[[]tui.PackageInfo](ctx, f, "Packages")
}
func (f *Far) EnablePackage(ctx context.Context, name string, on bool) error {
	return f.tell(ctx, "EnablePackage", name, on)
}
func (f *Far) Offer(ctx context.Context, kind tui.Extension, source, name string) (tui.Offer, error) {
	return ask[tui.Offer](ctx, f, "Offer", kind, source, name)
}
func (f *Far) OfferUpdate(ctx context.Context, kind tui.Extension, name string) (tui.Offer, error) {
	return ask[tui.Offer](ctx, f, "OfferUpdate", kind, name)
}
func (f *Far) TakeOffer(ctx context.Context) error { return f.tell(ctx, "TakeOffer") }
func (f *Far) Remove(ctx context.Context, kind tui.Extension, name string) error {
	return f.tell(ctx, "Remove", kind, name)
}

func (f *Far) SetGoal(ctx context.Context, goal tui.Prompt) error {
	return f.tell(ctx, "SetGoal", goal)
}
func (f *Far) PauseGoal(ctx context.Context) error  { return f.tell(ctx, "PauseGoal") }
func (f *Far) ResumeGoal(ctx context.Context) error { return f.tell(ctx, "ResumeGoal") }
func (f *Far) ClearGoal(ctx context.Context) error  { return f.tell(ctx, "ClearGoal") }
func (f *Far) LimitGoal(ctx context.Context, limits tui.GoalLimits) error {
	return f.tell(ctx, "LimitGoal", limits)
}

func (f *Far) Providers(ctx context.Context) ([]tui.ProviderInfo, error) {
	return ask[[]tui.ProviderInfo](ctx, f, "Providers")
}
func (f *Far) AddProvider(ctx context.Context, id, key string) error {
	return f.tell(ctx, "AddProvider", id, key)
}
func (f *Far) AddServer(ctx context.Context, address, key string) (string, error) {
	return ask[string](ctx, f, "AddServer", address, key)
}
func (f *Far) RemoveProvider(ctx context.Context, id string) error {
	return f.tell(ctx, "RemoveProvider", id)
}

func (f *Far) Components(ctx context.Context) []components.Component {
	out, _ := ask[[]components.Component](ctx, f, "Components")
	return out
}
func (f *Far) SetComponent(ctx context.Context, id, key string, value any) error {
	return f.tell(ctx, "SetComponent", id, key, value)
}
func (f *Far) InstallComponent(ctx context.Context, id string) error {
	return f.tell(ctx, "InstallComponent", id)
}
func (f *Far) RemoveComponent(ctx context.Context, id string) error {
	return f.tell(ctx, "RemoveComponent", id)
}

func (f *Far) RemoteServers(ctx context.Context) []tui.RemoteServer {
	out, _ := ask[[]tui.RemoteServer](ctx, f, "RemoteServers")
	return out
}
func (f *Far) ConnectRemote(ctx context.Context, server, name string) error {
	return f.tell(ctx, "ConnectRemote", server, name)
}
func (f *Far) DisconnectRemote(ctx context.Context) error { return f.tell(ctx, "DisconnectRemote") }

func (f *Far) WebSearch() tui.SearchKeeper { return farSearch{f} }

type farSearch struct{ f *Far }

func (s farSearch) Services(ctx context.Context) (websearch.Services, error) {
	return ask[websearch.Services](ctx, s.f, "WebSearch.Services")
}
func (s farSearch) Search(ctx context.Context, a websearch.Ask) (websearch.Answer, error) {
	return ask[websearch.Answer](ctx, s.f, "WebSearch.Search", a)
}
func (s farSearch) Check(ctx context.Context, id, key string) (websearch.Answer, error) {
	return ask[websearch.Answer](ctx, s.f, "WebSearch.Check", id, key)
}
func (s farSearch) SetKey(ctx context.Context, id, key string) error {
	return s.f.tell(ctx, "WebSearch.SetKey", id, key)
}
func (s farSearch) ForgetKey(ctx context.Context, id string) error {
	return s.f.tell(ctx, "WebSearch.ForgetKey", id)
}
func (s farSearch) Move(ctx context.Context, id string, by int) error {
	return s.f.tell(ctx, "WebSearch.Move", id, by)
}
func (s farSearch) Switch(ctx context.Context, id string, on bool) error {
	return s.f.tell(ctx, "WebSearch.Switch", id, on)
}
func (s farSearch) SetAddress(ctx context.Context, id, address string) error {
	return s.f.tell(ctx, "WebSearch.SetAddress", id, address)
}
func (s farSearch) SetReader(ctx context.Context, id string) error {
	return s.f.tell(ctx, "WebSearch.SetReader", id)
}
