package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

// item is one entry of the transcript as it is shown: a block, or several that fold into one. What
// the agent only looked at (files read, searches, commands, the thinking between them) becomes a single
// line when it is over, and agents working side by side share one tree.
type item struct {
	blocks []*block
	fold   foldKind
	// open shows a folded item call by call: a click on its line.
	open  bool
	cache renderCache
}

type foldKind int

const (
	foldNone foldKind = iota
	foldLooks
	foldAgents
)

// foldOf says which fold a block may join.
func foldOf(b *block) foldKind {
	switch {
	case b.kind == blockThinking:
		return foldLooks
	case b.kind == blockTool && kindOf(b.tool.name).folds():
		return foldLooks
	case b.kind == blockTool && kindOf(b.tool.name) == kindAgent:
		return foldAgents
	}
	return foldNone
}

// place puts a block into the transcript's items, joining the last one when both fold alike.
func (m *Model) place(b *block) {
	fold := foldOf(b)
	// What inline mode has printed into the scrollback cannot grow any more.
	if n := len(m.items); n > m.committed && fold != foldNone && m.items[n-1].fold == fold {
		m.items[n-1].blocks = append(m.items[n-1].blocks, b)
		return
	}
	m.items = append(m.items, &item{blocks: []*block{b}, fold: fold})
}

// remove takes a block out of the transcript: a reply the engine discarded.
func (m *Model) remove(b *block) {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i] == b {
			m.blocks = append(m.blocks[:i], m.blocks[i+1:]...)
			break
		}
	}
	for i := len(m.items) - 1; i >= 0; i-- {
		it := m.items[i]
		for j := len(it.blocks) - 1; j >= 0; j-- {
			if it.blocks[j] != b {
				continue
			}
			it.blocks = append(it.blocks[:j], it.blocks[j+1:]...)
			if len(it.blocks) == 0 {
				m.items = append(m.items[:i], m.items[i+1:]...)
			}
			return
		}
	}
}

func (it *item) live() bool {
	for _, b := range it.blocks {
		if b.live() {
			return true
		}
	}
	return false
}

// render is the item's lines. current is true for the transcript's last item while a turn runs: its
// fold is still being written, so it shows what is going on instead of the summary.
func (it *item) render(ctx renderContext, current bool) []string {
	if it.fold == foldNone {
		ctx.expanded = ctx.expanded || it.open
		return it.blocks[0].render(ctx)
	}
	live := it.live()
	key := ctx.key()
	key.expanded, key.current = it.open, current
	for _, b := range it.blocks {
		key.version += b.version + 1
		if b.kind == blockTool {
			for _, c := range b.tool.children {
				key.version += c.version
			}
		}
	}
	if live || current {
		// The elapsed seconds and the blinking bullet are part of what a working item shows.
		key.second, key.blink, key.asking = ctx.now.Unix(), ctx.blink, ctx.asking
	}
	if it.cache.valid && it.cache.key == key {
		return it.cache.lines
	}
	var lines []string
	switch {
	case it.open:
		inner := ctx
		inner.expanded = true
		for _, b := range it.blocks {
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, b.draw(inner)...)
		}
	case it.fold == foldAgents:
		lines = drawAgents(ctx, it.blocks)
	case live || current:
		lines = drawLooking(ctx, it.blocks)
	default:
		lines = drawLooked(ctx, it.blocks)
	}
	it.cache = renderCache{key: key, lines: lines, valid: true}
	return lines
}

// calls are the tool calls among blocks.
func calls(blocks []*block) []*toolCall {
	var out []*toolCall
	for _, b := range blocks {
		if b.kind == blockTool {
			out = append(out, b.tool)
		}
	}
	return out
}

// thought is how long the blocks' reasoning took, in all.
func thought(blocks []*block) time.Duration {
	var d time.Duration
	for _, b := range blocks {
		if b.kind == blockThinking && b.done {
			d += max(b.ended.Sub(b.at), time.Second)
		}
	}
	return d
}

