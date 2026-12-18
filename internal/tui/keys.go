package tui

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

// key routes one key press. The order is the order of precedence: the transcript view owns the
// keyboard while it is open, Ctrl+C always means something, a dialog owns the rest of the keys while
// it waits, and only then do the prompt's own keys apply.
func (m *Model) key(msg tea.KeyPressMsg) tea.Cmd {
	m.sel = nil
	if m.pager != nil {
		return m.pager.key(m, msg)
	}
	if m.dialog == nil {
		if cmd, done := m.talkKey(msg); done {
			return cmd
		}
	}
	if msg.String() == "ctrl+c" {
		return m.ctrlC()
	}
	if m.dialog != nil {
		return m.dialog.key(m, msg)
	}
	m.lastKey, m.slot = m.now(), ""
	if m.footerFocus {
		m.footerFocus = false
		switch msg.String() {
		case "enter":
			m.openTasks()
			return nil
		case "esc", "up":
			return nil
		}
	}
	if m.help {
		m.help = false
		if k := strokeOf(msg); k == "esc" || k == "?" {
			return nil
		}
	}

	var contexts []string
	if m.comp != nil && len(m.comp.items) > 0 {
		contexts = append(contexts, "Autocomplete")
	}
	if m.canBackground() {
		contexts = append(contexts, "Task")
	}
	action, taken := m.action(msg, append(contexts, "Chat", "Global", "Scroll")...)
	if taken && action == "" {
		return nil
	}
	if action != "" {
		if cmd, done := m.act(action, msg); done {
			return cmd
		}
	} else if msg.String() == "enter" {
		// The person took Enter's meaning away in their keybindings; it must not send all the same.
		return nil
	}

	if m.editor.Empty() && m.editor.VimMode() != "NORMAL" {
		switch strokeOf(msg) {
		case "right":
			if m.takeSuggestion() {
				return nil
			}
		case "?":
			if !m.shell {
				m.help = true
				return nil
			}
		case "!":
			if !m.shell {
				m.shell = true
				return nil
			}
		case "backspace":
			if m.shell {
				m.shell = false
				return nil
			}
		}
	}
	return m.edit(msg)
}

// edit gives a key to the prompt's editor.
func (m *Model) edit(msg tea.KeyPressMsg) tea.Cmd {
	switch m.editor.HandleKey(msg) {
	case textedit.Submit:
		return m.submit(SendDefault)
	case textedit.HistoryPrev:
		return m.historyPrev()
	case textedit.HistoryNext:
		m.historyNext()
		return nil
	case textedit.Handled:
		m.pendingKey = ""
		if !m.editor.Empty() {
			m.suggestion.drop()
		}
		m.refreshCompletion()
		if removed := m.editor.Removed(); removed != "" {
			m.slot = "ctrl+y brings back " + removed
		}
		if len(msg.Text) > 0 {
			// Typing means the person is back at the prompt; the transcript follows them down.
			m.port.follow, m.unseen = true, 0
		}
		return m.takePending()
	}
	return nil
}

