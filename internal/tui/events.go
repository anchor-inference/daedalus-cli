package tui

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/tui/markdown"
)

// applyEvent folds one backend event into the transcript. replay is true for history being drawn
// from a snapshot: it is the same events, but nothing in it should ring the bell or start a timer.
func (m *Model) applyEvent(event Event, replay bool) tea.Cmd {
	now := m.now()
	switch e := event.(type) {
	case ConnectionChanged:
		return m.connectionChanged(e)
	case SessionUpdated:
		m.session = e.Info
		m.touchHeader()
	case HistoryReset:
		m.resetTranscript()
		for _, h := range e.History {
			m.applyEvent(h, true)
		}
		if m.inline() {
			// The terminal's scrollback cannot be rewritten; a reset is drawn as a fresh start below.
			m.addNotice(NoticeInfo, "History replaced; the transcript below starts again.")
		}
	case UserMessage:
		m.userMessage(e)
	case TurnStarted:
		if !replay {
			at := e.At
			if at.IsZero() {
				at = now
			}
			m.beginTurn(at)
		}
	case ThinkingDelta:
		m.retry = nil
		b := m.streamBlock(e.MessageID+"#thinking", blockThinking)
		if m.thinkingAt.IsZero() {
			m.thinkingAt = now
		}
		b.stream.Append(e.Text)
		b.touch()
		m.turnChars += len(e.Text)
	case TextDelta:
		m.retry = nil
		if t := m.byID[e.MessageID+"#thinking"]; t != nil && !t.done {
			m.closeStream(t)
		}
		m.closeThinking()
		b := m.streamBlock(e.MessageID, blockAssistant)
		b.stream.Append(e.Text)
		b.touch()
		m.turnChars += len(e.Text)
	case MessageDone:
		for _, id := range []string{e.MessageID + "#thinking", e.MessageID} {
			if b := m.byID[id]; b != nil {
				m.closeStream(b)
			}
		}
	case MessageDiscarded:
		for _, id := range []string{e.MessageID + "#thinking", e.MessageID} {
			if b := m.byID[id]; b != nil {
				m.remove(b)
				delete(m.byID, id)
			}
		}
	case RetryScheduled:
		m.retry, m.retryAt = &e, now
	case ToolStarted:
		m.retry = nil
		m.closeThinking()
		at := e.At
		if at.IsZero() {
			at = now
		}
		b := &block{kind: blockTool, id: e.ID, at: at, tool: &toolCall{name: e.Name, input: e.Input, parent: e.Parent, started: at}}
		m.byID[e.ID] = b
		if parent := m.byID[e.Parent]; e.Parent != "" && parent != nil && parent.tool != nil {
			parent.tool.children = append(parent.tool.children, b)
			parent.touch()
		} else {
			m.appendBlock(b)
		}
	case ToolProgress:
		if b := m.byID[e.ID]; b != nil && b.tool != nil {
			b.tool.progress += e.Text
			if len(b.tool.progress) > 64*1024 {
				b.tool.progress = b.tool.progress[len(b.tool.progress)-32*1024:]
			}
			b.touch()
		}
	case ToolFinished:
		if b := m.byID[e.ID]; b != nil && b.tool != nil {
			at := e.At
			if at.IsZero() {
				at = now
			}
			b.tool.finished, b.tool.output, b.tool.isError, b.tool.ended = true, e.Output, e.IsError, at
			b.tool.progress, b.tool.receipt = "", e.Receipt
			b.touch()
			if parent := m.byID[b.tool.parent]; parent != nil {
				parent.touch()
			}
		}
	case FileChanged:
		if b := m.byID[e.ToolID]; b != nil && b.tool != nil {
			b.tool.change = append(b.tool.change, e.Change)
			b.touch()
		}
	case PermissionRequested:
		if replay {
			return nil
		}
		m.openPermission(e.Request)
		return m.notify("Permission needed: " + strings.TrimSpace(e.Request.Tool+" "+oneLine(e.Request.Text)))
	case PermissionResolved:
		closed := m.dropAsk(func(d dialog) bool {
			p, ok := d.(*permissionDialog)
			return ok && p.request.ID == e.ID
		})
		if closed && e.Via != "" && e.Via != "cli" {
			m.flash("Answered in " + elsewhere(e.Via))
		}
	case RemoteChanged:
		m.remoteChanged(e.Status)
	case QuestionAsked:
		if replay {
			return nil
		}
		m.openQuestion(e.Question)
		return m.notify("A question is waiting")
	case QuestionResolved:
		open := m.dropAsk(func(d dialog) bool {
			q, ok := d.(*questionDialog)
			return ok && q.question.ID == e.ID
		})
		if open && e.Via != "" && e.Via != "cli" {
			m.flash("Answered in " + elsewhere(e.Via))
		}
	case PlanProposed:
		if replay {
			return nil
		}
		m.openPlan(e.Plan)
		return m.notify("A plan is waiting for you")
	case PlanResolved:
		m.dropAsk(func(d dialog) bool {
			p, ok := d.(*planDialog)
			return ok && p.plan.ID == e.ID
		})
	case HookRan:
		switch {
		case e.Outcome == "blocked":
			m.addNotice(NoticeWarning, "The "+e.Event+" hook stopped this: "+firstOf(e.Message, e.Command))
		case e.Outcome == "failed":
			m.addNotice(NoticeWarning, "The "+e.Event+" hook failed: "+firstOf(e.Message, e.Command))
		case e.Message != "":
			m.addNotice(NoticeInfo, e.Event+" hook: "+e.Message)
		}
	case GoalChanged:
		return m.goalChanged(e.Goal)
	case GoalNote:
		return m.goalNoted(e, replay)
	case JobsChanged:
		m.jobsChanged(e.Items, replay)
	case MCPChanged:
		m.mcpChanged(e.Servers, replay)
	case InstallsChanged:
		var cmd tea.Cmd
		if len(e.Running) < len(m.installs) {
			cmd = m.lookAtVoice(nil) // it may be what is installed now
		}
		m.installs = e.Running
		if d, ok := m.dialog.(*componentsDialog); ok {
			cmd = tea.Batch(cmd, d.installsChanged(m, e.Running))
		}
		return cmd
	case TodosChanged:
		m.todos = e.Items
		if len(e.Items) > 0 && !replay {
			m.showTodo = true
		}
	case SideQuestionsChanged:
		m.asides.items = e.Items
	case SideQuestionsAnswered:
		m.sideAnswered(e)
	case QueueChanged:
		m.queue = e.Items
	case UsageChanged:
		if m.running {
			m.turnTokens += max(e.Usage.OutputTokens-m.usage.OutputTokens, 0)
		}
		m.usage = e.Usage
	case TurnEnded:
		if replay {
			return nil
		}
		return m.endTurn(e)
	case Notice:
		m.addNotice(e.Level, e.Text)
		if m.agents != nil && !replay {
			m.flash(e.Text)
		}
		if e.Call && !replay {
			return m.notify(e.Text)
		}
	case CompactionChanged:
		m.compacting = e.Running
		if e.Running {
			m.compactAt = now
			return nil
		}
		text := "Conversation summarised"
		switch {
		case e.Err != "":
			m.addNotice(NoticeError, "The conversation could not be summarised: "+e.Err)
			return nil
		case e.Auto:
			text = "The window was filling up, so the conversation was summarised"
		}
		if e.Before > 0 {
			text += " " + m.theme.Glyphs.Separator + " " + formatTokens(e.Before) + " to " + formatTokens(e.After) + " tokens"
		}
		m.appendBlock(&block{kind: blockCompact, text: text, at: now, tool: &toolCall{output: e.Summary, finished: true}})
	case SubagentChanged:
		if b := m.byID[e.ID]; b != nil && b.tool != nil {
			b.tool.agent = e
			b.touch()
		}
	case ModelChanged:
		m.session.Model, m.session.Effort = e.Model, e.Effort
		m.touchHeader()
	case DeviceWaiting:
		if e.Waiting {
			m.waitingDevice = e.Device
			if m.waitingDevice == "" {
				m.waitingDevice = "the terminal"
			}
		} else {
			if m.waitingDevice != "" && m.running {
				m.flash(m.waitingDevice + " is back · turn resumed")
			}
			m.waitingDevice = ""
		}
	case LoginChanged:
		if d, ok := m.dialog.(*loginDialog); ok {
			d.state, d.device, d.err = e.State, e.Device, e.Err
		}
		if e.State == LoginApproved {
			m.addNotice(NoticeInfo, "Paired as "+e.Device+".")
			return m.startSession(m.options.Start)
		}
	}
	return nil
}

