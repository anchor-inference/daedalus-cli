package permission

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/anchor-inference/daedalus-cli/internal/guard"
)

// Mode is how much happens without a question. It changes when the program asks and nothing else:
// the agent has the same tools and the same prompt in each, save the note that plan mode is on.
type Mode int

const (
	// Auto works in the folder without asking, files and commands alike, and asks for what leaves
	// it, for protected files and where a rule says to.
	Auto Mode = iota
	// Ask also asks before every change and every command that does more than read.
	Ask
	// AcceptEdits asks for commands and not for changes to files.
	AcceptEdits
	// Plan changes no file, and asks for each command that may.
	Plan
	// Bypass asks nothing at all. Only a flag at the start allows it.
	Bypass
)

var modeNames = []string{"auto", "ask", "accept-edits", "plan", "bypass"}

func (m Mode) String() string { return modeNames[m] }

// ParseMode reads a mode by our name or by Claude Code's. bypass is whether that one may be named too.
func ParseMode(s string, bypass bool) (Mode, error) {
	switch strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(s)) {
	case "", "auto":
		return Auto, nil
	case "ask", "default", "manual":
		return Ask, nil
	case "acceptedits", "edits":
		return AcceptEdits, nil
	case "plan":
		return Plan, nil
	case "bypass", "bypasspermissions":
		if bypass {
			return Bypass, nil
		}
		return 0, fmt.Errorf("working without any question is switched on by --dangerously-skip-permissions alone")
	}
	return 0, fmt.Errorf("unknown permission mode %q: one of auto, ask, accept-edits, plan", s)
}

// Action is the answer to a call.
type Action int

const (
	Allowed Action = iota
	MustAsk
	Refused
)

// Call is what the agent wants to do.
type Call struct {
	Tool  string
	Input map[string]any
	// Reads and Writes are the files a file tool touches, absolute.
	Reads, Writes []string
	// Claims is a skill, a command or an agent among the Writes that the call gives rights or hooks.
	Claims string
	// Command is set for a shell call and judged by its text.
	Command string
	// ReadOnly says the tool changes nothing, for a tool that is neither of the above.
	ReadOnly bool
	// Sites are the addresses of the pages a tool opens or acts on. The rules for WebFetch count for
	// them too, as does a rule for the tool itself with a domain.
	Sites []string
	// Asks is why a person is asked about a site although looking at one asks nobody. A rule that allows
	// the tool this very domain, or a hook, stands in for them; one for WebFetch or any site does not.
	Asks string
	// Confirm is why a person has to see this call in every mode that asks at all. No rule, hook or
	// earlier answer stands in for them: it is for what brings instructions or programs of others.
	Confirm string
	// Hook is "allow" or "ask" when a hook said so, Granted the rules a skill in use brings.
	Hook    string
	Granted []string
	// Limit is the mode the definition of the subagent that calls asks for. It narrows the session's
	// mode and never widens it; Auto is no limit.
	Limit Mode
}

// Verdict is the answer and why.
type Verdict struct {
	Action Action
	// Reason is for the person when asking and for the model when refused.
	Reason string
	// Remember is what "don't ask again" would add; empty when nothing narrow enough covers the call.
	Remember []Rule
	// EditMode offers to accept every edit from here on instead.
	EditMode bool
	// Elevated marks a request that goes beyond the folder or touches a protected file.
	Elevated bool
}

// Policy holds the rules, the mode and the folders of one session. It is safe for use from several
// goroutines.
type Policy struct {
	mu sync.Mutex
	// cwd is the working folder; folders are the real paths of it and of those added to it.
	cwd, home string
	folders   []string
	readable  []string
	sealed    []string
	posix     bool
	env       func(string) string
	mode      Mode
	rules     []Rule
}

// Config is what a Policy starts with.
type Config struct {
	Cwd     string
	Folders []string
	// Readable are folders that may be read without a question and not written: the skills, and the
	// full outputs of earlier calls.
	Readable []string
	// Sealed are files nobody is asked about, because the answer is no: the credentials.
	Sealed []string
	// Posix is false when commands run in PowerShell, whose text is only searched for paths.
	Posix bool
	// Env is what a `$NAME` in a command stands for; nil is the process's environment.
	Env   func(string) string
	Mode  Mode
	Rules []Rule
	// Home is for tests; empty is the person's.
	Home string
}