// act does what a key is bound to. done is false when the key should go to the editor after all.
func (m *Model) act(action string, msg tea.KeyPressMsg) (cmd tea.Cmd, done bool) {
	switch action {
	case "autocomplete:accept":
		return m.accept(false), true
	case "autocomplete:dismiss":
		m.comp = nil
	case "autocomplete:previous":
		m.comp.move(-1)
	case "autocomplete:next":
		m.comp.move(1)

	case "task:background":
		keeper := m.backend.(JobKeeper)
		return m.call("background", keeper.Background), true

	case "chat:submit":
		if m.comp != nil && len(m.comp.items) > 0 {
			return m.accept(true), true
		}
		// The editor decides: after a backslash, Enter is a new line.
		return m.edit(tea.KeyPressMsg{Code: tea.KeyEnter}), true
	case "chat:queueSubmit":
		switch {
		case m.shell:
			m.completeShell()
		case strokeOf(msg) == "tab" && m.takeSuggestion():
		case m.running && !m.editor.Empty():
			return m.submit(SendQueue), true
		case strokeOf(msg) != "tab":
			return m.submit(SendDefault), true
		}
	case "chat:sendNow":
		return m.submitNow(), true
	case "chat:newline":
		m.editor.InsertText("\n")
		m.refreshCompletion()
	case "chat:cancel":
		if m.editor.Vim() && m.editor.VimMode() != "NORMAL" && !m.editor.Empty() {
			return nil, false
		}
		return m.esc(), true
	case "chat:cycleMode":
		return m.cycleGuard(), true
	case "chat:modelPicker":
		return m.openModels("/model"), true
	case "chat:thinkingToggle":
		m.prefs.ShowThinking = !m.prefs.ShowThinking
		m.flash("The thinking is " + map[bool]string{true: "shown", false: "folded away"}[m.prefs.ShowThinking])
		return tea.Batch(m.savePrefs(), m.tick()), true
	case "chat:increaseEffort", "chat:decreaseEffort":
		if _, _, selecting := m.editor.Selection(); selecting || strings.Contains(m.editor.Value(), "\n") {
			return nil, false
		}
		return m.stepEffort(map[string]int{"chat:increaseEffort": 1, "chat:decreaseEffort": -1}[action]), true
	case "chat:undo":
		m.editor.Undo()
		m.refreshCompletion()
	case "chat:externalEditor":
		return m.externalEditor(), true
	case "chat:stash":
		m.swapStash()
	case "chat:imagePaste":
		return m.pasteImage(), true
	case "chat:clearInput":
		if m.editor.Empty() {
			return tea.ClearScreen, true
		}
		m.putAway()

	case voiceAction:
		if m.options.Voice == nil {
			return nil, true
		}
		return m.talk(msg), true

	case "app:exit":
		if !m.editor.Empty() {
			return nil, false
		}
		if m.pressedTwice("ctrl+d", "Press ctrl+d again to exit") {
			return m.quit(), true
		}
		return m.tick(), true
	case "app:toggleTodos":
		m.showTodo = !m.showTodo
	case "app:toggleTranscript":
		m.openPager()
	case "app:redraw", "chat:clearScreen":
		return tea.ClearScreen, true
	case "app:suspend":
		if runtime.GOOS == "windows" {
			return nil, false
		}
		return m.releasePointer(tea.Suspend), true
	case "history:search":
		m.openHistory()
	case "history:previous":
		return m.historyPrev(), true
	case "history:next":
		m.historyNext()

	case "scroll:pageUp":
		m.scrollBy(-max(m.transcriptHeight()-2, 1))
	case "scroll:pageDown":
		m.scrollBy(max(m.transcriptHeight()-2, 1))
	case "scroll:top":
		m.port.top()
	case "scroll:bottom":
		m.port.follow, m.unseen = true, 0
	default:
		return nil, false
	}
	return nil, true
}

// canBackground says whether something runs that can be moved out of the way.
func (m *Model) canBackground() bool {
	if _, ok := m.backend.(JobKeeper); !ok {
		return false
	}
	for i := len(m.blocks) - 1; i >= 0 && i >= len(m.blocks)-20; i-- {
		b := m.blocks[i]
		if b.kind == blockShell && b.live() {
			return true
		}
		if b.kind == blockTool && b.live() && (kindOf(b.tool.name) == kindShell || kindOf(b.tool.name) == kindAgent) {
			return true
		}
	}
	return false
}

