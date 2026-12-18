package tui

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/tui/markdown"
	"github.com/anchor-inference/daedalus-cli/internal/tui/theme"
)

// builtins are the slash commands this client answers itself. The backend's commands and skills are
// merged in from Backend.Commands; a builtin of the same name wins, since these change the client's
// own state and the backend cannot.
var builtins = []Command{
	{Name: "help", Description: "Show the keys and the commands"},
	{Name: "clear", Description: "Start a new session in this folder; the old one stays in /resume", Aliases: []string{"new", "reset"}},
	{Name: "compact", Description: "Summarise the conversation to make room", Args: "[what to keep]"},
	{Name: "autocompact", Description: "Say when the conversation is summarised by itself", Args: "[70% | 200k]"},
	{Name: "resume", Description: "Go on with an earlier session", Aliases: []string{"continue"}},
	{Name: "rewind", Description: "Go back to an earlier prompt, files included", Aliases: []string{"checkpoint", "undo"}},
	{Name: "branch", Description: "Go on in a copy of this session", Aliases: []string{"fork"}},
	{Name: "rename", Description: "Name this session", Args: "[name]"},
	{Name: "model", Description: "Choose the model and its effort", Args: "[model] [effort]"},
	{Name: "effort", Description: "Choose how long the model thinks", Args: "[level]"},
	{Name: "context", Description: "Show what fills the context window"},
	{Name: "usage", Description: "Show tokens and cost by model", Aliases: []string{"cost", "stats"}},
	{Name: "status", Description: "Show the session, the model, the account and the versions"},
	{Name: "config", Description: "Change the settings", Aliases: []string{"settings"}},
	{Name: "permissions", Description: "See and change what runs without asking", Aliases: []string{"allowed-tools"}},
	{Name: "plan", Description: "Read and plan only, until you approve", Args: "[task]"},
	{Name: "goal", Description: "Set a goal and let the agent work until it is reached", Args: "[goal | pause | resume | clear]"},
	{Name: "diff", Description: "Look through the changes, by file and by turn"},
	{Name: "tasks", Description: "Look after the commands in the background", Aliases: []string{"ps", "jobs", "bashes"}},
	{Name: "questions", Description: "Answer what the agent asked and went on without"},
	{Name: "services", Description: "See the programs, the schedules and the log of the background service"},
	{Name: "schedule", Description: "Run a prompt at a time, also with no terminal open", Args: "[when] [prompt]", Aliases: []string{"schedules"}},
	{Name: "loop", Description: "Repeat a prompt in this conversation", Args: "[5m] [--max N] [--until \"…\"] <prompt> | stop"},
	{Name: "btw", Description: "Ask something aside, without adding it to the conversation", Args: "<question>"},
	{Name: "init", Description: "Write an AGENTS.md that describes this project"},
	{Name: "memory", Description: "See and change what the agent remembers, and the files of instructions"},
	{Name: "secrets", Description: "Give the agent passwords and tokens to use and not to see"},
	{Name: "mcp", Description: "Look after the MCP servers"},
	{Name: "components", Description: "Install, change and switch off what dae has beyond the plain agent", Args: "[name]"},
	{Name: "voice", Description: "Speak instead of typing; again ends it", Args: "[test]"},
	{Name: "websearch", Description: "Choose the search services, set their keys, and try a search", Args: "[query]"},
	{Name: "agents", Description: "See all conversations of this machine, and start, answer and stop agents in the background"},
	{Name: "background", Description: "Let this conversation go on in the background and leave", Args: "[prompt]", Aliases: []string{"bg"}},
	{Name: "skills", Description: "See the skills, switch them off and on, install and update them"},
	{Name: "packages", Description: "Look after the packages of skills, agents, commands, hooks and MCP servers"},
	{Name: "hooks", Description: "See the hooks"},
	{Name: "add-dir", Description: "Let the agent work in another folder too", Args: "<folder>"},
	{Name: "export", Description: "Save or copy the conversation as Markdown", Args: "[file]"},
	{Name: "copy", Description: "Copy the last answer, or the Nth from the end", Args: "[N]"},
	{Name: "focus", Description: "Show only the last prompt, what was done and the answer"},
	{Name: "todos", Description: "Show or hide the agent's todo list"},
	{Name: "theme", Description: "Change the colours", Args: "[name]"},
	{Name: "statusline", Description: "Set the command that draws your own line under the prompt", Args: "[command | off]"},
	{Name: "keybindings", Description: "Open your keybindings.json"},
	{Name: "vim", Description: "Switch vim editing in the prompt on or off"},
	remoteBuiltin,
	{Name: "login", Description: "Add a provider's key, or pair this terminal"},
	{Name: "logout", Description: "Forget a provider's key, or the pairing with a server", Args: "[provider]"},
	{Name: "doctor", Description: "Check the settings, the engine, the keys and the providers"},
	{Name: "exit", Description: "Leave", Aliases: []string{"quit"}},
}

