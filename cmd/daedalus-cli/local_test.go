package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/engine/enginetest"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

type m = map[string]any

func tool(name string, input m) m { return m{"name": name, "input": input} }

func says(text string, tools ...m) m { return m{"text": text, "tools": append([]m{}, tools...)} }

// alone is a machine with no server: a project folder, and the real engine with scripted models when
// replies are given.
func alone(t *testing.T, replies ...m) (root string) {
	t.Helper()
	if len(replies) == 0 {
		return aloneWith(t, nil)
	}
	return aloneWith(t, m{"main": replies})
}

// aloneWith is alone with the replies of each queue of the scripted engine.
func aloneWith(t *testing.T, replies m) (root string) {
	t.Helper()
	// On macOS the folder for temporary files is a link, and dae goes by where a folder really is.
	home := permission.Real(t.TempDir())
	root = filepath.Join(home, "project")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, config.EnvConfigDir: filepath.Join(home, "config"), config.EnvDataDir: filepath.Join(home, "data"),
		auth.EnvStore: "file", auth.EnvToken: "", config.EnvServer: "", config.EnvProfile: "", "ANTHROPIC_API_KEY": "", "OPENAI_API_KEY": "", "OPENROUTER_API_KEY": "", "GEMINI_API_KEY": "", "GOOGLE_API_KEY": "",
		"XAI_API_KEY": "", "DEEPSEEK_API_KEY": "", "GROQ_API_KEY": ""} {
		t.Setenv(k, v)
	}
	t.Chdir(root)
	if len(replies) == 0 {
		t.Setenv(engine.Variable, enginetest.Path(t))
		return root
	}
	raw, _ := json.Marshal(m{"replies": replies, "record": filepath.Join(home, "requests.jsonl")})
	script := filepath.Join(home, "script.json")
	_ = os.WriteFile(script, raw, 0o600)
	t.Setenv(engine.Variable, enginetest.Scripted(t, home, script))
	// A terminal leaves no service behind there; the tests of the service unset it.
	t.Setenv("CI", "1")
	return root
}

func dae(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- run(args, strings.NewReader(stdin), &out, &errOut) }()
	select {
	case code := <-done:
		return code, out.String(), errOut.String()
	case <-time.After(60 * time.Second):
		t.Fatalf("dae %v did not finish", args)
	}
	return 0, "", ""
}

func TestLocalPrint(t *testing.T) {
	root := alone(t, says("Looking.", tool("Bash", m{"command": "echo made > made.txt"})), says("It is done."))
	code, out, errOut := dae(t, "", "-p", "make it")
	if code != 0 || out != "It is done.\n" || errOut != "" {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "made.txt")); string(raw) != "made\n" {
		t.Fatalf("%q", raw)
	}
	if code, out, _ = dae(t, "", "sessions"); code != 0 || !strings.Contains(out, "make it") {
		t.Fatal(code, out)
	}
	if code, out, _ = dae(t, "", "sessions", "--search", "make it"); code != 0 || strings.Count(out, "\n") != 3 || !strings.Contains(out, "\n    make it") {
		t.Fatalf("%d %q", code, out)
	}
	if code, out, _ = dae(t, "", "sessions", "--all", "--search", "nobody said this"); code != 0 || !strings.Contains(out, "No conversation has all these words") {
		t.Fatalf("%d %q", code, out)
	}

	code, out, errOut = dae(t, "", "-c", "-p", "again")
	if code != 0 {
		t.Fatal(code, out, errOut)
	}
	if code, out, _ = dae(t, "", "sessions"); code != 0 || strings.Count(out, "\n") != 2 {
		t.Fatal("--continue opened another conversation:\n" + out)
	}
}