// New makes a policy.
func New(c Config) *Policy {
	p := &Policy{cwd: Real(c.Cwd), home: c.Home, posix: c.Posix, env: c.Env}
	if p.home == "" {
		p.home = homeDir()
	}
	if p.home != "" {
		p.home = Real(p.home)
	}
	if p.env == nil {
		p.env = os.Getenv
	}
	p.Reset(c.Mode, c.Folders, c.Rules)
	for _, f := range c.Readable {
		p.readable = append(p.readable, Real(f))
	}
	for _, f := range c.Sealed {
		p.sealed = append(p.sealed, Real(f))
	}
	return p
}

// Reset puts a mode, the folders beside the working one, and the rules in the place of those there are.
func (p *Policy) Reset(mode Mode, folders []string, rules []Rule) {
	p.mu.Lock()
	p.mode, p.folders, p.rules = mode, []string{p.cwd}, rules
	p.mu.Unlock()
	for _, f := range folders {
		p.AddFolder(f)
	}
}

func (p *Policy) Mode() Mode { p.mu.Lock(); defer p.mu.Unlock(); return p.mode }

func (p *Policy) SetMode(m Mode) { p.mu.Lock(); defer p.mu.Unlock(); p.mode = m }

// Rules are the rules in force.
func (p *Policy) Rules() []Rule { p.mu.Lock(); defer p.mu.Unlock(); return slices.Clone(p.rules) }

// Folders are the folders the agent works in, the session's own first.
func (p *Policy) Folders() []string { p.mu.Lock(); defer p.mu.Unlock(); return slices.Clone(p.folders) }

// AddFolder lets the agent work in another folder too.
func (p *Policy) AddFolder(dir string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if dir = Real(dir); !slices.Contains(p.folders, dir) {
		p.folders = append(p.folders, dir)
	}
}

// Add puts a rule in force.
func (p *Policy) Add(rules ...Rule) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range rules {
		if !slices.ContainsFunc(p.rules, func(o Rule) bool { return o.Kind == r.Kind && o.Text == r.Text && o.Scope == r.Scope }) {
			p.rules = append(p.rules, r)
		}
	}
}

// Remove takes a rule out of force and reports whether it was there.
func (p *Policy) Remove(kind Kind, text, scope string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.rules)
	p.rules = slices.DeleteFunc(p.rules, func(r Rule) bool {
		return r.Kind == kind && r.Text == text && (scope == "" || r.Scope == scope)
	})
	return len(p.rules) != n
}

// judgement is one Judge in progress.
type judgement struct {
	*Policy
	call  Call
	rules []Rule
	// mode is the session's, narrowed for a subagent.
	mode  Mode
	reach reach
}

// Judge answers a call.
func (p *Policy) Judge(call Call) Verdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	j := p.open(call)
	v := j.judge()
	if v.Action == MustAsk && v.Reason == "" && j.mode != p.mode {
		v.Reason = "the definition of this subagent has the mode " + j.mode.String()
	}
	return v
}

// narrowed is the stricter of the session's mode and an agent's. Where the person wants no questions
// at all a definition does not bring them back, and one that only plans still only plans.
func (m Mode) narrowed(limit Mode) Mode {
	switch {
	case limit == Auto || m == Plan:
		return m
	case limit == Plan:
		return Plan
	case m == Ask || m == Bypass:
		return m
	}
	return limit
}

// Forbids says why a call may not be made in any mode, or nothing.
func (p *Policy) Forbids(call Call) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.open(call).forbidden()
}

// Unread reports the files a rule keeps from being read, for a search that goes through a whole
// folder; nil when there is no such rule.
func (p *Policy) Unread() func(path string) bool {
	j := judgement{Policy: p}
	for _, r := range p.Rules() {
		if r.Kind == KindDeny && class(r.tool) == "Read" && r.spec != "" {
			j.rules = append(j.rules, r)
		}
	}
	if len(j.rules) == 0 {
		return nil
	}
	return func(path string) bool {
		return slices.ContainsFunc(j.rules, func(r Rule) bool { return j.anyPath(r, []string{path}) })
	}
}

