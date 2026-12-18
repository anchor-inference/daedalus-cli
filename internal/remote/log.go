// Package remote shows a session that runs in this terminal in the Daedalus app, and lets the app
// answer it. The loop, the tools and the model keys stay here: the server gets a copy of what
// happened and hands back what the person typed there (docs/contract.md, "Remote control").
//
// It sits over tui.Backend, whatever that is: the screen's calls go through to the backend, the
// backend's events go through to the screen, and the bridge writes down what passes. It writes also
// while nothing is connected, because connecting shows the whole conversation and no backend can be
// asked for it again.
package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// What of one record is sent at most, in bytes. The server cuts a little later than this.
const (
	maxOutput = 32 << 10
	maxInput  = 64 << 10
	maxDiff   = 64 << 10
	maxText   = 256 << 10
)

// record is one thing that happened, as it travels. Which fields count depends on Kind.
type record struct {
	Kind     string         `json:"kind"`
	ID       string         `json:"id,omitempty"`
	At       string         `json:"at,omitempty"`
	Text     string         `json:"text,omitempty"`
	Thinking bool           `json:"thinking,omitempty"`
	Origin   string         `json:"origin,omitempty"`
	Files    []string       `json:"files,omitempty"`
	Images   int            `json:"images,omitempty"`
	Name     string         `json:"name,omitempty"`
	Input    map[string]any `json:"input,omitempty"`
	Parent   string         `json:"parent,omitempty"`
	Output   string         `json:"output,omitempty"`
	Length   int            `json:"length,omitempty"`
	IsError  bool           `json:"is_error,omitempty"`
	Diff     string         `json:"diff,omitempty"`
	State    string         `json:"state,omitempty"`
	Outcome  string         `json:"outcome,omitempty"`
	Error    string         `json:"error,omitempty"`
	Running  bool           `json:"running,omitempty"`
	Summary  string         `json:"summary,omitempty"`
	Level    string         `json:"level,omitempty"`
	Key      string         `json:"key,omitempty"`

	// pictures are the images of a message typed here that the server does not have yet.
	pictures []tui.Image
}

// block is a piece of the answer that is still being written.
type block struct {
	id       string
	message  string
	thinking bool
	text     strings.Builder
	// sentBytes and sentRunes are how far the preview has got: the same place, counted as this side
	// slices and as the server counts.
	sentBytes, sentRunes int
	// shown is whether the app has had any of it, also before the link dropped and the count began anew.
	shown bool
}

// segment is a message of the person and what followed it, up to the next one.
type segment struct {
	// start is the segment's first record.
	start int
	// key names what the segment holds as of its last mark, and is empty while it has grown since.
	key   string
	parts []string
}

// chatLog is the conversation as records, in order, and the segments they fall into.
type chatLog struct {
	records  []record
	segments []segment
	// turn is the first record of the turn that runs, -1 when none does.
	turn int
	open []*block
	// times is how many blocks there were of a message: one that is written to again after it was closed
	// is another block.
	times map[string]int
	// part is where a call stands in the parts of the segment being written.
	part  map[string]int
	names map[string]string
	diffs map[string]string
}

func newLog() *chatLog {
	return &chatLog{turn: -1, times: map[string]int{}, part: map[string]int{}, names: map[string]string{}, diffs: map[string]string{}}
}

