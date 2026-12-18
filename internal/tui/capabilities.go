package tui

import (
	"context"
	"time"
)

// What a backend may offer beyond Backend. Each interface is one thing the screen can show or do, and
// a backend implements those it has an answer for: the screen asks with a type assertion and leaves
// out the command, the row or the key of one that is missing. That is why they are not part of Backend:
// a conversation whose agent lives on a server has no local hooks to list, and a command that opens an
// empty panel is worse than one that is not there.

// Everything is the whole set. The local engine's backend and the fake implement it; naming it lets
// each say so at compile time.
type Everything interface {
	Backend
	ContextSource
	SideAsker
	SideQuestionKeeper
	JobKeeper
	MCPKeeper
	AgentLister
	HookLister
	MemoryLister
	MemoryKeeper
	SecretKeeper
	RuleKeeper
	PlanReviewer
	SessionKeeper
	SessionSearcher
	GuardLister
	Doctor
	SkillKeeper
	Extender
	Suggester
	GoalKeeper
}

// Doctor answers /doctor: whether what a conversation needs is there, each part with what is wrong.
type Doctor interface {
	Checkup(ctx context.Context) ([]Check, error)
}

// Check is one part that was looked at. Text is what was found, or what is wrong when OK is false.
type Check struct {
	Label string
	OK    bool
	Text  string
}

// Unpairer forgets the pairing of this machine with a Daedalus server, which /logout offers beside the
// keys of a ProviderKeeper.
type Unpairer interface {
	// PairedWith is the server's address, empty when there is no pairing.
	PairedWith() string
	Unpair(ctx context.Context) error
}

// ContextSource answers /context: what fills the window, by part.
type ContextSource interface {
	Context(ctx context.Context) (ContextUsage, error)
}

// SideAsker answers /btw: a question about the conversation that does not become part of it. It may
// be asked while a turn runs.
type SideAsker interface {
	AskAside(ctx context.Context, text string) (string, error)
}

// JobKeeper holds the commands that run in the background. Their state arrives as JobsChanged.
type JobKeeper interface {
	// Background moves what runs in the foreground (the agent's command, or one typed with `!`) to the
	// background, where it keeps running while the turn goes on. An error means nothing could be moved.
	Background(ctx context.Context) error
	// JobOutput is the end of what a job has printed.
	JobOutput(ctx context.Context, id string) (string, error)
	KillJob(ctx context.Context, id string) error
}

// MCPKeeper manages the MCP servers. Changes of their state also arrive as MCPChanged.
type MCPKeeper interface {
	MCPServers(ctx context.Context) ([]MCPServer, error)
	RestartMCP(ctx context.Context, name string) error
	EnableMCP(ctx context.Context, name string, enabled bool) error
	// LoginMCP starts a server's sign-in and returns the address to open, empty when the backend has
	// opened the browser itself.
	LoginMCP(ctx context.Context, name string) (string, error)
}

// Suggester predicts the prompt that comes next, after a turn. The text is empty when none is likely
// or when finding one would cost too much.
type Suggester interface {
	Suggest(ctx context.Context) (string, error)
}

// SkillKeeper lists every skill, and switches one off and on: one of the project for this folder, any
// other everywhere.
type SkillKeeper interface {
	Skills(ctx context.Context) ([]SkillInfo, error)
	EnableSkill(ctx context.Context, name string, enabled bool) error
}

// SkillInfo is one skill. One with Typed false is the model's alone to start.
type SkillInfo struct {
	Name        string
	Description string
	Scope       string
	Source      string
	Enabled     bool
	Typed       bool
	// Package is the one that brought it. From says where any other came from, with its version.
	Package, From string
	// Edited was changed since it was installed. Updates and Removes say what can be done with it.
	Edited, Updates, Removes bool
}

// AgentLister lists the agents a subagent can be started as.
type AgentLister interface {
	Agents(ctx context.Context) ([]AgentInfo, error)
}

// HookLister lists the hooks that are loaded.
type HookLister interface {
	Hooks(ctx context.Context) ([]HookInfo, error)
}

// MemoryLister lists the instruction and memory files in the prompt.
type MemoryLister interface {
	MemoryFiles(ctx context.Context) ([]MemoryFile, error)
}

// RuleKeeper holds the permission rules.
type RuleKeeper interface {
	Permissions(ctx context.Context) (Permissions, error)
	AddRule(ctx context.Context, rule PermissionRule) error
	RemoveRule(ctx context.Context, rule PermissionRule) error
	// AllowBlocked allows what was refused, named by Blocked.ID; once limits it to one more try.
	AllowBlocked(ctx context.Context, id string, once bool) error
	// AddFolder lets the agent work in another folder besides the session's.
	AddFolder(ctx context.Context, path string) error
}

// PlanReviewer answers a PlanProposed event.
type PlanReviewer interface {
	DecidePlan(ctx context.Context, id string, decision PlanDecision) error
}

// SessionKeeper manages saved sessions.
type SessionKeeper interface {
	RenameSession(ctx context.Context, id, title string) error
	DeleteSession(ctx context.Context, id string) error
	// PreviewSession is a saved session's history, for the resume picker's preview.
	PreviewSession(ctx context.Context, id string) ([]Event, error)
}

