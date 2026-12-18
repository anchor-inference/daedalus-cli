package engine

import "encoding/json"

// Protocol is the version both sides must have.
const Protocol = 1

type Initialize struct {
	Protocol    int               `json:"protocol"`
	Client      ClientInfo        `json:"client"`
	ConfigDir   string            `json:"config_dir"`
	DataDir     string            `json:"data_dir"`
	LogFile     string            `json:"log_file,omitempty"`
	Credentials map[string]string `json:"credentials"`
}

// ClientInfo is who holds the sessions this engine opens: another process that wants one of them is
// told the name and the pid.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Pid     int    `json:"pid"`
}

type Initialized struct {
	Protocol int `json:"protocol"`
	Engine   struct {
		Version     string `json:"version"`
		CoreVersion string `json:"core_version"`
	} `json:"engine"`
}

type Provider struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Wire       string `json:"wire"`
	Configured bool   `json:"configured"`
	Env        string `json:"env"`
	KeyURL     string `json:"key_url"`
	// Group is how it is paid: "plan", "api" or "local".
	Group string `json:"group"`
	// SignIn is the way to sign in where no key is typed: "chatgpt".
	SignIn string `json:"sign_in"`
	// Note is what a person should know before they choose it.
	Note string `json:"note"`
}

type ProviderCheck struct {
	OK bool `json:"ok"`
	// Models is how many it offers; nil when it does not say.
	Models *int `json:"models"`
	// Error is the problem as a failed turn has it.
	Error *Problem `json:"error"`
}

type Model struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	Provider        string   `json:"provider"`
	ContextWindow   int      `json:"context_window"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	Efforts         []string `json:"efforts"`
	DefaultEffort   string   `json:"default_effort"`
	Images          bool     `json:"images"`
	Price           *Price   `json:"price"`
	// Plan is true where a subscription pays for it, whatever its price.
	Plan bool `json:"plan"`
}

type Price struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

type Models struct {
	Default string  `json:"default"`
	Small   string  `json:"small"`
	Models  []Model `json:"models"`
}

// ToolSpec describes one of the client's tools to the engine.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
	ReadOnly    bool           `json:"read_only"`
	Parallel    bool           `json:"parallel"`
	TimeoutMs   int64          `json:"timeout_ms,omitempty"`
	Families    []string       `json:"families,omitempty"`
	// Deferred keeps the tool out of the model's list: it is announced by the first line of its
	// description and called through CallTool.
	Deferred bool `json:"deferred,omitempty"`
}

type OpenSession struct {
	Cwd                string     `json:"cwd"`
	Trusted            bool       `json:"trusted"`
	Resume             string     `json:"resume,omitempty"`
	Continue           bool       `json:"continue,omitempty"`
	Fork               bool       `json:"fork,omitempty"`
	Model              string     `json:"model,omitempty"`
	Effort             string     `json:"effort,omitempty"`
	Tools              []ToolSpec `json:"tools"`
	AppendSystemPrompt string     `json:"append_system_prompt,omitempty"`
	Headless           bool       `json:"headless,omitempty"`
	Ephemeral          bool       `json:"ephemeral,omitempty"`
	MaxTurns           int        `json:"max_turns,omitempty"`
	MaxCostUSD         float64    `json:"max_cost_usd,omitempty"`
	DeadlineMs         int64      `json:"deadline_ms,omitempty"`
	AnswerSchema       any        `json:"answer_schema,omitempty"`
	// Clean says that values must be taken out of what the engine's own tools return: it asks with
	// text.clean.
	Clean bool `json:"clean,omitempty"`
	// Settings and MCPServers come from the command line and count for this session alone.
	Settings   any `json:"settings,omitempty"`
	MCPServers any `json:"mcp_servers,omitempty"`
}

type OpenedSession struct {
	Session   SessionInfo    `json:"session"`
	History   []Event        `json:"history"`
	Queue     []QueuedItem   `json:"queue"`
	Todos     []TodoItem     `json:"todos"`
	Questions []SideQuestion `json:"questions"`
	Usage     Usage          `json:"usage"`
	Context   Context        `json:"context"`
	Goal      *Goal          `json:"goal"`
	// GoalLimits are those of a goal that names none; `session.clear` leaves them out.
	GoalLimits *GoalLimits `json:"goal_limits"`
}

type SessionInfo struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Cwd       string `json:"cwd"`
	Branch    string `json:"branch"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	CreatedAt int64  `json:"created_at"`
}

type SessionRow struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Cwd        string  `json:"cwd"`
	Branch     string  `json:"branch"`
	CreatedAt  int64   `json:"created_at"`
	UpdatedAt  int64   `json:"updated_at"`
	Messages   int     `json:"messages"`
	LastPrompt string  `json:"last_prompt"`
	CostUSD    float64 `json:"cost_usd"`
	// Origin is the conversation of another program it was made from, nil for one that began here.
	Origin *Origin `json:"origin"`
	// Untouched is true for such a session as long as nobody went on with it.
	Untouched bool `json:"untouched"`
	// Pieces come with a search.
	Pieces []FoundPiece `json:"pieces"`
}

