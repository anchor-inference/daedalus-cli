package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/diff"
	"github.com/anchor-inference/daedalus-cli/internal/tui/markdown"
	"github.com/anchor-inference/daedalus-cli/internal/tui/syntax"
	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

// blockKind is what one entry of the transcript is.
type blockKind int

const (
	blockWelcome blockKind = iota
	blockUser
	blockAssistant
	blockThinking
	blockTool
	blockNotice
	blockShell
	blockInterrupted
	blockCompact
	blockDone
	// blockCommand is a slash command the person ran, with what it answered.
	blockCommand
	blockAnswers
	blockPlan
	blockGoal
)

// block is one entry of the conversation: a prompt, an answer, a tool call, a notice.
//
// Each block renders itself to lines for a width and keeps the result until something about it
// changes, because the transcript of a long session is thousands of lines and is drawn ten times a
// second while the spinner turns. Only a block that is still changing (a streaming answer, a running
// tool) is rendered again on a frame; everything above it is a slice copy.
type block struct {
	kind blockKind
	id   string
	at   time.Time

	// text is the prompt, the notice or the shell command, by kind.
	text   string
	origin string
	images int
	level  NoticeLevel
	// model wrote this answer; shown in the detailed transcript.
	model string

	// stream is the answer or the reasoning as it arrives; done closes it.
	stream *markdown.Stream
	done   bool
	// ended is when a reasoning block finished, for "Thought for 12s".
	ended time.Time

	tool *toolCall
	// goal is what the judge of a goal said, or why one paused.
	goal *GoalNote
	// paint draws the result of a command, for a kind that has more to show than text.
	paint func(ctx renderContext) []string

	// printed is how many of the block's lines inline mode has already put into the scrollback.
	printed int

	// version counts changes; a cache is valid for one version. There are two caches, for the
	// conversation and for the detailed transcript, so opening one does not throw the other away.
	version int
	cache   [2]renderCache
}

type renderCache struct {
	key   renderKey
	lines []string
	valid bool
}

// renderKey is everything a rendering depends on besides the block itself.
type renderKey struct {
	width        int
	version      int
	look         int
	expanded     bool
	detailed     bool
	verbose      bool
	showThinking bool
	current      bool
	blink        bool
	second       int64
	asking       bool
}

// toolCall is a tool block's state.
type toolCall struct {
	name     string
	input    map[string]any
	parent   string
	output   string
	progress string
	isError  bool
	finished bool
	// stopped is a call the person's interrupt ended, which is no failure of the call.
	stopped bool
	change  []FileChange
	// receipt is what a check came to.
	receipt *Receipt
	started time.Time
	ended   time.Time
	// answers are what the person chose, for a question.
	answers []string
	// agent is how a subagent stands; children are its calls.
	agent    SubagentChanged
	children []*block
}

func (b *block) touch() { b.version++ }

// renderContext carries what every block rendering needs.
type renderContext struct {
	width int
	theme *theme.Theme
	// look counts changes of the theme, so a cache made under another one is not used.
	look     int
	md       *markdown.Renderer
	cwd      string
	expanded bool
	// detailed is the Ctrl+O transcript: everything in full, with times.
	detailed     bool
	verbose      bool
	showThinking bool
	blink        bool
	// background is the key that moves the running command there, "" when nothing can be moved.
	background string
	// asking is true while a question to the person is open: what looks like it runs waits for them.
	asking    bool
	now       time.Time
	agentName string
	header    header
	flat      bool
}

func (ctx renderContext) working() string {
	if ctx.asking {
		return "Waiting for you"
	}
	return "Running" + ctx.theme.Glyphs.Ellipsis
}

func (ctx renderContext) key() renderKey {
	return renderKey{width: ctx.width, look: ctx.look, expanded: ctx.expanded, detailed: ctx.detailed, verbose: ctx.verbose, showThinking: ctx.showThinking}
}