// SessionSearcher finds saved sessions by what was said and done in them, newest first. Empty words
// list the latest; everywhere takes those of every folder.
type SessionSearcher interface {
	SearchSessions(ctx context.Context, words string, everywhere bool, limit int) ([]SessionSummary, error)
}

// GuardLister names the guards Shift+Tab cycles through, in order. Without it they are ask, auto and
// plan.
type GuardLister interface {
	Guards() []Guard
}

// ContextUsage is what fills the context window.
type ContextUsage struct {
	Model string
	Used  int
	// Window is the model's limit, CompactAt where the conversation is summarised by itself (zero when
	// it is not).
	Window    int
	CompactAt int
	Parts     []ContextPart
}

// ContextPart is one part of the context. Name is one of system, tools, mcp, instructions, skills,
// agents, messages, reserved and free; the screen gives each a colour and draws the last two apart.
type ContextPart struct {
	Name   string
	Label  string
	Tokens int
}

// JobState is where a background job stands.
type JobState string

const (
	JobRunning JobState = "running"
	JobExited  JobState = "exited"
	JobFailed  JobState = "failed"
	JobKilled  JobState = "killed"
)

// Job is a command running, or that ran, in the background.
type Job struct {
	ID          string
	Command     string
	Description string
	State       JobState
	ExitCode    int
	Started     time.Time
	Ended       time.Time
}

// MCPState is where an MCP server stands.
type MCPState string

const (
	MCPConnected  MCPState = "connected"
	MCPConnecting MCPState = "connecting"
	MCPFailed     MCPState = "failed"
	MCPDisabled   MCPState = "disabled"
)

// MCPServer is one configured MCP server.
type MCPServer struct {
	Name string
	// Scope says which file it comes from: user or project.
	Scope string
	State MCPState
	// Tools are the names of its tools, without the server's prefix.
	Tools     []string
	Err       string
	NeedsAuth bool
}

// AgentInfo is an agent definition.
type AgentInfo struct {
	Name        string
	Description string
	Model       string
	// Tools is what it may use; empty is everything.
	Tools  []string
	Scope  string
	Source string
}

// HookInfo is one hook.
type HookInfo struct {
	Event   string
	Matcher string
	Command string
	Source  string
}

// MemoryFile is one file of instructions or memory in the prompt.
type MemoryFile struct {
	Path   string
	Scope  string
	Tokens int
}

// RuleKind is what a permission rule does.
type RuleKind string

const (
	RuleAllow RuleKind = "allow"
	RuleAsk   RuleKind = "ask"
	RuleDeny  RuleKind = "deny"
)

// PermissionRule is one rule, e.g. `Bash(npm test *)`, and the settings it is kept in.
type PermissionRule struct {
	Kind RuleKind
	Rule string
	// Scope is user, project, local or session.
	Scope string
}

// Blocked is something that was refused lately without the person being asked.
type Blocked struct {
	ID     string
	Tool   string
	Text   string
	Reason string
	At     time.Time
}

// Permissions is what /permissions shows.
type Permissions struct {
	Rules   []PermissionRule
	Blocked []Blocked
	// Folders are those the agent may work in, the session's own first.
	Folders []string
}

// Plan is what the agent proposes to do, waiting for the person.
type Plan struct {
	ID   string
	Text string
	// Path is the file the plan was written to, if it was: Ctrl+G opens it.
	Path string
}

// PlanDecision answers a plan. Approved starts the work under Guard; otherwise Feedback says what to
// change, and an empty one means the person closed the question and the turn ends.
type PlanDecision struct {
	Approved bool
	Guard    Guard
	Feedback string
}

// PlanProposed is a plan waiting for the person.
type PlanProposed struct{ Plan Plan }

// PlanResolved closes a plan, answered here or elsewhere.
type PlanResolved struct {
	ID       string
	Approved bool
}

// MessageDiscarded takes a reply back: it was cut off and is being asked for again.
type MessageDiscarded struct{ MessageID string }

// RetryScheduled is a model request that failed and will be sent again.
type RetryScheduled struct {
	Attempt int
	Max     int
	In      time.Duration
	// Reason is the protocol's word for it (overloaded, rate_limited), Message the provider's.
	Reason  string
	Message string
}

// HookRan is a hook that has finished. Outcome is what it did: "ok", "blocked" or "failed".
type HookRan struct {
	Event   string
	Command string
	Outcome string
	Message string
}

// JobsChanged replaces the list of background jobs, running and lately ended.
type JobsChanged struct{ Items []Job }

// MCPChanged replaces the list of MCP servers.
type MCPChanged struct{ Servers []MCPServer }

func (PlanProposed) isEvent()     {}
func (PlanResolved) isEvent()     {}
func (MessageDiscarded) isEvent() {}
func (RetryScheduled) isEvent()   {}
func (HookRan) isEvent()          {}
func (JobsChanged) isEvent()      {}
func (MCPChanged) isEvent()       {}
