package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// StatusLine is the person's own line under the prompt: a command that reads the session as JSON and
// prints what to show. The fields have Claude Code's names, so the scripts people already have work
// here as they are.
type StatusLine struct {
	Command string `json:"command"`
	// Padding is how many columns are left free before it.
	Padding int `json:"padding,omitempty"`
	// RefreshInterval runs it again every so many seconds; zero only after something changed.
	RefreshInterval int `json:"refreshInterval,omitempty"`
}

// statusRun is the state of that command.
type statusRun struct {
	lines []string
	// wanted counts the requests to run: only the latest is worth running, which is the debounce.
	wanted int
	cancel context.CancelFunc
	last   time.Time
}

type (
	statusDueMsg  struct{ wanted int }
	statusDoneMsg struct {
		wanted int
		out    string
		err    error
	}
)

const (
	statusDebounce = 300 * time.Millisecond
	statusWall     = 5 * time.Second
	statusRows     = 4
)

// refreshStatus asks for the status line to be made anew, a moment from now.
func (m *Model) refreshStatus() tea.Cmd {
	if m.prefs.StatusLine == nil || m.prefs.StatusLine.Command == "" || m.manual {
		return nil
	}
	m.status.wanted++
	wanted := m.status.wanted
	return tea.Tick(statusDebounce, func(time.Time) tea.Msg { return statusDueMsg{wanted} })
}

func (m *Model) runStatus(wanted int) tea.Cmd {
	if wanted != m.status.wanted || m.prefs.StatusLine == nil {
		return nil
	}
	if m.status.cancel != nil {
		m.status.cancel()
	}
	ctx, cancel := context.WithTimeout(m.ctx, statusWall)
	m.status.cancel = cancel
	m.status.last = m.now()
	input, err := json.Marshal(m.statusInput())
	if err != nil {
		return nil
	}
	command, width, height, cwd := m.prefs.StatusLine.Command, m.width, m.height, m.cwdForDisplay()
	return func() tea.Msg {
		defer cancel()
		cmd := shellCommand(ctx, command)
		if info, err := os.Stat(cwd); err == nil && info.IsDir() {
			cmd.Dir = cwd
		}
		cmd.Env = append(os.Environ(), "COLUMNS="+itoa(width), "LINES="+itoa(height))
		cmd.Stdin = bytes.NewReader(input)
		// A script that leaves a child holding its output must not hold the line up past the limit.
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		return statusDoneMsg{wanted: wanted, out: string(out), err: err}
	}
}

func shellCommand(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("sh"); err != nil {
			return exec.CommandContext(ctx, "cmd", "/C", command)
		}
	}
	return exec.CommandContext(ctx, "sh", "-c", command)
}

func (m *Model) statusDone(msg statusDoneMsg) {
	if msg.wanted != m.status.wanted {
		return
	}
	m.status.lines = nil
	if msg.err != nil {
		// Nothing is shown for a script that fails, as nothing is shown for one that prints nothing: a
		// broken line under every prompt would be worse than a missing one. /statusline tells why.
		m.status.lines = nil
		return
	}
	for _, line := range strings.Split(strings.TrimRight(msg.out, "\r\n"), "\n") {
		if len(m.status.lines) == statusRows {
			break
		}
		m.status.lines = append(m.status.lines, onlyStyle(line))
	}
}

// onlyStyle keeps the colours and links of a line and drops every other control sequence, which would
// move the cursor out of the line it is drawn on.
func onlyStyle(s string) string {
	var b strings.Builder
	var state byte
	for len(s) > 0 {
		seq, width, n, next := ansi.DecodeSequence(s, state, nil)
		switch {
		case width > 0:
			b.WriteString(seq)
		case strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m"), strings.HasPrefix(seq, "\x1b]8;"):
			b.WriteString(seq)
		case seq == "\t":
			b.WriteString("    ")
		}
		if n <= 0 {
			break
		}
		state, s = next, s[n:]
	}
	return b.String()
}

// statusInput is the JSON the command reads.
func (m *Model) statusInput() map[string]any {
	cwd := m.cwdForDisplay()
	added, removed := 0, 0
	for _, b := range m.blocks {
		if b.kind == blockTool {
			for _, c := range b.tool.change {
				a, r := changeCount(c)
				added, removed = added+a, removed+r
			}
		}
	}
	label := m.session.Model
	for _, o := range m.models {
		if o.ID == m.session.Model && o.Label != "" {
			label = o.Label
		}
	}
	used := 0
	if m.usage.ContextWindow > 0 {
		used = min(m.usage.ContextTokens*100/m.usage.ContextWindow, 100)
	}
	out := map[string]any{
		"hook_event_name": "Status",
		"session_id":      m.session.ID,
		"session_name":    m.session.Title,
		"transcript_path": m.session.Transcript,
		"cwd":             cwd,
		"version":         m.options.Version,
		"permission_mode": permissionMode(m.guard),
		"model":           map[string]any{"id": m.session.Model, "display_name": label},
		"effort":          map[string]any{"level": m.session.Effort},
		"workspace":       map[string]any{"current_dir": cwd, "project_dir": m.options.Cwd, "added_dirs": []string{}, "git_branch": m.branch},
		"output_style":    map[string]any{"name": "default"},
		"cost": map[string]any{
			"total_cost_usd":        m.usage.CostUSD,
			"total_duration_ms":     m.usage.Duration.Milliseconds(),
			"total_api_duration_ms": m.usage.APIDuration.Milliseconds(),
			"total_lines_added":     added,
			"total_lines_removed":   removed,
		},
		"context_window": map[string]any{
			"total_input_tokens":   m.usage.InputTokens,
			"total_output_tokens":  m.usage.OutputTokens,
			"context_window_size":  m.usage.ContextWindow,
			"used_percentage":      used,
			"remaining_percentage": 100 - used,
			"current_usage": map[string]any{
				"input_tokens":                m.usage.ContextTokens,
				"cache_read_input_tokens":     m.usage.CacheRead,
				"cache_creation_input_tokens": m.usage.CacheWrite,
			},
		},
		"exceeds_200k_tokens": m.usage.ContextTokens > 200_000,
	}
	if mode := m.editor.VimMode(); mode != "" {
		out["vim"] = map[string]any{"mode": mode}
	}
	return out
}

func permissionMode(g Guard) string {
	switch g {
	case GuardAsk:
		return "default"
	case GuardEdits:
		return "acceptEdits"
	case GuardPlan:
		return "plan"
	case GuardBypass:
		return "bypassPermissions"
	}
	return "auto"
}
