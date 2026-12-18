package hands

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/guard"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/ptyd/sidechan"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
)

// shell is what commands run in: bash wherever there is one, since that is what the models write.
type shell struct {
	path  string
	flags []string
	// posix is false for PowerShell; bash is false for a plain sh, which has no PIPESTATUS.
	posix, bash bool
}

// ShellArgs is the command line that runs a command as Bash does, for a program that outlives the
// conversation.
func ShellArgs(command string) []string {
	sh := findShell()
	return slices.Concat([]string{sh.path}, sh.flags, []string{command})
}

// Within is a command that begins in another folder, as the permission rules are to read it: what it
// touches there is judged as touched there.
func Within(folder, command string) string {
	if findShell().posix {
		return "cd '" + strings.ReplaceAll(folder, "'", `'\''`) + "' && " + command
	}
	return "cd '" + strings.ReplaceAll(folder, "'", "''") + "'; " + command
}

// Quiet are the variables that keep a program from waiting for somebody who is not there.
func Quiet() map[string]string { return maps.Clone(quietly) }

func findShell() shell {
	if runtime.GOOS == "windows" {
		if p := gitBash(); p != "" {
			return shell{path: p, flags: []string{"-c"}, posix: true, bash: true}
		}
		p, err := exec.LookPath("pwsh")
		if err != nil {
			p = "powershell"
		}
		return shell{path: p, flags: []string{"-NoProfile", "-NonInteractive", "-Command"}}
	}
	for _, p := range []string{"/bin/bash", "/usr/bin/bash", "/usr/local/bin/bash", "/opt/homebrew/bin/bash", "/run/current-system/sw/bin/bash"} {
		if _, err := os.Stat(p); err == nil {
			return shell{path: p, flags: []string{"-c"}, posix: true, bash: true}
		}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return shell{path: p, flags: []string{"-c"}, posix: true, bash: true}
	}
	return shell{path: "/bin/sh", flags: []string{"-c"}, posix: true}
}

// gitBash is the bash that comes with Git for Windows. The bash.exe in System32 is another thing: it
// runs the command inside a Linux virtual machine, where the project's folder has another name.
func gitBash() string {
	if p := os.Getenv("DAEDALUS_CLI_BASH"); p != "" {
		return p
	}
	var found []string
	if git, err := exec.LookPath("git"); err == nil {
		// <Git>\cmd\git.exe or <Git>\bin\git.exe
		found = append(found, filepath.Join(filepath.Dir(filepath.Dir(git)), "bin", "bash.exe"))
	}
	for _, v := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
		if dir := os.Getenv(v); dir != "" {
			if v == "LocalAppData" {
				dir = filepath.Join(dir, "Programs")
			}
			found = append(found, filepath.Join(dir, "Git", "bin", "bash.exe"))
		}
	}
	for _, p := range found {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// JobState is where a background job stands, in the protocol's words.
type JobState string

const (
	JobRunning JobState = "running"
	JobExited  JobState = "exited"
	JobFailed  JobState = "failed"
	JobKilled  JobState = "killed"
)

// Job is a background job as others see it.
type Job struct {
	ID, Command, Description string
	State                    JobState
	ExitCode                 *int
	Started, Ended           time.Time
}

// JobEvent is a job that started or ended.
type JobEvent struct {
	Job
	// Tail is the end of its output once it ended.
	Tail string
	// Known is true when the agent has the outcome already: it ended the job itself, or was waiting
	// for its end.
	Known bool
}

type job struct {
	Job
	log string
	// end stops it.
	end  func()
	out  *spool
	done chan struct{}
	// read is how far BashOutput has got in the log.
	read int64
	// pipe is the file the exit codes of a pipeline are written to.
	pipe       string
	background bool
	// killed is true when it was ended here, byPerson when it was not the agent who did.
	killed, byPerson bool
	watched          int
	result           sidechan.ExecResult
}

// spool writes a command's output to its file, and to the screen while it is in the foreground. The
// person's secrets are taken out before either, so that no file holds them that nobody looks after.
type spool struct {
	mu    sync.Mutex
	f     *os.File
	size  int64
	tee   func([]byte)
	clean *secrets.Stream
}

func (s *spool) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clean.Write(p)
}