// elsewhere names the place a question was answered in, if not here.
func elsewhere(via string) string {
	if via == "terminal" {
		return "another terminal"
	}
	return "the " + via
}

func effortSuffix(effort string) string {
	if effort == "" {
		return ""
	}
	return " (" + effort + ")"
}

func (m *Model) lastBlock() *block {
	if len(m.blocks) == 0 {
		return nil
	}
	return m.blocks[len(m.blocks)-1]
}

func (m *Model) userMessage(e UserMessage) {
	if b := m.byID[e.ID]; e.ID != "" && b != nil {
		// The echo of a prompt drawn when it was sent.
		return
	}
	for i, q := range m.queue {
		if q.ID == e.ID || (e.ID == "" && q.Text == e.Text) {
			m.queue = append(m.queue[:i:i], m.queue[i+1:]...)
			break
		}
	}
	at := e.At
	if at.IsZero() {
		at = m.now()
	}
	text := e.Text
	if e.Display != "" {
		text = e.Display
	}
	b := &block{kind: blockUser, id: e.ID, text: text, origin: e.Origin, images: e.Images, at: at}
	if e.ID != "" {
		m.byID[e.ID] = b
	}
	m.appendBlock(b)
}

func (m *Model) streamBlock(id string, kind blockKind) *block {
	if b := m.byID[id]; b != nil && !b.done {
		return b
	}
	b := &block{kind: kind, id: id, at: m.now(), model: m.modelName(), stream: markdown.NewStream(m.md)}
	m.byID[id] = b
	m.appendBlock(b)
	return b
}