func (p *Policy) open(call Call) *judgement {
	j := judgement{Policy: p, call: call, rules: p.rules, mode: p.mode.narrowed(call.Limit)}
	for _, text := range call.Granted {
		if r, ok := Parse(KindAllow, text, ScopeSkill, p.cwd); ok {
			j.rules = append(slices.Clip(j.rules), r)
		}
	}
	if call.Command != "" {
		j.reach = reachOf(call.Command, p.cwd, p.home, p.posix, p.env)
	}
	return &j
}

// forbidden is what neither a mode nor the person at the moment can allow.
func (j *judgement) forbidden() string {
	for _, f := range j.touched() {
		if slices.Contains(j.sealed, Real(f)) {
			return f + " holds the keys of this program. It is never read or changed."
		}
	}
	if r := j.named(KindDeny); r != nil {
		return fmt.Sprintf("The rule %s of the %s settings forbids this. Do it another way, or tell the person that the rule stands in the way.", r.Text, r.Scope)
	}
	if j.reach.ruin != "" {
		return fmt.Sprintf("Deleting %s with everything in it is refused in every mode.", j.reach.ruin)
	}
	return ""
}

func (j *judgement) judge() Verdict {
	if why := j.forbidden(); why != "" {
		return Verdict{Action: Refused, Reason: why}
	}
	if j.mode == Bypass {
		return Verdict{}
	}
	reading := j.reading()
	// A plan often hangs on what the tests say, and no one can tell from its text what a command
	// changes. So the person says, each time: a rule that lets commands run was not made for the mode
	// that promises to change nothing.
	planning := j.mode == Plan && !reading
	if planning && (j.call.Command == "" || len(j.reach.writes) > 0 || j.onlyFiles()) {
		if j.Policy.mode != Plan {
			return Verdict{Action: Refused, Reason: "Your definition has the mode plan: you may change nothing. Say in your report what should be changed."}
		}
		return Verdict{Action: Refused, Reason: "Plan mode is on: nothing may be changed yet. Go on reading, then propose the plan with ExitPlanMode."}
	}
	if r := j.named(KindAsk); r != nil {
		return Verdict{Action: MustAsk, Reason: "the rule " + r.Text + " says to ask"}
	}
	if j.call.Confirm != "" {
		return Verdict{Action: MustAsk, Reason: j.call.Confirm}
	}
	if j.call.Hook == "ask" {
		return Verdict{Action: MustAsk, Reason: "a hook says to ask"}
	}
	if path, why := j.guarded(); path != "" {
		return Verdict{Action: MustAsk, Reason: why + ": " + j.show(path), Elevated: true}
	}
	if !planning && (j.call.Hook == "allow" || j.allowedByRule()) {
		return Verdict{}
	}
	if out := j.outside(); len(out) > 0 {
		v := Verdict{Action: MustAsk, Elevated: true, Remember: j.rememberFolders(out, reading)}
		verb := "changes"
		if reading {
			verb = "reads"
		} else if j.call.Command != "" {
			verb = "uses"
		}
		v.Reason = verb + " files outside the working folder: " + j.show(out[0])
		if n := len(out) - 1; n > 0 {
			v.Reason += fmt.Sprintf(" and %d more", n)
		}
		return v
	}
	if j.call.Asks != "" {
		return Verdict{Action: MustAsk, Reason: j.call.Asks, Remember: j.rememberTool()}
	}
	if j.reach.machine != "" {
		return Verdict{Action: MustAsk, Elevated: true, Reason: j.reach.machine + " acts on the whole machine, not on this folder", Remember: j.rememberCommand()}
	}
	if planning {
		return Verdict{Action: MustAsk, Reason: "plan mode is on, and this command may change something"}
	}
	if reading || j.mode == Auto {
		return Verdict{}
	}
	switch {
	case len(j.call.Writes) > 0:
		if j.mode == AcceptEdits {
			return Verdict{}
		}
		return Verdict{Action: MustAsk, EditMode: true}
	case j.call.Command != "":
		if j.mode == AcceptEdits && j.onlyFiles() {
			return Verdict{}
		}
		return Verdict{Action: MustAsk, Remember: j.rememberCommand()}
	}
	return Verdict{Action: MustAsk, Remember: j.rememberTool()}
}

// touched are all paths a call names.
func (j *judgement) touched() []string {
	return slices.Concat(j.call.Reads, j.call.Writes, j.reach.reads, j.reach.uses, j.reach.writes)
}