func (s *spool) put(p []byte) {
	if room := maxSpool - s.size; room > 0 {
		n, _ := s.f.Write(p[:min(int64(len(p)), room)])
		s.size += int64(n)
	}
	if s.tee != nil {
		s.tee(p)
	}
}

// close writes what was kept back, and ends the file.
func (s *spool) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clean.Flush()
	_ = s.f.Close()
}

// quietly keeps programs from waiting for somebody who is not there: a pager, an editor, a password.
var quietly = map[string]string{"PAGER": "cat", "GIT_PAGER": "cat", "GIT_TERMINAL_PROMPT": "0", "GIT_EDITOR": "true", "DAEDALUS_CLI": "1"}

func (h *Hands) env() map[string]string {
	env := map[string]string{}
	for k, v := range quietly {
		env[k] = v
	}
	if h.opt.Temp != "" {
		env["TMPDIR"] = h.opt.Temp
		if runtime.GOOS == "windows" {
			env["TMP"], env["TEMP"] = h.opt.Temp, h.opt.Temp
		}
	}
	for k, v := range h.opt.Env {
		env[k] = v
	}
	return env
}

// start runs a command. Every command is started as a job of its own, so that moving it to the
// background later is a matter of no longer waiting for it.
func (h *Hands) start(command, description string, tee func([]byte)) (*job, error) {
	return h.startAs(command, "", "", description, tee)
}

