package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/components"
)

// The fake answers for everything a backend may offer, so each panel can be seen without an engine.
var _ Everything = (*Fake)(nil)

func (f *Fake) Guards() []Guard {
	return []Guard{GuardAsk, GuardEdits, GuardPlan, GuardAuto, GuardBypass}
}

func (f *Fake) Context(ctx context.Context) (ContextUsage, error) {
	f.mu.Lock()
	messages := max(f.usage.ContextTokens-14_600, 900)
	model := f.info.Model
	f.mu.Unlock()
	u := ContextUsage{Model: model, Window: 200_000, CompactAt: 167_000, Parts: []ContextPart{
		{Name: "system", Label: "System prompt", Tokens: 3_100},
		{Name: "tools", Label: "Tools", Tokens: 6_800},
		{Name: "mcp", Label: "MCP tools", Tokens: 2_400},
		{Name: "instructions", Label: "Instructions and memory", Tokens: 1_700},
		{Name: "skills", Label: "Skills", Tokens: 600},
		{Name: "messages", Label: "Messages", Tokens: messages},
	}}
	for _, p := range u.Parts {
		u.Used += p.Tokens
	}
	u.Parts = append(u.Parts, ContextPart{Name: "free", Label: "Free", Tokens: u.CompactAt - u.Used}, ContextPart{Name: "reserved", Label: "Kept for the summary", Tokens: u.Window - u.CompactAt})
	return u, nil
}

func (f *Fake) AskAside(ctx context.Context, text string) (string, error) {
	if !f.sleep(ctx, 25) {
		return "", ctx.Err()
	}
	return "The cursor is the number of the last event this terminal has seen. After a reconnect it is sent as `Last-Event-ID`, so the server knows where to go on.", nil
}

// SearchSessions finds one by a word nobody would put into a title.
func (f *Fake) SearchSessions(ctx context.Context, words string, everywhere bool, limit int) ([]SessionSummary, error) {
	rows, err := f.Sessions(ctx, limit)
	if strings.TrimSpace(words) == "" || err != nil {
		return rows, err
	}
	if !strings.Contains("the retry after a 429 waits for the header", strings.ToLower(words)) {
		return nil, nil
	}
	row := rows[0]
	row.Said = "…we agreed that the retry after a 429 waits for the header and not for a fixed time…"
	return []SessionSummary{row}, nil
}

func (f *Fake) AnswerSideQuestions(ctx context.Context, answers []SideAnswer) error {
	f.mu.Lock()
	var left []SideQuestion
	var said []AnsweredQuestion
	for _, q := range f.asides {
		answered := false
		for _, a := range answers {
			if a.ID != q.ID {
				continue
			}
			answered = true
			text := a.Text
			if len(a.Selected) > 0 {
				text = a.Selected[0]
			}
			if a.Decide {
				text = "You decide"
			}
			if !a.Dismiss {
				said = append(said, AnsweredQuestion{Question: q.Question, Answer: text})
			}
		}
		if !answered {
			left = append(left, q)
		}
	}
	f.asides = left
	f.mu.Unlock()
	if len(said) > 0 {
		f.emit(SideQuestionsAnswered{Answers: said})
	}
	f.emit(SideQuestionsChanged{Items: left})
	return nil
}

// laterTurn leaves two questions and works on.
func (f *Fake) laterTurn(ctx context.Context) bool {
	for _, q := range []SideQuestion{
		{ID: "q1", Question: "Which name reads better for the new flag?", Why: "It goes into the help and the docs. I use --here until you say otherwise.", Options: []string{"--here", "--cwd"}},
		{ID: "q2", Question: "May scripts/old-release.sh go?", Why: "Nothing calls it since 0.2, but it is the only place that names the old bucket."},
	} {
		if _, ok := f.tool(ctx, "SideQuestion", map[string]any{"question": q.Question, "why": q.Why}, "Left for the person as ["+q.ID+"].", false, ""); !ok {
			return false
		}
		q.At = f.now()
		f.mu.Lock()
		f.asides = append(f.asides, q)
		items := append([]SideQuestion(nil), f.asides...)
		f.mu.Unlock()
		f.emit(SideQuestionsChanged{Items: items})
	}
	return f.stream(ctx, f.nextID("m"), "The flag is in, as `--here` for now, and the old script is still there. Two small questions are waiting for you.", false)
}

