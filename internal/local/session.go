package local

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/chatgpt"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

var (
	_ tui.Everything = (*Backend)(nil)
	_ tui.OwnAgent   = (*Backend)(nil)
)

// Start opens a session: a new one, the last of this folder, a named one, or a copy of one.
func (b *Backend) Start(ctx context.Context, r tui.StartRequest) (tui.Session, error) {
	b.pump.hold(true)
	// Let go only after this has returned: the caller draws the history first.
	defer func() { go b.pump.hold(false) }()
	b.mu.Lock()
	before, live := b.session.ID, b.live
	b.mu.Unlock()
	request := engine.OpenSession{Resume: r.Resume, Continue: r.Continue && r.Resume == "", Fork: r.Fork}
	if r.Fork && r.Resume == "" && !r.Continue {
		request.Resume = before
	}
	if request.Resume != "" && request.Resume == before && live && !r.Fork {
		// The same one again: closed first, since the engine holds a session once.
		if err := b.closeSession(ctx, before); err != nil {
			return tui.Session{}, err
		}
		before = ""
	}
	opened, err := b.open(ctx, request)
	if err != nil {
		return tui.Session{}, err
	}
	if before != "" && live && before != opened.Session.ID {
		_ = b.closeSession(ctx, before)
	}
	if b.opt.Title != "" && before == "" {
		if err := b.RenameSession(ctx, opened.Session.ID, b.opt.Title); err != nil {
			return tui.Session{}, err
		}
		opened.Session.Title = b.opt.Title
	}
	s := b.snapshotOf(opened)
	if r.Prompt != "" {
		if err := b.Send(ctx, tui.Prompt{Text: r.Prompt, ClientID: b.newID("start")}); err != nil {
			return s, err
		}
		s.Running = true
	}
	return s, nil
}

func (b *Backend) closeSession(ctx context.Context, id string) error {
	b.mu.Lock()
	p := b.proc
	if b.session.ID == id {
		b.live = false
	}
	b.mu.Unlock()
	if p == nil {
		return nil
	}
	return p.Call(ctx, "session.close", map[string]any{"session_id": id}, nil)
}

func (b *Backend) snapshotOf(o engine.OpenedSession) tui.Session {
	var jobs []tui.Job
	for _, j := range b.Jobs() {
		if j.State == tui.JobRunning {
			jobs = append(jobs, j)
		}
	}
	return tui.Session{Info: b.info(o.Session), History: b.history(o.History), Queue: queue(o.Queue), Todos: todos(o.Todos), Questions: sideQuestions(o.Questions), Usage: b.LastUsage(), Jobs: jobs, Goal: goalOf(o.Goal)}
}

// transcript is the file the engine keeps a session in.
func (b *Backend) transcript(id string) string {
	if id == "" || b.opt.Ephemeral {
		return ""
	}
	found, _ := filepath.Glob(filepath.Join(globEscape(b.opt.DataDir), "sessions", "*", id+".jsonl"))
	if len(found) == 0 {
		return ""
	}
	return found[0]
}

var globMeta = regexp.MustCompile(`[*?\[]`)

func globEscape(s string) string { return globMeta.ReplaceAllString(s, "[$0]") }

// Sessions are those of this folder, newest first.
func (b *Backend) Sessions(ctx context.Context, limit int) ([]tui.SessionSummary, error) {
	return b.sessions(ctx, "session.list", map[string]any{"cwd": b.opt.Cwd, "limit": limit})
}

// AllSessions are those of every folder.
func (b *Backend) AllSessions(ctx context.Context, limit int) ([]tui.SessionSummary, error) {
	return b.sessions(ctx, "session.list", map[string]any{"limit": limit})
}

// SearchSessions finds conversations by what was said and done in them. Empty words list the latest.
func (b *Backend) SearchSessions(ctx context.Context, words string, everywhere bool, limit int) ([]tui.SessionSummary, error) {
	asked := map[string]any{"limit": limit}
	if !everywhere {
		asked["cwd"] = b.opt.Cwd
	}
	if strings.TrimSpace(words) == "" {
		return b.sessions(ctx, "session.list", asked)
	}
	asked["query"] = words
	return b.sessions(ctx, "session.search", asked)
}