// reading reports a call that changes nothing.
func (j *judgement) reading() bool {
	switch {
	case j.call.Command != "":
		return j.reach.readOnly
	case len(j.call.Writes) > 0:
		return false
	case len(j.call.Reads) > 0 && len(j.call.Sites) == 0:
		return true
	}
	return j.call.ReadOnly
}

// named finds a deny or ask rule for the call: one part of a command line is enough.
func (j *judgement) named(kind Kind) *Rule {
	for i := range j.rules {
		r := &j.rules[i]
		if r.Kind != kind {
			continue
		}
		// `Service` is that tool, whatever it runs; `Bash(…)` counts for its command as well.
		if r.spec == "" && r.re == nil && r.tool == j.call.Tool {
			return r
		}
		switch class(r.tool) {
		case "Edit":
			if j.anyPath(*r, j.call.Writes) || j.anyPath(*r, j.reach.writes) || r.spec != "" && j.anyPath(*r, j.reach.uses) {
				return r
			}
		case "Read":
			if j.anyPath(*r, j.call.Reads) || r.spec != "" && (j.anyPath(*r, j.reach.reads) || j.anyPath(*r, j.reach.uses)) {
				return r
			}
		case "Bash":
			if j.call.Command == "" {
				continue
			}
			if r.spec == "" || r.matchesText(strings.TrimSpace(j.call.Command)) || r.spelled(j.call.Command, j.reach.parsed, j.reach.commands) {
				return r
			}
		default:
			// `*` is every tool, the shell included.
			if (j.call.Command == "" || r.re != nil) && j.about(*r) {
				return r
			}
		}
	}
	return nil
}

// anyPath holds the rule against each path as it was named and as it really is, so that a link is no
// way around a rule.
func (j *judgement) anyPath(r Rule, paths []string) bool {
	for _, f := range paths {
		if r.matchesPath(f, j.cwd, j.home) || r.matchesPath(Real(f), j.cwd, j.home) {
			return true
		}
	}
	return false
}

// guarded finds what always asks: a change to a protected file, the reading of one with keys.
func (j *judgement) guarded() (path, why string) {
	for _, f := range slices.Concat(j.call.Writes, j.reach.writes, j.reach.uses) {
		if j.special(f) {
			return f, "changes a protected file"
		}
	}
	for _, f := range append(j.reach.carried, j.call.Claims) {
		if f != "" {
			return f, "may bring rights and hooks of its own, which count without a further question"
		}
	}
	for _, f := range j.touched() {
		if HoldsKeys(f) || HoldsKeys(Real(f)) {
			return f, "this file usually holds keys or passwords"
		}
	}
	for _, c := range j.reach.commands {
		if len(c.Words) > 0 && guard.ProgramName(c.Words[0]) == "rm" && slices.ContainsFunc(j.reach.uses, func(f string) bool { return slices.Contains(j.folders, Real(f)) }) {
			return j.cwd, "deletes the working folder itself"
		}
	}
	return "", ""
}

// special looks at the path from the working folder on: a project that itself lies under ~/.claude is
// a project like any other.
func (j *judgement) special(f string) bool {
	for _, p := range []string{f, Real(f)} {
		for _, dir := range j.folders {
			if rel, ok := below(p, dir); ok {
				p = rel
				break
			}
		}
		if special(p) {
			return true
		}
	}
	return false
}

// allowedByRule reports that allow rules cover the whole call.
func (j *judgement) allowedByRule() bool {
	var rules []Rule
	for _, r := range j.rules {
		if r.Kind == KindAllow {
			rules = append(rules, r)
		}
	}
	if len(rules) == 0 {
		return false
	}
	covered := func(tool string, f string) bool {
		return slices.ContainsFunc(rules, func(r Rule) bool {
			// Who may change a file may read it.
			right := class(r.tool) == tool || tool == "Read" && class(r.tool) == "Edit" && r.spec != ""
			// The real path must be covered: a link inside an allowed folder leads out of it.
			return right && r.matchesPath(Real(f), j.cwd, j.home)
		})
	}
	if j.call.Command != "" {
		return j.commandAllowed(rules, covered)
	}
	if len(j.call.Sites) > 0 && len(j.call.Reads) > 0 {
		return false // what may be done on a page says nothing about the files that are sent to it
	}
	if files := len(j.call.Reads) + len(j.call.Writes); files > 0 {
		for _, f := range j.call.Writes {
			if !covered("Edit", f) {
				return false
			}
		}
		for _, f := range j.call.Reads {
			if len(j.call.Writes) == 0 && !covered("Read", f) {
				return false
			}
		}
		return true
	}
	return slices.ContainsFunc(rules, j.about)
}