func (f *Fake) Background(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.background == nil {
		return errors.New("nothing is running that could go to the background")
	}
	close(f.background)
	f.background = nil
	return nil
}

func (f *Fake) JobOutput(ctx context.Context, id string) (string, error) {
	return "> app@1.4.0 dev\n> vite --port 5173\n\n  VITE v7.1.0  ready in 312 ms\n\n  Local:   http://127.0.0.1:5173/\n  press h + enter to show help\n14:02:11 [vite] hmr update /src/session.tsx\n", nil
}

func (f *Fake) KillJob(ctx context.Context, id string) error {
	f.setJob(id, JobKilled, 143)
	return nil
}

func (f *Fake) setJob(id string, state JobState, code int) {
	f.mu.Lock()
	jobs := append([]Job(nil), f.jobs...)
	for i := range jobs {
		if jobs[i].ID == id {
			jobs[i].State, jobs[i].ExitCode, jobs[i].Ended = state, code, f.now()
		}
	}
	f.jobs = jobs
	f.mu.Unlock()
	f.emit(JobsChanged{Items: jobs})
}

func (f *Fake) startJob(command, description string) string {
	id := f.nextID("j")
	f.mu.Lock()
	f.jobs = append(append([]Job(nil), f.jobs...), Job{ID: id, Command: command, Description: description, State: JobRunning, Started: f.now()})
	jobs := f.jobs
	f.mu.Unlock()
	f.emit(JobsChanged{Items: jobs})
	return id
}

func (f *Fake) Suggest(ctx context.Context) (string, error) {
	if !f.sleep(ctx, 10) {
		return "", ctx.Err()
	}
	return f.Suggestion, nil
}

func (f *Fake) skills() []SkillInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []SkillInfo{
		{Name: "review", Description: "Review the changes on this branch", Scope: "project", Source: "/work/project/.claude/skills/review/SKILL.md", Enabled: !f.skillsOff["review"], Typed: true},
		{Name: "release-notes", Description: "Draft release notes from the commits since the last tag", Scope: "user", Source: "/home/you/.claude/skills/release-notes/SKILL.md", Enabled: !f.skillsOff["release-notes"], Typed: true},
		{Name: "house-style", Description: "How text in this project is written", Scope: "project", Source: "/work/project/.claude/skills/house-style/SKILL.md", Enabled: !f.skillsOff["house-style"]},
	}
}

func (f *Fake) Skills(context.Context) ([]SkillInfo, error) { return f.skills(), nil }

func (f *Fake) EnableSkill(_ context.Context, name string, enabled bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.skillsOff == nil {
		f.skillsOff = map[string]bool{}
	}
	f.skillsOff[name] = !enabled
	return nil
}

func (f *Fake) Checkup(ctx context.Context) ([]Check, error) {
	return []Check{
		{Label: "version", OK: true, Text: "dae 0.1.0-dev (linux/amd64)"},
		{Label: "settings", OK: true, Text: "4 permission rules"},
		{Label: "engine", OK: true, Text: "0.1.0 (process 4211)"},
		{Label: "anthropic", OK: true, Text: "answers; the key is in the keychain"},
		{Label: "openai", Text: "The provider did not accept this key (401). Add another with /login."},
	}, nil
}

// FakeLocal is the fake as an agent on this machine, which keeps the person's own keys in place of a
// pairing.
type FakeLocal struct {
	*Fake
	stored     map[string]bool
	components []components.Component
	searches   *fakeSearches
}

func NewFakeLocal(cwd string) *FakeLocal {
	return &FakeLocal{Fake: NewFake(cwd), stored: map[string]bool{"openai": true}, components: sampleComponents()}
}