// offered leaves out the commands this backend has no answer for.
func (m *Model) offered(name string) bool {
	has := true
	switch name {
	case "btw":
		_, has = m.backend.(SideAsker)
	case "questions":
		_, has = m.backend.(SideQuestionKeeper)
	case "tasks":
		_, has = m.backend.(JobKeeper)
	case "services", "schedule", "loop":
		has = m.options.Background != nil
	case "memory":
		_, has = m.backend.(MemoryLister)
	case "secrets":
		_, has = m.backend.(SecretKeeper)
	case "mcp":
		_, has = m.backend.(MCPKeeper)
	case "components":
		_, has = m.backend.(ComponentKeeper)
	case "voice":
		has = m.options.Voice != nil
	case "websearch":
		has = m.searchKeeper() != nil
	case "agents":
		_, has = m.backend.(AgentLister)
		has = has || m.options.Agents != nil
	case "background":
		has = m.options.Leave != nil || m.visiting
	case "hooks":
		_, has = m.backend.(HookLister)
	case "packages":
		_, has = m.backend.(Extender)
	case "permissions", "add-dir":
		_, has = m.backend.(RuleKeeper)
	case "rename":
		_, has = m.backend.(SessionKeeper)
	case "doctor":
		_, has = m.backend.(Doctor)
	case "goal":
		_, has = m.backend.(GoalKeeper)
	case "logout":
		if _, has = m.backend.(ProviderKeeper); !has {
			_, has = m.backend.(Unpairer)
		}
	}
	return has
}

// allCommands is the palette's list: the builtins, then the backend's commands and skills by name.
func (m *Model) allCommands() []Command {
	out := make([]Command, 0, len(builtins)+len(m.commands))
	seen := map[string]bool{}
	for _, c := range builtins {
		if !m.offered(c.Name) {
			continue
		}
		out = append(out, c)
		seen[c.Name] = true
		for _, a := range c.Aliases {
			seen[a] = true
		}
	}
	extra := make([]Command, 0, len(m.commands))
	for _, c := range m.commands {
		if !seen[c.Name] {
			extra = append(extra, c)
			seen[c.Name] = true
		}
	}
	sort.SliceStable(extra, func(i, j int) bool { return extra[i].Name < extra[j].Name })
	return append(out, extra...)
}

func (m *Model) findCommand(name string) (Command, bool) {
	for _, c := range m.allCommands() {
		if c.Name == name {
			return c, true
		}
		for _, a := range c.Aliases {
			if a == name {
				return c, true
			}
		}
	}
	return Command{}, false
}

// answer puts a command and what it did into the transcript.
func (m *Model) answer(line, text string) tea.Cmd {
	m.appendBlock(&block{kind: blockCommand, text: line, origin: text, at: m.now()})
	return m.commit()
}

// breaks are the commands that would pull the conversation out from under a running turn.
var breaks = map[string]bool{"clear": true, "compact": true, "resume": true, "rewind": true, "branch": true}

