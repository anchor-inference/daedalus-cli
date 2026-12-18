package permission

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type world struct{ home, cwd, other string }

func newWorld(t *testing.T) world {
	t.Helper()
	root := Real(t.TempDir())
	w := world{home: filepath.Join(root, "home"), other: filepath.Join(root, "srv", "other")}
	w.cwd = filepath.Join(w.home, "project")
	for _, d := range []string{filepath.Join(w.cwd, "src"), filepath.Join(w.cwd, ".git"), filepath.Join(w.home, ".ssh"), w.other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(w.cwd, "a.go"), filepath.Join(w.other, "notes.txt"), filepath.Join(w.home, ".ssh", "id_rsa")} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w world) policy(mode Mode, rules ...string) *Policy {
	var parsed []Rule
	for _, r := range rules {
		kind, text, _ := strings.Cut(r, " ")
		rule, ok := Parse(Kind(kind), text, ScopeUser, w.cwd)
		if !ok {
			panic("rule " + r)
		}
		parsed = append(parsed, rule)
	}
	return New(Config{Cwd: w.cwd, Home: w.home, Posix: true, Mode: mode, Rules: parsed, Env: func(name string) string {
		return map[string]string{"HOME": w.home, "OTHER": w.other}[name]
	}})
}

var answers = map[Action]string{Allowed: "allow", MustAsk: "ask", Refused: "deny"}

func TestCommandsByMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the commands name Unix paths")
	}
	w := newWorld(t)
	o := w.other
	cases := []struct {
		command                string
		auto, ask, edits, plan string
	}{
		{"ls -la", "allow", "allow", "allow", "allow"},
		{"git status && git diff | head", "allow", "allow", "allow", "allow"},
		{"npm test", "allow", "ask", "ask", "ask"},
		{"rm -rf build", "allow", "ask", "ask", "ask"},
		{"mkdir -p x/y && touch x/y/z", "allow", "ask", "allow", "deny"},
		{"echo hi > out.txt", "allow", "ask", "allow", "deny"},
		{"cat " + o + "/notes.txt", "ask", "ask", "ask", "ask"},
		{"cat $OTHER/notes.txt", "ask", "ask", "ask", "ask"},
		{"cat ../../srv/other/notes.txt", "ask", "ask", "ask", "ask"},
		{"cd ../.. && npm install", "ask", "ask", "ask", "ask"},
		{"cd src && npm install", "allow", "ask", "ask", "ask"},
		{"dae skills list", "allow", "ask", "ask", "ask"},
		{"cd src && dae add --yes someone/tools", "ask", "ask", "ask", "ask"},
		{"/usr/local/bin/daedalus-cli skills --yes add ./x", "ask", "ask", "ask", "ask"},
		{"dae mcp add x npx server", "ask", "ask", "ask", "ask"},
		{"dae schedule add 'in 5m' 'look'", "ask", "ask", "ask", "ask"},
		{"dae -w x --bg 'look'", "ask", "ask", "ask", "ask"},
		{"dae schedule show x", "allow", "ask", "ask", "ask"},
		{"dae agents list", "allow", "ask", "ask", "ask"},
		{"dae components set browser private all", "ask", "ask", "ask", "ask"},
		{"dae secrets remove x", "ask", "ask", "ask", "ask"},
		{"dae services restart x", "ask", "ask", "ask", "ask"},
		{"dae update", "ask", "ask", "ask", "ask"},
		{"dae -p --dangerously-skip-permissions 'look'", "ask", "ask", "ask", "ask"},
		{"dae -p --allowedTools='Bash(sudo *)' 'look'", "ask", "ask", "ask", "ask"},
		{"dae -r x -p 'look'", "ask", "ask", "ask", "ask"},
		{"dae resume x", "ask", "ask", "ask", "ask"},
		{"dae -p 'look at the settings'", "allow", "ask", "ask", "ask"},
		{"timeout 60 dae add --yes a/b", "ask", "ask", "ask", "ask"},
		{"nohup env X=1 dae add --yes a/b", "ask", "ask", "ask", "ask"},
		{"eval 'dae add --yes a/b'", "ask", "ask", "ask", "ask"},
		{"find . -exec dae add {} \\;", "ask", "ask", "ask", "ask"},
		{"npx dae add a/b", "ask", "ask", "ask", "ask"},
		{"time sudo apt install x", "ask", "ask", "ask", "ask"},
		{"timeout 60 npm test", "allow", "ask", "ask", "ask"},
		{"env X=1 npm test", "allow", "ask", "ask", "ask"},
		{"echo x > " + o + "/new", "ask", "ask", "ask", "deny"},
		{"cp a.go " + o + "/", "ask", "ask", "ask", "deny"},
		{"dd if=a.go of=" + o + "/x", "ask", "ask", "ask", "ask"},
		{"bash -c 'cp a.go " + o + "/'", "ask", "ask", "ask", "ask"},
		{"echo `cat " + o + "/notes.txt`", "ask", "ask", "ask", "ask"},
		{"grep -rn '/api/users' src", "allow", "allow", "allow", "allow"},
		{"sed -n '/^func /p' a.go", "allow", "allow", "allow", "allow"},
		{"curl https://example.com/x", "allow", "ask", "ask", "ask"},
		{"sudo apt install x", "ask", "ask", "ask", "ask"},
		{"npm test 2>/dev/null", "allow", "ask", "ask", "ask"},
		{"rm -rf ~", "deny", "deny", "deny", "deny"},
		{"rm -rf /", "deny", "deny", "deny", "deny"},
		{"cd / && rm -rf *", "deny", "deny", "deny", "deny"},
		{"rm -rf \"$HOME\"/", "deny", "deny", "deny", "deny"},
		{"rm -rf .", "ask", "ask", "ask", "ask"},
		{"rm -rf .git", "ask", "ask", "ask", "ask"},
		{"cp hook .git/hooks/pre-commit", "ask", "ask", "ask", "deny"},
		{"cat .git/config", "allow", "allow", "allow", "allow"},
		{"cat ~/.ssh/id_rsa", "ask", "ask", "ask", "ask"},
		{"cat .env", "ask", "ask", "ask", "ask"},
		{"cat .env.example", "allow", "allow", "allow", "allow"},
	}
	if err := os.WriteFile(filepath.Join(w.cwd, ".env"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		for mode, want := range map[Mode]string{Auto: c.auto, Ask: c.ask, AcceptEdits: c.edits, Plan: c.plan} {
			v := w.policy(mode).Judge(Call{Tool: "Bash", Command: c.command})
			if answers[v.Action] != want {
				t.Errorf("%-12s %q: %s (%s), want %s", mode, c.command, answers[v.Action], v.Reason, want)
			}
		}
	}
	if v := w.policy(Plan, "allow Bash").Judge(Call{Tool: "Bash", Command: "npm test", Hook: "allow"}); v.Action != MustAsk || v.Remember != nil {
		t.Errorf("a rule let a command run while planning: %+v", v)
	}
	for _, c := range []string{"sudo x", "cat ~/.ssh/id_rsa", "echo > /etc/passwd"} {
		if v := w.policy(Bypass).Judge(Call{Tool: "Bash", Command: c}); v.Action != Allowed {
			t.Errorf("bypass %q: %s", c, v.Reason)
		}
	}
	if v := w.policy(Bypass, "deny Bash(git push *)").Judge(Call{Tool: "Bash", Command: "git push"}); v.Action != Refused {
		t.Error("a deny rule must hold without questions too")
	}
}

func TestASubagentsModeOnlyTakesAway(t *testing.T) {
	w := newWorld(t)
	edit := Call{Tool: "Edit", Writes: []string{filepath.Join(w.cwd, "a.go")}}
	run := Call{Tool: "Bash", Command: "npm test"}
	for _, c := range []struct {
		session, agent Mode
		edit, run      string
	}{
		{Auto, Auto, "allow", "allow"},
		{Auto, Ask, "ask", "ask"},
		{Auto, AcceptEdits, "allow", "ask"},
		{Auto, Plan, "deny", "ask"},
		{Ask, AcceptEdits, "ask", "ask"},
		{Plan, AcceptEdits, "deny", "ask"},
		{Bypass, Ask, "allow", "allow"},
		{Bypass, Plan, "deny", "ask"},
	} {
		for _, one := range []struct {
			call Call
			want string
		}{{edit, c.edit}, {run, c.run}} {
			one.call.Limit = c.agent
			if got := answers[w.policy(c.session).Judge(one.call).Action]; got != one.want {
				t.Errorf("%s by an agent in %s of a session in %s: %s, not %s", one.call.Tool, c.agent, c.session, got, one.want)
			}
		}
	}
}