// drawLooked is a fold that is over: one line, and a line for each call that failed.
func drawLooked(ctx renderContext, blocks []*block) []string {
	t := ctx.theme
	var ended, failed, browser []*toolCall
	stopped := 0
	for _, c := range calls(blocks) {
		switch {
		case c.stopped:
			stopped++
		case c.isError && kindOf(c.name) != kindShell:
			failed = append(failed, c)
		case kindOf(c.name) == kindBrowser:
			browser = append(browser, c)
		default:
			ended = append(ended, c)
			if c.isError {
				failed = append(failed, c)
			}
		}
	}
	summary := tally(ended)
	if len(ended) == 1 {
		summary = firstOf(didOne(ended[0], ctx.cwd, ctx.width-gutter), summary)
	}
	if d := thought(blocks); d > 0 {
		head := "Thought for " + formatElapsed(d)
		if summary != "" {
			head += ", " + strings.ToLower(summary[:1]) + summary[1:]
		}
		summary = head
	}
	pad := strings.Repeat(" ", gutter)
	var out []string
	if summary != "" {
		lead := t.Fg(t.Palette.Success).Render(t.Glyphs.Check) + " "
		if len(ended) == 0 {
			lead = t.Dim().Render(t.Glyphs.Thought) + " "
		}
		if ctx.flat {
			lead = pad
		}
		for _, line := range wrapPlain(summary, ctx.width-gutter) {
			out = append(out, lead+countsOf(t, line))
			lead = pad
		}
	}
	for _, c := range browser {
		lead := t.Fg(t.Palette.Success).Render(t.Glyphs.Check) + " "
		if ctx.flat {
			lead = pad
		}
		out = append(out, lead+countsOf(t, browsed(c, ctx.width-gutter)))
	}
	if ctx.showThinking {
		for _, b := range blocks {
			if b.kind == blockThinking {
				out = append(out, thinkingText(ctx, b)...)
			}
		}
	}
	if stopped > 0 {
		out = append(out, pad+t.Dim().Render(fmt.Sprintf("Did not finish %d %s", stopped, plural(stopped, "call", "calls"))))
	}
	for i, c := range failed {
		if i == collapsedRows {
			out = append(out, hangPrefix(ctx)+t.Dim().Render(fmt.Sprintf("%s and %d more failed", t.Glyphs.Ellipsis, len(failed)-i)))
			break
		}
		out = append(out, failureLine(ctx, c))
	}
	if ctx.verbose {
		for _, b := range blocks {
			if b.kind == blockTool {
				out = append(out, b.draw(ctx)...)
			}
		}
	}
	return out
}

// countsOf is a summary with its numbers, and what stands between backticks, brighter than the words
// around them: how much was done and to what is what the eye looks for.
func countsOf(t *theme.Theme, line string) string {
	var b strings.Builder
	for i, part := range strings.Split(line, "`") {
		if i%2 == 1 {
			b.WriteString(t.Fg(t.Palette.Code).Render(part))
			continue
		}
		for part != "" {
			n := strings.IndexAny(part, "0123456789")
			if n < 0 {
				n = len(part)
			}
			if n > 0 {
				b.WriteString(t.Dim().Render(part[:n]))
			}
			part = part[n:]
			// "12s" and "1m" are one figure.
			if n = len(part) - len(strings.TrimLeft(strings.TrimLeft(part, "0123456789"), "smh")); n > 0 {
				b.WriteString(t.Bold().Render(part[:n]))
				part = part[n:]
			}
		}
	}
	return b.String()
}

// didOne says what a single call did by name, where "ran 1 command" would say less in as many words.
// The name stands between backticks, for countsOf; "" leaves it to the tally.
func didOne(c *toolCall, cwd string, width int) string {
	_, arg := toolTitle(c.name, c.input, cwd)
	verb := ""
	switch kindOf(c.name) {
	case kindShell:
		verb = "Ran"
	case kindRead:
		verb = "Read"
	case kindFetch:
		verb = "Fetched"
	case kindWeb:
		verb, arg = "Searched the web for", stringArg(c.input, "query")
	case kindSearch:
		verb, arg = "Searched for", firstOf(stringArg(c.input, "pattern"), stringArg(c.input, "query"))
	case kindSkill:
		verb = "Read the skill"
	case kindWait:
		verb = "Waited for"
		if strings.Contains(c.output, " in the background as ") {
			verb = "Waits in the background for"
		}
	}
	arg = oneLine(strings.ReplaceAll(arg, "`", "'"))
	if verb == "" || arg == "" {
		return ""
	}
	// A third of the line is kept for the time it may have taken to think before.
	return verb + " `" + ansi.Truncate(arg, max(width-len(verb)-24, 12), "…") + "`"
}

