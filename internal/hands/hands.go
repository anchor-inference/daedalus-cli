// Package hands is the tools the agent works with on this machine: the shell, reading, changing and
// searching files. The engine is told what they are when a session opens and asks for each call; who
// may do what is decided outside, with the Call that Prepare returns.
//
// Their names and arguments are Claude Code's, which the models know, and their descriptions are
// short, since they are sent with every request.
package hands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/ptyd/sidechan"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
)

// Recorder is told of every change to a file before it is made and after, for /rewind.
type Recorder interface {
	// Before keeps the file as it is now. An error stops the change: a step that cannot be taken
	// back must not be taken as if it could.
	Before(path string) error
	After(path string)
}

// Options configure the hands.
type Options struct {
	Cwd string
	// Outputs is the folder full outputs are kept in, Temp one the agent's commands may fill.
	Outputs string
	Temp    string
	// Env are variables for the commands, on top of this process's.
	Env    map[string]string
	Tether sidechan.Tether
	// Record may be nil: nothing can be rewound then.
	Record Recorder
	// Unread tells which files a rule of the person keeps from being read; it or its answer may be nil.
	Unread func() func(path string) bool
	// OnJobs is called when a background job starts or ends.
	OnJobs func(JobEvent)
	// OnOutput is called with what a foreground command prints, for the screen.
	OnOutput func(callID, text string)
	// Secrets are what the person lets commands use. Nil is none.
	Secrets *secrets.Keeper
	Log     *slog.Logger
}

// Hands run the tools of one session.
type Hands struct {
	opt   Options
	shell shell
	exec  *sidechan.Exec
	// keys takes the keys of the environment out of what commands print.
	keys *strings.Replacer

	mu sync.Mutex
	// seen is every file the agent has read or written, by what it held then.
	seen map[string][32]byte
	jobs []*job
	last int

	// foreground is closed and replaced to send what runs in the foreground to the background.
	foreground chan struct{}
	waiting    int
	// editing makes changes one at a time: two calls of one reply may change the same file.
	editing sync.Mutex
}

// New makes the hands.
func New(opt Options) (*Hands, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(opt.Outputs, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", opt.Outputs, err)
	}
	h := &Hands{opt: opt, shell: findShell(), exec: sidechan.NewOpenExec(os.Environ(), home, opt.Log), keys: keysOf(os.Environ(), opt.Env), seen: map[string][32]byte{}, foreground: make(chan struct{})}
	if opt.Tether != nil {
		h.exec.Tie(opt.Tether)
	}
	return h, nil
}

// Posix reports that commands run in a POSIX shell.
func (h *Hands) Posix() bool { return h.shell.posix }

// ShellPath names the shell, for /status.
func (h *Hands) ShellPath() string { return h.shell.path }

// Change is one file a call changes, for the diff.
type Change struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
	// Line is where Before and After begin in the file, when they are only a part of it.
	Line    int  `json:"line,omitempty"`
	Created bool `json:"created,omitempty"`
	Deleted bool `json:"deleted,omitempty"`
	// MovedTo is the file's new place.
	MovedTo string `json:"moved_to,omitempty"`
}

// Result is what a call gives back.
type Result struct {
	Text    string
	Images  []engine.Content
	IsError bool
	Changes []Change
	// ExitCode is set for a command that ended.
	ExitCode *int
	// Job is set for one that goes on in the background.
	Job string
	// Receipt is what a check came to.
	Receipt *Receipt
}

func fail(format string, a ...any) Result {
	return Result{Text: fmt.Sprintf(format, a...), IsError: true}
}

// Prepared is a call that was understood and not yet done.
type Prepared struct {
	// Call is what the permission rules are asked about.
	Call permission.Call
	// Text is the call in one line or a few, for the prompt; Description the agent's own words.
	Text        string
	Description string
	// First is what has to be allowed before the preview may look, such as a download, and FirstText
	// that in one line.
	First     *permission.Call
	FirstText string
	// Preview is what it would change, or why it cannot be done. It reads the files, so it is asked for
	// only once reading them is known to be allowed. It may put what it found into Text.
	Preview func() ([]Change, error)
	Run     func(ctx context.Context) Result
	// Agreed is told when the person themselves said yes.
	Agreed func()
	// MainOnly keeps a call from subagents, which do not see enough to make it.
	MainOnly bool
}

