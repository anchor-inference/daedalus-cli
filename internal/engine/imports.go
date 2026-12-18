package engine

// ImportSession writes a conversation of another program down as a session.
type ImportSession struct {
	Cwd       string `json:"cwd"`
	Branch    string `json:"branch,omitempty"`
	Title     string `json:"title,omitempty"`
	CreatedAt int64  `json:"created_at,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
	// Model is the name the other program used.
	Model  string `json:"model,omitempty"`
	Origin Origin `json:"origin"`
	// Note is shown after the last message.
	Note string `json:"note"`
	// Messages is the path of a file with one ImportMessage a line.
	Messages string `json:"messages"`
	// Replace is the session made from the same conversation before, to be written anew.
	Replace string `json:"replace,omitempty"`
}

// Origin is the conversation of another program a session was made from.
type Origin struct {
	Agent string `json:"agent"`
	Name  string `json:"name"`
	ID    string `json:"id"`
	// Mark changes with the original.
	Mark string `json:"mark"`
}

// Who says an ImportMessage. A summary is the other program's own, of all that came before it.
const (
	ImportUser      = "user"
	ImportAssistant = "assistant"
	ImportSummary   = "summary"
)

type ImportMessage struct {
	Role   string       `json:"role"`
	At     int64        `json:"at"`
	Text   string       `json:"text,omitempty"`
	Images []Image      `json:"images,omitempty"`
	Calls  []ImportCall `json:"calls,omitempty"`
}

// ImportCall is a call with its result; Output is nil when there is none.
type ImportCall struct {
	Name    string         `json:"name"`
	Input   map[string]any `json:"input"`
	Output  *string        `json:"output,omitempty"`
	IsError bool           `json:"is_error,omitempty"`
	Images  []Image        `json:"images,omitempty"`
}