func TestLocalJSON(t *testing.T) {
	alone(t, says("", tool("Bash", m{"command": "touch /outside-the-folder"})), says("Not allowed."))
	code, out, errOut := dae(t, "", "-p", "try", "--output-format", "json")
	var r app.Record
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err, out, errOut)
	}
	if code != 0 || r.Result != "Not allowed." || r.Subtype != "success" || r.NumTurns != 2 || r.Usage == nil || r.CostUSD == nil || len(r.Denials) != 1 || r.Denials[0].Tool != "Bash" {
		t.Fatalf("%d %s", code, out)
	}
}

func TestLocalJSONHasTheReceipts(t *testing.T) {
	check := func(command string) m {
		return tool("CallTool", m{"name": "Verify", "arguments": m{"claim": "The tests pass", "command": command}})
	}
	alone(t, says("", check("echo no tests ran in 0.00s")), says("", check("echo 2 passed in 0.10s")), says("They pass."))
	_, out, errOut := dae(t, "", "-p", "check it", "--output-format", "json")
	var r app.Record
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err, out, errOut)
	}
	if len(r.Receipts) != 2 || r.Receipts[0].Verified || r.Receipts[0].Why != "no test was run" || !r.Receipts[1].Verified || *r.Receipts[1].TestsRun != 2 {
		t.Fatal(out)
	}
}

func TestLocalStreamOfMessages(t *testing.T) {
	alone(t, says("One."), says("Two."))
	in := `{"type":"user","message":{"role":"user","content":"first"}}` + "\n" + `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"second"}]}}` + "\n"
	code, out, errOut := dae(t, in, "-p", "--input-format", "stream-json", "--output-format", "stream-json")
	if code != 0 || strings.Count(out, `"type":"result"`) != 2 || !strings.Contains(out, `"result":"One."`) || !strings.Contains(out, `"result":"Two."`) {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if strings.Count(out, `"type":"init"`) != 1 {
		t.Fatal(out)
	}
}

// What works in the background when the answer is given: a subagent is waited for and its report is in
// the answer, a command is ended and named.
func TestLocalBackgroundWork(t *testing.T) {
	root := aloneWith(t, m{
		"main": []m{
			says("", tool("Task", m{"description": "dig", "prompt": "look", "background": true}), tool("Bash", m{"command": "sleep 300; touch late", "run_in_background": true})),
			says("Both run."), {"text": "It found gold.", "expect": "the vein is here"}},
		"task": []m{{"text": "the vein is here", "delay_ms": 300}},
	})
	code, out, errOut := dae(t, "", "-p", "dig", "--output-format", "json")
	var r app.Record
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err, out, errOut)
	}
	if code != 0 || r.Result != "It found gold." || len(r.Background) != 1 || r.Background[0].State != "stopped" || r.Background[0].Command != "sleep 300; touch late" {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(root, "late")); err == nil {
		t.Fatal("the command ran on")
	}
}