func (m *Model) closeStream(b *block) {
	if b.done {
		return
	}
	b.done = true
	b.stream.Close()
	if b.kind == blockThinking {
		b.ended = m.now()
		if !m.thinkingAt.IsZero() {
			m.thoughtFor, m.thinkingAt = m.now().Sub(m.thinkingAt), time.Time{}
		}
	}
	b.touch()
}

// closeThinking ends any reasoning still open: once the answer or a tool call starts, the model has
// stopped thinking even if the backend sent no explicit end for it.
func (m *Model) closeThinking() {
	for i := len(m.blocks) - 1; i >= 0 && i >= len(m.blocks)-6; i-- {
		if b := m.blocks[i]; b.kind == blockThinking && !b.done {
			m.closeStream(b)
		}
	}
}

func (m *Model) beginTurn(at time.Time) {
	if m.running {
		return
	}
	m.running = true
	m.turnStart = at
	m.suggestion.drop()
	m.turnChars, m.turnTokens = 0, 0
	m.thinkingAt, m.thoughtFor, m.retry = time.Time{}, 0, nil
	seed := at.UnixNano() / int64(time.Millisecond)
	m.verb = verbFor(seed)
	m.tip = tips[max(seed, -seed)%int64(len(tips))]
}

func (m *Model) endTurn(e TurnEnded) tea.Cmd {
	took := m.now().Sub(m.turnStart)
	m.running, m.retry = false, nil
	m.thinkingAt = time.Time{}
	for _, b := range m.blocks {
		if (b.kind == blockAssistant || b.kind == blockThinking) && !b.done {
			m.closeStream(b)
		}
		if b.kind == blockTool && e.Outcome != TurnCompleted {
			stopCalls(b, m.now())
		}
	}
	if e.Outcome != TurnCompleted {
		// What the agent asked went with the turn.
		m.dropAsk(func(d dialog) bool { return blocking(d) })
	}
	var next tea.Cmd
	switch e.Outcome {
	case TurnInterrupted:
		m.appendBlock(&block{kind: blockInterrupted, at: m.now()})
	case TurnFailed:
		text := firstOf(e.Err, "the turn failed")
		if help := remedies[e.Reason]; help != "" {
			text += " " + m.theme.Glyphs.Separator + " " + help
		}
		m.addNotice(NoticeError, text)
	case TurnLimited:
		if m.goalRuns() {
			// Its own limit: the goal says so when the judge has looked.
			break
		}
		m.addNotice(NoticeWarning, firstOf(e.Err, "Stopped at the limit set for a turn")+" "+m.theme.Glyphs.Separator+" write a message to go on")
	default:
		m.appendBlock(&block{kind: blockDone, text: m.doneLine(took), at: m.now()})
		if !m.goalRuns() {
			next = m.suggest()
		}
	}
	m.showLateGoalNotes()
	if m.goalRuns() {
		// The next turn begins by itself: there is nothing to suggest, and nobody to call yet.
		return nil
	}
	return tea.Batch(next, m.notify(map[TurnOutcome]string{TurnCompleted: "The turn is done", TurnInterrupted: "The turn was stopped", TurnFailed: "The turn failed", TurnLimited: "The turn stopped at a limit"}[e.Outcome]))
}