func (b *block) live() bool {
	switch b.kind {
	case blockAssistant, blockThinking:
		return !b.done
	case blockTool:
		return !b.tool.finished || b.tool.anyChildRunning()
	case blockShell:
		return !b.tool.finished
	}
	return false
}

func (t *toolCall) anyChildRunning() bool {
	for _, c := range t.children {
		if !c.tool.finished {
			return true
		}
	}
	return false
}

// render returns the block's lines at the context's width, from the cache when nothing changed.
func (b *block) render(ctx renderContext) []string {
	key := ctx.key()
	key.version = b.version
	if b.kind != blockAssistant && b.live() {
		key.blink, key.second, key.asking = ctx.blink, ctx.now.Unix(), ctx.asking
	}
	cache := &b.cache[0]
	if ctx.detailed {
		cache = &b.cache[1]
	}
	if cache.valid && cache.key == key {
		return cache.lines
	}
	lines := b.draw(ctx)
	*cache = renderCache{key: key, lines: lines, valid: true}
	return lines
}

// Layout constants. The gutter is where the bullet sits; results hang under the call at the result
// indent, which is what lines a `⎿` up with the text of the call above it.
const (
	gutter       = 2
	resultIndent = 5
)

func (b *block) draw(ctx renderContext) []string {
	t := ctx.theme
	g := t.Glyphs
	switch b.kind {
	case blockWelcome:
		return drawWelcome(ctx)
	case blockUser:
		return drawUser(ctx, b)
	case blockAssistant:
		return drawAnswer(ctx, b)
	case blockThinking:
		return thinkingText(ctx, b)
	case blockTool:
		return drawTool(ctx, b)
	case blockNotice:
		return drawNotice(ctx, b)
	case blockShell:
		return drawShell(ctx, b)
	case blockInterrupted:
		text := t.Fg(t.Palette.Warning).Render("Interrupted") + t.Dim().Render(" "+g.Separator+" What should "+ctx.agentName+" do instead?")
		return []string{hangPrefix(ctx) + ansi.Truncate(text, max(ctx.width-resultIndent, 10), g.Ellipsis)}
	case blockDone:
		return []string{t.Fg(t.Palette.Accent).Render(g.Star) + " " + t.Dim().Render(ansi.Truncate(b.text, max(ctx.width-gutter, 10), g.Ellipsis))}
	case blockCompact:
		line := t.Dim().Render(g.Notice + " " + b.text)
		summary := strings.TrimSpace(b.tool.output)
		if summary == "" {
			return []string{line}
		}
		if ctx.detailed || ctx.expanded {
			return append([]string{line}, resultLines(ctx, wrapPlain(summary, ctx.width-resultIndent), t.Dim())...)
		}
		return []string{joinHint(line, t.Faint().Render(" (ctrl+o to read the summary)"), ctx.width)}
	case blockCommand:
		out := band(ctx, g.Prompt+" ", b.text, t.Dim())
		if b.paint != nil {
			inner := ctx
			inner.width = max(ctx.width-resultIndent, 10)
			for i, line := range b.paint(inner) {
				prefix := strings.Repeat(" ", resultIndent)
				if i == 0 {
					prefix = hangPrefix(ctx)
				}
				out = append(out, prefix+line)
			}
			return out
		}
		if b.origin == "" {
			return out
		}
		return append(out, resultLines(ctx, wrapPlain(b.origin, ctx.width-resultIndent), t.Dim())...)
	case blockGoal:
		return drawGoalNote(ctx, *b.goal)
	case blockAnswers:
		out := []string{t.Fg(t.Palette.Success).Render(g.Bullet) + " " + t.Bold().Render("You answered")}
		return append(out, answerLines(ctx, b.tool.answers)...)
	case blockPlan:
		out := []string{t.Fg(t.Palette.Plan).Render(g.Bullet) + " " + t.Bold().Render(b.text)}
		if b.origin != "" {
			out = append(out, hangPrefix(ctx)+t.Dim().Render(ansi.Truncate(b.origin, max(ctx.width-resultIndent, 10), g.Ellipsis)))
		}
		return append(out, drawPlan(ctx, b.stream.Text())...)
	}
	return nil
}