// about reports that a rule without paths or commands is about the call.
func (j *judgement) about(r Rule) bool {
	if len(j.call.Sites) == 0 {
		return r.names(j.call.Tool) && r.matchesInput(j.call.Tool, j.call.Input)
	}
	// What may be fetched may be opened and looked at. To act there is another thing.
	if !r.names(j.call.Tool) && (class(r.tool) != "WebFetch" || r.Kind == KindAllow && !j.call.ReadOnly) {
		return false
	}
	domain, ok := strings.CutPrefix(r.spec, "domain:")
	if j.call.Asks != "" && r.Kind == KindAllow && (!ok || !r.names(j.call.Tool)) {
		return false
	}
	if !ok {
		return r.spec == ""
	}
	of := func(site string) bool { return wildcard(strings.ToLower(domain)).MatchString(hostOf(site)) }
	if r.Kind == KindAllow {
		return !slices.ContainsFunc(j.call.Sites, func(s string) bool { return !of(s) })
	}
	return slices.ContainsFunc(j.call.Sites, of)
}

func (j *judgement) commandAllowed(rules []Rule, covered func(string, string) bool) bool {
	var bash []Rule
	for _, r := range rules {
		if class(r.tool) == "Bash" {
			if r.spec == "" || r.matchesText(strings.TrimSpace(j.call.Command)) && !strings.Contains(r.spec, "*") {
				return true
			}
			bash = append(bash, r)
		}
	}
	if !j.reach.parsed {
		return false
	}
	for _, f := range j.reach.writes {
		if !covered("Edit", f) && !((j.mode == Auto || j.mode == AcceptEdits) && j.inside(f)) {
			return false
		}
	}
	ruled := false
	var all func(commands []guard.Command) bool
	all = func(commands []guard.Command) bool {
		for _, c := range commands {
			switch {
			case len(c.Words) == 0 || c.Data:
			case slices.ContainsFunc(bash, func(r Rule) bool { return r.allows(c) }):
				ruled = true
			case len(c.Inner) > 0:
				if !all(c.Inner) {
					return false
				}
			case !c.ReadOnly:
				return false
			}
		}
		return true
	}
	if !all(j.reach.commands) {
		return false
	}
	if ruled {
		return true
	}
	// Nothing but reading: the files decide.
	for _, f := range j.reach.reads {
		if !j.readableWithoutAsking(f) && !covered("Read", f) {
			return false
		}
	}
	return true
}

// inside reports a path in a folder the agent works in.
func (j *judgement) inside(f string) bool {
	real := Real(f)
	return slices.ContainsFunc(j.folders, func(dir string) bool { _, ok := below(real, dir); return ok })
}

func (j *judgement) readableWithoutAsking(f string) bool {
	if j.inside(f) {
		return true
	}
	real := Real(f)
	return slices.ContainsFunc(j.readable, func(dir string) bool { _, ok := below(real, dir); return ok })
}

// outside are the paths beyond the folders, those a rule of the session covers left out.
func (j *judgement) outside() []string {
	var out []string
	add := func(files []string, read bool) {
		for _, f := range files {
			if j.inside(f) || read && j.readableWithoutAsking(f) || slices.Contains(out, f) {
				continue
			}
			tool := "Edit"
			if read {
				tool = "Read"
			}
			if slices.ContainsFunc(j.rules, func(r Rule) bool {
				return r.Kind == KindAllow && r.spec != "" && (class(r.tool) == tool || class(r.tool) == "Edit") && r.matchesPath(Real(f), j.cwd, j.home)
			}) {
				continue
			}
			out = append(out, f)
		}
	}
	add(j.call.Writes, false)
	add(j.reach.writes, false)
	add(j.call.Reads, true)
	add(j.reach.reads, true)
	add(j.reach.uses, false)
	return out
}