// runSlash runs a line that starts with a slash.
func (m *Model) runSlash(line string) tea.Cmd {
	name, args, _ := strings.Cut(strings.TrimPrefix(line, "/"), " ")
	args = strings.TrimSpace(args)
	command, ok := m.findCommand(name)
	if !ok {
		return m.answer(line, "There is no command /"+name+". Type / to see them all.")
	}
	if command.Source != CommandBuiltin {
		id := m.nextID()
		b := &block{kind: blockUser, id: id, text: line, at: m.now()}
		m.appendBlock(b)
		return tea.Batch(m.call("/"+command.Name, func(ctx context.Context) error { return m.backend.RunCommand(ctx, line) }), m.commit())
	}
	if m.running && breaks[command.Name] {
		return m.answer(line, "The agent is working. Press esc to stop it first, or wait for the turn to end.")
	}
	switch command.Name {
	case "help":
		m.openHelp()
	case "clear":
		return m.clearSession()
	case "compact":
		m.compacting, m.compactAt = true, m.now()
		return tea.Batch(m.call("compact", func(ctx context.Context) error { return m.backend.Compact(ctx, args) }), m.tick())
	case "autocompact":
		return m.setCompaction(line, args)
	case "resume":
		if args != "" {
			return m.startAnother(StartRequest{Resume: args})
		}
		return m.openResume()
	case "branch":
		return tea.Batch(m.answer(line, "Going on in a copy; the original stays as it is."), m.startAnother(StartRequest{Fork: true, Resume: m.session.ID}))
	case "rename":
		return m.rename(line, args)
	case "rewind":
		return m.openRewind()
	case "model":
		if args != "" {
			model, effort, _ := strings.Cut(args, " ")
			return m.setModel(line, model, strings.TrimSpace(effort))
		}
		return m.openModels(line)
	case "effort":
		if args != "" {
			return m.setModel(line, m.session.Model, args)
		}
		return m.openEffort(line)
	case "config":
		return m.openSettings("Config")
	case "status":
		return m.openSettings("Status")
	case "usage":
		return m.openSettings("Usage")
	case "context":
		return m.showContext(line)
	case "permissions":
		return m.openPermissions()
	case "plan":
		cmds := []tea.Cmd{m.setGuard(GuardPlan)}
		if args != "" {
			cmds = append(cmds, m.send(Prompt{Text: args}, args))
		} else {
			cmds = append(cmds, m.answer(line, "Plan mode is on: "+m.options.AgentName+" reads and plans, and changes nothing until you approve."))
		}
		return tea.Batch(cmds...)
	case "goal":
		return m.goalCommand(line, args)
	case "diff":
		return m.openDiff()
	case "questions":
		return m.openQuestions(line)
	case "tasks":
		m.openTasks()
	case "services":
		if args == "log" {
			return m.openBackground(logPage)
		}
		return m.openBackground(ProgramPage)
	case "schedule":
		if args == "" {
			return m.openBackground(SchedulePage)
		}
		return m.schedule(line, args)
	case "loop":
		return m.loop(line, args)
	case "btw":
		if args == "" {
			return m.answer(line, "Write the question after it: /btw what does this flag do?")
		}
		return m.openAside(args)
	case "init":
		return m.send(Prompt{Text: initPrompt}, line)
	case "memory":
		return m.openMemory()
	case "secrets":
		return m.openSecrets()
	case "mcp":
		return m.openMCP()
	case "components":
		return m.openComponents(args)
	case "voice":
		return m.slashVoice(line, args)
	case "websearch":
		return m.openWebSearch(args)
	case "agents":
		if m.options.Agents != nil {
			return m.openAgentsScreen()
		}
		return m.openAgents()
	case "background":
		return m.leaveBehind(line, args)
	case "skills":
		return m.openSkills()
	case "packages":
		return m.openPackages()
	case "hooks":
		return m.openHooks()
	case "add-dir":
		if args == "" {
			return m.answer(line, "Name the folder: /add-dir ../other")
		}
		return m.ruleCall("add-dir", "Added "+args, line, func(ctx context.Context, k RuleKeeper) error { return k.AddFolder(ctx, args) })
	case "export":
		return m.export(line, args)
	case "copy":
		return m.copyAnswer(line, args)
	case "focus":
		m.focusView = !m.focusView
		m.port.follow = true
		if m.focusView {
			m.flash("Focus view on " + m.theme.Glyphs.Separator + " /focus goes back")
		} else {
			m.flash("Focus view off")
		}
		return m.tick()
	case "todos":
		m.showTodo = !m.showTodo
		if len(m.todos) == 0 {
			return m.answer(line, "The agent has no todo list in this session.")
		}
	case "theme":
		if args != "" {
			return m.setTheme(line, args)
		}
		m.openThemes(line)
	case "statusline":
		return m.setStatusLine(line, args)
	case "keybindings":
		return m.editKeys(line)
	case "vim":
		m.setVim(!m.prefs.Vim)
		text := "Vim editing is off"
		if m.prefs.Vim {
			text = "Vim editing is on; esc goes to NORMAL"
		}
		return tea.Batch(m.savePrefs(), m.answer(line, text))
	case remoteBuiltin.Name:
		return m.remoteCommand(args)
	case "login":
		return m.openLogin()
	case "logout":
		return m.logout(line, args)
	case "doctor":
		return m.openDoctor()
	case "exit":
		return m.quit()
	}
	return nil
}