func (b *Backend) sessions(ctx context.Context, method string, asked map[string]any) ([]tui.SessionSummary, error) {
	p, err := b.engine(ctx)
	if err != nil {
		return nil, err
	}
	var found struct {
		Sessions []engine.SessionRow `json:"sessions"`
	}
	if err := p.Call(ctx, method, asked, &found); err != nil {
		return nil, err
	}
	current := b.SessionID()
	b.mu.Lock()
	running := b.running != ""
	b.mu.Unlock()
	out := make([]tui.SessionSummary, 0, len(found.Sessions))
	for _, s := range found.Sessions {
		from := ""
		if s.Origin != nil {
			from = s.Origin.Name
		}
		var best engine.FoundPiece
		for _, p := range s.Pieces {
			// What was said tells a person more than what a tool put out.
			if p.Words > best.Words || p.Words == best.Words && best.Who == "tool" && p.Who != "tool" {
				best = p
			}
		}
		out = append(out, tui.SessionSummary{From: from, Said: b.opt.Secrets.Clean(best.Text), ID: s.ID, Title: s.Title, Cwd: s.Cwd, Branch: s.Branch, Updated: at(s.UpdatedAt), Messages: s.Messages, LastPrompt: s.LastPrompt, CostUSD: s.CostUSD,
			Running: s.ID == current && running})
	}
	return out, nil
}

// Send gives the agent a prompt, with the files it names.
func (b *Backend) Send(ctx context.Context, prompt tui.Prompt) error {
	return b.deliver(ctx, prompt, func(send engine.SendTurn) (string, any) { return "turn.send", send })
}

// deliver makes the person's words into a message, with what they name and what waits to be told, and
// hands it to the engine as the call `as` makes of it.
func (b *Backend) deliver(ctx context.Context, prompt tui.Prompt, as func(engine.SendTurn) (string, any)) error {
	p, id, err := b.ready(ctx)
	if err != nil {
		return err
	}
	// The minute's round does not run while a laptop sleeps.
	b.renew(time.Minute)
	if prompt.ClientID == "" {
		prompt.ClientID = b.newID("prompt")
	}
	send := engine.SendTurn{SessionID: id, Text: prompt.Text, ClientID: prompt.ClientID, Mode: "auto", Display: prompt.Display}
	if prompt.Mode == tui.SendQueue {
		send.Mode = "queue"
	}
	for _, image := range prompt.Images {
		data, mime, _, err := hands.FitImage(image.Data, image.MIME)
		if err != nil {
			return fmt.Errorf("%s: %w", orElse(image.Name, "the picture"), err)
		}
		send.Images = append(send.Images, engine.Image{Mime: mime, DataB64: base64.StdEncoding.EncodeToString(data), Name: image.Name})
	}
	b.mu.Lock()
	notes := b.notes
	b.notes = nil
	b.mu.Unlock()
	send.Context = append(send.Context, notes...)
	for _, c := range prompt.Context {
		send.Context = append(send.Context, engine.ContextItem(c))
	}
	items, images := b.attached(ctx, prompt.Text)
	send.Context, send.Images = append(send.Context, items...), append(send.Images, images...)
	method, params := as(send)
	if err := p.Call(ctx, method, params, nil); err != nil {
		b.mu.Lock()
		b.notes = append(notes, b.notes...)
		b.mu.Unlock()
		return err
	}
	return nil
}

// note tells the agent something with the person's next prompt.
func (b *Backend) note(title, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notes = append(b.notes, engine.ContextItem{Title: title, Text: text})
}

var (
	mention = regexp.MustCompile(`(?:^|[\s(\[])@(?:"([^"\n]+)"|([^\s"]+))`)
	lines   = regexp.MustCompile(`#L(\d+)(?:-L?(\d+))?$`)
)

// attached are the files and folders a prompt names with `@`. They are read here, so the agent has
// them at once; naming one is permission to read it, except against a deny rule.
func (b *Backend) attached(ctx context.Context, text string) (items []engine.ContextItem, images []engine.Image) {
	const most = 20
	seen := map[string]bool{}
	for _, m := range mention.FindAllStringSubmatch(text, -1) {
		name := m[1] + m[2]
		input := map[string]any{}
		path := name
		if r := lines.FindStringSubmatch(path); r != nil {
			path = strings.TrimSuffix(path, r[0])
			from, to := number(r[1]), number(r[1])
			if r[2] != "" {
				to = number(r[2])
			}
			input["offset"], input["limit"] = from, max(to-from+1, 1)
		}
		if strings.HasPrefix(path, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, path[2:])
			}
		}
		full := path
		if !filepath.IsAbs(full) {
			full = filepath.Join(b.opt.Cwd, path)
		}
		if _, err := os.Stat(full); err != nil {
			full = strings.TrimRight(full, ".,;:!?)]'")
			if _, err := os.Stat(full); err != nil {
				continue // an address, a name: not every @ is a file
			}
		}
		if seen[name] || len(seen) == most {
			continue
		}
		seen[name] = true
		input["file_path"] = full
		p, err := b.hands.Prepare("", "Read", input)
		if err != nil {
			continue
		}
		if v := b.policy.Judge(p.Call); v.Action == permission.Refused {
			b.emit(tui.Notice{Level: tui.NoticeWarning, Text: "@" + name + " was not attached: " + v.Reason})
			continue
		}
		r := p.Run(ctx)
		if r.IsError {
			b.emit(tui.Notice{Level: tui.NoticeWarning, Text: "@" + name + " was not attached: " + r.Text})
			continue
		}
		if r.Text != "" {
			items = append(items, engine.ContextItem{Title: p.Text, Text: r.Text})
		}
		for _, image := range r.Images {
			images = append(images, engine.Image{Mime: image.Mime, DataB64: image.DataB64, Name: filepath.Base(full)})
		}
	}
	return items, images
}