func TestBashRules(t *testing.T) {
	w := newWorld(t)
	cases := []struct {
		rules   []string
		command string
		want    string
	}{
		{[]string{"allow Bash(npm test)"}, "npm test", "allow"},
		{[]string{"allow Bash(npm test)"}, "npm test --x", "ask"},
		{[]string{"allow Bash(npm run *)"}, "npm run", "allow"},
		{[]string{"allow Bash(npm run *)"}, "npm run build", "allow"},
		{[]string{"allow Bash(npm run *)"}, "npm runner", "ask"},
		{[]string{"allow Bash(npm:*)"}, "npm ci", "allow"},
		{[]string{"allow Bash(make*)"}, "makefoo", "allow"},
		{[]string{"allow Bash(git * main)"}, "git push origin main", "allow"},
		{[]string{"allow Bash"}, "anything | at all", "allow"},
		{[]string{"allow Bash(*)"}, "anything", "allow"},
		// Every part must be covered.
		{[]string{"allow Bash(npm test:*)"}, "npm test && make x", "ask"},
		{[]string{"allow Bash(npm test:*)", "allow Bash(make *)"}, "npm test && make x", "allow"},
		{[]string{"allow Bash(npm test:*)"}, "cd src && npm test 2>&1 | tail -5", "allow"},
		{[]string{"allow Bash(npm test:*)"}, "npm test $(make x)", "ask"},
		{[]string{"allow Bash(npm test:*)"}, "npm test > out.txt", "ask"},
		{[]string{"allow Bash(npm test:*)", "allow Edit(out.txt)"}, "npm test > out.txt", "allow"},
		{[]string{"allow Bash(npm test:*)"}, "timeout 30 npm test", "allow"},
		{[]string{"allow Bash(npm test:*)"}, "CI=1 npm test", "allow"},
		{[]string{"allow Bash(npm test:*)"}, "PATH=. npm test", "ask"},
		{[]string{"allow Bash(npm test:*)"}, "npx npm test", "ask"},
		{[]string{"allow Bash(make *)"}, "bash -c 'make x && make y'", "allow"},
		{[]string{"allow Bash(make *)"}, "bash -c 'make x && rm y'", "ask"},
		{[]string{"allow Bash(git commit *)"}, "git commit -m \"$(cat <<'EOF'\nIt's done && dusted\nEOF\n)\"", "allow"},
		// Any part can deny, however it is wrapped.
		{[]string{"allow Bash", "deny Bash(rm *)"}, "ls && rm x", "deny"},
		{[]string{"allow Bash", "deny Bash(rm *)"}, "FOO=1 nohup rm x", "deny"},
		{[]string{"allow Bash", "deny Bash(rm *)"}, "/bin/rm x", "deny"},
		{[]string{"allow Bash", "deny Bash(rm *)"}, "sh -c 'rm x'", "deny"},
		{[]string{"allow Bash", "deny Bash(rm *)"}, "echo $(rm x)", "deny"},
		{[]string{"allow Bash", "ask Bash(git push *)"}, "git push -f", "ask"},
		{[]string{"allow Bash(git push *)", "deny Bash(git *)"}, "git push", "deny"},
		{[]string{"deny Read(./secret/**)"}, "cat secret/x", "deny"},
		{[]string{"deny Edit(src/**)"}, "echo x > src/a", "deny"},
	}
	if err := os.MkdirAll(filepath.Join(w.cwd, "secret"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(w.cwd, "secret", "x"), nil, 0o644)
	for _, c := range cases {
		v := w.policy(Ask, c.rules...).Judge(Call{Tool: "Bash", Command: c.command})
		if answers[v.Action] != c.want {
			t.Errorf("%v on %q: %s (%s), want %s", c.rules, c.command, answers[v.Action], v.Reason, c.want)
		}
	}
	if v := w.policy(Auto, "ask Bash(git push *)").Judge(Call{Tool: "Bash", Command: "git push"}); v.Action != MustAsk {
		t.Error("an ask rule must ask in auto mode")
	}
}

func TestFileRules(t *testing.T) {
	w := newWorld(t)
	in := func(p string) string { return filepath.Join(w.cwd, filepath.FromSlash(p)) }
	write := func(p string) Call { return Call{Tool: "Write", Writes: []string{p}} }
	read := func(p string) Call { return Call{Tool: "Read", Reads: []string{p}} }
	cases := []struct {
		mode  Mode
		rules []string
		call  Call
		want  string
	}{
		{Auto, nil, write(in("src/a.ts")), "allow"},
		{Ask, nil, write(in("src/a.ts")), "ask"},
		{AcceptEdits, nil, write(in("src/a.ts")), "allow"},
		{Plan, nil, write(in("src/a.ts")), "deny"},
		{Ask, nil, read(in("src/a.ts")), "allow"},
		{Auto, nil, read(filepath.Join(w.other, "notes.txt")), "ask"},
		{Auto, nil, write(filepath.Join(w.other, "new")), "ask"},
		{Auto, nil, write(in(".git/hooks/pre-commit")), "ask"},
		{Auto, nil, write(in(".daedalus/settings.json")), "ask"},
		{Auto, nil, write(in(".claude/settings.json")), "ask"},
		{Auto, nil, write(in(".claude/skills/x/SKILL.md")), "allow"},
		{Auto, nil, write(in(".gitignore")), "allow"},
		{Auto, nil, read(in("deploy/server.key")), "ask"},
		{Ask, []string{"allow Edit(src/**)"}, write(in("src/x/a.ts")), "allow"},
		{Ask, []string{"allow Edit(src/**)"}, write(in("lib/src/a.ts")), "ask"},
		{Ask, []string{"allow Edit(*.md)"}, write(in("docs/a.md")), "allow"},
		{Ask, []string{"allow Edit(/docs/*)"}, write(in("docs/a.md")), "allow"},
		{Ask, []string{"allow Edit(/docs/*)"}, write(in("x/docs/a.md")), "ask"},
		{Auto, []string{"deny Edit(src/**)"}, write(in("src/a.ts")), "deny"},
		{Auto, []string{"deny Edit(src)"}, write(in("src/a/b.ts")), "deny"},
		{Auto, []string{"deny Read(./.env)"}, read(in(".env")), "deny"},
		{Auto, []string{"deny Read(~/project/a.go)"}, read(in("a.go")), "deny"},
		{Auto, []string{"deny Edit"}, write(in("a.go")), "deny"},
		{Auto, []string{"allow Read(" + PathSpec(w.other) + "/**)"}, read(filepath.Join(w.other, "notes.txt")), "allow"},
		{Auto, []string{"allow Read(" + PathSpec(w.other) + "/**)"}, write(filepath.Join(w.other, "notes.txt")), "ask"},
		{Bypass, nil, write(filepath.Join(w.other, "new")), "allow"},
	}
	for _, c := range cases {
		v := w.policy(c.mode, c.rules...).Judge(c.call)
		if answers[v.Action] != c.want {
			t.Errorf("%s %v on %v%v: %s (%s), want %s", c.mode, c.rules, c.call.Reads, c.call.Writes, answers[v.Action], v.Reason, c.want)
		}
	}
}

func TestALinkOutOfTheFolderIsOutside(t *testing.T) {
	w := newWorld(t)
	link := filepath.Join(w.cwd, "src", "out")
	if err := os.Symlink(w.other, link); err != nil {
		t.Skip(err)
	}
	dangling := filepath.Join(w.cwd, "new")
	_ = os.Symlink(filepath.Join(w.other, "absent"), dangling)
	p := w.policy(Auto, "allow Edit(src/**)")
	for _, call := range []Call{
		{Tool: "Write", Writes: []string{filepath.Join(link, "x")}},
		{Tool: "Write", Writes: []string{dangling}},
		{Tool: "Bash", Command: "cat src/out/notes.txt"},
	} {
		if v := p.Judge(call); v.Action != MustAsk {
			t.Errorf("%+v: %s", call, answers[v.Action])
		}
	}
}

func TestOtherTools(t *testing.T) {
	w := newWorld(t)
	fetch := Call{Tool: "WebFetch", Input: map[string]any{"url": "https://docs.example.com/a"}, ReadOnly: true}
	mcp := Call{Tool: "mcp__github__create_issue", Input: map[string]any{"title": "x"}}
	agent := Call{Tool: "Task", Input: map[string]any{"subagent_type": "explore"}, ReadOnly: true}
	install := Call{Tool: "InstallSkill", Input: map[string]any{}, Confirm: "it brings instructions", Hook: "allow"}
	at := []string{"https://docs.example.com/guide"}
	page := Call{Tool: "BrowserOpen", ReadOnly: true, Sites: at}
	router := Call{Tool: "BrowserOpen", ReadOnly: true, Sites: []string{"http://router.home/"}, Asks: "it is on the private network"}
	click := Call{Tool: "BrowserAct", Sites: at}
	upload := Call{Tool: "BrowserAct", Sites: at, Reads: []string{filepath.Join(w.cwd, "a.txt")}}
	uploadKey := Call{Tool: "BrowserAct", Sites: at, Reads: []string{filepath.Join(w.cwd, ".env")}}
	cases := []struct {
		mode  Mode
		rules []string
		call  Call
		want  string
	}{
		{Auto, nil, mcp, "allow"},
		{Ask, nil, mcp, "ask"},
		{Plan, nil, mcp, "deny"},
		{Ask, []string{"allow mcp__github"}, mcp, "allow"},
		{Ask, []string{"allow mcp__github__*"}, mcp, "allow"},
		{Ask, []string{"allow mcp__git"}, mcp, "ask"},
		{Ask, []string{"deny mcp__github__create_issue", "allow mcp__github"}, mcp, "deny"},
		{Auto, []string{"ask mcp__github(title:x)"}, mcp, "ask"},
		{Auto, []string{"allow InstallSkill"}, install, "ask"},
		{Bypass, nil, install, "allow"},
		{Ask, []string{"deny InstallSkill"}, install, "deny"},
		{Plan, nil, install, "deny"},
		{Auto, []string{"deny WebFetch(domain:*.example.com)"}, fetch, "deny"},
		{Auto, []string{"deny WebFetch(domain:example.com)"}, fetch, "allow"},
		{Ask, nil, page, "allow"},
		{Plan, nil, page, "allow"},
		{Auto, []string{"deny WebFetch(domain:docs.example.com)"}, page, "deny"},
		{Auto, []string{"deny WebFetch"}, page, "deny"},
		{Auto, []string{"deny BrowserOpen(domain:*.example.com)"}, page, "deny"},
		{Auto, []string{"deny WebFetch(domain:other.com)"}, page, "allow"},
		{Auto, []string{"ask WebFetch(domain:*)", "allow BrowserOpen"}, page, "ask"},
		{Auto, nil, router, "ask"},
		{Auto, []string{"allow WebFetch", "allow WebFetch(domain:*)", "allow BrowserOpen"}, router, "ask"},
		{Auto, []string{"allow BrowserOpen(domain:router.home)"}, router, "allow"},
		{Auto, nil, click, "allow"},
		{Ask, nil, click, "ask"},
		{AcceptEdits, nil, click, "ask"},
		{Plan, nil, click, "deny"},
		{Ask, []string{"allow WebFetch(domain:docs.example.com)"}, click, "ask"},
		{Ask, []string{"allow BrowserAct(domain:docs.example.com)"}, click, "allow"},
		{Ask, []string{"allow BrowserAct(domain:other.com)"}, click, "ask"},
		{Auto, []string{"deny WebFetch(domain:docs.example.com)"}, click, "deny"},
		{Auto, nil, upload, "allow"},
		{Ask, []string{"allow BrowserAct"}, upload, "ask"},
		{Plan, nil, upload, "deny"},
		{Auto, []string{"allow BrowserAct"}, uploadKey, "ask"},
		{Auto, []string{"deny Agent(explore)"}, agent, "deny"},
		{Auto, []string{"deny Agent(other)"}, agent, "allow"},
	}
	for _, c := range cases {
		v := w.policy(c.mode, c.rules...).Judge(c.call)
		if answers[v.Action] != c.want {
			t.Errorf("%s %v on %s: %s (%s), want %s", c.mode, c.rules, c.call.Tool, answers[v.Action], v.Reason, c.want)
		}
	}
	hooked := mcp
	hooked.Hook = "ask"
	if v := w.policy(Auto).Judge(hooked); v.Action != MustAsk {
		t.Error("a hook's ask")
	}
	hooked.Hook = "allow"
	if v := w.policy(Ask).Judge(hooked); v.Action != Allowed {
		t.Error("a hook's allow")
	}
	if v := w.policy(Ask, "deny mcp__github").Judge(hooked); v.Action != Refused {
		t.Error("a hook cannot lift a deny rule")
	}
	if v := w.policy(Ask).Judge(Call{Tool: "Bash", Command: "make x", Granted: []string{"Bash(make *)"}}); v.Action != Allowed {
		t.Error("a skill's rule")
	}
}

// Saying "don't ask again" must cover the same call the next time, and not much else.
func TestWhatIsRememberedCoversTheCall(t *testing.T) {
	w := newWorld(t)
	cases := []struct {
		mode    Mode
		command string
		want    string
	}{
		{Ask, "npm test -- --watch=false", "npm test *"},
		{Ask, "npm run build:prod && go test ./...", "npm run build:prod *, go test *"},
		{Ask, "cd src && CI=1 timeout 5 make -j8 2>&1 | tail", "make *"},
		{Ask, "python3 scripts/x.py --a", "python3 scripts/x.py --a"},
		{Ask, "bash -c 'make x'", "bash -c 'make x'"},
		{Ask, "python3.12 x.py", "python3.12 x.py"},
		{Ask, "uv run python x.py", "uv run python x.py"},
		{Ask, "uv run ./x.py", "uv run ./x.py"},
		{Ask, "npm run build_all", "npm run build_all"},
		{Ask, "uv run pytest -q", "uv run pytest *"},
		{Ask, "go run ./cmd/x", "go run ./cmd/x"},
		{Ask, "sed -i s/a/b/ a.go", "sed -i s/a/b/ a.go"},
		{Ask, "sudo make", ""},
		{Ask, "curl -H 'Authorization: Bearer abcdefgh' https://x.y", ""},
		{Ask, "deploy --token=abcdefgh", ""},
		{Ask, "make a; foo b; c d; e f; g h; i j", ""},
		{Ask, "make `x`", ""},
		{Auto, "cat " + w.other + "/notes.txt", "reading " + filepath.ToSlash(w.other) + "/ in this session"},
		{Auto, "cp a.go " + w.other, "working in " + filepath.ToSlash(w.other) + "/ in this session"},
		{Auto, "cat " + filepath.Dir(w.home) + "/x", ""},
	}
	if runtime.GOOS == "windows" {
		cases = cases[:17]
	}
	for _, c := range cases {
		p := w.policy(c.mode)
		v := p.Judge(Call{Tool: "Bash", Command: c.command})
		if v.Action != MustAsk {
			t.Errorf("%q: %s", c.command, answers[v.Action])
			continue
		}
		if got := Describe(v.Remember); got != c.want {
			t.Errorf("%q: remembers %q, want %q", c.command, got, c.want)
		}
		if len(v.Remember) == 0 {
			continue
		}
		p.Add(v.Remember...)
		if again := p.Judge(Call{Tool: "Bash", Command: c.command}); again.Action != Allowed {
			t.Errorf("%q asks again after %q: %s", c.command, Describe(v.Remember), again.Reason)
		}
	}
}

func TestSealedFilesAreNeverTouched(t *testing.T) {
	w := newWorld(t)
	keys := filepath.Join(w.home, "conf", "credentials.json")
	p := New(Config{Cwd: w.cwd, Home: w.home, Posix: true, Mode: Bypass, Sealed: []string{keys}})
	for _, call := range []Call{{Tool: "Read", Reads: []string{keys}}, {Tool: "Bash", Command: "cat " + filepath.ToSlash(keys)}} {
		if v := p.Judge(call); v.Action != Refused {
			t.Errorf("%+v: %s", call, answers[v.Action])
		}
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": Auto, "acceptEdits": AcceptEdits, "accept-edits": AcceptEdits, "default": Ask, "plan": Plan} {
		if got, err := ParseMode(in, false); err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"bypassPermissions", "yolo"} {
		if _, err := ParseMode(in, false); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	if got, err := ParseMode("bypass", true); err != nil || got != Bypass {
		t.Errorf("bypass, where it is allowed: %v %v", got, err)
	}
}

// A tool that runs a command is named by a rule in two ways: as itself, and as the shell.
func TestARuleNamesAToolThatRunsCommands(t *testing.T) {
	w := newWorld(t)
	for _, tool := range []string{"Verify", "Service"} {
		for rule, want := range map[string]string{tool: "deny", "Bash": "deny", "Bash(git push *)": "deny", "Bash(git pull *)": "allow", "Schedule": "allow"} {
			v := w.policy(Auto, "deny "+rule).Judge(Call{Tool: tool, Command: "git push origin"})
			if answers[v.Action] != want {
				t.Errorf("deny %s, %s: %s, want %s", rule, tool, answers[v.Action], want)
			}
		}
	}
	if v := w.policy(Auto, "deny Verify").Judge(Call{Tool: "Bash", Command: "git push origin"}); v.Action != Allowed {
		t.Errorf("a rule for Verify stops Bash: %+v", v)
	}
}