// ctrlC copies a selection, cancels a dialog, interrupts a turn, clears a draft, and exits on a
// second press, whichever of these there is.
func (m *Model) ctrlC() tea.Cmd {
	switch {
	case m.dialog != nil:
		return m.dialog.cancel(m)
	case m.editor.Selected() != "":
		text := m.editor.Selected()
		m.flash("Copied")
		return tea.Batch(tea.SetClipboard(text), m.tick())
	case m.running || m.goalRuns():
		return m.interrupt()
	case !m.editor.Empty():
		m.putAway()
		return nil
	}
	if m.pressedTwice("ctrl+c", "Press ctrl+c again to exit") {
		return m.quit()
	}
	return m.tick()
}

// putAway clears the prompt, keeping what was in it for the next Up.
func (m *Model) putAway() {
	m.draft = m.editor.Expanded()
	m.editor.Reset()
	m.shell, m.comp = false, nil
}

// esc closes what is open, interrupts a turn, and as a double press clears the prompt or, on an empty
// prompt, opens the rewind list.
func (m *Model) esc() tea.Cmd {
	switch {
	case m.running || m.goalRuns():
		return m.interrupt()
	case m.shell && m.editor.Empty():
		m.shell = false
		return nil
	case !m.editor.Empty():
		if m.pressedTwice("esc", "Press esc again to clear") {
			m.remember(m.editor.Expanded())
			m.putAway()
			return nil
		}
		return m.tick()
	}
	if m.pressedTwice("esc", "Press esc again to go back to an earlier prompt") {
		return m.openRewind()
	}
	return m.tick()
}

func (m *Model) interrupt() tea.Cmd {
	return m.call("interrupt", func(ctx context.Context) error { return m.backend.Interrupt(ctx) })
}

// cycleGuard moves to the next guard, the Shift+Tab of Claude Code. The guard is enforced by the
// executor on this machine, so the change is sent to it at once.
func (m *Model) cycleGuard() tea.Cmd {
	guards := m.guards()
	next := guards[0]
	for i, g := range guards {
		if g == m.guard {
			next = guards[(i+1)%len(guards)]
		}
	}
	return m.setGuard(next)
}

func (m *Model) stepEffort(delta int) tea.Cmd {
	levels := m.efforts()
	for i, e := range levels {
		if e != m.session.Effort {
			continue
		}
		effort := levels[step(i, delta, len(levels))]
		model := m.session.Model
		m.session.Effort = effort
		m.touchHeader()
		m.flash("Effort: " + m.effortDial(effort) + " " + effort)
		return tea.Batch(m.tick(), m.call("effort", func(ctx context.Context) error { return m.backend.SetModel(ctx, model, effort) }))
	}
	return nil
}

// swapStash puts the draft aside, or brings the one put aside back.
func (m *Model) swapStash() {
	switch {
	case !m.editor.Empty():
		m.stash = m.editor
	case m.stash != nil:
		m.editor = m.stash
		m.stash = nil
		return
	default:
		return
	}
	m.editor = textedit.New()
	m.setVim(m.prefs.Vim)
	m.comp = nil
}

// historyPrev walks back through the prompts typed in this folder. On an empty prompt, a queued
// message comes back first: Up is how Claude Code takes back what was queued.
func (m *Model) historyPrev() tea.Cmd {
	if m.editor.Empty() && m.draft != "" {
		m.recall(m.draft)
		m.draft = ""
		return nil
	}
	if m.editor.Empty() && len(m.queue) > 0 {
		return m.withdraw(false)
	}
	if m.histPos == 0 || len(m.history) == 0 {
		return nil
	}
	if m.histPos == len(m.history) {
		m.histDraft = m.editor.Value()
		if m.shell {
			m.histDraft = "!" + m.histDraft
		}
	}
	m.histPos--
	m.recall(m.history[m.histPos])
	return nil
}

func (m *Model) withdraw(now bool) tea.Cmd {
	last := m.queue[len(m.queue)-1]
	return func() tea.Msg {
		text, err := m.backend.Withdraw(m.ctx, last.ID)
		return withdrawMsg{text: text, now: now, err: err}
	}
}