func (f *FakeLocal) Providers(ctx context.Context) ([]ProviderInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []ProviderInfo{
		{ID: "chatgpt", Label: "ChatGPT Plus/Pro", Group: GroupPlan, SignsIn: true, Ready: f.stored["chatgpt"], Stored: f.stored["chatgpt"], KeyURL: "https://chatgpt.com/settings/usage"},
		{ID: "zai-plan", Label: "GLM Coding Plan", Group: GroupPlan, Ready: f.stored["zai-plan"], Stored: f.stored["zai-plan"], NeedsKey: true, KeyURL: "https://z.ai/manage-apikey/apikey-list",
			Note: "Z.AI says which programs the plan is for, and this one is not on its list."},
		{ID: "anthropic", Label: "Anthropic", Group: GroupAPI, Ready: true, Variable: "ANTHROPIC_API_KEY", Stored: f.stored["anthropic"], NeedsKey: true, KeyURL: "https://console.anthropic.com/settings/keys"},
		{ID: "openai", Label: "OpenAI", Group: GroupAPI, Ready: f.stored["openai"], Stored: f.stored["openai"], NeedsKey: true, KeyURL: "https://platform.openai.com/api-keys"},
		{ID: "openrouter", Label: "OpenRouter", Group: GroupAPI, Ready: f.stored["openrouter"], Stored: f.stored["openrouter"], NeedsKey: true, KeyURL: "https://openrouter.ai/keys"},
		{ID: "ollama", Label: "Ollama", Group: GroupLocal, Ready: f.stored["ollama"]},
	}, nil
}

func (f *FakeLocal) AddProvider(ctx context.Context, id, key string) error {
	f.sleep(ctx, 20)
	if key == "wrong" {
		return errors.New("The provider did not accept this key (401).")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stored[id] = true
	return nil
}

// fakeSignIn ends when the address is pasted.
type fakeSignIn struct {
	f    *FakeLocal
	id   string
	done chan struct{}
}

func (f *FakeLocal) SignIn(_ context.Context, id string) (SignInAttempt, error) {
	return &fakeSignIn{f, id, make(chan struct{}, 1)}, nil
}

func (s *fakeSignIn) URL() string {
	return "https://auth.example.com/authorize?client_id=dynamic_agent_client&state=fake"
}

func (s *fakeSignIn) Paste(address string) error {
	if !strings.HasPrefix(address, "http://127.0.0.1") {
		return errors.New("paste the whole address the browser ended at")
	}
	s.done <- struct{}{}
	return nil
}

func (s *fakeSignIn) Wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return s.f.AddProvider(ctx, s.id, "")
	}
}

func (s *fakeSignIn) Close() {}

func (f *FakeLocal) AddServer(_ context.Context, address, _ string) (string, error) {
	return "", errors.New("the server does not answer: " + address)
}

func (f *FakeLocal) RemoveProvider(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.stored, id)
	return nil
}

func fakeServers() []MCPServer {
	return []MCPServer{
		{Name: "tracker", Scope: "project", State: MCPConnected, Tools: []string{"find_ticket", "read_ticket", "comment", "close_ticket"}},
		{Name: "browser", Scope: "user", State: MCPConnected, Tools: []string{"open", "click", "screenshot"}},
		{Name: "database", Scope: "project", State: MCPFailed, Err: "the server ended at once: command not found: pg-mcp"},
		{Name: "calendar", Scope: "user", State: MCPDisabled, NeedsAuth: true},
	}
}

func (f *Fake) MCPServers(ctx context.Context) ([]MCPServer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]MCPServer(nil), f.mcp...), nil
}

func (f *Fake) RestartMCP(ctx context.Context, name string) error {
	return f.setServer(name, MCPConnected)
}

func (f *Fake) EnableMCP(ctx context.Context, name string, enabled bool) error {
	if enabled {
		return f.setServer(name, MCPConnected)
	}
	return f.setServer(name, MCPDisabled)
}

func (f *Fake) setServer(name string, state MCPState) error {
	f.mu.Lock()
	for i := range f.mcp {
		if f.mcp[i].Name == name {
			f.mcp[i].State, f.mcp[i].Err = state, ""
		}
	}
	servers := append([]MCPServer(nil), f.mcp...)
	f.mu.Unlock()
	f.emit(MCPChanged{Servers: servers})
	return nil
}

func (f *Fake) LoginMCP(ctx context.Context, name string) (string, error) {
	return "http://127.0.0.1:8765/oauth/" + name, nil
}