// startAs is start with text around the command that is run with it and is not part of it.
func (h *Hands) startAs(command, before, after, description string, tee func([]byte)) (*job, error) {
	secret, err := h.opt.Secrets.Environment(h.opt.Cwd, command)
	if err != nil {
		return nil, err
	}
	if h.opt.Temp != "" {
		_ = os.MkdirAll(h.opt.Temp, 0o700)
	}
	j, f, err := h.newJob("bash", Job{Command: command, Description: description})
	if err != nil {
		return nil, err
	}
	line := before + command + after
	if h.shell.bash && strings.Contains(command, "|") {
		j.pipe = j.log + ".pipe"
		line = `trap 'printf "%s " "${PIPESTATUS[@]}" > ` + `'"'` + strings.ReplaceAll(filepath.ToSlash(j.pipe), "'", "") + `'"'` + `' EXIT` + "\n" + line
	}
	out := &spool{f: f, tee: tee}
	out.clean = h.opt.Secrets.Stream(out.put)
	env := h.env()
	maps.Copy(env, secret)
	_, run, err := h.exec.RunOrHandOver(context.Background(), sidechan.ExecRequest{Argv: append(append([]string{h.shell.path}, h.shell.flags...), line), Cwd: h.opt.Cwd, Env: env}, sidechan.HandOver{Log: out})
	if err != nil {
		f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	j.end, j.out = run.Stop, out
	h.number(j, "bash")
	go func() {
		result := run.Result()
		out.close()
		h.ended(j, result)
	}()
	return j, nil
}

// newJob is a job that begins now, with the file its output goes to.
func (h *Hands) newJob(kind string, what Job) (*job, *os.File, error) {
	// Another dae that cleans up may have removed it.
	if err := os.MkdirAll(h.opt.Outputs, 0o700); err != nil {
		return nil, nil, err
	}
	f, err := os.CreateTemp(h.opt.Outputs, kind+"-*.log")
	if err != nil {
		return nil, nil, err
	}
	what.State, what.Started = JobRunning, time.Now()
	return &job{Job: what, log: f.Name(), done: make(chan struct{})}, f, nil
}

// number gives a job its id and puts it among the others.
func (h *Hands) number(j *job, kind string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last++
	j.ID = kind + "_" + strconv.Itoa(h.last)
	h.jobs = append(h.jobs, j)
}

// ended notes how a job came out and tells who needs to know.
func (h *Hands) ended(j *job, result sidechan.ExecResult) {
	h.mu.Lock()
	j.result, j.Ended = result, time.Now()
	code := result.ExitCode
	switch {
	case j.killed:
		j.State = JobKilled
	case code == 0:
		j.State, j.ExitCode = JobExited, &code
	default:
		j.State, j.ExitCode = JobFailed, &code
	}
	close(j.done)
	background, known, seen := j.background, j.killed && !j.byPerson || j.watched > 0, j.Job
	h.mu.Unlock()
	if background && h.opt.OnJobs != nil {
		h.opt.OnJobs(JobEvent{Job: seen, Tail: h.lastLines(j.log, tailLines), Known: known})
	}
}

// command is the one a call names.
func (h *Hands) command(a args) (string, error) {
	command := strings.TrimSpace(a.str("command"))
	if command == "" {
		return "", errors.New("command is missing")
	}
	if strings.ContainsRune(command, 0) {
		return "", errors.New("the command holds a zero byte")
	}
	_, err := h.opt.Secrets.Used(h.opt.Cwd, command)
	return command, err
}

func (h *Hands) prepareBash(callID string, a args) (*Prepared, error) {
	command, err := h.command(a)
	if err != nil {
		return nil, err
	}
	limit := commandTime
	if n := a.num("timeout", 0); n > 0 {
		limit = time.Duration(n) * time.Millisecond
		if n < 1000 {
			limit = time.Duration(n) * time.Second // nobody waits 30 milliseconds for a build
		}
		limit = min(limit, maxCommandTime)
	}
	background := a.yes("run_in_background")
	return &Prepared{
		Call: permission.Call{Command: command},
		Text: command,
		Run: func(ctx context.Context) Result {
			return h.run(ctx, callID, command, a.str("description"), limit, background)
		},
	}, nil
}

func (h *Hands) run(ctx context.Context, callID, command, description string, limit time.Duration, background bool) Result {
	var tee func([]byte)
	if h.opt.OnOutput != nil && !background {
		tee = func(p []byte) { h.opt.OnOutput(callID, plain(p)) }
	}
	j, err := h.start(command, description, tee)
	if err != nil {
		return fail("the command could not be started: %v", err)
	}
	if background {
		h.toBackground(j)
		return Result{Text: "Runs in the background as " + j.ID + ". You are told when it ends; BashOutput reads its output, KillShell ends it.", Job: j.ID}
	}
	switch h.wait(ctx, j, limit) {
	case waitedOut:
		out, _, _ := h.spooled(j.log, 0)
		h.mu.Lock()
		if st, err := os.Stat(j.log); err == nil {
			j.read = st.Size()
		}
		h.mu.Unlock()
		return Result{Text: join(out, fmt.Sprintf("[still running after %s: it goes on in the background as %s. You are told when it ends; BashOutput reads on, KillShell ends it.]", short(time.Since(j.Started)), j.ID)), Job: j.ID}
	case waitedCancelled:
		h.stop(j)
		out, _ := h.collect(j)
		return Result{Text: join(out, "[interrupted by the person]"), IsError: true}
	}
	return h.finished(j)
}

type waited int

const (
	waitedDone waited = iota
	waitedOut
	waitedCancelled
)

// wait waits for a job's end for as long as limit; zero is without end. When the time is out, or the
// person sends it there, the job goes to the background.
func (h *Hands) wait(ctx context.Context, j *job, limit time.Duration) waited {
	h.mu.Lock()
	moved := h.foreground
	h.waiting++
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.waiting--; h.mu.Unlock() }()
	var out <-chan time.Time
	if limit > 0 {
		t := time.NewTimer(limit)
		defer t.Stop()
		out = t.C
	}
	select {
	case <-j.done:
		return waitedDone
	case <-ctx.Done():
		return waitedCancelled
	case <-out:
	case <-moved:
	}
	if !h.toBackground(j) {
		return waitedDone
	}
	return waitedOut
}