type SentPrompt struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	At   int64  `json:"at"`
}

type SendTurn struct {
	SessionID string        `json:"session_id"`
	Text      string        `json:"text"`
	Images    []Image       `json:"images,omitempty"`
	ClientID  string        `json:"client_id"`
	Mode      string        `json:"mode"`
	Context   []ContextItem `json:"context,omitempty"`
	Display   string        `json:"display,omitempty"`
}

type Image struct {
	Mime    string `json:"mime"`
	DataB64 string `json:"data_b64"`
	Name    string `json:"name,omitempty"`
}

type ContextItem struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

type Usage struct {
	Input         int          `json:"input"`
	Output        int          `json:"output"`
	CacheRead     int          `json:"cache_read"`
	CacheWrite    int          `json:"cache_write"`
	Requests      int          `json:"requests"`
	Steps         int          `json:"steps"`
	CostUSD       float64      `json:"cost_usd"`
	CostKnown     bool         `json:"cost_known"`
	ByModel       []ModelUsage `json:"by_model"`
	DurationMs    int64        `json:"duration_ms"`
	APIDurationMs int64        `json:"api_duration_ms"`
}

type ModelUsage struct {
	Model      string   `json:"model"`
	Input      int      `json:"input"`
	Output     int      `json:"output"`
	CacheRead  int      `json:"cache_read"`
	CacheWrite int      `json:"cache_write"`
	Requests   int      `json:"requests"`
	CostUSD    *float64 `json:"cost_usd"`
}

type Context struct {
	Used      int           `json:"used"`
	Window    int           `json:"window"`
	CompactAt int           `json:"compact_at"`
	Parts     []ContextPart `json:"parts"`
}

type ContextPart struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Tokens int    `json:"tokens"`
}

type CommandInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Args        string `json:"args"`
	Source      string `json:"source"`
	Scope       string `json:"scope"`
}

// SkillInfo is a line of skills.list.
type SkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Scope       string `json:"scope"`
	Path        string `json:"path"`
	Enabled     bool   `json:"enabled"`
	Typed       bool   `json:"typed"`
	// Package is the one that brought it, empty for any other.
	Package string `json:"package"`
}

type MCPServer struct {
	Name      string   `json:"name"`
	Scope     string   `json:"scope"`
	State     string   `json:"state"`
	Tools     []string `json:"tools"`
	Error     string   `json:"error"`
	NeedsAuth bool     `json:"needs_auth"`
}

// JobChanged tells the engine about a background job, which lives in the client.
type JobChanged struct {
	SessionID string `json:"session_id"`
	JobID     string `json:"job_id"`
	Command   string `json:"command"`
	State     string `json:"state"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	Tail      string `json:"tail"`
	// Known is an end the agent needs no word of: it ended the job, or saw it end.
	Known bool `json:"known,omitempty"`
}

// ToolCall is the engine asking for one of the client's tools.
type ToolCall struct {
	SessionID string         `json:"session_id"`
	CallID    string         `json:"call_id"`
	Name      string         `json:"name"`
	Input     map[string]any `json:"input"`
	Parent    string         `json:"parent"`
	// Hook is "allow" or "ask" when a hook said so; Granted are the rules a skill in use brings.
	Hook    string   `json:"hook"`
	Granted []string `json:"granted"`
	// Mode is the permission mode in the definition of the subagent that calls.
	Mode string `json:"mode"`
	// Asked is the input the model gave, when a hook put Input in its place.
	Asked map[string]any `json:"asked"`
}

// ToolResult answers it.
type ToolResult struct {
	Content []Content      `json:"content"`
	IsError bool           `json:"is_error"`
	Meta    map[string]any `json:"meta,omitempty"`
}

type Content struct {
	Type    string `json:"type"`
	Text    string `json:"text,omitempty"`
	Mime    string `json:"mime,omitempty"`
	DataB64 string `json:"data_b64,omitempty"`
}

// PermissionRequest asks about a tool the engine runs itself.
type PermissionRequest struct {
	ToolCall
	ReadOnly bool   `json:"read_only"`
	Title    string `json:"title"`
}

type PermissionAnswer struct {
	Decision string `json:"decision"`
	Message  string `json:"message,omitempty"`
}

type QuestionRequest struct {
	SessionID string         `json:"session_id"`
	CallID    string         `json:"call_id"`
	Questions []QuestionItem `json:"questions"`
}

type QuestionItem struct {
	Header   string           `json:"header"`
	Question string           `json:"question"`
	Options  []QuestionOption `json:"options"`
	Multi    bool             `json:"multi"`
}

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
	Preview     string `json:"preview"`
}

type QuestionAnswer struct {
	Answers  []Choice `json:"answers,omitempty"`
	Declined bool     `json:"declined,omitempty"`
}

type Choice struct {
	Selected []string `json:"selected"`
	Custom   string   `json:"custom"`
}

// Event is one thing that happened in a session.
type Event struct {
	SessionID string          `json:"session_id,omitempty"`
	Seq       int64           `json:"seq"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
}