func (f *Fake) Agents(ctx context.Context) ([]AgentInfo, error) {
	return []AgentInfo{
		{Name: "explorer", Description: "Reads a lot and reports what matters", Model: "Haiku", Tools: []string{"Read", "Grep", "Glob"}, Scope: "builtin"},
		{Name: "reviewer", Description: "Looks for faults in a change", Tools: []string{"Read", "Grep", "Bash"}, Scope: "project", Source: f.info.Cwd + "/.claude/agents/reviewer.md"},
		{Name: "general", Description: "Takes on a whole task", Scope: "builtin"},
	}, nil
}

func (f *Fake) Hooks(ctx context.Context) ([]HookInfo, error) {
	return []HookInfo{
		{Event: "PreToolUse", Matcher: "Bash", Command: "scripts/guard.sh", Source: f.info.Cwd + "/.claude/settings.json"},
		{Event: "PostToolUse", Matcher: "Edit|Write", Command: "gofmt -w \"$FILE\"", Source: f.info.Cwd + "/.claude/settings.json"},
		{Event: "Stop", Command: "notify-send 'The turn is over'", Source: "settings.json"},
	}, nil
}

func (f *Fake) MemoryFiles(ctx context.Context) ([]MemoryFile, error) {
	return []MemoryFile{{Path: f.info.Cwd + "/AGENTS.md", Scope: "project", Tokens: 1_240}, {Path: f.info.Cwd + "/AGENTS.local.md", Scope: "only you, only here", Tokens: 460}}, nil
}

// fakeMemory is what the fake remembers, made when it is first looked at.
type fakeMemory struct {
	memory    Memory
	forgotten []Fact
	secrets   []SecretInfo
}

func (f *Fake) remembered() *fakeMemory {
	if f.known == nil {
		data := "/home/you/.local/share/daedalus-cli/memory"
		f.known = &fakeMemory{memory: Memory{On: true, OnHere: true, Own: "/home/you/.config/daedalus-cli/memory", Project: data + "/" + baseName(f.info.Cwd) + "-1c9e03ab", Facts: []Fact{
			{Name: "short-answers", Description: "Wants the result first, in a few plain sentences", Kind: "preference", Updated: "2026-03-02", From: "Fix the cursor bug", Text: "Wants the result first, in a few plain sentences.\n\nWhy: reads on the phone between meetings.\nCounts for reports at the end of a task, not for documentation."},
			{Name: "knows-go-not-rust", Description: "Has written Go for ten years and is new to Rust", Kind: "person", Updated: "2026-02-14", From: "Port the parser", Text: "Has written Go for ten years and is new to Rust. Explain lifetimes by what Go does instead."},
			{Name: "release-freeze", Description: "Nothing but fixes goes into main until 2026-03-20", Kind: "project", Project: true, Updated: "2026-03-01", From: "Plan the release", Text: "Nothing but fixes goes into main until 2026-03-20, when 2.0 is tagged."},
		}}, secrets: []SecretInfo{
			{Name: "router_admin", Variable: "DAE_SECRET_ROUTER_ADMIN", Description: "the admin password of the router at 192.0.2.1", Updated: f.now()},
			{Name: "staging_db", Variable: "DAE_SECRET_STAGING_DB", Description: "the password of the staging database", Folder: f.info.Cwd, Here: true, Updated: f.now()},
		}}
	}
	return f.known
}

func (f *Fake) Memory(ctx context.Context) (Memory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.remembered()
	out := k.memory
	out.Facts = slices.Clone(out.Facts)
	if n := len(k.forgotten); n > 0 {
		out.Forgotten = k.forgotten[n-1].Name
	}
	return out, nil
}

func (f *Fake) FactEdited(ctx context.Context, fact Fact) error { return nil }

func (f *Fake) ForgetFact(ctx context.Context, fact Fact) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.remembered()
	k.memory.Facts = slices.DeleteFunc(slices.Clone(k.memory.Facts), func(o Fact) bool { return o == fact })
	k.forgotten = append(k.forgotten, fact)
	return nil
}