const initPrompt = `Look through this project and write an AGENTS.md at its root for the agents that will work here.

Include the commands to build, check and test it (with how to run a single test), the shape of the code that
takes reading several files to understand, and the conventions a newcomer would break. Take over what is
useful from a README, a CLAUDE.md or editor rules that are already here. Leave out what any reader can see
from the file tree, and general advice. If there is an AGENTS.md already, improve it.`

func (m *Model) clearSession() tea.Cmd {
	return func() tea.Msg {
		session, err := m.backend.Clear(m.ctx)
		return startedMsg{session: session, err: err, cleared: true}
	}
}

func (m *Model) startAnother(request StartRequest) tea.Cmd {
	return func() tea.Msg {
		session, err := m.backend.Start(m.ctx, request)
		return startedMsg{session: session, err: err, cleared: true}
	}
}

func (m *Model) rename(line, name string) tea.Cmd {
	keeper, ok := m.backend.(SessionKeeper)
	if !ok {
		return nil
	}
	if name == "" {
		return m.answer(line, "Write the name after it: /rename the cursor bug")
	}
	id := m.session.ID
	m.session.Title, m.named = name, true
	return tea.Batch(m.answer(line, "This session is now called "+name), m.call("rename", func(ctx context.Context) error { return keeper.RenameSession(ctx, id, name) }))
}

// setGuard changes what runs without asking, here and in the backend, and remembers it for the next
// session. Bypassing every check is not remembered: it is asked for each time.
func (m *Model) setGuard(guard Guard) tea.Cmd {
	m.guard = guard
	if guard != GuardBypass {
		m.prefs.Guard = guardName(guard)
	}
	return tea.Batch(m.savePrefs(), m.refreshStatus(), m.call("guard", func(ctx context.Context) error {
		return m.backend.SetGuard(ctx, guard)
	}))
}

var guardNames = map[Guard]string{GuardAsk: "ask", GuardAuto: "auto", GuardPlan: "plan", GuardEdits: "edits", GuardBypass: "bypass"}

func guardName(g Guard) string { return guardNames[g] }

func guardNamed(name string) (Guard, bool) {
	if name == "accept-edits" {
		return GuardEdits, true // as the command line calls it
	}
	for g, n := range guardNames {
		if n == name {
			return g, true
		}
	}
	return GuardAuto, false
}

func (m *Model) setVim(on bool) {
	m.prefs.Vim = on
	m.editor.SetVim(on)
	m.editor.SetVimEscape(m.prefs.VimEscape)
}