func drawPlan(ctx renderContext, plan string) []string {
	t := ctx.theme
	width := max(ctx.width-resultIndent, 10)
	var out []string
	for _, line := range strings.Split(ctx.md.Render(plan, width), "\n") {
		out = append(out, strings.Repeat(" ", resultIndent-2)+t.Fg(t.Palette.Plan).Render(t.Glyphs.Bar)+" "+line)
	}
	return out
}

func hangPrefix(ctx renderContext) string {
	return strings.Repeat(" ", gutter) + ctx.theme.Dim().Render(ctx.theme.Glyphs.Result) + "  "
}

// resultLines hangs lines under a call: the first behind `⎿`, the rest at the same indent.
func resultLines(ctx renderContext, lines []string, style lipgloss.Style) []string {
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		prefix := strings.Repeat(" ", resultIndent)
		if i == 0 {
			prefix = hangPrefix(ctx)
		}
		out = append(out, prefix+style.Render(line))
	}
	return out
}

// hang puts a marker before the first line and indents the rest under it.
func hang(marker string, body []string) []string {
	out := make([]string, 0, len(body))
	pad := strings.Repeat(" ", gutter)
	for i, line := range body {
		if i == 0 {
			out = append(out, marker+line)
		} else if line == "" {
			out = append(out, "")
		} else {
			out = append(out, pad+line)
		}
	}
	return out
}

// wrapPlain wraps unstyled text to width, keeping its own line breaks.
func wrapPlain(text string, width int) []string {
	width = max(width, 8)
	var out []string
	for _, line := range strings.Split(text, "\n") {
		wrapped := ansi.Wrap(strings.ReplaceAll(line, "\t", "    "), width, " ")
		out = append(out, strings.Split(wrapped, "\n")...)
	}
	return out
}

// printableLine makes a line of a program's output safe to put on the screen: colours, cursor moves and
// a carriage return that would draw over the line belong to the terminal the program thought it had.
func printableLine(s string) string {
	if i := strings.LastIndexByte(strings.TrimRight(s, "\r"), '\r'); i >= 0 {
		// A progress bar redraws its line; what is left on a terminal is the last drawing.
		s = s[i+1:]
	}
	s = ansi.Strip(strings.ReplaceAll(s, "\t", "    "))
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func printableLines(text string) []string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		lines[i] = printableLine(line)
	}
	return lines
}

// collapsedRows is how many lines of a tool's output show before the rest folds behind ctrl+o.
const collapsedRows = 3

// unfoldHint ends the row that stands for what is not shown.
const unfoldHint = "(ctrl+o to expand)"

// collapse hangs output under a call, folding everything after the first few lines into one
// `… +N lines (ctrl+o to expand)` row unless the transcript is expanded.
func collapse(ctx renderContext, lines []string, style lipgloss.Style) []string {
	width := max(ctx.width-resultIndent, 10)
	whole := ctx.expanded || ctx.detailed || ctx.verbose
	var clipped []string
	for _, line := range lines {
		line = printableLine(line)
		if ansi.StringWidth(line) > width {
			if whole {
				clipped = append(clipped, strings.Split(ansi.Hardwrap(line, width, true), "\n")...)
				continue
			}
			line = ansi.Truncate(line, width, ctx.theme.Glyphs.Ellipsis)
		}
		clipped = append(clipped, line)
	}
	if whole || len(clipped) <= collapsedRows+1 {
		return resultLines(ctx, clipped, style)
	}
	hidden := len(clipped) - collapsedRows
	out := resultLines(ctx, clipped[:collapsedRows], style)
	more := fmt.Sprintf("%s +%d %s %s", ctx.theme.Glyphs.Ellipsis, hidden, plural(hidden, "line", "lines"), unfoldHint)
	return append(out, strings.Repeat(" ", resultIndent)+ctx.theme.Faint().Render(more))
}