// failureLine is one failed call: what it was, and the first line of why. The rest is in the detailed
// transcript.
func failureLine(ctx renderContext, c *toolCall) string {
	t := ctx.theme
	display, arg := toolTitle(c.name, c.input, ctx.cwd)
	what := arg
	if kindOf(c.name) != kindShell {
		what = strings.TrimSpace(display + " " + arg)
	}
	why := lastSolidLine(c.output)
	if strings.HasPrefix(why, "[") && strings.HasSuffix(why, "]") {
		// "[exit code 1]" was added for the model; what the program itself said last tells more.
		why = firstOf(lastSolidLine(strings.TrimSuffix(strings.TrimRight(c.output, "\n "), why)), why)
	}
	if kindOf(c.name) != kindShell {
		why = oneLine(c.output)
	}
	room := max(ctx.width-resultIndent, 10)
	what = ansi.Truncate(what, max(room/2, 10), t.Glyphs.Ellipsis)
	line := t.Fg(t.Palette.Error).Render(t.Glyphs.Cross+" "+what) + t.Dim().Render(" "+t.Glyphs.Separator+" "+strings.ReplaceAll(why, "\t", " "))
	return hangPrefix(ctx) + ansi.Truncate(line, room, t.Glyphs.Ellipsis)
}

// lastSolidLine is the last line with something on it: what a failing command says at the end.
func lastSolidLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// drawLooking is a fold being written: what runs now, with the command or the file under it and the
// last lines it printed. Between two calls the last one stays, so the place does not collapse and
// open again for every call.
func drawLooking(ctx renderContext, blocks []*block) []string {
	t := ctx.theme
	all := calls(blocks)
	if len(all) == 0 {
		if !blocks[len(blocks)-1].live() {
			return drawLooked(ctx, blocks)
		}
		if ctx.showThinking {
			var out []string
			for _, b := range blocks {
				out = append(out, thinkingText(ctx, b)...)
			}
			return out
		}
		return nil
	}
	var running []*toolCall
	for _, c := range all {
		if !c.finished {
			running = append(running, c)
		}
	}
	if len(running) == 0 {
		running = all[len(all)-1:]
	}
	first := running[0]
	head := doing(first.name, first.input, ctx.cwd)
	if len(running) > 1 {
		head = fmt.Sprintf("Making %d calls", len(running))
	}
	style := t.Fg(t.Palette.Text)
	elapsed := ""
	// While a question is open a call may well be waiting behind it: its clock would count the person.
	if !first.finished && !ctx.asking {
		if d := ctx.now.Sub(first.started); d >= 2*time.Second {
			elapsed = " " + t.Glyphs.Separator + " " + formatElapsed(d)
		}
	}
	done := len(all) - len(running)
	if done > 0 {
		elapsed += fmt.Sprintf(" %s +%d done", t.Glyphs.Separator, done)
	}
	room := max(ctx.width-gutter-ansi.StringWidth(elapsed), 10)
	lead := liveBullet(ctx) + " "
	if ctx.flat {
		lead = strings.Repeat(" ", gutter)
	}
	out := []string{lead + style.Render(ansi.Truncate(head, room, t.Glyphs.Ellipsis)) + t.Dim().Render(elapsed)}
	inner := max(ctx.width-resultIndent, 10)
	for i, c := range running {
		if i == collapsedRows {
			out = append(out, strings.Repeat(" ", resultIndent)+t.Dim().Render(fmt.Sprintf("%s +%d more", t.Glyphs.Ellipsis, len(running)-i)))
			break
		}
		_, arg := toolTitle(c.name, c.input, ctx.cwd)
		sign := ""
		if kindOf(c.name) == kindShell {
			sign = t.Fg(t.Palette.ShellBorder).Render("$") + " "
		}
		prefix := hangPrefix(ctx)
		if i > 0 {
			prefix = strings.Repeat(" ", resultIndent)
		}
		out = append(out, prefix+ansi.Truncate(sign+t.Fg(t.Palette.Code).Render(arg), inner, t.Glyphs.Ellipsis))
	}
	if len(running) == 1 && !first.finished {
		if first.progress != "" {
			for _, line := range tailLines(first.progress, collapsedRows) {
				out = append(out, strings.Repeat(" ", resultIndent)+t.Faint().Render(ansi.Truncate(printableLine(line), inner, t.Glyphs.Ellipsis)))
			}
		}
		if ctx.background != "" && !ctx.asking && kindOf(first.name) == kindShell && ctx.now.Sub(first.started) >= 5*time.Second {
			out = append(out, strings.Repeat(" ", resultIndent)+t.Faint().Render("("+ctx.background+" to run in the background)"))
		}
	}
	return out
}