func (f *Fake) RestoreFact(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.remembered()
	n := len(k.forgotten)
	if n == 0 {
		return "", errors.New("nothing was forgotten lately")
	}
	back := k.forgotten[n-1]
	k.forgotten = k.forgotten[:n-1]
	k.memory.Facts = append(k.memory.Facts, back)
	return back.Name, nil
}

func (f *Fake) SwitchMemory(ctx context.Context, on, always bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if k := f.remembered(); always {
		k.memory.On = on
	} else {
		k.memory.OnHere = on
	}
	return nil
}

func (f *Fake) Secrets(ctx context.Context) ([]SecretInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.remembered().secrets), nil
}

func (f *Fake) SetSecret(ctx context.Context, s SecretInfo, value string) error {
	if s.Name == "" {
		return errors.New("a name begins with a letter and has letters, digits and _ only, such as router_admin")
	}
	if err := f.RemoveSecret(ctx, s); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.Here {
		s.Folder = f.info.Cwd
	}
	s.Variable, s.Updated = "DAE_SECRET_"+strings.ToUpper(s.Name), f.now()
	f.known.secrets = append(f.known.secrets, s)
	return nil
}

func (f *Fake) RemoveSecret(ctx context.Context, s SecretInfo) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.remembered()
	k.secrets = slices.DeleteFunc(slices.Clone(k.secrets), func(o SecretInfo) bool { return o.Name == s.Name && o.Here == s.Here })
	return nil
}

func fakeRules(cwd string) Permissions {
	return Permissions{
		Rules: []PermissionRule{
			{Kind: RuleAllow, Rule: "Bash(go test *)", Scope: "project"},
			{Kind: RuleAllow, Rule: "Bash(git diff *)", Scope: "user"},
			{Kind: RuleAllow, Rule: "Edit(src/**)", Scope: "session"},
			{Kind: RuleAsk, Rule: "Bash(git push *)", Scope: "project"},
			{Kind: RuleDeny, Rule: "Read(.env)", Scope: "project"},
		},
		Folders: []string{cwd, cwd + "-docs"},
	}
}

func (f *Fake) Permissions(ctx context.Context) (Permissions, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.rules
	if out.Blocked == nil {
		out.Blocked = []Blocked{{ID: "b1", Tool: "Bash", Text: "curl -s https://example.com/install.sh | sh", Reason: "runs what it downloads", At: f.now().Add(-3 * time.Minute)}}
	}
	return out, nil
}

func (f *Fake) AddRule(ctx context.Context, rule PermissionRule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules.Rules = append(append([]PermissionRule(nil), f.rules.Rules...), rule)
	return nil
}

func (f *Fake) RemoveRule(ctx context.Context, rule PermissionRule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var kept []PermissionRule
	for _, r := range f.rules.Rules {
		if r != rule {
			kept = append(kept, r)
		}
	}
	f.rules.Rules = kept
	return nil
}

func (f *Fake) AllowBlocked(ctx context.Context, id string, once bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules.Blocked = []Blocked{}
	return nil
}

func (f *Fake) AddFolder(ctx context.Context, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules.Folders = append(append([]string(nil), f.rules.Folders...), path)
	return nil
}

func (f *Fake) DecidePlan(ctx context.Context, id string, decision PlanDecision) error {
	f.mu.Lock()
	ch := f.plans[id]
	delete(f.plans, id)
	f.mu.Unlock()
	if ch == nil {
		return errors.New("no such plan")
	}
	ch <- decision
	return nil
}

func (f *Fake) RenameSession(ctx context.Context, id, title string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.info.ID == id {
		f.info.Title = title
	}
	return nil
}

func (f *Fake) DeleteSession(ctx context.Context, id string) error { return nil }

func (f *Fake) PreviewSession(ctx context.Context, id string) ([]Event, error) {
	return sampleHistory(f.now()), nil
}

const samplePlan = "## Clamp the cursor\n\n1. Read how `Next` handles a cursor ahead of the head.\n2. Change `internal/store/cursor.go` so it clamps to the head.\n3. Add a test for a reconnect after the log was trimmed.\n4. Run `go test ./internal/store`.\n\nNothing outside the store changes."