func number(s string) int {
	n := 0
	_, _ = fmt.Sscan(s, &n)
	return n
}

// Interrupt stops the turn, or a command typed with `!`.
func (b *Backend) Interrupt(ctx context.Context) error {
	err := b.call(ctx, "turn.interrupt", nil, nil)
	if engine.Reason(err) == engine.ReasonNotRunning {
		return nil
	}
	return err
}

func (b *Backend) Withdraw(ctx context.Context, id string) (string, error) {
	var out struct {
		Text string `json:"text"`
	}
	err := b.call(ctx, "queue.withdraw", map[string]any{"id": id}, &out)
	if err == nil {
		b.mu.Lock()
		b.settleTurns(func(a *awaited) bool { return a.item == id }, "interrupted")
		b.mu.Unlock()
	}
	return out.Text, err
}

func (b *Backend) Commands(ctx context.Context) ([]tui.Command, error) {
	var found struct {
		Commands []engine.CommandInfo `json:"commands"`
	}
	if err := b.call(ctx, "commands.list", nil, &found); err != nil {
		return nil, err
	}
	out := make([]tui.Command, 0, len(found.Commands))
	for _, c := range found.Commands {
		source := tui.CommandServer
		if c.Source == "skill" {
			source = tui.CommandSkill
		}
		out = append(out, tui.Command{Name: c.Name, Description: c.Description, Args: c.Args, Scope: c.Scope, Source: source})
	}
	return out, nil
}

func (b *Backend) RunCommand(ctx context.Context, line string) error {
	name, args, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "/"), " ")
	return b.call(ctx, "command.run", map[string]any{"name": name, "args": strings.TrimSpace(args), "client_id": b.newID("command")}, nil)
}

func (b *Backend) Models(ctx context.Context) ([]tui.ModelOption, error) {
	p, err := b.engine(ctx)
	if err != nil {
		return nil, err
	}
	var found engine.Models
	if err := p.Call(ctx, "models.list", nil, &found); err != nil {
		return nil, err
	}
	var providers struct {
		Providers []engine.Provider `json:"providers"`
	}
	if err := p.Call(ctx, "providers.list", nil, &providers); err != nil {
		return nil, err
	}
	labels := map[string]string{}
	for _, provider := range providers.Providers {
		labels[provider.ID] = provider.Label
	}
	out := make([]tui.ModelOption, 0, len(found.Models))
	for _, m := range found.Models {
		option := tui.ModelOption{ID: m.ID, Label: m.Label, Efforts: m.Efforts, Effort: m.DefaultEffort, Default: m.ID == found.Default, ContextWindow: m.ContextWindow, Provider: m.Provider, ProviderLabel: labels[m.Provider], Plan: m.Plan}
		if m.Price != nil {
			price := tui.Price(*m.Price)
			option.Price = &price
		}
		out = append(out, option)
	}
	return out, nil
}