func (m *Model) historyNext() {
	if m.histPos >= len(m.history) {
		m.footerFocus = m.editor.Empty() && m.jobsLabel() != ""
		return
	}
	m.histPos++
	if m.histPos == len(m.history) {
		m.recall(m.histDraft)
		return
	}
	m.recall(m.history[m.histPos])
}

// recall puts an earlier prompt into the editor, back into shell mode when it was a `!` command.
func (m *Model) recall(entry string) {
	command, shell := strings.CutPrefix(entry, "!")
	m.shell = shell
	m.editor.SetValue(command)
	m.comp = nil
}

// completeShell finishes a `!` command from the ones run before, the latest first.
func (m *Model) completeShell() {
	typed := m.editor.Value()
	for i := len(m.history) - 1; i >= 0; i-- {
		if command, ok := strings.CutPrefix(m.history[i], "!"); ok && command != typed && strings.HasPrefix(command, typed) {
			m.editor.SetValue(command)
			return
		}
	}
}

// invisible reports a character that draws nothing and can hide text from the person who pasted it:
// tags, direction marks, zero-width spaces. The joiners that emoji and some scripts are written with
// stay.
func invisible(r rune) bool {
	switch {
	case r == 0x200C || r == 0x200D:
		return false
	case r >= 0x200B && r <= 0x200F, r >= 0x202A && r <= 0x202E, r >= 0x2060 && r <= 0x2069, r == 0xFEFF, r == 0x00AD:
		return true
	case r >= 0xE0000 && r <= 0xE007F:
		return true
	}
	return false
}

// withoutInvisible drops what cannot be seen, except the tags of a flag such as Scotland's.
func withoutInvisible(s string) (string, int) {
	dropped, flag := 0, false
	clean := strings.Map(func(r rune) rune {
		if r == 0x1F3F4 {
			flag = true
			return r
		}
		tag := r >= 0xE0000 && r <= 0xE007F
		if tag && flag {
			return r
		}
		flag = false
		if invisible(r) || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			dropped++
			return -1
		}
		return r
	}, s)
	return clean, dropped
}

// submit sends what is in the prompt: a slash command, a shell command, or a message.
func (m *Model) submit(mode SendMode) tea.Cmd {
	raw := m.editor.Expanded()
	text, dropped := withoutInvisible(strings.TrimSpace(raw))
	images := m.referencedImages()
	if text == "" && len(images) == 0 {
		return nil
	}
	m.comp, m.help = nil, false
	m.port.follow, m.unseen = true, 0
	m.remember(raw)
	m.editor.Reset()
	if m.stash != nil {
		m.swapStash()
	}
	if dropped > 0 {
		m.addNotice(NoticeWarning, itoa(dropped)+" "+plural(dropped, "character", "characters")+" that cannot be seen "+plural(dropped, "was", "were")+" taken out of your message")
	}
	if m.shell {
		m.shell = false
		return m.runShell(text)
	}
	if strings.HasPrefix(text, "/") && len(images) == 0 {
		// A message may begin with a path; no command has a second slash in its name.
		name, _, _ := strings.Cut(text[1:], " ")
		if name != "" && !strings.ContainsAny(name, "/\n") {
			return m.runSlash(text)
		}
	}
	if m.shut {
		m.editor.SetValue(raw)
		m.addNotice(NoticeWarning, "Nothing is open to send this to. /model chooses a model, /login adds a provider, /resume opens an earlier conversation.")
		return m.commit()
	}
	if m.editor.Empty() {
		// A draft that came back keeps the pictures it names.
		m.images = nil
	}
	return m.send(Prompt{Text: text, Images: images, Mode: mode}, text)
}