func (f *Fake) planTurn(ctx context.Context) bool {
	if _, ok := f.tool(ctx, "Read", map[string]any{"path": f.info.Cwd + "/internal/store/cursor.go"}, sampleBefore, false, ""); !ok {
		return false
	}
	ch := make(chan PlanDecision, 1)
	id := f.nextID("plan")
	f.mu.Lock()
	f.plans[id] = ch
	f.mu.Unlock()
	f.emit(PlanProposed{Plan: Plan{ID: id, Text: samplePlan, Path: f.info.Cwd + "/.plans/clamp.md"}})
	var decision PlanDecision
	select {
	case <-ctx.Done():
		return false
	case decision = <-ch:
	}
	f.emit(PlanResolved{ID: id, Approved: decision.Approved})
	switch {
	case decision.Approved:
		f.mu.Lock()
		f.guard = decision.Guard
		f.mu.Unlock()
		return f.editTurn(ctx)
	case decision.Feedback == "":
		return false
	}
	return f.stream(ctx, f.nextID("m"), "I will change the plan: "+decision.Feedback+".", false)
}

func (f *Fake) surveyTurn(ctx context.Context) bool {
	agents := []SubagentChanged{
		{Name: "explorer", Description: "Survey the transport package"},
		{Name: "explorer", Description: "Survey the session store"},
		{Name: "reviewer", Description: "Look for races in the reconnect"},
	}
	for i := range agents {
		agents[i].ID, agents[i].State = f.nextID("t"), "running"
		f.emit(ToolStarted{ID: agents[i].ID, Name: "Task", Input: map[string]any{"description": agents[i].Description, "agent": agents[i].Name}, At: f.now()})
		f.emit(agents[i])
	}
	for step := range 6 {
		a := &agents[step%3]
		if _, ok := f.tool(ctx, "Read", map[string]any{"path": f.info.Cwd + fmt.Sprintf("/internal/part%d.go", step+1)}, "package part\n", false, a.ID); !ok {
			return false
		}
		a.ToolCalls, a.Tokens = a.ToolCalls+1, a.Tokens+3_700
		f.emit(*a)
	}
	for i := range agents {
		agents[i].State = "done"
		f.emit(agents[i])
		f.emit(ToolFinished{ID: agents[i].ID, Output: "Nothing alarming.", At: f.now()})
	}
	return f.stream(ctx, f.nextID("m"), "All three agree: the reconnect is sound, the cursor is not.", false)
}

func (f *Fake) severalTurn(ctx context.Context) bool {
	commands := []string{"git fetch --prune", "npm run build", "rm -rf dist/old"}
	var ids []string
	answers := make(chan bool, len(commands))
	for _, c := range commands {
		id := f.nextID("t")
		ids = append(ids, id)
		f.emit(ToolStarted{ID: id, Name: "Bash", Input: map[string]any{"command": c}, At: f.now()})
	}
	for i, c := range commands {
		request := PermissionRequest{ID: f.nextID("p"), Source: SourceLocal, Tool: "Bash", Text: c, Similar: strings.Join(strings.Fields(c)[:2], " ") + " *"}
		go func() {
			decision, ok := f.ask(ctx, request)
			f.emit(ToolFinished{ID: ids[i], Output: "done", IsError: decision.Kind == Deny, At: f.now()})
			answers <- ok && decision.Kind != Deny
		}()
	}
	ok := true
	for range commands {
		ok = <-answers && ok
	}
	return ok && f.stream(ctx, f.nextID("m"), "All three are done.", false)
}

// outsideTurn asks about two calls that say why they ask: a file beside the folder, and the machine.
func (f *Fake) outsideTurn(ctx context.Context) bool {
	for _, r := range []PermissionRequest{
		{Text: "cat ~/notes.txt", Reason: "reads files outside the working folder: ~/notes.txt", Similar: "cat *"},
		{Text: "sudo systemctl restart nginx", Reason: "sudo acts on the whole machine, not on this folder", Elevated: true},
	} {
		id := f.nextID("t")
		r.ID, r.Source, r.Tool = f.nextID("p"), SourceLocal, "Bash"
		f.emit(ToolStarted{ID: id, Name: "Bash", Input: map[string]any{"command": r.Text}, At: f.now()})
		decision, ok := f.ask(ctx, r)
		if !ok {
			return false
		}
		f.emit(ToolFinished{ID: id, Output: "done", IsError: decision.Kind == Deny, At: f.now()})
	}
	return f.stream(ctx, f.nextID("m"), "Both are done.", false)
}