// header is what the start of a session shows beside the logo.
type header struct {
	name, version, model, effort, account, folder, branch string
}

// cardWidth is as wide as the card of the start gets; more would only be empty.
const cardWidth = 76

// drawWelcome is the card a conversation starts with: what is working here, where, and the four keys
// that lead to everything else.
func drawWelcome(ctx renderContext) []string {
	t := ctx.theme
	g := t.Glyphs
	h := ctx.header
	sep := t.Faint().Render(" " + g.Separator + " ")
	var using []string
	for i, part := range []string{h.model, h.effort, h.account} {
		switch {
		case part == "":
		case i == 0:
			using = append(using, t.Fg(t.Palette.Code).Render(part))
		default:
			using = append(using, t.Dim().Render(part))
		}
	}
	folder := t.Fg(t.Palette.Text).Render(h.folder)
	if h.branch != "" {
		folder += sep + t.Fg(t.Palette.Accent).Render(h.branch)
	}
	title := t.Bold().Render(h.name)
	if h.version != "" {
		title += " " + t.Dim().Render(h.version)
	}
	mark := ansi.StringWidth(g.Logo[0])
	width := min(ctx.width, cardWidth)
	if ctx.flat || width < mark+30 {
		out := []string{title, strings.Join(using, sep), folder}
		for i, line := range out {
			out[i] = ansi.Truncate(line, max(ctx.width, 1), g.Ellipsis)
		}
		return out
	}
	var keys []string
	for _, k := range [][2]string{{"/", "commands"}, {"@", "files"}, {"!", "shell"}, {"?", "shortcuts"}} {
		keys = append(keys, t.Fg(t.Palette.Suggestion).Bold(true).Render(k[0])+" "+t.Dim().Render(k[1]))
	}
	const pad = 3
	logo := func(i int) string { return t.Glow(g.Logo[i]) }
	gap := strings.Repeat(" ", pad)
	body := []string{
		"",
		gap + logo(0) + gap + strings.Join(using, sep),
		gap + logo(1) + gap + folder,
		gap + logo(2) + gap + strings.Join(keys, "  "),
		"",
	}
	return card(t, title, body, width)
}

// card frames lines, with a title set into its upper edge. The edge runs through the product's two
// colours from left to right, so the uprights have the colours the rules meet them in.
func card(t *theme.Theme, title string, body []string, width int) []string {
	g := t.Glyphs
	dashes := func(from, n int) string { return t.GlowPart(strings.Repeat(g.Rule, max(n, 0)), from, width) }
	left, right := t.GlowPart(g.Side, 0, width), t.GlowPart(g.Side, width-1, width)
	title = ansi.Truncate(title, max(width-8, 1), g.Ellipsis)
	taken := 4 + ansi.StringWidth(title)
	out := []string{t.GlowPart(g.Corners[0], 0, width) + dashes(1, 1) + " " + title + " " + dashes(taken, width-taken-1) + t.GlowPart(g.Corners[1], width-1, width)}
	for _, line := range body {
		line = ansi.Truncate(line, width-3, g.Ellipsis)
		out = append(out, left+line+strings.Repeat(" ", width-2-ansi.StringWidth(line))+right)
	}
	return append(out, t.GlowPart(g.Corners[2], 0, width)+dashes(1, width-2)+t.GlowPart(g.Corners[3], width-1, width))
}