// setModel changes the model or its effort and says so once the backend has agreed.
func (m *Model) setModel(line, model, effort string) tea.Cmd {
	for _, o := range m.models {
		if strings.EqualFold(o.Label, model) {
			model = o.ID
		}
	}
	for _, o := range m.models {
		if o.ID == model && effort != "" && len(o.Efforts) == 0 {
			return m.answer(line, o.Label+noEfforts)
		}
		if o.ID == model && effort != "" && !contains(o.Efforts, effort) {
			return m.answer(line, o.Label+" has no effort "+effort+"; it has "+strings.Join(o.Efforts, ", "))
		}
	}
	change := m.side(line, func(ctx context.Context) (string, error) {
		if err := m.backend.SetModel(ctx, model, effort); err != nil {
			return "", err
		}
		name := model
		for _, o := range m.models {
			if o.ID == model && o.Label != "" {
				name = o.Label
			}
		}
		text := "The model is " + name
		if effort != "" {
			text += ", with " + effort + " effort"
		}
		return text, nil
	})
	if !m.shut {
		return change
	}
	open := m.startSession(m.options.Start)
	return func() tea.Msg {
		done := change().(sideMsg)
		if done.err != nil {
			return done
		}
		return open()
	}
}

// sideMsg is the answer of a command that had to ask the backend first.
type sideMsg struct {
	line string
	text string
	err  error
}

// side runs a command's work off the update loop and puts its answer into the transcript.
func (m *Model) side(line string, fn func(ctx context.Context) (string, error)) tea.Cmd {
	return func() tea.Msg {
		text, err := fn(m.ctx)
		return sideMsg{line: line, text: text, err: err}
	}
}

func (m *Model) sideDone(msg sideMsg) tea.Cmd {
	if msg.err != nil {
		return m.answer(msg.line, "That did not work: "+msg.err.Error())
	}
	return m.answer(msg.line, msg.text)
}

func (m *Model) setTheme(line, name string) tea.Cmd {
	if name == "auto" {
		name = ""
	}
	if name != "" && !contains(theme.Names, name) {
		if _, ok := m.customThemes()[name]; !ok {
			return m.answer(line, "There is no theme "+name+"; there are auto, "+strings.Join(m.themeNames()[1:], ", "))
		}
	}
	m.prefs.Theme = name
	m.applyTheme()
	return tea.Batch(m.savePrefs(), m.answer(line, "The colours are "+strings.ToLower(m.themeLabel(name)[:1])+m.themeLabel(name)[1:]))
}

func (m *Model) streamOf(text string) *markdown.Stream {
	s := markdown.NewStream(m.md)
	s.Append(text)
	s.Close()
	return s
}

// setStatusLine sets the command of the person's own line, shows the present one, or turns it off.
func (m *Model) setStatusLine(line, args string) tea.Cmd {
	now := m.prefs.StatusLine
	switch {
	case args == "" && (now == nil || now.Command == ""):
		return m.answer(line, "No status line is set. Give it a command that reads the session as JSON and prints a line, for example:\n/statusline jq -r '.model.display_name + \" \" + .workspace.current_dir'\nA script written for Claude Code's status line works as it is.")
	case args == "":
		command := now.Command
		input := m.statusInput()
		return m.side(line, func(ctx context.Context) (string, error) {
			out, err := tryStatus(ctx, command, input)
			if err != nil {
				return "", err
			}
			return "The status line is made by: " + command + "\n" + out, nil
		})
	case args == "off":
		m.prefs.StatusLine, m.status = nil, statusRun{wanted: m.status.wanted + 1}
		return tea.Batch(m.savePrefs(), m.answer(line, "The status line is off"))
	}
	next := StatusLine{Command: args}
	if now != nil {
		next.Padding, next.RefreshInterval = now.Padding, now.RefreshInterval
	}
	m.prefs.StatusLine = &next
	return tea.Batch(m.savePrefs(), m.refreshStatus(), m.answer(line, "The status line is made by: "+args))
}