// send gives a prompt to the agent: shown at once when it starts a turn, among the queued ones while a
// turn runs. display is what the transcript shows for it.
func (m *Model) send(prompt Prompt, display string) tea.Cmd {
	prompt.Context = append(m.attached, prompt.Context...)
	m.attached = nil
	id := m.nextID()
	prompt.ClientID = id
	if m.running {
		m.queue = append(m.queue, QueuedMessage{ID: id, Text: display, Mode: prompt.Mode})
	} else {
		b := &block{kind: blockUser, id: id, text: display, images: len(prompt.Images), at: m.now()}
		m.byID[id] = b
		m.appendBlock(b)
		m.beginTurn(m.now())
	}
	return tea.Batch(m.call("send", func(ctx context.Context) error { return m.backend.Send(ctx, prompt) }), m.commit(), m.tick())
}

// submitNow is ctrl+x ctrl+s: what is in the prompt, or else the last queued message, is read at
// once, with the command that held the agent up moved to the background.
func (m *Model) submitNow() tea.Cmd {
	if !m.editor.Empty() {
		return tea.Batch(m.stepAside(), m.submit(SendDefault))
	}
	if len(m.queue) > 0 {
		return m.withdraw(true)
	}
	return nil
}

func (m *Model) sendNow(text string) tea.Cmd {
	return tea.Batch(m.stepAside(), m.send(Prompt{Text: text}, text))
}

func (m *Model) stepAside() tea.Cmd {
	if !m.canBackground() {
		return nil
	}
	keeper := m.backend.(JobKeeper)
	return func() tea.Msg {
		// Nothing to move is no failure of the message.
		_ = keeper.Background(m.ctx)
		return nil
	}
}

// referencedImages is the pasted images whose placeholders are still in the prompt; a placeholder
// the person deleted takes its picture with it.
func (m *Model) referencedImages() []Image {
	var out []Image
	for _, n := range m.editor.Images() {
		if n >= 1 && n <= len(m.images) {
			out = append(out, m.images[n-1])
		}
	}
	return out
}

func (m *Model) remember(raw string) {
	if strings.TrimSpace(raw) == "" {
		return
	}
	entry := raw
	if m.shell {
		entry = "!" + raw
	}
	if len(m.history) == 0 || m.history[len(m.history)-1] != entry {
		m.history = append(m.history, entry)
		store, cwd := m.store, m.options.Cwd
		go func() { _ = store.AppendHistory(cwd, entry) }()
	}
	m.histPos = len(m.history)
	m.histDraft = ""
}

func (m *Model) runShell(command string) tea.Cmd {
	b := &block{kind: blockShell, text: command, at: m.now(), tool: &toolCall{name: "shell", started: m.now()}}
	id := m.nextID()
	b.id = id
	m.byID[id] = b
	m.appendBlock(b)
	return tea.Batch(m.tick(), func() tea.Msg {
		result, err := m.backend.Shell(m.ctx, command)
		return shellMsg{command: id, result: result, err: err}
	})
}

// The names under which a `!` command and its output go to the agent; they are Claude Code's, which
// models have been trained on.
const (
	shellInputTitle  = "bash-input"
	shellOutputTitle = "bash-stdout"
)

// shellDone shows a `!` command's output and gives it to the agent: at once, so it can say something
// about it, or with the next prompt when the person has turned that off.
func (m *Model) shellDone(msg shellMsg) tea.Cmd {
	b := m.byID[msg.command]
	if b == nil {
		return nil
	}
	b.tool.finished, b.tool.ended = true, m.now()
	b.touch()
	if msg.err != nil {
		b.tool.output, b.tool.isError = msg.err.Error(), true
		return m.commit()
	}
	if msg.result.Job != "" {
		b.tool.output = "Goes on in the background"
		return m.commit()
	}
	b.tool.output = msg.result.Output
	b.tool.isError = msg.result.ExitCode != 0
	if b.tool.isError {
		b.tool.output = strings.TrimRight(b.tool.output, "\n") + "\n(exit " + itoa(msg.result.ExitCode) + ")"
	}
	output := b.tool.output
	if len(output) > 16*1024 {
		output = output[:8*1024] + "\n…\n" + output[len(output)-8*1024:]
	}
	notes := []ContextNote{{Title: shellInputTitle, Text: b.text}, {Title: shellOutputTitle, Text: strings.ToValidUTF8(output, "")}}
	if !m.prefs.AnswerShellOn() || m.running {
		m.attached = append(m.attached, notes...)
		return m.commit()
	}
	// The command is on the screen already; the echo of the prompt that carries it is not drawn again.
	id := m.nextID()
	m.byID[id] = b
	m.beginTurn(m.now())
	prompt := Prompt{Text: "!" + b.text, Context: append(m.attached, notes...), ClientID: id}
	m.attached = nil
	return tea.Batch(m.call("send", func(ctx context.Context) error { return m.backend.Send(ctx, prompt) }), m.commit(), m.tick())
}