// band draws text on the faint background that marks what the person typed, over the whole width.
func band(ctx renderContext, marker, text string, mark lipgloss.Style) []string {
	t := ctx.theme
	shade := func(s lipgloss.Style) lipgloss.Style {
		if t.Plain || t.Palette.UserBackground == nil {
			return s
		}
		return s.Background(t.Palette.UserBackground)
	}
	var out []string
	indent := ansi.StringWidth(marker)
	for i, line := range wrapPlain(text, ctx.width-indent-1) {
		lead := strings.Repeat(" ", indent)
		if i == 0 {
			lead = marker
		}
		pad := max(ctx.width-indent-ansi.StringWidth(line), 0)
		if ctx.flat {
			// A screen reader would read the padding, and a band is for eyes.
			pad, shade = 0, func(s lipgloss.Style) lipgloss.Style { return s }
		}
		out = append(out, shade(mark).Render(lead)+shade(t.Fg(t.Palette.Text)).Render(line+strings.Repeat(" ", pad)))
	}
	return out
}

func drawUser(ctx renderContext, b *block) []string {
	t := ctx.theme
	text := b.text
	if b.images > 0 && !strings.Contains(text, "[Image #") {
		text = strings.TrimSpace(text + fmt.Sprintf(" [%d %s]", b.images, plural(b.images, "image", "images")))
	}
	marker, style := t.Glyphs.Prompt+" ", t.Fg(t.Palette.Suggestion).Bold(true)
	if rest, ok := strings.CutPrefix(text, "!"); ok && !strings.Contains(text, "\n") {
		text, marker, style = strings.TrimSpace(rest), t.Glyphs.Bang+" ", t.Fg(t.Palette.ShellBorder)
	}
	if ctx.flat {
		marker = "You: "
	}
	out := band(ctx, marker, text, style)
	if b.origin != "" {
		out = append(out, strings.Repeat(" ", gutter)+t.Faint().Render("from "+b.origin))
	}
	if ctx.detailed && !b.at.IsZero() {
		out = append(out, strings.Repeat(" ", gutter)+t.Faint().Render(b.at.Format("15:04:05")))
	}
	return out
}

func drawAnswer(ctx renderContext, b *block) []string {
	t := ctx.theme
	marker, room := t.Fg(t.Palette.Suggestion).Render(t.Glyphs.Bullet)+" ", ctx.width-gutter
	if ctx.flat {
		// The speaker's name has a row of its own, so that the answer is wrapped and indented as ever.
		marker, room = "", ctx.width
	}
	body := b.stream.Render(max(room, 10))
	if len(body) == 0 {
		return nil
	}
	out := hang(marker, body)
	if ctx.flat {
		out = append([]string{ctx.agentName + ":"}, body...)
	}
	if ctx.detailed && b.done {
		stamp := b.at.Format("15:04:05")
		if b.model != "" {
			stamp += " " + t.Glyphs.Separator + " " + b.model
		}
		out = append(out, strings.Repeat(" ", max(ctx.width-ansi.StringWidth(stamp), 0))+t.Faint().Render(stamp))
	}
	return out
}

// thinkingText is the model's reasoning itself.
func thinkingText(ctx renderContext, b *block) []string {
	t := ctx.theme
	style := t.Dim().Italic(true)
	text := strings.TrimSpace(b.stream.Text())
	if text == "" {
		return nil
	}
	var out []string
	for i, line := range wrapPlain(text, ctx.width-gutter) {
		lead := strings.Repeat(" ", gutter)
		if i == 0 {
			lead = t.Glyphs.Thought + " "
		}
		out = append(out, style.Render(lead+line))
	}
	return out
}

func drawNotice(ctx renderContext, b *block) []string {
	t := ctx.theme
	style, marker := t.Dim(), t.Glyphs.Notice
	switch b.level {
	case NoticeWarning:
		style, marker = t.Fg(t.Palette.Warning), t.Glyphs.Warning
	case NoticeError:
		style, marker = t.Fg(t.Palette.Error), t.Glyphs.Cross
	}
	lines := wrapPlain(b.text, ctx.width-gutter)
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	return hang(style.Render(marker)+" ", lines)
}