func stamp(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// add appends a record that is no part of a segment's key.
func (l *chatLog) add(r record) { l.records = append(l.records, r) }

// grow adds to the key of the segment being written and returns the part's place.
func (l *chatLog) grow(part string) int {
	if len(l.segments) == 0 {
		// An answer with no question before it: what is left of a conversation that was summarised.
		l.segments = append(l.segments, segment{})
	}
	s := &l.segments[len(l.segments)-1]
	s.key = ""
	s.parts = append(s.parts, part)
	return len(s.parts) - 1
}

// mark ends the segment as it stands, so both sides can tell later that they have it whole.
//
// What comes before the first keyed record (a notice about the configuration) has no segment: it is
// said again on every start and would make every conversation look like another one.
func (l *chatLog) mark() {
	if len(l.segments) == 0 {
		return
	}
	s := &l.segments[len(l.segments)-1]
	sum := sha256.New()
	for _, part := range s.parts {
		fmt.Fprintf(sum, "%d:%s", len(part), part)
	}
	s.key = hex.EncodeToString(sum.Sum(nil))[:32]
	l.add(record{Kind: "mark", Key: s.key})
}

// idle marks the segment after a record that came between two turns: without it the server would hold
// the record past the segment's end, and cut it the next time the two compare.
func (l *chatLog) idle() {
	if l.turn < 0 {
		l.mark()
	}
}

func (l *chatLog) user(r record) {
	l.close("", false)
	if len(l.segments) > 0 && l.records[len(l.records)-1].Kind != "mark" {
		l.mark()
	}
	start := len(l.records)
	if len(l.segments) == 0 {
		start = 0
	}
	l.segments = append(l.segments, segment{start: start})
	clear(l.part)
	r.Text = clip(r.Text, maxText)
	l.grow("user:" + strings.TrimSpace(r.Text))
	l.add(r)
}

func (l *chatLog) delta(message, text string, thinking bool) {
	for _, b := range l.open {
		if b.message == message && b.thinking == thinking {
			b.text.WriteString(text)
			return
		}
	}
	if !thinking {
		// The reasoning of a reply is over when its words begin.
		l.close(message, true)
	}
	id := message
	if thinking {
		id += "#thinking"
	}
	l.times[id]++
	if n := l.times[id]; n > 1 {
		id = fmt.Sprintf("%s#%d", id, n)
	}
	b := &block{id: id, message: message, thinking: thinking}
	b.text.WriteString(text)
	l.open = append(l.open, b)
}

// close writes down the blocks of a message, or of every message when it is empty; only its reasoning
// when thinkingOnly.
func (l *chatLog) close(message string, thinkingOnly bool) {
	kept := l.open[:0]
	for _, b := range l.open {
		if (message != "" && b.message != message) || (thinkingOnly && !b.thinking) {
			kept = append(kept, b)
			continue
		}
		text := b.text.String()
		if strings.TrimSpace(text) == "" && !b.shown {
			continue
		}
		if !b.thinking {
			l.grow("text:" + strings.TrimSpace(text))
		}
		l.add(record{Kind: "text", ID: b.id, Thinking: b.thinking, Text: clip(text, maxText)})
	}
	l.open = kept
}

// discard takes a reply back. What the app has seen of it is replaced by nothing.
func (l *chatLog) discard(message string) {
	kept := l.open[:0]
	for _, b := range l.open {
		if b.message != message {
			kept = append(kept, b)
		} else if b.shown {
			l.add(record{Kind: "text", ID: b.id, Thinking: b.thinking})
		}
	}
	l.open = kept
}

func (l *chatLog) toolStarted(e tui.ToolStarted) {
	if e.Parent == "" {
		l.close("", false)
		l.part[e.ID] = l.grow("tool:" + e.Name + ":")
		l.names[e.ID] = e.Name
	}
	l.add(record{Kind: "tool", ID: e.ID, Name: e.Name, Input: clipInput(e.Input), Parent: e.Parent, At: stamp(e.At)})
}

func (l *chatLog) toolFinished(e tui.ToolFinished) {
	if at, ok := l.part[e.ID]; ok {
		s := &l.segments[len(l.segments)-1]
		s.key = ""
		s.parts[at] = fmt.Sprintf("tool:%s:%t", l.names[e.ID], e.IsError)
	}
	l.add(record{Kind: "result", ID: e.ID, Output: clipMiddle(e.Output, maxOutput), Length: utf8.RuneCountInString(e.Output), IsError: e.IsError, Diff: l.diffs[e.ID], At: stamp(e.At)})
	delete(l.diffs, e.ID)
}

func (l *chatLog) fileChanged(e tui.FileChanged) {
	have := l.diffs[e.ToolID]
	l.diffs[e.ToolID] = have + unified(e.Change, maxDiff-len(have))
}

func (l *chatLog) turnStarted(at time.Time) {
	if l.turn >= 0 {
		return
	}
	l.turn = len(l.records)
	// The message the turn answers belongs to it: the app draws both as one run.
	if l.turn > 0 && l.records[l.turn-1].Kind == "user" {
		l.turn--
	}
	l.add(record{Kind: "turn", State: "started", At: stamp(at)})
}

func (l *chatLog) turnEnded(e tui.TurnEnded) {
	if l.turn < 0 {
		return
	}
	l.close("", false)
	l.turn = -1
	clear(l.diffs)
	r := record{Kind: "turn", State: "ended", At: stamp(e.At)}
	switch e.Outcome {
	case tui.TurnCompleted:
		r.Outcome = "completed"
	case tui.TurnInterrupted:
		r.Outcome = "interrupted"
	case tui.TurnLimited:
		r.Outcome, r.Error = "failed", orElse(e.Err, "The turn reached one of its limits.")
	default:
		r.Outcome, r.Error = "failed", orElse(e.Err, "The turn failed.")
	}
	l.add(r)
	l.mark()
}

// apply writes down one event. It answers false for an event that is not part of the conversation.
func (l *chatLog) apply(event tui.Event) bool {
	switch e := event.(type) {
	case tui.UserMessage:
		origin := "terminal"
		if e.Origin != "" {
			origin = e.Origin
		}
		l.user(record{Kind: "user", ID: e.ID, Text: orElse(e.Display, e.Text), Origin: origin, Images: e.Images, At: stamp(e.At)})
	case tui.TurnStarted:
		l.turnStarted(e.At)
	case tui.TextDelta:
		l.delta(e.MessageID, e.Text, false)
	case tui.ThinkingDelta:
		l.delta(e.MessageID, e.Text, true)
	case tui.MessageDone:
		l.close(e.MessageID, false)
	case tui.MessageDiscarded:
		l.discard(e.MessageID)
	case tui.ToolStarted:
		l.toolStarted(e)
	case tui.ToolFinished:
		l.toolFinished(e)
	case tui.FileChanged:
		l.fileChanged(e)
	case tui.PlanProposed:
		// The question about it is cut to a few lines in the app's lists; the plan itself is to be read.
		l.close("", false)
		l.add(record{Kind: "text", ID: "plan-" + e.Plan.ID, Text: clip(e.Plan.Text, maxText)})
	case tui.CompactionChanged:
		l.close("", false)
		l.add(record{Kind: "compaction", Running: e.Running, Summary: clip(e.Summary, maxText)})
		if e.Err != "" {
			l.add(record{Kind: "notice", Level: "error", Text: "Compaction failed: " + e.Err})
		}
		l.idle()
	case tui.Notice:
		l.close("", false)
		l.add(record{Kind: "notice", Level: [...]string{"info", "warning", "error"}[e.Level], Text: clip(e.Text, 4000)})
		l.idle()
	case tui.TurnEnded:
		l.turnEnded(e)
	default:
		return false
	}
	return true
}

// load writes down a history that was opened or put in the place of another.
func load(history []tui.Event, running bool) *chatLog {
	l := newLog()
	for _, event := range history {
		l.apply(event)
	}
	switch {
	case running && l.turn < 0:
		// A history does not have to say where the running turn began.
		l.turn = 0
		if n := len(l.segments); n > 0 {
			l.turn = l.segments[n-1].start
		}
	case !running:
		l.close("", false)
		l.turn = -1
		if n := len(l.segments); n > 0 && l.segments[n-1].key == "" {
			l.mark()
		}
	}
	return l
}

// keys names the segments that are whole, for the server to compare with its own.
func (l *chatLog) keys() []string {
	out := []string{}
	for _, s := range l.segments {
		if s.key == "" {
			break
		}
		out = append(out, s.key)
	}
	return out
}

// from is the first record of what comes after the segments the server keeps.
func (l *chatLog) from(keep int) int {
	switch {
	case keep <= 0:
		return 0
	case keep < len(l.segments):
		return l.segments[keep].start
	}
	return len(l.records)
}

// past is the first record that does not belong to a turn that is over.
func (l *chatLog) past() int {
	if l.turn >= 0 {
		return l.turn
	}
	return len(l.records)
}

func orElse(s, other string) string {
	if strings.TrimSpace(s) == "" {
		return other
	}
	return s
}

// cutAt is the last place at or before n that does not split a character.
func cutAt(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:cutAt(s, limit)] + "…"
}

// clipMiddle keeps the beginning and the end: what a command was about, and how it ended.
func clipMiddle(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	head, tail := cutAt(s, limit/2), cutAt(s, len(s)-limit/2)
	return fmt.Sprintf("%s\n… %d characters left out …\n%s", s[:head], utf8.RuneCountInString(s[head:tail]), s[tail:])
}

// clipInput cuts the long strings of a call's arguments until the whole fits: a file being written is
// in there, and the app draws its diff from the result.
func clipInput(input map[string]any) map[string]any {
	for _, limit := range []int{maxInput, 16 << 10, 2 << 10, 200} {
		cut, _ := clipValue(input, limit).(map[string]any)
		if raw, err := json.Marshal(cut); err == nil && len(raw) <= maxInput {
			return cut
		}
	}
	return map[string]any{"note": "the arguments are too long to show here"}
}

func clipValue(v any, limit int) any {
	switch v := v.(type) {
	case string:
		return clip(v, limit)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, value := range v {
			out[key] = clipValue(value, limit)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, value := range v {
			out[i] = clipValue(value, limit)
		}
		return out
	}
	return v
}