// SetModel changes the model of the session and keeps it as the person's choice for the next ones.
func (b *Backend) SetModel(ctx context.Context, model, effort string) error {
	b.mu.Lock()
	if model == "" {
		model = b.session.Model
	}
	if effort == "" && model == b.session.Model {
		effort = b.session.Effort
	}
	if b.shut != nil {
		// There is no session to change; the one that is opened next takes it.
		b.opt.Model, b.opt.Effort = model, effort
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()
	params := map[string]any{"model": model}
	if effort != "" {
		params["effort"] = effort
	}
	var set struct {
		Model  string `json:"model"`
		Effort string `json:"effort"`
	}
	if err := b.call(ctx, "session.set_model", params, &set); err != nil {
		return err
	}
	b.mu.Lock()
	b.session.Model, b.session.Effort = set.Model, set.Effort
	b.mu.Unlock()
	err := b.KeepModel(set.Model)
	if err == nil && set.Effort != "" {
		err = b.places.Edit(permission.ScopeUser, func(o *config.Object) error { return o.Set("effort", set.Effort) })
	}
	if err != nil {
		b.emit(tui.Notice{Level: tui.NoticeWarning, Text: "The model counts for this session; it could not be kept for the next: " + err.Error()})
	}
	return nil
}

// KeepModel makes a model the person's choice for new sessions.
func (b *Backend) KeepModel(id string) error {
	return b.places.Edit(permission.ScopeUser, func(o *config.Object) error { return o.Set("model", id) })
}

func (b *Backend) Compact(ctx context.Context, focus string) error {
	return b.call(ctx, "session.compact", map[string]any{"focus": focus}, nil)
}

// Clear begins a new session in the same folder. The old one is kept and can be resumed.
func (b *Backend) Clear(ctx context.Context) (tui.Session, error) {
	p, id, err := b.ready(ctx)
	if err != nil {
		return tui.Session{}, err
	}
	b.pump.hold(true)
	defer func() { go b.pump.hold(false) }()
	b.opening.Lock()
	defer b.opening.Unlock()
	b.mu.Lock()
	b.holding = true
	b.mu.Unlock()
	var opened engine.OpenedSession
	offered := b.tools.refresh()
	err = p.Call(ctx, "session.clear", map[string]any{"session_id": id}, &opened)
	opened.Context.Window = b.LastUsage().ContextWindow
	b.adopt(p, opened, offered, err)
	if err != nil {
		return tui.Session{}, err
	}
	return b.snapshotOf(opened), nil
}

// Checkpoints are the prompts of the session, with what was changed in the files for each.
func (b *Backend) Checkpoints(ctx context.Context) ([]tui.Checkpoint, error) {
	var found struct {
		Prompts []engine.SentPrompt `json:"prompts"`
	}
	if err := b.call(ctx, "session.prompts", nil, &found); err != nil {
		return nil, err
	}
	b.mu.Lock()
	snap := b.snap
	b.mu.Unlock()
	out := make([]tui.Checkpoint, 0, len(found.Prompts))
	for _, p := range found.Prompts {
		c := tui.Checkpoint{ID: p.ID, Prompt: p.Text, At: at(p.At)}
		if snap != nil {
			files, ok := snap.Files(p.ID)
			c.Code = ok
			c.Files = []tui.FileCount{}
			for _, f := range files {
				c.Files = append(c.Files, tui.FileCount{Path: b.show(f.Path), Added: f.Added, Removed: f.Removed})
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// show is a path as the person reads it.
func (b *Backend) show(path string) string {
	if rel, err := filepath.Rel(b.opt.Cwd, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// Rewind goes back to a prompt. The files go first: a rewind of both that could not restore them
// must not have cut the conversation already.
func (b *Backend) Rewind(ctx context.Context, id string, scope tui.RewindScope) error {
	b.mu.Lock()
	snap, running := b.snap, b.running != ""
	b.mu.Unlock()
	if running {
		return errors.New("a turn is running: stop it first")
	}
	if scope == tui.RewindBoth || scope == tui.RewindCode {
		if snap == nil {
			return errors.New("this session keeps no copies of the files")
		}
		done, err := snap.Rewind(id, b.show)
		if err != nil {
			return err
		}
		text, level := done.String(), tui.NoticeInfo
		if len(done.Kept) > 0 {
			level = tui.NoticeWarning
		}
		// After the cut, so that it stands under the history that is drawn anew.
		defer b.emit(tui.Notice{Level: level, Text: text})
		if scope == tui.RewindCode && len(done.Restored)+len(done.Deleted) > 0 {
			b.note("Files were put back", "The person has put files back as they were before an earlier prompt of theirs. Read a file again before you change it.\n"+text)
		}
		if scope == tui.RewindCode {
			return nil
		}
	}
	if scope == tui.RewindSummarizeBefore {
		return b.call(ctx, "session.compact", map[string]any{"prompt_id": id}, nil)
	}
	var out engine.OpenedSession
	if err := b.call(ctx, "session.rewind", map[string]any{"prompt_id": id, "summarize": scope == tui.RewindSummarize}, &out); err != nil {
		return err
	}
	b.emit(tui.HistoryReset{History: b.history(out.History)})
	return nil
}

// Shell runs what the person typed after `!`. Nothing is judged: it is their own command.
func (b *Backend) Shell(ctx context.Context, command string) (tui.ShellResult, error) {
	out, code, job, err := b.hands.Shell(ctx, b.newID("shell"), command)
	return tui.ShellResult{Output: b.opt.Secrets.Clean(out), ExitCode: code, Job: job}, err
}

var modes = map[tui.Guard]permission.Mode{tui.GuardAuto: permission.Auto, tui.GuardAsk: permission.Ask, tui.GuardEdits: permission.AcceptEdits, tui.GuardPlan: permission.Plan, tui.GuardBypass: permission.Bypass}

// SetGuard changes the permission mode.
func (b *Backend) SetGuard(_ context.Context, guard tui.Guard) error {
	mode, ok := modes[guard]
	if !ok || mode == permission.Bypass && !b.opt.Bypass {
		return errors.New("working without any question is switched on by --dangerously-skip-permissions alone")
	}
	b.policy.SetMode(mode)
	b.mu.Lock()
	p, id, live := b.proc, b.session.ID, b.live
	b.mu.Unlock()
	if p != nil && live {
		b.tellMode(p, id)
	}
	return nil
}

// Guards are the modes Shift+Tab goes through.
func (b *Backend) Guards() []tui.Guard {
	guards := []tui.Guard{tui.GuardAuto, tui.GuardAsk, tui.GuardEdits, tui.GuardPlan}
	if b.opt.Bypass {
		guards = append([]tui.Guard{tui.GuardBypass}, guards...)
	}
	return guards
}

// Guard is the mode in force, for the screen to start in.
func (b *Backend) Guard() tui.Guard {
	mode := b.policy.Mode()
	for g, m := range modes {
		if m == mode {
			return g
		}
	}
	return tui.GuardAuto
}

func (b *Backend) Status(_ context.Context) (tui.Status, error) {
	b.mu.Lock()
	s, p := b.session, b.proc
	b.mu.Unlock()
	engineLine := "not running"
	if p != nil {
		engineLine = fmt.Sprintf("%s (process %d)", p.Version, p.Pid())
	}
	items := []tui.StatusItem{
		{Label: "Version", Value: b.opt.Version + " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"},
		{Label: "Engine", Value: engineLine},
		{Label: "Folder", Value: b.opt.Cwd},
		{Label: "Trusted", Value: map[bool]string{true: "yes", false: "no: the project's settings only narrow what is allowed"}[b.opt.Trusted]},
		{Label: "Permissions", Value: b.policy.Mode().String()},
	}
	more := slices.DeleteFunc(b.policy.Folders()[1:], func(f string) bool { return f == b.temp })
	if len(more) > 0 {
		items = append(items, tui.StatusItem{Label: "More folders", Value: strings.Join(more, ", ")})
	}
	if s.ID != "" {
		items = append(items, tui.StatusItem{Label: "Session", Value: strings.TrimSpace(s.ID + "  " + s.Title)}, tui.StatusItem{Label: "Model", Value: strings.TrimSpace(s.Model + " " + s.Effort)})
	}
	return tui.Status{Items: append(items,
		tui.StatusItem{Label: "Shell", Value: b.hands.ShellPath()},
		tui.StatusItem{Label: "Keys", Value: b.opt.Store.Backend()},
		tui.StatusItem{Label: "Settings", Value: b.opt.ConfigDir},
		tui.StatusItem{Label: "Data", Value: b.opt.DataDir},
	)}, nil
}

// Login is pairing with a server, of which there is none here: see ProviderKeeper.
func (b *Backend) Login(context.Context) (tui.LoginChallenge, error) {
	return tui.LoginChallenge{}, errors.New("the agent runs on this machine and has no server to pair with. `dae login` in a terminal adds a provider of models")
}

func (b *Backend) Context(ctx context.Context) (tui.ContextUsage, error) {
	var c engine.Context
	if err := b.call(ctx, "session.context", nil, &c); err != nil {
		return tui.ContextUsage{}, err
	}
	b.mu.Lock()
	out := tui.ContextUsage{Model: b.session.Model, Used: c.Used, Window: c.Window, CompactAt: c.CompactAt}
	b.mu.Unlock()
	for _, p := range c.Parts {
		out.Parts = append(out.Parts, tui.ContextPart(p))
	}
	return out, nil
}

// SetCompaction says when the conversation is summarised by itself: in the session's own file, and with
// always in the person's configuration too.
func (b *Backend) SetCompaction(ctx context.Context, chosen *tui.Compaction, always bool) (tui.ContextUsage, error) {
	var value map[string]any
	switch {
	case chosen == nil:
	case chosen.Off:
		value = map[string]any{"auto": false}
	default:
		value = map[string]any{"auto": true, "at": chosen.At}
	}
	own := value
	if always && value == nil {
		// The session was opened with the configuration as it was: an empty choice of its own is what
		// no choice at all will mean to the next.
		own = map[string]any{}
	}
	if err := b.call(ctx, "session.set_compaction", map[string]any{"compaction": own}, nil); err != nil {
		return tui.ContextUsage{}, err
	}
	if always {
		err := b.places.Edit(permission.ScopeUser, func(o *config.Object) error {
			if value == nil {
				o.Delete("compaction")
				return nil
			}
			return o.Set("compaction", value)
		})
		if err != nil {
			return tui.ContextUsage{}, fmt.Errorf("it counts for this session; it could not be kept for the next: %w", err)
		}
	}
	return b.Context(ctx)
}

func (b *Backend) AskAside(ctx context.Context, text string) (string, error) {
	var out struct {
		Text string `json:"text"`
	}
	err := b.call(ctx, "btw.ask", map[string]any{"text": text}, &out)
	return out.Text, err
}

// AnswerSideQuestions hands the person's answers to the agent: at its next request while it works,
// with a turn of their own otherwise.
func (b *Backend) AnswerSideQuestions(ctx context.Context, answers []tui.SideAnswer) error {
	out := make([]engine.SideAnswer, 0, len(answers))
	for _, a := range answers {
		out = append(out, engine.SideAnswer(a))
	}
	return b.call(ctx, "questions.answer", map[string]any{"answers": out}, nil)
}

// Suggest asks for the prompt that probably comes next.
func (b *Backend) Suggest(ctx context.Context) (string, error) {
	var out struct {
		Text string `json:"text"`
	}
	err := b.call(ctx, "prompt.suggest", nil, &out)
	return out.Text, err
}

func (b *Backend) Background(context.Context) error { return b.hands.Background() }

func (b *Backend) JobOutput(_ context.Context, id string) (string, error) {
	out, err := b.hands.JobOutput(id)
	return b.opt.Secrets.Clean(out), err
}

func (b *Backend) KillJob(_ context.Context, id string) error { return b.hands.KillJob(id) }

func (b *Backend) MCPServers(ctx context.Context) ([]tui.MCPServer, error) {
	var found struct {
		Servers []engine.MCPServer `json:"servers"`
	}
	if err := b.call(ctx, "mcp.list", nil, &found); err != nil {
		return nil, err
	}
	return servers(found.Servers), nil
}

func (b *Backend) RestartMCP(ctx context.Context, name string) error {
	return b.call(ctx, "mcp.restart", map[string]any{"name": name}, nil)
}

func (b *Backend) EnableMCP(ctx context.Context, name string, enabled bool) error {
	return b.call(ctx, "mcp.set_enabled", map[string]any{"name": name, "enabled": enabled}, nil)
}

func (b *Backend) LoginMCP(ctx context.Context, name string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	err := b.call(ctx, "mcp.login", map[string]any{"name": name}, &out)
	return out.URL, err
}

func (b *Backend) Agents(ctx context.Context) ([]tui.AgentInfo, error) {
	var found struct {
		Agents []engine.AgentInfo `json:"agents"`
	}
	if err := b.call(ctx, "agents.list", nil, &found); err != nil {
		return nil, err
	}
	out := make([]tui.AgentInfo, 0, len(found.Agents))
	for _, a := range found.Agents {
		out = append(out, tui.AgentInfo{Name: a.Name, Description: a.Description, Model: a.Model, Tools: a.Tools, Scope: a.Scope, Source: a.Path})
	}
	return out, nil
}

func (b *Backend) Hooks(ctx context.Context) ([]tui.HookInfo, error) {
	var found struct {
		Hooks []engine.HookInfo `json:"hooks"`
	}
	if err := b.call(ctx, "hooks.list", nil, &found); err != nil {
		return nil, err
	}
	out := make([]tui.HookInfo, 0, len(found.Hooks))
	for _, h := range found.Hooks {
		out = append(out, tui.HookInfo{Event: h.Event, Matcher: h.Matcher, Command: h.Command, Source: h.Path})
	}
	return out, nil
}

func (b *Backend) MemoryFiles(ctx context.Context) ([]tui.MemoryFile, error) {
	var found struct {
		Files []engine.MemoryFile `json:"files"`
	}
	if err := b.call(ctx, "memory.files", nil, &found); err != nil {
		return nil, err
	}
	out := make([]tui.MemoryFile, 0, len(found.Files))
	for _, f := range found.Files {
		out = append(out, tui.MemoryFile(f))
	}
	return out, nil
}

func (b *Backend) Permissions(context.Context) (tui.Permissions, error) {
	out := tui.Permissions{Folders: slices.DeleteFunc(b.policy.Folders(), func(f string) bool { return f == b.temp })}
	for _, r := range b.policy.Rules() {
		out.Rules = append(out.Rules, tui.PermissionRule{Kind: tui.RuleKind(r.Kind), Rule: r.Text, Scope: r.Scope})
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out.Blocked = append(out.Blocked, b.blocked...)
	return out, nil
}

// AddRule puts a rule in force and in the settings of its scope.
func (b *Backend) AddRule(_ context.Context, rule tui.PermissionRule) error {
	if rule.Scope == "" {
		rule.Scope = permission.ScopeSession
	}
	base := b.opt.Cwd
	if rule.Scope == permission.ScopeProject || rule.Scope == permission.ScopeLocal {
		base = b.places.Project()
	}
	r, ok := permission.Parse(permission.Kind(rule.Kind), rule.Rule, rule.Scope, base)
	if !ok {
		return fmt.Errorf("%q is not a rule, such as Bash(npm test *), Edit(docs/**) or WebSearch", rule.Rule)
	}
	if r.Scope != permission.ScopeSession {
		if err := b.places.AddRule(r.Scope, r.Kind, r.Text); err != nil {
			return err
		}
	}
	b.policy.Add(r)
	return nil
}

func (b *Backend) RemoveRule(_ context.Context, rule tui.PermissionRule) error {
	switch rule.Scope {
	case permission.ScopeUser, permission.ScopeProject, permission.ScopeLocal:
		if err := b.places.RemoveRule(rule.Scope, permission.Kind(rule.Kind), rule.Rule); err != nil {
			return err
		}
	}
	if !b.policy.Remove(permission.Kind(rule.Kind), rule.Rule, rule.Scope) {
		return errors.New("there is no such rule")
	}
	return nil
}

// AllowBlocked lets through what was refused: once, or by a rule from now on. The agent hears of it
// with the next prompt.
func (b *Backend) AllowBlocked(_ context.Context, id string, once bool) error {
	b.mu.Lock()
	call, ok := b.calls[id]
	text := ""
	for _, x := range b.blocked {
		if x.ID == id {
			text = x.Text
		}
	}
	b.mu.Unlock()
	if !ok {
		return errors.New("this is no longer in the list")
	}
	v := b.policy.Judge(call)
	if v.Action == permission.Refused {
		return errors.New(v.Reason)
	}
	if once {
		b.mu.Lock()
		b.once[keyOf(call)]++
		b.mu.Unlock()
	} else if v.Action == permission.MustAsk {
		if len(v.Remember) == 0 {
			return errors.New("no rule narrow enough covers this; allow it once, or write a rule")
		}
		b.remember(v)
	}
	b.mu.Lock()
	delete(b.calls, id)
	kept := b.blocked[:0]
	for _, x := range b.blocked {
		if x.ID != id {
			kept = append(kept, x)
		}
	}
	b.blocked = kept
	b.mu.Unlock()
	b.note("The person allowed something", "What was refused before is allowed now: "+call.Tool+" "+text)
	return nil
}

// AddFolder widens where the agent works, for this session.
func (b *Backend) AddFolder(_ context.Context, path string) error {
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(b.opt.Cwd, path)
	}
	if st, err := os.Stat(path); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	b.policy.AddFolder(path)
	b.note("Working folder added", "You may now read and change files in "+path+" as well.")
	return nil
}

func (b *Backend) RenameSession(ctx context.Context, id, title string) error {
	if id == "" {
		id = b.SessionID()
	}
	return b.global(ctx, "session.rename", map[string]any{"session_id": id, "title": title}, nil)
}

// global asks about a session that need not be open.
func (b *Backend) global(ctx context.Context, method string, params map[string]any, result any) error {
	p, err := b.engine(ctx)
	if err != nil {
		return err
	}
	return p.Call(ctx, method, params, result)
}

func (b *Backend) DeleteSession(ctx context.Context, id string) error {
	if id == b.SessionID() {
		return errors.New("this conversation is open: leave it first")
	}
	if err := b.global(ctx, "session.delete", map[string]any{"session_id": id}, nil); err != nil {
		return err
	}
	return os.RemoveAll(b.snapshotDir(filepath.Base(id)))
}

func (b *Backend) PreviewSession(ctx context.Context, id string) ([]tui.Event, error) {
	var out struct {
		History []engine.Event `json:"history"`
	}
	if err := b.global(ctx, "session.history", map[string]any{"session_id": id}, &out); err != nil {
		return nil, err
	}
	return b.history(out.History), nil
}

// notifyHooks runs the Notification hooks: the person may not be looking at the screen.
func (b *Backend) notifyHooks(message, kind string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = b.call(ctx, "hook.run", map[string]any{"event": "Notification", "message": message, "notification_type": kind}, nil)
}

func (b *Backend) Providers(ctx context.Context) ([]tui.ProviderInfo, error) {
	var found struct {
		Providers []engine.Provider `json:"providers"`
	}
	if err := b.global(ctx, "providers.list", nil, &found); err != nil {
		return nil, err
	}
	own := b.ownServers()
	out := make([]tui.ProviderInfo, 0, len(found.Providers))
	for _, p := range found.Providers {
		info := tui.ProviderInfo{ID: p.ID, Label: p.Label, Group: p.Group, Ready: p.Configured, KeyURL: p.KeyURL, Note: p.Note, NeedsKey: p.Env != "", SignsIn: p.SignIn != "",
			Stored: slices.Contains(b.opt.State.Providers, p.ID), Own: own[p.ID]}
		if p.ID == chatGPT {
			info.KeyURL = chatgpt.UsagePage
		}
		if p.Env != "" && os.Getenv(p.Env) != "" {
			info.Variable = p.Env
		}
		out = append(out, info)
	}
	return out, nil
}

// CheckProvider makes one cheap request with the key there is.
func (b *Backend) CheckProvider(ctx context.Context, id string) error {
	return b.check(ctx, map[string]any{"provider": id})
}

func (b *Backend) check(ctx context.Context, params map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var checked engine.ProviderCheck
	if err := b.global(ctx, "providers.check", params, &checked); err != nil {
		return err
	}
	if checked.OK {
		return nil
	}
	if checked.Error == nil {
		return errors.New("the provider did not accept it")
	}
	return &engine.Error{Message: checked.Error.Message, Data: engine.ErrorData{Reason: checked.Error.Reason}}
}

func (b *Backend) AddProvider(ctx context.Context, id, key string) error {
	params := map[string]any{"provider": id}
	if key != "" {
		params["key"] = key
	}
	if err := b.check(ctx, params); err != nil {
		return err
	}
	if key == "" {
		return nil
	}
	if err := b.opt.Store.Set(account(id), key); err != nil {
		return fmt.Errorf("the key works, but it could not be stored: %w", err)
	}
	if err := b.rememberProvider(id); err != nil {
		return err
	}
	return b.global(ctx, "credentials.set", params, nil)
}

func (b *Backend) rememberProvider(id string) error {
	if slices.Contains(b.opt.State.Providers, id) {
		return nil
	}
	b.opt.State.Providers = append(b.opt.State.Providers, id)
	return b.opt.State.Save()
}

func (b *Backend) RemoveProvider(ctx context.Context, id string) error {
	var err error
	if id == chatGPT {
		err = b.chatgpt.end(ctx)
	} else {
		err = ForgetProvider(b.opt.Store, b.opt.State, id)
	}
	if errors.Is(err, ErrNotTold) {
		b.emit(tui.Notice{Level: tui.NoticeWarning, Text: "ChatGPT could not be told of it. " + ErrNotTold.Error() + "."})
	} else if err != nil {
		return err
	}
	if b.ownServers()[id] {
		return b.editServers(func(servers *config.Object) error { servers.Delete(id); return nil })
	}
	return b.global(ctx, "credentials.set", map[string]any{"provider": id, "key": nil}, nil)
}

// ForgetProvider takes a provider's key out of the store.
func ForgetProvider(store auth.Store, state *settings.State, id string) error {
	if err := store.Delete(account(id)); err != nil && !errors.Is(err, auth.ErrNotFound) {
		return err
	}
	state.Providers = slices.DeleteFunc(state.Providers, func(p string) bool { return p == id })
	return state.Save()
}

// GuardName is the permission mode in a word.
func (b *Backend) GuardName() string { return b.policy.Mode().String() }

// ownFolders are those every conversation in this folder may work in beside it.
func (b *Backend) ownFolders() []string { return append([]string{b.temp}, b.settings.Folders...) }

// onlyHere is whether a rule stands in no settings file.
func onlyHere(scope string) bool {
	return scope == permission.ScopeSession || scope == permission.ScopeFlag
}

// Grants is what the conversation may do by now, as far as no settings say it.
func (b *Backend) Grants() tui.AgentGrants {
	g := tui.AgentGrants{Mode: b.GuardName(), Bypass: b.opt.Bypass}
	own := []string{b.opt.Cwd}
	for _, f := range b.ownFolders() {
		own = append(own, permission.Real(f))
	}
	for _, f := range b.policy.Folders() {
		if !slices.Contains(own, f) {
			g.Folders = append(g.Folders, f)
		}
	}
	for _, r := range b.policy.Rules() {
		if onlyHere(r.Scope) {
			g.Rules = append(g.Rules, tui.PermissionRule{Kind: tui.RuleKind(r.Kind), Rule: r.Text, Scope: r.Scope})
		}
	}
	return g
}

// Regrant puts what a conversation had in another process in the place of what this one was started
// with. It comes before the conversation is opened.
func (b *Backend) Regrant(g tui.AgentGrants) error {
	mode, err := permission.ParseMode(g.Mode, g.Bypass)
	if err != nil {
		return err
	}
	rules := slices.DeleteFunc(b.policy.Rules(), func(r permission.Rule) bool { return onlyHere(r.Scope) })
	for _, one := range g.Rules {
		r, ok := permission.Parse(permission.Kind(one.Kind), one.Rule, one.Scope, b.opt.Cwd)
		if !ok {
			return fmt.Errorf("%q is not a permission rule", one.Rule)
		}
		rules = append(rules, r)
	}
	b.opt.Bypass = g.Bypass
	b.policy.Reset(mode, append(b.ownFolders(), g.Folders...), rules)
	return nil
}