func drawShell(ctx renderContext, b *block) []string {
	t := ctx.theme
	out := band(ctx, t.Glyphs.Bang+" ", b.text, t.Fg(t.Palette.ShellBorder))
	if !b.tool.finished {
		note := "Running" + t.Glyphs.Ellipsis
		if d := ctx.now.Sub(b.tool.started); d >= 2*time.Second {
			note += " " + formatElapsed(d)
		}
		if ctx.background != "" {
			note += " " + t.Glyphs.Separator + " " + ctx.background + " to run in the background"
		}
		return append(out, hangPrefix(ctx)+t.Dim().Render(note))
	}
	if strings.TrimSpace(b.tool.output) == "" {
		return append(out, hangPrefix(ctx)+t.Dim().Render("(no output)"))
	}
	style := t.Dim()
	if b.tool.isError {
		style = t.Fg(t.Palette.Error)
	}
	return append(out, collapse(ctx, strings.Split(strings.TrimRight(b.tool.output, "\n"), "\n"), style)...)
}

// liveBullet blinks between bright and faint: a call in flight, without spending a line on it.
func liveBullet(ctx renderContext) string {
	t := ctx.theme
	if ctx.blink {
		return t.Fg(t.Palette.Accent).Render(t.Glyphs.Bullet)
	}
	return t.Faint().Render(t.Glyphs.Bullet)
}

func bullet(ctx renderContext, call *toolCall) string {
	t := ctx.theme
	switch {
	case !call.finished:
		return liveBullet(ctx)
	case call.stopped:
		return t.Fg(t.Palette.Warning).Render(t.Glyphs.Bullet)
	case call.isError:
		return t.Fg(t.Palette.Error).Render(t.Glyphs.Bullet)
	}
	return t.Fg(t.Palette.Success).Render(t.Glyphs.Bullet)
}

func callTitle(ctx renderContext, display, arg string) string {
	t := ctx.theme
	title := t.Bold().Render(display)
	if arg == "" {
		return title
	}
	if room := ctx.width - gutter - ansi.StringWidth(display) - 2; room > 4 {
		arg = ansi.Truncate(arg, room, t.Glyphs.Ellipsis)
	}
	return title + t.Faint().Render("(") + t.Fg(t.Palette.Code).Render(arg) + t.Faint().Render(")")
}