type UserMessage struct {
	ID       string `json:"id"`
	ClientID string `json:"client_id"`
	Text     string `json:"text"`
	Display  string `json:"display"`
	Images   []struct {
		Mime string `json:"mime"`
		Name string `json:"name"`
	} `json:"images"`
	At int64 `json:"at"`
}

type MessageText struct {
	MessageID string `json:"message_id"`
	Channel   string `json:"channel"`
	Text      string `json:"text"`
}

type ToolStarted struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Input  map[string]any `json:"input"`
	Parent string         `json:"parent"`
	At     int64          `json:"at"`
}

type ToolOutput struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type ToolFinished struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Output     string          `json:"output"`
	IsError    bool            `json:"is_error"`
	Meta       json.RawMessage `json:"meta"`
	Parent     string          `json:"parent"`
	At         int64           `json:"at"`
	DurationMs int64           `json:"duration_ms"`
}

// SideQuestion is one the agent left and went on without.
type SideQuestion struct {
	ID       string   `json:"id"`
	Question string   `json:"question"`
	Why      string   `json:"why"`
	Options  []string `json:"options"`
	At       int64    `json:"at"`
}

// SideAnswer answers one of them.
type SideAnswer struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected,omitempty"`
	Text     string   `json:"text,omitempty"`
	Decide   bool     `json:"decide,omitempty"`
	Dismiss  bool     `json:"dismiss,omitempty"`
}

// FoundPiece is a message that fits a search, cut to the words that were looked for.
type FoundPiece struct {
	Message int    `json:"message"`
	Who     string `json:"who"`
	// Words is how many of those looked for stand in it.
	Words int    `json:"words"`
	Text  string `json:"text"`
}

type TodoItem struct {
	Text       string `json:"text"`
	ActiveText string `json:"active_text"`
	Status     string `json:"status"`
}

type QueuedItem struct {
	ID       string `json:"id"`
	ClientID string `json:"client_id"`
	Text     string `json:"text"`
	Mode     string `json:"mode"`
}

type UsageChanged struct {
	Usage         Usage `json:"usage"`
	ContextUsed   int   `json:"context_used"`
	ContextWindow int   `json:"context_window"`
}

type SubagentChanged struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	State       string `json:"state"`
	ToolCalls   int    `json:"tool_calls"`
	Tokens      int    `json:"tokens"`
	Activity    string `json:"activity"`
	Background  bool   `json:"background"`
	// Again is true for an agent that worked before and was sent a further message.
	Again bool `json:"again"`
}

type Compaction struct {
	State   string `json:"state"`
	Reason  string `json:"reason"`
	Before  int    `json:"before"`
	After   int    `json:"after"`
	Summary string `json:"summary"`
	Error   string `json:"error"`
}

type Retry struct {
	Attempt int    `json:"attempt"`
	Max     int    `json:"max"`
	InMs    int64  `json:"in_ms"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// HookRun asks the hooks of a moment only the client sees; HookDecision is what they say.
type HookRun struct {
	SessionID string         `json:"session_id"`
	Event     string         `json:"event"`
	ToolName  string         `json:"tool_name,omitempty"`
	ToolInput map[string]any `json:"tool_input,omitempty"`
	Message   string         `json:"message,omitempty"`
	Title     string         `json:"title,omitempty"`
	Kind      string         `json:"notification_type,omitempty"`
}

type HookDecision struct {
	Decision string `json:"decision"`
	Message  string `json:"message"`
	// Input replaces what the tool is called with.
	Input map[string]any `json:"input"`
}

type AgentInfo struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Model       string   `json:"model"`
	Tools       []string `json:"tools"`
	Scope       string   `json:"scope"`
	Path        string   `json:"path"`
}

type HookInfo struct {
	Event   string `json:"event"`
	Matcher string `json:"matcher"`
	Command string `json:"command"`
	Path    string `json:"path"`
	Scope   string `json:"scope"`
}

type MemoryFile struct {
	Path   string `json:"path"`
	Scope  string `json:"scope"`
	Tokens int    `json:"tokens"`
}

type Hook struct {
	Event   string `json:"event"`
	Command string `json:"command"`
	Outcome string `json:"outcome"`
	Message string `json:"message"`
}

type Notice struct {
	Level string `json:"level"`
	Text  string `json:"text"`
}

type TurnStarted struct {
	RunID string `json:"run_id"`
	At    int64  `json:"at"`
}

// Problem is what went wrong, with the reason in the protocol's words.
type Problem struct {
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	Provider string `json:"provider"`
}

type TurnEnded struct {
	RunID      string   `json:"run_id"`
	Outcome    string   `json:"outcome"`
	Error      *Problem `json:"error"`
	At         int64    `json:"at"`
	DurationMs int64    `json:"duration_ms"`
	Usage      Usage    `json:"usage"`
	// Structured is the answer as the schema of the session wanted it.
	Structured json.RawMessage `json:"structured_output"`
}