// toBackground stops waiting for a job; false when it has just ended.
func (h *Hands) toBackground(j *job) bool {
	h.mu.Lock()
	select {
	case <-j.done:
		if j.State != JobRunning {
			h.mu.Unlock()
			return false
		}
	default:
	}
	j.background = true
	seen := j.Job
	h.mu.Unlock()
	if h.opt.OnJobs != nil {
		h.opt.OnJobs(JobEvent{Job: seen})
	}
	return true
}

// Background sends every command that is waited for to the background.
func (h *Hands) Background() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting == 0 {
		return errors.New("no command is running in the foreground")
	}
	close(h.foreground)
	h.foreground = make(chan struct{})
	return nil
}

func (h *Hands) stop(j *job) {
	h.mu.Lock()
	j.killed = true
	h.mu.Unlock()
	j.end()
	<-j.done
}

// collect reads the output of a job that has ended and drops its files, unless the result names them.
func (h *Hands) collect(j *job) (string, []int) {
	out, cut, err := h.spooled(j.log, 0)
	if err != nil {
		out = "(its output could not be read: " + err.Error() + ")"
	}
	if !cut {
		_ = os.Remove(j.log)
	}
	h.mu.Lock()
	h.jobs = slices.DeleteFunc(h.jobs, func(o *job) bool { return o == j })
	h.mu.Unlock()
	return out, pipeCodes(j)
}

func pipeCodes(j *job) []int {
	if j.pipe == "" {
		return nil
	}
	raw, err := os.ReadFile(j.pipe)
	_ = os.Remove(j.pipe)
	if err != nil {
		return nil
	}
	var codes []int
	for _, w := range strings.Fields(string(raw)) {
		if n, err := strconv.Atoi(w); err == nil {
			codes = append(codes, n)
		}
	}
	return codes
}

func (h *Hands) finished(j *job) Result {
	out, codes := h.collect(j)
	text, bad := h.ending(j, out, codes)
	return Result{Text: text, IsError: bad, ExitCode: j.ExitCode}
}

// ending puts what the exit says under a command's output, and whether it is a failure.
func (h *Hands) ending(j *job, out string, codes []int) (string, bool) {
	code := j.result.ExitCode
	out = strings.TrimRight(out, "\n")
	var notes []string
	switch {
	case j.killed:
		notes = append(notes, "[ended by KillShell]")
	case j.result.Signal != "":
		note := "[ended by " + j.result.Signal
		if j.result.OOMKills > 0 {
			note += ": the memory ran out"
		}
		notes = append(notes, note+"]")
	case code != 0:
		notes = append(notes, "[exit code "+strconv.Itoa(code)+"]")
	case strings.TrimSpace(out) == "":
		notes = append(notes, "(no output, exit code 0)")
	}
	if hidden := hiddenFailure(codes); hidden != "" && code == 0 {
		notes = append(notes, hidden)
	}
	bad := code != 0 && !answersWithOne(j.Command, code)
	if bad {
		if hint := h.hint(j.Command, out); hint != "" {
			notes = append(notes, "Hint: "+hint)
		}
	}
	return join(out, strings.Join(notes, "\n")), bad
}

// hiddenFailure says so when a command before the last of a pipeline failed: the shell reports only
// the last one's code, and `npm test | tail` looks like success. A program stopped by a reader that
// had enough (141, `… | head`) has not failed.
func hiddenFailure(codes []int) string {
	if len(codes) < 2 {
		return ""
	}
	for _, c := range codes[:len(codes)-1] {
		if c != 0 && c != 141 {
			words := make([]string, len(codes))
			for i, c := range codes {
				words[i] = strconv.Itoa(c)
			}
			return "[a command in the pipeline failed; their exit codes: " + strings.Join(words, " ") + "]"
		}
	}
	return ""
}