// drawTool is a call with a row of its own: its title, then its result.
func drawTool(ctx renderContext, b *block) []string {
	t := ctx.theme
	call := b.tool
	whole := ctx.expanded || ctx.detailed || ctx.verbose
	switch kindOf(call.name) {
	case kindTodo:
		// The list itself is under the spinner; the call that changed it says nothing more.
		if !ctx.detailed {
			return nil
		}
	case kindAsk:
		if !call.finished && !ctx.detailed {
			return nil
		}
		if len(call.answers) > 0 {
			out := []string{bullet(ctx, call) + " " + t.Bold().Render("You answered")}
			return append(out, answerLines(ctx, call.answers)...)
		}
	case kindCheck:
		if call.receipt != nil {
			return drawReceipt(ctx, call)
		}
	case kindPlan:
		plan := stringArg(call.input, "plan")
		if !call.finished && !ctx.detailed {
			return nil
		}
		if plan != "" {
			out := []string{bullet(ctx, call) + " " + t.Bold().Render("Plan")}
			return append(out, drawPlan(ctx, plan)...)
		}
	case kindLater:
		// What the tool answers is for the agent. A person reads what hangs on the question.
		if call.finished && !call.isError && !whole {
			display, arg := toolTitle(call.name, call.input, ctx.cwd)
			out := []string{bullet(ctx, call) + " " + callTitle(ctx, display, arg)}
			if why := oneLine(stringArg(call.input, "why")); why != "" {
				out = append(out, resultLines(ctx, wrapPlain(why, ctx.width-resultIndent), t.Dim())...)
			}
			return out
		}
	case kindMemory:
		if !ctx.detailed && !ctx.expanded {
			return drawRemembered(ctx, call)
		}
	case kindAgent:
		if !ctx.detailed && !ctx.expanded {
			return drawAgents(ctx, []*block{b})
		}
	}

	display, arg := toolTitle(call.name, call.input, ctx.cwd)
	if whole && kindOf(call.name) == kindShell {
		arg = strings.TrimSpace(stringArg(call.input, "command"))
	}
	out := []string{bullet(ctx, call) + " " + callTitle(ctx, display, arg)}
	if whole && (strings.Contains(arg, "\n") || ansi.StringWidth(arg) > ctx.width-gutter-len(display)-2) {
		// In full means in full: a command too long for the title goes under it.
		out = []string{bullet(ctx, call) + " " + t.Bold().Render(display)}
		for _, line := range wrapPlain(arg, ctx.width-gutter) {
			out = append(out, strings.Repeat(" ", gutter)+t.Fg(t.Palette.Text).Render(line))
		}
	}
	for _, c := range call.children {
		for _, line := range c.draw(narrower(ctx, gutter)) {
			out = append(out, strings.Repeat(" ", gutter)+line)
		}
	}
	if !call.finished {
		if call.progress != "" {
			return append(out, collapse(ctx, tailLines(call.progress, collapsedRows+1), t.Dim())...)
		}
		if len(call.children) == 0 {
			out = append(out, hangPrefix(ctx)+t.Dim().Render(ctx.working()))
		}
		return out
	}
	if call.stopped {
		return append(out, hangPrefix(ctx)+t.Fg(t.Palette.Warning).Render("Interrupted"))
	}
	if len(call.change) > 0 && !call.isError {
		for _, change := range call.change {
			out = append(out, drawChange(ctx, change, len(call.change) > 1)...)
		}
		return out
	}
	text := strings.TrimRight(call.output, "\n")
	if call.isError {
		if text == "" {
			text = "failed"
		}
		lines := strings.Split(text, "\n")
		if kindOf(call.name) == kindEdit {
			lines[0] = "Could not change the file: " + lines[0]
		}
		if !whole {
			// The first line says what went wrong; the rest is a ctrl+o away.
			lines = lines[:1]
		}
		return append(out, collapse(ctx, lines, t.Fg(t.Palette.Error))...)
	}
	if !whole {
		if summary := toolSummary(call.name, call.input, call.output); summary != "" {
			return append(out, hangPrefix(ctx)+t.Dim().Render(summary))
		}
	}
	if text == "" {
		return append(out, hangPrefix(ctx)+t.Dim().Render("(no output)"))
	}
	return append(out, collapse(ctx, strings.Split(text, "\n"), t.Dim())...)
}

func narrower(ctx renderContext, by int) renderContext {
	ctx.width = max(ctx.width-by, 10)
	return ctx
}

func answerLines(ctx renderContext, answers []string) []string {
	var lines []string
	for _, a := range answers {
		lines = append(lines, wrapPlain(ctx.theme.Glyphs.Separator+" "+a, ctx.width-resultIndent)...)
	}
	return resultLines(ctx, lines, ctx.theme.Dim())
}

// drawChange is the summary and the inline diff of a file edit. named puts the file before the counts,
// for a call that changed several.
func drawChange(ctx renderContext, change FileChange, named bool) []string {
	t := ctx.theme
	whole := ctx.expanded || ctx.detailed
	width := max(ctx.width-resultIndent-1, 16)
	prefix := ""
	if named {
		prefix = relPath(change.Path, ctx.cwd) + ": "
	}
	var rows []string
	var summary string
	if change.Before == "" {
		n := countLines(change.After)
		summary = fmt.Sprintf("Wrote %d %s", n, plural(n, "line", "lines"))
		limit := 10
		if whole {
			limit = 0
		}
		rows = codeRows(t, change.Path, change.After, width, limit)
	} else {
		lines := diff.Lines(change.Before, change.After)
		summary = changeSummary(diff.Count(lines))
		limit := 60
		if whole {
			limit = 0
		}
		rows = diff.Render(t, diff.Source{Path: change.Path, Before: change.Before, After: change.After, Line: change.Line}, lines, width, limit)
	}
	if prefix != "" {
		summary = prefix + strings.ToLower(summary[:1]) + summary[1:]
	}
	out := []string{hangPrefix(ctx) + t.Dim().Render(ansi.Truncate(summary, width, t.Glyphs.Ellipsis))}
	for _, row := range rows {
		out = append(out, strings.Repeat(" ", resultIndent+1)+row)
	}
	return out
}