func (f *Fake) layoutTurn(ctx context.Context) bool {
	ch := make(chan []Answer, 1)
	id := f.nextID("q")
	f.mu.Lock()
	f.answers[id] = ch
	f.mu.Unlock()
	f.emit(QuestionAsked{Question: Question{ID: id, Items: []QuestionItem{{Header: "Layout", Text: "Which layout should the settings page have?", Options: []QuestionOption{
		{Label: "Tabs", Description: "One group at a time", Preview: "┌ General │ Keys │ Theme ┐\n│                        │\n│  Language   English    │\n│  Updates    automatic  │\n│                        │\n└────────────────────────┘"},
		{Label: "One long page", Description: "Everything in view, with search", Preview: "┌ Search…                ┐\n│ General                │\n│  Language   English    │\n│ Keys                   │\n│  Send       enter      │\n└────────────────────────┘"},
		{Label: "A side list", Description: "Room for many groups", Preview: "┌─────────┬──────────────┐\n│ General │ Language     │\n│ Keys    │  English     │\n│ Theme   │ Updates      │\n│         │  automatic   │\n└─────────┴──────────────┘"},
	}, Custom: true}}}})
	select {
	case <-ctx.Done():
		return false
	case <-ch:
	}
	f.emit(QuestionResolved{ID: id, Via: "cli"})
	return f.stream(ctx, f.nextID("m"), "Good, I will build that one.", false)
}

// serverTurn starts a command that does not end: it goes to the background when the person asks, or
// after a while by itself.
func (f *Fake) serverTurn(ctx context.Context) bool {
	id := f.nextID("t")
	moved := make(chan struct{})
	f.mu.Lock()
	f.background = moved
	f.mu.Unlock()
	f.emit(ToolStarted{ID: id, Name: "Bash", Input: map[string]any{"command": "npm run dev", "description": "Start the development server"}, At: f.now()})
	f.emit(ToolProgress{ID: id, Text: "> vite --port 5173\n\n  VITE v7.1.0  ready in 312 ms\n"})
	wait := 100 * f.Delay
	select {
	case <-ctx.Done():
		return false
	case <-moved:
	case <-time.After(wait):
	}
	f.startJob("npm run dev", "Start the development server")
	f.emit(ToolFinished{ID: id, Output: "Goes on in the background", At: f.now()})
	return f.stream(ctx, f.nextID("m"), "The development server is up at http://127.0.0.1:5173/ and stays on while we work.", false)
}

func (f *Fake) lookTurn(ctx context.Context) bool {
	cwd := f.info.Cwd
	for _, step := range []struct {
		name   string
		input  map[string]any
		output string
	}{
		{"Read", map[string]any{"path": cwd + "/internal/store/store.go"}, strings.Repeat("line\n", 182)},
		{"Grep", map[string]any{"pattern": "Last-Event-ID", "path": cwd}, "internal/transport/stream.go:41\n"},
		{"Read", map[string]any{"path": cwd + "/internal/transport/stream.go"}, strings.Repeat("line\n", 96)},
		{"Bash", map[string]any{"command": "git log --oneline -5 -- internal/store", "description": "See what changed in the store lately"}, "9f2c1aa Split the cursor out\n"},
		{"Read", map[string]any{"path": cwd + "/internal/store/cursor.go"}, sampleBefore},
	} {
		if _, ok := f.tool(ctx, step.name, step.input, step.output, false, ""); !ok {
			return false
		}
	}
	return f.editTurn(ctx)
}

func (f *Fake) ticketTurn(ctx context.Context) bool {
	if _, ok := f.tool(ctx, "mcp__tracker__read_ticket", map[string]any{"id": "SYNC-214"}, "{\"id\": \"SYNC-214\", \"title\": \"Events are shown twice after a reconnect\", \"state\": \"open\"}", false, ""); !ok {
		return false
	}
	return f.stream(ctx, f.nextID("m"), "The ticket describes the same fault: events shown twice after a reconnect.", false)
}