// remedies are what helps against a failure, by the protocol's word for it.
var remedies = map[string]string{
	"unauthorized":     "/login to sign in again or change the key",
	"context_exceeded": "/compact makes room",
	"context_too_long": "/compact makes room",
	"rate_limited":     "/model chooses another model",
	"overloaded":       "/model chooses another model",
	"quota_exceeded":   "/usage shows the limits",
}

// doneLine is what stays where the spinner was: "Forged for 6s · done 13:15 · 1 shell still running".
func (m *Model) doneLine(took time.Duration) string {
	sep := " " + m.theme.Glyphs.Separator + " "
	text := m.verb[1] + " for " + formatElapsed(max(took, time.Second)) + sep + "done " + m.now().Format("15:04")
	if n := m.runningJobs(); n > 0 {
		text += sep + fmt.Sprintf("%d %s still running", n, plural(n, "command", "commands"))
	}
	if waiting := m.asides.label(); waiting != "" {
		text += sep + waiting + " for you"
	}
	return text
}

func stopCalls(b *block, at time.Time) {
	for _, c := range b.tool.children {
		stopCalls(c, at)
	}
	if b.tool.finished {
		return
	}
	b.tool.finished, b.tool.stopped, b.tool.ended = true, true, at
	b.touch()
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (m *Model) runningJobs() int {
	n := 0
	for _, j := range m.jobs {
		if j.State == JobRunning {
			n++
		}
	}
	return n
}

// jobsChanged takes the new list of background jobs and says in the transcript which have ended since
// the last one: nobody is looking at them.
func (m *Model) jobsChanged(jobs []Job, replay bool) {
	running := map[string]bool{}
	for _, j := range m.jobs {
		running[j.ID] = j.State == JobRunning
	}
	for _, j := range jobs {
		if !running[j.ID] || j.State == JobRunning || replay {
			continue
		}
		what := firstOf(j.Description, oneLine(j.Command))
		switch {
		case j.State == JobKilled:
			m.addNotice(NoticeInfo, "Stopped in the background: "+what)
		case j.State == JobFailed || j.ExitCode != 0:
			m.addNotice(NoticeWarning, fmt.Sprintf("Failed in the background (exit %d): %s", j.ExitCode, what))
		default:
			m.addNotice(NoticeInfo, "Finished in the background: "+what)
		}
	}
	m.jobs = jobs
	if m.runningJobs() == 0 {
		m.footerFocus = false
	}
}

// mcpChanged names the servers that went wrong since the last list.
func (m *Model) mcpChanged(servers []MCPServer, replay bool) {
	before := map[string]MCPServer{}
	for _, s := range m.mcp {
		before[s.Name] = s
	}
	for _, s := range servers {
		old := before[s.Name]
		switch {
		case replay:
		case s.State == MCPFailed && old.State != MCPFailed:
			m.addNotice(NoticeWarning, "The MCP server "+s.Name+" did not start "+m.theme.Glyphs.Separator+" /mcp shows why")
		case s.NeedsAuth && !old.NeedsAuth:
			m.addNotice(NoticeWarning, "The MCP server "+s.Name+" needs you to sign in "+m.theme.Glyphs.Separator+" /mcp")
		}
	}
	m.mcp = servers
}

func (m *Model) modelName() string {
	for _, o := range m.models {
		if o.ID == m.session.Model && o.Label != "" {
			return o.Label
		}
	}
	return m.session.Model
}

func (m *Model) connectionChanged(e ConnectionChanged) tea.Cmd {
	was := m.conn
	m.conn, m.connAttempt, m.connRetry = e.State, e.Attempt, e.RetryIn
	switch {
	case e.State == Online && was == Reconnecting:
		if m.running {
			m.flash("Reconnected · turn resumed")
		} else {
			m.flash("Reconnected")
		}
	case e.State == Unauthorized:
		m.addNotice(NoticeError, "The server refused this device. Run /login to pair it again.")
	case e.State == Offline && was != Offline:
		text := "Disconnected from the server."
		if e.Err != "" {
			text += " " + e.Err
		}
		m.addNotice(NoticeWarning, text)
	}
	return nil
}

// notify tells a person who has switched to another window that the turn ended or that a decision
// waits. OSC 9 is a desktop notification in the terminals that have them and nothing in the others.
// tmux passes it through only wrapped, and drops it unless the person has allowed that, so there the
// bell rings as well; Apple's terminal has the bell alone.
func (m *Model) notify(text string) tea.Cmd {
	if m.focus || m.looking || !m.prefs.NotifyOn() {
		return nil
	}
	seq := "\x1b]9;" + m.options.AgentName + ": " + printableLine(text) + "\x07"
	switch {
	case os.Getenv("TMUX") != "":
		seq = "\x1bPtmux;" + strings.ReplaceAll(seq, "\x1b", "\x1b\x1b") + "\x1b\\\a"
	case os.Getenv("TERM_PROGRAM") == "Apple_Terminal":
		seq = "\a"
	}
	return tea.Raw(seq)
}

// commit prints finished blocks into the terminal's scrollback in inline mode. Blocks are committed
// strictly in order, so a finished tool call below a still-streaming answer waits for the answer:
// what reaches the scrollback can never be reordered or redrawn. A streaming answer is printed a
// finished Markdown block at a time, so the live region holds only the block being written; a live
// region that grows taller than the window makes the terminal scroll half-drawn frames into the
// scrollback, where they stay as duplicates.
func (m *Model) commit() tea.Cmd {
	if !m.inline() || m.width == 0 || !m.viewed {
		return nil
	}
	// Nothing is printed until the first frame has surely reached the terminal: Bubble Tea clears
	// the lines already on screen when a print precedes the first flush, which the renderer gate
	// measured as a wiped shell history.
	if wait := firstFlushDelay - time.Since(m.viewedAt); wait > 0 {
		if m.commitPending {
			return nil
		}
		m.commitPending = true
		return tea.Tick(wait, func(time.Time) tea.Msg { return commitMsg{} })
	}
	var printed []string
	ctx := m.renderContext(m.width, false)
	first := m.committed == 0
	add := func(lines []string, begins bool) {
		if begins && !first && len(lines) > 0 {
			printed = append(printed, "")
		}
		first = first && len(lines) == 0
		printed = append(printed, lines...)
	}
	for m.committed < len(m.items) {
		it := m.items[m.committed]
		last := m.committed == len(m.items)-1
		if it.fold != foldNone {
			if it.live() || last && m.running {
				// More calls may still join it.
				break
			}
			add(it.render(ctx, false), true)
			m.committed++
			continue
		}
		b := it.blocks[0]
		lines := b.render(ctx)
		if b.live() {
			if b.kind == blockAssistant {
				if stable := min(b.stream.StableLines(max(m.width-gutter, 10)), len(lines)); stable > b.printed {
					add(lines[b.printed:stable], b.printed == 0)
					b.printed = stable
				}
			}
			break
		}
		add(lines[min(b.printed, len(lines)):], b.printed == 0)
		m.committed++
	}
	if len(printed) == 0 {
		return nil
	}
	return tea.Println(strings.Join(m.fitted(printed), "\n"))
}

// firstFlushDelay is how long inline mode waits after the first frame before printing anything.
const firstFlushDelay = 300 * time.Millisecond

type commitMsg struct{}