func TestLocalBackgroundInAStream(t *testing.T) {
	alone(t, says("", tool("Bash", m{"command": "read line; sleep 300", "run_in_background": true})), says("It serves."), says("Still."))
	in := `{"type":"user","message":{"role":"user","content":"first"}}` + "\n" + `{"type":"user","message":{"role":"user","content":"second"}}` + "\n"
	code, out, errOut := dae(t, in, "-p", "--input-format", "stream-json", "--output-format", "stream-json")
	if code != 0 || strings.Count(out, `"state":"running"}]`) == 0 || !strings.Contains(out, `"result":"Still."`) {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
}

func TestLocalAnswerForAProgram(t *testing.T) {
	root := alone(t, says("Two of them."), says("```json\n{\"failed\": [\"a\", \"b\"]}\n```"))
	if err := os.WriteFile(filepath.Join(root, "schema.json"), []byte(`{"type":"object","properties":{"failed":{"type":"array"}},"required":["failed"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := dae(t, "", "-p", "which fail?", "--json-schema", "schema.json", "--output-format", "json")
	var r app.Record
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err, out, errOut)
	}
	if code != 0 || string(r.Structured) != `{"failed":["a","b"]}` || r.NumTurns != 2 {
		t.Fatalf("%d %s", code, out)
	}
	// Each run starts the script again.
	if code, out, errOut := dae(t, "", "-p", "which fail?", "--json-schema", `{"type":"object","required":["failed"]}`); code != 0 || out != `{"failed":["a","b"]}`+"\n" {
		t.Fatal(code, out, errOut)
	}
	for _, args := range [][]string{{"-p", "x", "--json-schema", `{"type":"nothing"}`}, {"-p", "x", "--json-schema", "no-such-file"}, {"x", "--json-schema", "{}"}} {
		if code, _, errOut := dae(t, "", args...); code != app.ExitUsage || errOut == "" {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
}

func TestLocalGoal(t *testing.T) {
	judge := func(verdict string) m { return m{"text": verdict} }
	work := tool("Bash", m{"command": "true"})
	again := `{"verdict": "continue", "next_step": "Run it.", "progress": "half"}`
	for _, c := range []struct {
		verdicts      []m
		args          []string
		code          int
		subtype, goal string
		turns         int
	}{
		{[]m{judge(again), judge(`{"verdict": "done", "summary": "It ran."}`)}, nil, app.ExitOK, "success", "reached", 2},
		{[]m{judge(`{"verdict": "impossible", "reason": "No compiler."}`)}, nil, app.ExitFailed, "goal_impossible", "impossible", 1},
		{[]m{judge(`{"verdict": "ask", "question": "Which one?"}`)}, nil, app.ExitWaiting, "waiting_for_operator", "asking", 1},
		{[]m{judge(again), judge(again)}, []string{"--settings", `{"goal": {"turns": 2}}`}, app.ExitFailed, "goal_paused", "paused", 2},
	} {
		t.Run(c.goal, func(t *testing.T) {
			root := aloneWith(t, m{"main": []m{says("", work), says("One."), {"text": "", "expect": "Run it.", "tools": []m{work}}, says("Two.")}, "goal": c.verdicts})
			code, out, errOut := dae(t, "the log\n", append([]string{"-p", "--goal", "make it run", "--output-format", "json"}, c.args...)...)
			var r app.Record
			if err := json.Unmarshal([]byte(out), &r); err != nil {
				t.Fatal(err, out, errOut)
			}
			if code != c.code || r.Subtype != c.subtype || r.Goal == nil || r.Goal.State != c.goal || r.Goal.Turns != c.turns || r.Goal.Reason == "" || r.NumTurns != 2*c.turns {
				t.Fatalf("%s: exit %d, %s", c.goal, code, out)
			}
			if want := []string{"", "One.", "Two."}[c.turns]; r.Result != want || *r.CostUSD != *r.Goal.CostUSD {
				t.Fatalf("%s: %s", c.goal, out)
			}
			sent, err := os.ReadFile(filepath.Join(filepath.Dir(root), "requests.jsonl"))
			if err != nil || !strings.Contains(string(sent), "the log") {
				t.Fatal("what was piped in did not come along")
			}
		})
	}
	for _, args := range [][]string{{"--goal", "x"}, {"-p", "y", "--goal", "x"}} {
		if code, _, _ := dae(t, "", args...); code != app.ExitUsage {
			t.Fatalf("%v: exit %d", args, code)
		}
	}
}

func TestLocalFailuresHaveTheirExitCodes(t *testing.T) {
	alone(t, m{"error": m{"reason": "auth", "message": "bad key"}})
	if code, _, errOut := dae(t, "", "-p", "hi"); code != app.ExitAuth || !strings.Contains(errOut, "bad key") {
		t.Fatal(code, errOut)
	}
	for _, args := range [][]string{{"-p", "hi", "--permission-mode", "yolo"}, {"-p", "hi", "--allowedTools", "Bash(("}, {"-p", "hi", "--add-dir", "nowhere"}, {"-p"}, {"-p", "x", "--model", "script/none"}, {"-p", "x", "--settings", `{"env":`}, {"statu"}, {"-p", "x", "--server", "http://127.0.0.1:1", "--max-turns", "2"}} {
		if code, out, errOut := dae(t, "", args...); code != app.ExitUsage || errOut == "" {
			t.Errorf("%v: exit %d %s %s", args, code, out, errOut)
		}
	}
}

func TestLocalTimeout(t *testing.T) {
	alone(t, says("", tool("Bash", m{"command": "sleep 60"})), says("As far as I got."))
	start := time.Now()
	// A tenth of the time is kept for the last answer. Of two seconds that was too little for a busy
	// Windows runner, which first has to end the command.
	code, out, _ := dae(t, "", "-p", "wait", "--timeout", "10s")
	if code != app.ExitTimeout || out != "As far as I got.\n" {
		t.Fatal(code, out)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("it waited for the command")
	}
}

func TestLocalRulesAndSettingsForOneRun(t *testing.T) {
	root := alone(t, says("", tool("Bash", m{"command": "touch no.txt"}), tool("Bash", m{"command": "echo $GREETING > yes.txt"})), says("Ok."))
	code, _, errOut := dae(t, "", "-p", "go", "--disallowedTools", "Bash(touch *)", "--settings", `{"env":{"GREETING":"hello"}}`)
	if code != 0 {
		t.Fatal(code, errOut)
	}
	if _, err := os.Stat(filepath.Join(root, "no.txt")); err == nil {
		t.Fatal("the deny rule was not kept")
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "yes.txt")); string(raw) != "hello\n" {
		t.Fatalf("%q", raw)
	}
}

func TestNoProvider(t *testing.T) {
	alone(t)
	code, _, errOut := dae(t, "", "-p", "hi")
	if code != app.ExitAuth && code != 0 { // a local model server on the machine is a provider
		t.Fatal(code, errOut)
	}
	if code == app.ExitAuth && !strings.Contains(errOut, "dae login") {
		t.Fatal(errOut)
	}
	if code, _, errOut := dae(t, "", "login", "nobody"); code != app.ExitUsage || !strings.Contains(errOut, "openrouter") {
		t.Fatal(code, errOut)
	}
}

// A provider is added by its name: the key is checked with it, stored, and used by the next
// conversation, against a server that speaks the Chat Completions API.
func TestLoginAndAnswer(t *testing.T) {
	alone(t)
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer good-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"wrong key"}}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"small-one","object":"model"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"1","object":"chat.completion.chunk","model":"small-one","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello from there."},"finish_reason":null}]}

data: {"id":"1","object":"chat.completion.chunk","model":"small-one","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}

data: [DONE]

`)
	}))
	defer srv.Close()
	entry, _ := json.Marshal(m{"label": "Work", "base_url": srv.URL + "/v1", "api_key_env": "WORK_MODEL_KEY", "list_models": true})
	if code, _, errOut := dae(t, "", "config", "set", "providers.work", string(entry)); code != 0 {
		t.Fatal(errOut)
	}
	if code, out, errOut := dae(t, "bad-key\n", "login", "work"); code != app.ExitAuth || !strings.Contains(errOut, "key") {
		t.Fatal(code, out, errOut)
	}
	code, out, errOut := dae(t, "good-key\n", "login", "work")
	if code != 0 || !strings.Contains(out, "Work is ready") || strings.Contains(out, "good-key") {
		t.Fatal(code, out, errOut)
	}
	if _, out, _ := dae(t, "", "config", "get", "model"); out != "work/small-one\n" {
		t.Fatal(out)
	}
	if code, out, errOut := dae(t, "", "-p", "hi"); code != 0 || out != "Hello from there.\n" {
		t.Fatal(code, out, errOut, asked)
	}
	if code, _, errOut := dae(t, "", "logout", "work"); code != 0 {
		t.Fatal(errOut)
	}
	if code, out, _ := dae(t, "", "-p", "hi"); code != app.ExitAuth {
		t.Fatal(code, out)
	}
	// The same server by its address alone, found through the questions: local models, the last row.
	providers := strings.NewReplacer("http://", "", ":", "-", ".", "-").Replace(srv.URL)
	code, out, errOut = dae(t, "3\n6\n"+strings.TrimPrefix(srv.URL, "http://")+"\ngood-key\n", "login")
	if code != 0 || !strings.Contains(out, "Subscriptions") || !strings.Contains(out, providers+" is ready") || strings.Contains(out, "good-key") {
		t.Fatal(code, out, errOut)
	}
	if code, out, errOut := dae(t, "", "-p", "hi"); code != 0 || out != "Hello from there.\n" {
		t.Fatal(code, out, errOut)
	}
}