// openInEditor hands a file to the person's editor and gives what it holds afterwards to done.
func (m *Model) openInEditor(path string, done func(text string, err error) tea.Msg) tea.Cmd {
	parts := strings.Fields(m.editorCommand())
	if len(parts) == 0 {
		return nil
	}
	cmd := exec.Command(parts[0], append(parts[1:], path)...)
	// The program gets the answer, and passes it on to a conversation inside the screen of /agents.
	answer := func(text string, err error) tea.Msg {
		if m.visiting {
			return nestedMsg{m, done(text, err)}
		}
		return done(text, err)
	}
	return m.releasePointer(tea.ExecProcess(cmd, func(err error) tea.Msg {
		if err != nil {
			return answer("", err)
		}
		data, err := os.ReadFile(path)
		return answer(string(data), err)
	}))
}

// openTextInEditor opens text in the editor through a file that is deleted afterwards.
func (m *Model) openTextInEditor(text string, done func(text string, err error) tea.Msg) tea.Cmd {
	f, err := os.CreateTemp("", "prompt-*.md")
	if err != nil {
		m.flash("editor: " + err.Error())
		return m.tick()
	}
	_, _ = f.WriteString(text)
	_ = f.Close()
	path := f.Name()
	return m.openInEditor(path, func(text string, err error) tea.Msg {
		_ = os.Remove(path)
		return done(text, err)
	})
}

func (m *Model) externalEditor() tea.Cmd {
	return m.openTextInEditor(m.editor.Expanded(), func(text string, err error) tea.Msg { return editorMsg{text: text, err: err} })
}

// paste puts pasted text into the prompt, or into the dialog that is typing.
func (m *Model) paste(content string) tea.Cmd {
	if m.pager != nil {
		return nil
	}
	if m.dialog != nil {
		if p, ok := m.dialog.(paster); ok {
			p.paste(content)
		}
		if p, ok := m.dialog.(*picker); ok && p.filterable {
			return p.search(m, p.filter)
		}
		return nil
	}
	m.lastKey = m.now()
	if path := strings.TrimSpace(content); isImagePath(path) && !strings.Contains(path, "\n") {
		return m.loadImageFile(path)
	}
	m.editor.Paste(content)
	m.refreshCompletion()
	return m.takePending()
}

func (m *Model) scrollBy(delta int) {
	m.port.scroll(m.transcript(), m.transcriptHeight(), delta)
	if m.port.follow {
		m.unseen = 0
	}
}

// openBrowser shows an address in the browser of this machine. Through SSH that would be the wrong
// machine, so the address is copied instead.
func (m *Model) openBrowser(url string) tea.Cmd {
	if overSSH() {
		m.flash("Copied the link")
		return tea.Batch(tea.SetClipboard(url), m.tick())
	}
	m.flash("Opening " + url)
	return tea.Batch(m.tick(), func() tea.Msg {
		if err := runBrowser(m.ctx, url); err != nil {
			return resultMsg{op: "open " + url, err: err}
		}
		return nil
	})
}

func runBrowser(ctx context.Context, url string) error {
	name, args := "xdg-open", []string{url}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Run()
}