// answersWithOne reports programs whose exit code 1 is an answer, "no match" or "they differ".
func answersWithOne(command string, code int) bool {
	if code != 1 {
		return false
	}
	commands, ok := guard.Split(command)
	if !ok || len(commands) == 0 {
		return false
	}
	c := commands[len(commands)-1]
	if len(c.Words) == 0 {
		return false
	}
	switch c.Words[0] {
	case "grep", "egrep", "fgrep", "rg", "diff", "cmp", "test", "[", "[[", "pgrep":
		return true
	case "git":
		return len(c.Words) > 1 && (c.Words[1] == "diff" || c.Words[1] == "grep")
	}
	return false
}

func join(out, note string) string {
	if strings.TrimSpace(out) == "" {
		return note
	}
	if note == "" {
		return out
	}
	return strings.TrimRight(out, "\n") + "\n" + note
}

func short(d time.Duration) string {
	if d < time.Minute {
		return strconv.Itoa(int(d.Seconds())) + " s"
	}
	return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
}

var (
	notFound = regexp.MustCompile(`(?m)(?:^|: )([\w.+-]+): (?:command )?not found$`)
	noModule = regexp.MustCompile(`No module named '?([\w.]+)`)
	inUse    = regexp.MustCompile(`(?i)EADDRINUSE|address already in use`)
	wantsTTY = regexp.MustCompile(`(?i)a terminal is required|terminal prompts disabled|not a tty|no tty present`)
	noRight  = regexp.MustCompile(`(?m)(\./[\w./-]+): Permission denied`)
)

// hint is the one line that saves the next step after a common failure.
func (h *Hands) hint(command, out string) string {
	end := out[max(0, len(out)-4000):]
	if m := notFound.FindStringSubmatch(end); m != nil {
		name := m[1]
		for _, other := range map[string][]string{"python": {"python3"}, "pip": {"pip3", "python3 -m pip"}, "docker-compose": {"docker compose"}, "node": {"bun"}, "make": {"gmake"}, "sed": {"gsed"}}[name] {
			if _, err := exec.LookPath(strings.Fields(other)[0]); err == nil {
				return other + " is there."
			}
		}
		for _, dir := range []string{filepath.Join("node_modules", ".bin"), filepath.Join(".venv", "bin"), filepath.Join("venv", "bin"), filepath.Join(".venv", "Scripts")} {
			if _, err := os.Stat(filepath.Join(h.opt.Cwd, dir, name)); err == nil {
				return filepath.ToSlash(filepath.Join(dir, name)) + " is there."
			}
		}
		return ""
	}
	if m := noModule.FindStringSubmatch(end); m != nil {
		for _, dir := range []string{".venv", "venv"} {
			python := filepath.Join(dir, "bin", "python")
			if _, err := os.Stat(filepath.Join(h.opt.Cwd, python)); err == nil && !strings.Contains(command, dir) {
				return "the project has its own Python in " + filepath.ToSlash(python) + "."
			}
		}
		return ""
	}
	if inUse.MatchString(end) {
		if jobs := h.Jobs(); slices.ContainsFunc(jobs, func(j Job) bool { return j.State == JobRunning }) {
			var ids []string
			for _, j := range jobs {
				if j.State == JobRunning {
					ids = append(ids, j.ID)
				}
			}
			return "the port may be held by a job of yours: " + strings.Join(ids, ", ") + "."
		}
		return ""
	}
	if wantsTTY.MatchString(end) {
		return "nobody can type into a command here. Ask the person to run it themselves, with `! <command>` at the prompt."
	}
	if m := noRight.FindStringSubmatch(end); m != nil {
		return m[1] + " is not executable: run it with its interpreter, or chmod +x it."
	}
	return ""
}

// Jobs are the background jobs, the oldest first.
func (h *Hands) Jobs() []Job {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Job
	for _, j := range h.jobs {
		if j.background {
			out = append(out, j.Job)
		}
	}
	return out
}

func (h *Hands) find(id string) *job {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, j := range h.jobs {
		if j.background && (j.ID == id || j.ID[strings.IndexByte(j.ID, '_')+1:] == id) {
			return j
		}
	}
	return nil
}

