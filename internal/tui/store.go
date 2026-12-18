package tui

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Prefs are the person's settings for this interface, kept on this machine.
//
// They are local on purpose: a theme or an editor mode belongs to the terminal a person sits at, not
// to the server session, and the same session opened from a light terminal on a laptop and a dark one
// on a desktop should look right on both.
type Prefs struct {
	Theme string `json:"theme,omitempty"`
	Vim   bool   `json:"vim,omitempty"`
	// Inline turns fullscreen off: the transcript is printed into the terminal's own scrollback.
	Inline bool `json:"inline,omitempty"`
	// ShowThinking draws the model's reasoning in the transcript instead of one collapsed row.
	ShowThinking bool `json:"show_thinking,omitempty"`
	// Verbose draws tool results whole instead of collapsing them.
	Verbose bool `json:"verbose,omitempty"`
	// Notify rings the terminal when a turn ends or a request waits while the window is unfocused.
	Notify *bool `json:"notify,omitempty"`
	// Guard is the local guard the next session starts in.
	Guard string `json:"guard,omitempty"`
	// VimEscape is two letters that leave vim's insert mode, such as "jj".
	VimEscape string `json:"vim_escape,omitempty"`
	// ReducedMotion keeps the screen still: no turning mark, no moving light, no blinking.
	ReducedMotion bool `json:"reduced_motion,omitempty"`
	// ScreenReader prints plain text into the scrollback, with words where others see marks.
	ScreenReader bool `json:"screen_reader,omitempty"`
	// Tips shows a tip under the spinner; nil is on.
	Tips *bool `json:"tips,omitempty"`
	// Suggestions shows a predicted next prompt in the empty input; nil is on.
	Suggestions *bool `json:"suggestions,omitempty"`
	// AnswerShell lets the agent answer the output of a `!` command at once; nil is on. Off, it goes
	// along with the next prompt.
	AnswerShell *bool       `json:"answer_shell,omitempty"`
	StatusLine  *StatusLine `json:"status_line,omitempty"`
}

// TipsOn, SuggestionsOn and AnswerShellOn are those settings with their default: on.
func (p Prefs) TipsOn() bool        { return p.Tips == nil || *p.Tips }
func (p Prefs) SuggestionsOn() bool { return p.Suggestions == nil || *p.Suggestions }
func (p Prefs) AnswerShellOn() bool { return p.AnswerShell == nil || *p.AnswerShell }

// NotifyOn is Notify with its default: on.
func (p Prefs) NotifyOn() bool { return p.Notify == nil || *p.Notify }

// Store keeps the prefs and the prompt history.
type Store interface {
	LoadPrefs() Prefs
	SavePrefs(Prefs) error
	// History is the prompts typed in this folder, oldest first.
	History(cwd string) []string
	AppendHistory(cwd, prompt string) error
	// AllHistory is the prompts of every folder, oldest first.
	AllHistory() []HistoryEntry
}

// maxHistory bounds the history file. A person reaches for the last few hundred prompts; a file that
// grew without bound would be read whole at every start.
const maxHistory = 1000

// FileStore keeps prefs.json and history.jsonl in one directory.
type FileStore struct {
	Dir string
	mu  sync.Mutex
}

// ConfigDir is where the person's themes and keybindings.json lie, beside the prefs.
func (s *FileStore) ConfigDir() string {
	if s == nil {
		return ""
	}
	return s.Dir
}

// DefaultStoreDir is the per-user configuration folder of the client.
func DefaultStoreDir() string {
	if dir := os.Getenv("DAEDALUS_CLI_HOME"); dir != "" {
		return dir
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "daedalus-cli")
}

func (s *FileStore) LoadPrefs() Prefs {
	var prefs Prefs
	if s == nil || s.Dir == "" {
		return prefs
	}
	data, err := os.ReadFile(filepath.Join(s.Dir, "prefs.json"))
	if err != nil {
		return prefs
	}
	// A damaged file gives the defaults rather than an error: a settings file must never be the
	// reason the program does not start.
	_ = json.Unmarshal(data, &prefs)
	return prefs
}

func (s *FileStore) SavePrefs(prefs Prefs) error {
	if s == nil || s.Dir == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		return err
	}
	// Written beside and renamed over, so a crash mid-write leaves the old file rather than half of
	// a new one.
	tmp := filepath.Join(s.Dir, ".prefs.json.tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.Dir, "prefs.json"))
}

// HistoryEntry is one prompt with the folder and the time it was typed in.
type HistoryEntry struct {
	Cwd  string    `json:"cwd"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

func (s *FileStore) readHistory() []HistoryEntry {
	f, err := os.Open(filepath.Join(s.Dir, "history.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var entries []HistoryEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var entry HistoryEntry
		if json.Unmarshal(scanner.Bytes(), &entry) == nil && entry.Text != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

func (s *FileStore) History(cwd string) []string {
	if s == nil || s.Dir == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, entry := range s.readHistory() {
		if entry.Cwd == cwd {
			out = append(out, entry.Text)
		}
	}
	return out
}

func (s *FileStore) AllHistory() []HistoryEntry {
	if s == nil || s.Dir == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readHistory()
}

func (s *FileStore) AppendHistory(cwd, prompt string) error {
	if s == nil || s.Dir == "" || strings.TrimSpace(prompt) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	entries := append(s.readHistory(), HistoryEntry{Cwd: cwd, Text: prompt, At: time.Now().UTC()})
	if len(entries) > maxHistory {
		entries = entries[len(entries)-maxHistory:]
	}
	var b strings.Builder
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	tmp := filepath.Join(s.Dir, ".history.jsonl.tmp")
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.Dir, "history.jsonl"))
}

// MemoryStore keeps everything in memory, for tests and for a client with nowhere to write.
type MemoryStore struct {
	mu      sync.Mutex
	Prefs   Prefs
	Entries map[string][]string
}

func (s *MemoryStore) LoadPrefs() Prefs {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Prefs
}

func (s *MemoryStore) SavePrefs(p Prefs) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Prefs = p
	return nil
}

func (s *MemoryStore) History(cwd string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Entries[cwd]...)
}

func (s *MemoryStore) AppendHistory(cwd, prompt string) error {
	if strings.TrimSpace(prompt) == "" {
		return errors.New("empty prompt")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Entries == nil {
		s.Entries = map[string][]string{}
	}
	s.Entries[cwd] = append(s.Entries[cwd], prompt)
	return nil
}

func (s *MemoryStore) AllHistory() []HistoryEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []HistoryEntry
	for _, cwd := range sortedKeys(s.Entries) {
		for _, text := range s.Entries[cwd] {
			out = append(out, HistoryEntry{Cwd: cwd, Text: text})
		}
	}
	return out
}