func TestLocalLine(t *testing.T) {
	root := alone(t, says("", tool("Write", m{"file_path": "a.txt", "content": "x\n"})), says("Written."))
	in, keys := io.Pipe()
	var mu sync.Mutex
	var shown bytes.Buffer
	answered := false
	screen := writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		shown.Write(p)
		if !answered && strings.Contains(shown.String(), "May it") {
			answered = true
			go func() { _, _ = io.WriteString(keys, "y\n"); _ = keys.Close() }()
		}
		return len(p), nil
	})
	go func() { _, _ = io.WriteString(keys, "write it\n") }()
	var errs bytes.Buffer
	code := run([]string{"--plain", "--permission-mode", "ask"}, in, screen, &errs)
	out, errOut := shown.String(), errs.String()
	if code != 0 || !strings.Contains(out, "+ x") || !strings.Contains(out, "Written.") || !strings.Contains(out, "--resume") {
		t.Fatalf("%d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); err != nil {
		t.Fatal(err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestMCPCommands(t *testing.T) {
	root := alone(t, says("x"))
	ok := func(args ...string) string {
		t.Helper()
		code, out, errOut := dae(t, "", args...)
		if code != 0 {
			t.Fatalf("%v: %d %s", args, code, errOut)
		}
		return out
	}
	ok("mcp", "add", "files", "-e", "KEY=secret-value", "--", "npx", "-y", "server", "--root", ".")
	ok("mcp", "add", "--scope", "user", "--transport", "http", "docs", "https://example.com/mcp", "--header", "X: y")
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(`{"mcpServers":{"shared":{"command":"serve"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	theirs, _ := json.Marshal(m{"mcpServers": m{"everywhere": m{"command": "kept"}}, "projects": m{root: m{"mcpServers": m{"here": m{"command": "kept-here"}}}}})
	if err := os.WriteFile(filepath.Join(filepath.Dir(root), ".claude.json"), theirs, 0o600); err != nil {
		t.Fatal(err)
	}
	list := ok("mcp", "list")
	for _, want := range []string{"files", "npx -y server --root .", "docs", "https://example.com/mcp", "shared", "not used until you trust", "everywhere", "kept-here"} {
		if !strings.Contains(list, want) {
			t.Errorf("no %q in\n%s", want, list)
		}
	}
	if out := ok("mcp", "get", "files"); strings.Contains(out, "secret-value") || !strings.Contains(out, "KEY") {
		t.Fatal(out)
	}
	raw, _ := os.ReadFile(filepath.Join(root, ".daedalus", "settings.local.json"))
	var file struct {
		Servers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcp_servers"`
	}
	if err := json.Unmarshal(raw, &file); err != nil || file.Servers["files"].Command != "npx" || len(file.Servers["files"].Args) != 4 || file.Servers["files"].Env["KEY"] != "secret-value" {
		t.Fatalf("%s %v", raw, err)
	}
	ok("mcp", "remove", "files")
	if code, _, _ := dae(t, "", "mcp", "remove", "shared"); code == 0 {
		t.Fatal("changed a file that is not ours")
	}
}

func TestConfigCommand(t *testing.T) {
	alone(t, says("x"))
	for _, args := range [][]string{{"set", "model", "script/gpt-scripted"}, {"set", "providers.work.base_url", "http://127.0.0.1:1/v1"}, {"set", "read_claude_settings", "false"}} {
		if code, _, errOut := dae(t, "", append([]string{"config"}, args...)...); code != 0 {
			t.Fatal(args, errOut)
		}
	}
	if _, out, _ := dae(t, "", "config", "get", "read_claude_settings"); out != "false\n" {
		t.Fatal(out)
	}
	if _, out, _ := dae(t, "", "-p", "x", "--output-format", "stream-json"); !strings.Contains(out, "script/gpt-scripted") {
		t.Fatal(out)
	}
	if code, _, _ := dae(t, "", "config", "unset", "providers.work.base_url"); code != 0 {
		t.Fatal(code)
	}
	if code, _, _ := dae(t, "", "config", "get", "providers"); code == 0 {
		t.Fatal("an empty object was left")
	}
	if code, _, _ := dae(t, "", "config", "set", "permissions.default_mode", "bypass"); code != app.ExitUsage {
		t.Fatal("a file may not switch every question off")
	}
	if code, out, errOut := dae(t, "", "doctor"); code != 0 || !strings.Contains(out, "engine") {
		t.Fatal(code, out, errOut)
	}
}

// screen runs the built program in a terminal.
type screen struct {
	t    *testing.T
	f    *os.File
	mu   sync.Mutex
	seen bytes.Buffer
}

var escapes = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[()][A-Z0-9]|\x1b[=>78]`)

func (s *screen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return escapes.ReplaceAllString(s.seen.String(), "")
}

func (s *screen) wait(want string) {
	s.t.Helper()
	// The screen moves the cursor where it could write a space.
	plain := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, " ", "")) }
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(plain(s.text()), plain(want)) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Fatalf("%q did not appear in\n%s", want, s.text())
}

func (s *screen) send(keys string) {
	s.t.Helper()
	if _, err := s.f.WriteString(keys); err != nil {
		s.t.Fatal(err)
	}
}

// shown starts the program on a terminal of its own.
func shown(t *testing.T, root string) (*screen, *exec.Cmd) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the terminal of this test is a Unix one")
	}
	binary := filepath.Join(filepath.Dir(root), "dae")
	_, file, _, _ := runtime.Caller(0)
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = filepath.Dir(file)
	build.Env = append(os.Environ(), "HOME="+realHome, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	cmd := exec.Command(binary)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = f.Close() })
	s := &screen{t: t, f: f}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := f.Read(buf)
			s.mu.Lock()
			s.seen.Write(buf[:n])
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	s.wait("trust?")
	s.send("1\r")
	s.wait("scripted")
	return s, cmd
}

func TestLocalScreen(t *testing.T) {
	root := alone(t, says("", tool("Write", m{"file_path": "../beside.txt", "content": "x\n"})), says("The answer is heron."))
	s, cmd := shown(t, root)
	s.send("tell me")
	s.wait("tell me")
	s.send("\r")
	s.wait("beside.txt")
	s.send("1")
	// One word: an answer drawn in two frames is not in one piece among what the terminal was sent.
	s.wait("heron.")
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "beside.txt")); err != nil {
		t.Fatal(err)
	}
	s.send("\x03")
	s.send("\x03")
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err, s.text())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it did not end:\n" + s.text())
	}
	s.wait("--resume")
	// The folder is trusted from now on.
	if raw, _ := os.ReadFile(filepath.Join(filepath.Dir(root), "config", "state.json")); !strings.Contains(string(raw), "project") {
		t.Fatalf("%s", raw)
	}
}

// realHome is where the Go build cache is, before the tests move HOME away.
var realHome = os.Getenv("HOME")

func TestLineModeShowsTheControlCharactersOfACommand(t *testing.T) {
	alone(t, says("", tool("Bash", m{"command": "touch x # \x1b[2K\rls"})))
	code, out, errOut := dae(t, "go\n", "--plain", "--permission-mode", "ask")
	if code != 0 || !strings.Contains(out, "May it: Bash touch x # <U+001B>[2K<U+000D>ls") || strings.ContainsAny(out, "\x1b\r") {
		t.Fatalf("%d %q %s", code, out, errOut)
	}
}