func (h *Hands) noJob(id string) Result {
	var ids []string
	for _, j := range h.Jobs() {
		ids = append(ids, j.ID+" ("+string(j.State)+")")
	}
	if len(ids) == 0 {
		return fail("there is no job %q: none was started", id)
	}
	return fail("there is no job %q. There are: %s", id, strings.Join(ids, ", "))
}

func (h *Hands) output(ctx context.Context, a args) Result {
	j := h.find(a.str("bash_id"))
	if j == nil {
		return h.noJob(a.str("bash_id"))
	}
	if n := a.num("wait", 0); n > 0 {
		h.mu.Lock()
		j.watched++
		h.mu.Unlock()
		t := time.NewTimer(min(time.Duration(n)*time.Second, maxJobWait))
		select {
		case <-j.done:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
		h.mu.Lock()
		j.watched--
		h.mu.Unlock()
	}
	h.mu.Lock()
	from := j.read
	if st, err := os.Stat(j.log); err == nil {
		j.read = st.Size()
	}
	state := j.State
	h.mu.Unlock()
	out, _, err := h.spooled(j.log, from)
	if err != nil {
		return fail("the output of %s cannot be read: %v", j.ID, err)
	}
	if pattern := a.str("filter"); pattern != "" {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fail("filter: %v", err)
		}
		var kept []string
		for _, l := range strings.Split(out, "\n") {
			if re.MatchString(l) {
				kept = append(kept, l)
			}
		}
		out = strings.Join(kept, "\n")
	}
	if state == JobRunning {
		note := "[running for " + short(time.Since(j.Started)) + "]"
		if strings.TrimSpace(out) == "" {
			note = "(no new output) " + note
		}
		return Result{Text: join(out, note), Job: j.ID}
	}
	text, bad := h.ending(j, out, pipeCodes(j))
	return Result{Text: text, IsError: bad, ExitCode: j.ExitCode, Job: j.ID}
}

func (h *Hands) kill(a args) Result {
	id := a.str("bash_id")
	j := h.find(id)
	if j == nil {
		return h.noJob(id)
	}
	select {
	case <-j.done:
		return Result{Text: j.ID + " had ended already."}
	default:
	}
	h.stop(j)
	return Result{Text: "Ended " + j.ID + ".", Job: j.ID}
}

// JobOutput is the end of a job's output, for the screen.
func (h *Hands) JobOutput(id string) (string, error) {
	j := h.find(id)
	if j == nil {
		return "", fmt.Errorf("there is no job %s", id)
	}
	out, _, err := h.spooled(j.log, 0)
	return out, err
}

// KillJob ends a job for the person. The agent is told, since it did not do it.
func (h *Hands) KillJob(id string) error {
	j := h.find(id)
	if j == nil {
		return fmt.Errorf("there is no job %s", id)
	}
	h.mu.Lock()
	j.byPerson = true
	h.mu.Unlock()
	h.stop(j)
	return nil
}

// Shell runs a command the person typed. It is not limited in time: they see it and can send it to
// the background, which is when job is not empty.
func (h *Hands) Shell(ctx context.Context, callID, command string) (out string, code int, job string, err error) {
	var tee func([]byte)
	if h.opt.OnOutput != nil {
		tee = func(p []byte) { h.opt.OnOutput(callID, plain(p)) }
	}
	j, err := h.start(command, "", tee)
	if err != nil {
		return "", 0, "", err
	}
	switch h.wait(ctx, j, 0) {
	case waitedOut:
		out, _, _ := h.spooled(j.log, 0)
		return out, 0, j.ID, nil
	case waitedCancelled:
		h.stop(j)
		out, _ := h.collect(j)
		return out, -1, "", ctx.Err()
	}
	out, _ = h.collect(j)
	return out, j.result.ExitCode, "", nil
}

// Close ends every job.
func (h *Hands) Close() {
	h.mu.Lock()
	jobs := slices.Clone(h.jobs)
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() { defer wg.Done(); h.stop(j) }()
	}
	wg.Wait()
	for _, j := range jobs {
		_ = os.Remove(j.pipe)
	}
}