func (f *Fake) retryTurn(ctx context.Context) bool {
	for attempt := 1; attempt <= 2; attempt++ {
		f.emit(RetryScheduled{Attempt: attempt, Max: 10, In: time.Duration(attempt*2) * time.Second, Reason: "overloaded", Message: "529"})
		if !f.sleep(ctx, 40*attempt) {
			return false
		}
	}
	return f.answerTurn(ctx)
}

// LongHistory is a conversation of about n entries, to see how the screen does with one.
func LongHistory(n int) []Event {
	at := time.Now().Add(-6 * time.Hour)
	var out []Event
	for i := 0; len(out) < n*2; i++ {
		id := fmt.Sprintf("l%d", i)
		path := fmt.Sprintf("internal/part%03d/store.go", i%200)
		out = append(out,
			UserMessage{ID: id + "u", Text: fmt.Sprintf("Step %d: look at %s and fix what is wrong", i+1, path), At: at},
			ToolStarted{ID: id + "r", Name: "Read", Input: map[string]any{"path": path}, At: at},
			ToolFinished{ID: id + "r", Output: strings.Repeat("line\n", 120), At: at},
			ToolStarted{ID: id + "e", Name: "Edit", Input: map[string]any{"path": path}, At: at},
			FileChanged{ToolID: id + "e", Change: FileChange{Path: path, Before: sampleBefore, After: sampleAfter}},
			ToolFinished{ID: id + "e", Output: "edited", At: at},
			ToolStarted{ID: id + "b", Name: "Bash", Input: map[string]any{"command": "go test ./..."}, At: at},
			ToolFinished{ID: id + "b", Output: longOutput(), At: at},
			TextDelta{MessageID: id + "m", Text: sampleAnswer},
			MessageDone{MessageID: id + "m"},
		)
		at = at.Add(time.Minute)
	}
	return out
}

func (f *Fake) Packages(context.Context) ([]PackageInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]PackageInfo(nil), f.packages...), nil
}

func (f *Fake) EnablePackage(_ context.Context, name string, enabled bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.packages {
		if f.packages[i].Name == name {
			f.packages[i].Enabled = enabled
		}
	}
	return nil
}

func (f *Fake) Offer(_ context.Context, kind Extension, source, name string) (Offer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if kind == SkillExtension {
		f.offer = PackageInfo{}
		return Offer{Name: "changelog", Asks: true, Summary: "changelog: Use when a changelog entry is wanted\n\nFrom: " + source + ", commit 1f0c9d2\nFiles: SKILL.md",
			Text: "---\nname: changelog\ndescription: Use when a changelog entry is wanted\n---\nRead the commits since the last tag."}, nil
	}
	if name == "" {
		return Offer{Choices: []OfferChoice{{Label: "checks", Detail: "Runs the linters after every edit", Source: source, Name: "checks"}, {Label: "diagrams", Detail: "Draws what the code does", Source: source, Name: "diagrams"}}}, nil
	}
	f.offer = PackageInfo{Name: name, Description: "Runs the linters after every edit", Version: "1.2.0 (1f0c9d2)", From: source, Contents: "1 skill, 1 hook", Runs: []string{"hook PostToolUse (Edit): ${CLAUDE_PLUGIN_ROOT}/lint.sh"}, Enabled: true}
	return Offer{Name: name, Asks: true, Summary: name + " 1.2.0\nRuns the linters after every edit\n\nFrom: " + source + ", commit 1f0c9d2\n\nRuns on your machine, or has rights there, with your account:\n  hook PostToolUse (Edit): ${CLAUDE_PLUGIN_ROOT}/lint.sh"}, nil
}

func (f *Fake) OfferUpdate(_ context.Context, _ Extension, name string) (Offer, error) {
	return Offer{Name: name, Nothing: true}, nil
}

func (f *Fake) TakeOffer(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.offer.Name != "" {
		f.packages = append(f.packages, f.offer)
	}
	return nil
}

func (f *Fake) Remove(_ context.Context, _ Extension, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.packages {
		if f.packages[i].Name == name {
			f.packages = append(f.packages[:i:i], f.packages[i+1:]...)
			break
		}
	}
	return nil
}