// onlyFiles reports a command line that only moves files about in the folder, which accepting edits
// covers as much as an edit does.
func (j *judgement) onlyFiles() bool {
	if !j.reach.parsed {
		return false
	}
	for _, c := range j.reach.commands {
		if c.ReadOnly || len(c.Words) == 0 && len(c.Redirects) > 0 {
			continue
		}
		if len(c.Words) == 0 {
			return false
		}
		switch c.Words[0] {
		case "mkdir", "touch", "cp", "mv", "rmdir", "echo", "cat", "printf", "tee":
		default:
			return false
		}
	}
	return true
}

func (j *judgement) rememberCommand() []Rule {
	if !j.reach.parsed || len(j.reach.writes) > 0 && j.mode == Ask {
		return nil
	}
	var rules []Rule
	for _, c := range j.reach.commands {
		if c.ReadOnly || len(c.Words) == 0 || c.Data {
			continue
		}
		text := suggestion(c)
		if text == "" {
			return nil
		}
		r, ok := Parse(KindAllow, text, ScopeLocal, j.cwd)
		if !ok || !r.allows(c) {
			return nil
		}
		if !slices.ContainsFunc(rules, func(o Rule) bool { return o.Text == r.Text }) {
			rules = append(rules, r)
		}
	}
	// More than a few rules at once is more than anybody reads before saying yes.
	if len(rules) > 5 {
		return nil
	}
	return rules
}

func (j *judgement) rememberTool() []Rule {
	text := j.call.Tool
	if class(text) == "WebFetch" {
		raw, _ := j.call.Input["url"].(string)
		host := hostOf(raw)
		if host == "" {
			return nil
		}
		text += "(domain:" + host + ")"
	}
	if len(j.call.Sites) > 0 {
		host := hostOf(j.call.Sites[0])
		if host == "" || len(j.call.Sites) > 1 || len(j.call.Reads) > 0 {
			return nil
		}
		text += "(domain:" + host + ")"
	}
	r, ok := Parse(KindAllow, text, ScopeLocal, j.cwd)
	if !ok {
		return nil
	}
	return []Rule{r}
}

// rememberFolders offers the folders the call reached, for this session only: a wish to look
// somewhere today is no standing permission.
func (j *judgement) rememberFolders(files []string, reading bool) []Rule {
	tool := "Edit"
	if reading {
		tool = "Read"
	}
	var rules []Rule
	for _, f := range files {
		dir := Real(f)
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			dir = filepath.Dir(dir)
		}
		if broad(dir, j.home) {
			return nil
		}
		r, ok := Parse(KindAllow, tool+"("+PathSpec(dir)+")", ScopeSession, j.cwd)
		if !ok {
			return nil
		}
		if !slices.ContainsFunc(rules, func(o Rule) bool { return o.Text == r.Text }) {
			rules = append(rules, r)
		}
	}
	if len(rules) > 3 {
		return nil
	}
	return rules
}

// broad reports a folder too large to open with one answer: a root, a top folder of the system, the
// home folder or one that holds it.
func broad(dir, home string) bool {
	if _, holds := below(home, dir); holds && home != "" {
		return true
	}
	return filepath.Dir(filepath.Dir(dir)) == filepath.Dir(dir)
}

// PathSpec writes an absolute path as a rule does.
func PathSpec(path string) string {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" && len(path) > 1 && path[1] == ':' {
		return "//" + strings.ToLower(path[:1]) + path[2:]
	}
	return "/" + path
}

// show is a path as a person reads it: from the folder when it lies there, else with `~`.
func (j *judgement) show(f string) string {
	if rel, ok := below(f, j.cwd); ok {
		return rel
	}
	if rel, ok := below(f, j.home); ok && rel != "." {
		return "~/" + rel
	}
	return f
}

// Describe names what Remember would add, for the prompt.
func Describe(rules []Rule) string {
	var parts []string
	for _, r := range rules {
		text := r.Text
		switch {
		case r.Scope == ScopeSession && class(r.tool) == "Read":
			text = "reading " + strings.TrimPrefix(r.spec, "/") + "/ in this session"
		case r.Scope == ScopeSession && class(r.tool) == "Edit":
			text = "working in " + strings.TrimPrefix(r.spec, "/") + "/ in this session"
		case class(r.tool) == "Bash":
			text = r.spec
		case strings.HasPrefix(r.spec, "domain:"):
			text = strings.TrimPrefix(r.spec, "domain:")
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, ", ")
}