// changeSummary is "Added 2 lines, removed 1 line".
func changeSummary(added, removed int) string {
	var parts []string
	if added > 0 {
		parts = append(parts, fmt.Sprintf("added %d %s", added, plural(added, "line", "lines")))
	}
	if removed > 0 {
		parts = append(parts, fmt.Sprintf("removed %d %s", removed, plural(removed, "line", "lines")))
	}
	if len(parts) == 0 {
		return "No lines changed"
	}
	return capital(strings.Join(parts, ", "))
}

// codeRows is a file as numbered, coloured lines, at most max of them (0 for all).
func codeRows(t *theme.Theme, path, text string, width, max int) []string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	coloured := syntax.Lines(t, path, text)
	gutter := len(itoa(len(lines)))
	var out []string
	for i, line := range lines {
		if max > 0 && i == max && len(lines) > max+1 {
			out = append(out, t.Faint().Render(fmt.Sprintf("%s +%d lines %s", t.Glyphs.Ellipsis, len(lines)-max, unfoldHint)))
			break
		}
		code := t.Fg(t.Palette.Text).Render(strings.ReplaceAll(line, "\t", "    "))
		if i < len(coloured) && coloured[i] != nil {
			code = ""
			for _, span := range coloured[i] {
				style := t.Fg(t.Palette.Text)
				if span.Color != nil {
					style = t.Fg(span.Color).Italic(span.Italic)
				}
				code += style.Render(strings.ReplaceAll(span.Text, "\t", "    "))
			}
		}
		number := itoa(i + 1)
		out = append(out, t.Faint().Render(strings.Repeat(" ", gutter-len(number))+number+"  ")+ansi.Truncate(code, width-gutter-2, t.Glyphs.Ellipsis))
	}
	return out
}

func tailLines(text string, n int) []string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// drawTodoLines draws a todo list at an indent; hang puts the first row behind `⎿`.
func drawTodoLines(ctx renderContext, items []Todo, indent int, hangFirst bool) []string {
	t := ctx.theme
	g := t.Glyphs
	var out []string
	for i, item := range items {
		var mark, text string
		room := max(ctx.width-indent-2, 8)
		short := func(s string) string { return ansi.Truncate(s, room, g.Ellipsis) }
		switch item.Status {
		case TodoDone:
			mark = t.Fg(t.Palette.Success).Render(g.Check)
			text = t.Faint().Strikethrough(true).Render(short(item.Text))
		case TodoActive:
			mark = t.Fg(t.Palette.Accent).Render(g.BoxActive)
			name := item.ActiveText
			if name == "" {
				name = item.Text
			}
			text = t.Bold().Render(short(name))
		default:
			mark = t.Dim().Render(g.Box)
			text = t.Dim().Render(short(item.Text))
		}
		prefix := strings.Repeat(" ", indent)
		if i == 0 && hangFirst {
			prefix = hangPrefix(ctx)
		}
		out = append(out, prefix+mark+" "+text)
	}
	return out
}

// joinHint adds a hint to a line when there is room for all of it: half a hint is only noise.
func joinHint(line, hint string, width int) string {
	if ansi.StringWidth(line)+ansi.StringWidth(hint) > width {
		return ansi.Truncate(line, width, "")
	}
	return line + hint
}