// Prepare reads a call. The error is for the model.
func (h *Hands) Prepare(callID, name string, input map[string]any) (*Prepared, error) {
	a := args(input)
	if name := h.placeholder(name, input); name != "" {
		return nil, fmt.Errorf("«secret:%s» stands for a value you do not see, and would be written as it is. A command can use the value: it is in $%s%s. Where a file holds it, change the rest of the file only", name, secrets.Prefix, strings.ToUpper(name))
	}
	p, err := h.prepare(callID, name, a)
	if err != nil {
		return nil, err
	}
	p.Call.Tool, p.Call.Input = name, input
	if p.Description == "" {
		p.Description = a.str("description")
	}
	return p, nil
}

// placeholder is the name of a secret whose placeholder a call would put somewhere in the place of
// the value. To look for one does no harm.
func (h *Hands) placeholder(tool string, input map[string]any) string {
	switch tool {
	case "Read", "Grep", "Glob", "BashOutput", "TaskOutput", "KillShell", "KillBash", "TaskStop":
		return ""
	}
	raw, _ := json.Marshal(input)
	return h.opt.Secrets.Shown(string(raw))
}

func (h *Hands) prepare(callID, name string, a args) (*Prepared, error) {
	switch name {
	case "Bash", "PowerShell", "shell", "Shell":
		return h.prepareBash(callID, a)
	case "Verify":
		return h.prepareVerify(callID, a)
	case "WaitFor":
		return h.prepareWait(a)
	case "BashOutput", "TaskOutput":
		return &Prepared{Call: permission.Call{ReadOnly: true}, Text: a.str("bash_id"), Run: func(ctx context.Context) Result { return h.output(ctx, a) }}, nil
	case "KillShell", "KillBash", "TaskStop":
		return &Prepared{Call: permission.Call{ReadOnly: true}, Text: a.str("bash_id"), Run: func(context.Context) Result { return h.kill(a) }}, nil
	case "Read":
		return h.prepareRead(a)
	case "Write":
		return h.prepareWrite(a)
	case "Edit", "MultiEdit", "ApplyPatch", "apply_patch":
		// Either format under either name: a model that learnt the other one still means what it says.
		if text := a.str("input"); text != "" {
			return h.preparePatch(text)
		}
		return h.prepareEdit(a)
	case "Grep":
		return h.prepareGrep(a)
	case "Glob":
		return h.prepareGlob(a)
	}
	return nil, fmt.Errorf("there is no tool %s", name)
}

// Has reports whether the tool is one of these.
func (h *Hands) Has(name string) bool {
	for _, s := range h.Specs() {
		if s.Name == name {
			return true
		}
	}
	switch name {
	case "PowerShell", "shell", "Shell", "KillBash", "MultiEdit", "apply_patch":
		return true
	}
	return false
}

// path makes a path absolute: from the working folder, with `~`, and with the drive paths of Git Bash
// on Windows.
func (h *Hands) path(p string) (string, error) {
	p = strings.TrimSpace(p)
	if u, ok := strings.CutPrefix(p, "file://"); ok {
		p = u
	}
	if p == "" {
		return "", errors.New("file_path is missing")
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("the path holds a zero byte")
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[1:])
	}
	p = permission.Native(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(h.opt.Cwd, p)
	}
	p = filepath.Clean(p)
	if err := unusable(p); err != nil {
		return "", err
	}
	return p, nil
}

// show is a path as results name it: from the working folder when it lies there, which is shorter
// and what the next call can use.
func (h *Hands) show(p string) string {
	if rel, err := filepath.Rel(h.opt.Cwd, p); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return p
}

// keep writes a text that was cut to a file of its own and returns its path.
func (h *Hands) keep(text string) string {
	f, err := os.CreateTemp(h.opt.Outputs, "result-*.txt")
	if err != nil {
		return ""
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		return ""
	}
	return f.Name()
}

// limited is text as a result: cut when it must be, with the whole on disk.
func (h *Hands) limited(text string) string {
	text = h.opt.Secrets.Clean(text)
	if out, fits := shorten(text, ""); fits {
		return out
	}
	out, _ := shorten(text, h.keep(text))
	return out
}

// Prune deletes full outputs older than a week below dir.
func Prune(dir string) {
	cutoff := time.Now().Add(-keepOutputs)
	sessions, _ := os.ReadDir(dir)
	for _, s := range sessions {
		folder := filepath.Join(dir, s.Name())
		files, err := os.ReadDir(folder)
		if err != nil {
			continue
		}
		// A folder that was just made is empty too, and the conversation that made it is about to write
		// there.
		made, err := s.Info()
		fresh := err != nil || made.ModTime().After(cutoff)
		left := len(files)
		for _, f := range files {
			if info, err := f.Info(); err == nil && info.ModTime().Before(cutoff) && os.RemoveAll(filepath.Join(folder, f.Name())) == nil {
				left--
			}
		}
		if left == 0 && !fresh {
			_ = os.Remove(folder)
		}
	}
}