// drawAgents is one subagent, or a tree of those started together.
func drawAgents(ctx renderContext, blocks []*block) []string {
	t := ctx.theme
	g := t.Glyphs
	running := 0
	for _, b := range blocks {
		if b.live() {
			running++
		}
	}
	if len(blocks) == 1 {
		call := blocks[0].tool
		display, arg := toolTitle(call.name, call.input, ctx.cwd)
		if call.agent.Again {
			// The call names the agent by an id that says nothing to a person.
			display = firstOf(call.agent.Name, display)
		}
		out := []string{bullet(ctx, call) + " " + callTitle(ctx, display, arg)}
		lines := agentLines(ctx, call, false)
		for i, line := range lines {
			prefix := strings.Repeat(" ", resultIndent)
			if i == 0 {
				prefix = hangPrefix(ctx)
			}
			out = append(out, prefix+ansi.Truncate(line, max(ctx.width-resultIndent, 10), g.Ellipsis))
		}
		return out
	}
	head := fmt.Sprintf("%d agents finished", len(blocks))
	mark := t.Fg(t.Palette.Success).Render(g.Bullet)
	if running > 0 {
		head = fmt.Sprintf("Running %d agents%s", len(blocks), g.Ellipsis)
		mark = liveBullet(ctx)
	}
	out := []string{mark + " " + t.Bold().Render(head)}
	for i, b := range blocks {
		branch, trunk := g.Branch, g.Trunk
		if i == len(blocks)-1 {
			branch, trunk = g.LastBranch, "  "
		}
		_, arg := toolTitle(b.tool.name, b.tool.input, ctx.cwd)
		lines := agentLines(ctx, b.tool, true)
		room := max(ctx.width-resultIndent-1, 10)
		name := t.Fg(t.Agent(i)).Render(arg)
		out = append(out, "  "+t.Faint().Render(branch)+" "+ansi.Truncate(name+t.Dim().Render(" "+g.Separator+" ")+lines[0], room, g.Ellipsis))
		for _, line := range lines[1:] {
			out = append(out, "  "+t.Faint().Render(trunk)+" "+t.Dim().Render(g.Result)+"  "+ansi.Truncate(line, max(room-3, 10), g.Ellipsis))
		}
	}
	return out
}

// agentLines is how a subagent stands: its counts, and what it does now or why it failed.
func agentLines(ctx renderContext, call *toolCall, short bool) []string {
	t := ctx.theme
	sep := " " + t.Glyphs.Separator + " "
	running := !call.finished || call.agent.Background && call.agent.State == "running"
	uses := max(len(call.children), call.agent.ToolCalls)
	parts := []string{fmt.Sprintf("%d tool %s", uses, plural(uses, "use", "uses"))}
	if call.agent.Tokens > 0 {
		parts = append(parts, formatTokens(call.agent.Tokens)+" tokens")
	}
	end := call.ended
	if running {
		end = ctx.now
	}
	if d := end.Sub(call.started); d >= time.Second && !(running && call.agent.Background) {
		parts = append(parts, formatElapsed(d))
	}
	if call.agent.Again {
		parts = append([]string{"continued"}, parts...)
	}
	counts := strings.Join(parts, sep)
	switch {
	case stringArg(call.input, "agent_id") != "" && call.finished && !call.isError && call.agent.State == "":
		return []string{t.Dim().Render("Told it while it works")}
	case running && call.agent.Background:
		return []string{t.Dim().Render("In the background" + sep + counts)}
	case running:
		// The call itself says more than the agent's word for it, which may be no more than the tool's name.
		activity := call.agent.Detail
		if n := len(call.children); n > 0 {
			last := call.children[n-1].tool
			activity = doing(last.name, last.input, ctx.cwd)
		}
		if activity == "" {
			activity = "Starting" + t.Glyphs.Ellipsis
		}
		return []string{t.Dim().Render(counts), t.Dim().Render(activity)}
	case call.stopped:
		return []string{t.Fg(t.Palette.Warning).Render("Stopped") + t.Dim().Render(sep+counts)}
	case call.isError:
		return []string{t.Fg(t.Palette.Error).Render("Failed") + t.Dim().Render(sep+counts), t.Fg(t.Palette.Error).Render(oneLine(call.output))}
	}
	if short {
		return []string{t.Dim().Render("Done" + sep + counts)}
	}
	return []string{t.Dim().Render("Done (" + counts + ")")}
}