// editKeys opens keybindings.json, with an empty one written first when there is none, and reads it
// again afterwards.
func (m *Model) editKeys(line string) tea.Cmd {
	file := m.keysFile()
	if file == "" {
		return m.answer(line, "There is no folder to keep keybindings.json in.")
	}
	if _, err := os.Stat(file); os.IsNotExist(err) {
		if err := os.MkdirAll(m.configHome(), 0o700); err != nil {
			return m.answer(line, err.Error())
		}
		if err := os.WriteFile(file, []byte(keysTemplate), 0o600); err != nil {
			return m.answer(line, err.Error())
		}
	}
	return m.openInEditor(file, func(string, error) tea.Msg { return keysEditedMsg{line: line} })
}

type keysEditedMsg struct{ line string }

func (m *Model) keysEdited(line string) tea.Cmd {
	m.keys = newKeymap(m.keysFile())
	if len(m.keys.problems) > 0 {
		return m.answer(line, strings.Join(m.keys.problems, "\n"))
	}
	return m.answer(line, "The keys are read from "+shortPath(m.keysFile()))
}

// openAside asks /btw's question and shows the answer over the prompt.
func (m *Model) openAside(question string) tea.Cmd {
	asker, ok := m.backend.(SideAsker)
	if !ok {
		return nil
	}
	m.dialog = &asideDialog{question: question, waiting: true, since: m.now()}
	return tea.Batch(m.load("aside", func(ctx context.Context) (any, error) { return asker.AskAside(ctx, question) }), m.tick())
}

// asideDialog is a side question and its answer. It is not part of the conversation and leaves
// nothing in it.
type asideDialog struct {
	question string
	answer   string
	err      string
	waiting  bool
	since    time.Time
	top      int
}

func (d *asideDialog) view(m *Model) []string {
	t := m.theme
	body := []string{t.Dim().Render(ansiTruncate(m, d.question, m.width-4)), ""}
	hint := "esc to close"
	switch {
	case d.waiting:
		body = append(body, m.spin()+" "+t.Dim().Render("Thinking about it"+t.Glyphs.Ellipsis+" "+formatElapsed(m.now().Sub(d.since))))
	case d.err != "":
		body = append(body, t.Fg(t.Palette.Error).Render(d.err))
	default:
		rows := strings.Split(m.md.Render(d.answer, max(m.width-4, 10)), "\n")
		room := max(m.pageRoom()-2, 3)
		d.top = min(max(d.top, 0), max(len(rows)-room, 0))
		hint = "c to copy " + t.Glyphs.Separator + " " + hint
		if len(rows) > room {
			rows, hint = rows[d.top:d.top+room], "↑/↓ to scroll "+t.Glyphs.Separator+" "+hint
		}
		body = append(body, rows...)
	}
	return m.framed("By the way", nil, 0, body, hint)
}

func (d *asideDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc", "enter", "q", "space":
		m.closeDialog()
	case "up", "k":
		d.top--
	case "down", "j":
		d.top++
	case "c":
		if d.answer != "" {
			m.flash("Copied the answer")
			return tea.Batch(tea.SetClipboard(d.answer), m.tick())
		}
	}
	return nil
}

func (d *asideDialog) cancel(m *Model) tea.Cmd {
	m.closeDialog()
	return nil
}

func (d *asideDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	if msg.kind != "aside" {
		return nil
	}
	d.waiting = false
	if msg.err != nil {
		d.err = msg.err.Error()
	} else if text, ok := msg.data.(string); ok {
		d.answer = text
	}
	return nil
}

// ruleCall changes a permission and says so in the transcript.
func (m *Model) ruleCall(op, done, line string, fn func(ctx context.Context, k RuleKeeper) error) tea.Cmd {
	keeper, ok := m.backend.(RuleKeeper)
	if !ok {
		return nil
	}
	return m.side(line, func(ctx context.Context) (string, error) {
		if err := fn(ctx, keeper); err != nil {
			return "", fmt.Errorf("%s: %w", op, err)
		}
		return done, nil
	})
}
