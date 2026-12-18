package hands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type rig struct {
	*Hands
	t    *testing.T
	dir  string
	jobs chan JobEvent
	log  *recordLog
}

type recordLog struct{ before, after []string }

func (r *recordLog) Before(p string) error { r.before = append(r.before, filepath.Base(p)); return nil }
func (r *recordLog) After(p string)        { r.after = append(r.after, filepath.Base(p)) }

func newRig(t *testing.T) *rig {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, dir: filepath.Join(dir, "project"), jobs: make(chan JobEvent, 20), log: &recordLog{}}
	if err := os.Mkdir(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.Hands, err = New(Options{Cwd: r.dir, Outputs: filepath.Join(dir, "out"), Temp: filepath.Join(dir, "tmp"), Record: r.log, OnJobs: func(e JobEvent) { r.jobs <- e }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

func (r *rig) call(name string, input map[string]any) Result {
	r.t.Helper()
	p, err := r.Prepare("c1", name, input)
	if err != nil {
		return Result{Text: err.Error(), IsError: true}
	}
	return p.Run(context.Background())
}

func (r *rig) put(name, text string) string {
	r.t.Helper()
	p := filepath.Join(r.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *rig) get(name string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, filepath.FromSlash(name)))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func has(t *testing.T, r Result, isError bool, parts ...string) {
	t.Helper()
	if r.IsError != isError {
		t.Errorf("error %v, want %v: %s", r.IsError, isError, r.Text)
	}
	for _, p := range parts {
		if !strings.Contains(r.Text, p) {
			t.Errorf("%q is missing in:\n%s", p, r.Text)
		}
	}
}

func posix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix commands")
	}
}

func TestTheToolsAreSmall(t *testing.T) {
	r := newRig(t)
	raw, err := json.Marshal(r.Specs())
	if err != nil {
		t.Fatal(err)
	}
	// Four characters to a token is usual for such text; three and a half is on the safe side.
	if tokens := len(raw) * 2 / 7; tokens > 3000 {
		t.Errorf("the tools take about %d tokens", tokens)
	}
	if bytes.Contains(raw, []byte(`"required":null`)) {
		t.Error("a schema with required: null")
	}
}

func TestBashSaysHowItEnded(t *testing.T) {
	posix(t)
	r := newRig(t)
	has(t, r.call("Bash", map[string]any{"command": "echo hi; echo there >&2"}), false, "hi", "there")
	has(t, r.call("Bash", map[string]any{"command": "true"}), false, "(no output, exit code 0)")
	has(t, r.call("Bash", map[string]any{"command": "echo x; exit 3"}), true, "x\n[exit code 3]")
	has(t, r.call("Bash", map[string]any{"command": "false | cat"}), false, "pipeline failed", "1 0")
	if got := r.call("Bash", map[string]any{"command": "yes | head -1"}); got.Text != "y" {
		t.Errorf("a reader that had enough is no failure: %q", got.Text)
	}
	has(t, r.call("Bash", map[string]any{"command": "echo \"it's\" | cat; exit 4"}), true, "it's", "[exit code 4]")
	has(t, r.call("Bash", map[string]any{"command": "echo a | grep b"}), false, "[exit code 1]")
	has(t, r.call("Bash", map[string]any{"command": "kill -9 $$"}), true, "[ended by")
	has(t, r.call("Bash", map[string]any{"command": `printf '\033[31mred\033[0m\n10%%\r50%%\r100%%\n'`}), false, "red\n100%")
	has(t, r.call("Bash", map[string]any{"cmd": []any{"bash", "-lc", "echo words"}}), false, "words")
	has(t, r.call("Bash", map[string]any{"command": "pwd; echo $TMPDIR; cat"}), false, r.dir, "tmp")
	r.put("node_modules/.bin/tscx", "")
	has(t, r.call("Bash", map[string]any{"command": "tscx --init"}), true, "Hint: node_modules/.bin/tscx is there.")
	if files, _ := os.ReadDir(r.opt.Outputs); len(files) != 0 {
		t.Errorf("%d files left behind", len(files))
	}
}

func TestLongOutputKeepsBothEndsAndTheWholeOnDisk(t *testing.T) {
	posix(t)
	r := newRig(t)
	for _, n := range []int{5000, 400_000} {
		got := r.call("Bash", map[string]any{"command": fmt.Sprintf("seq 1 %d", n)})
		lines := strings.Split(got.Text, "\n")
		if lines[0] != "1" || lines[len(lines)-1] != fmt.Sprint(n) || len(got.Text) > maxOutputBytes+500 || len(lines) > maxOutputLines+10 {
			t.Errorf("%d lines from %q to %q", len(lines), lines[0], lines[len(lines)-1])
		}
		at := strings.Index(got.Text, "[… ")
		note := got.Text[at : at+strings.IndexByte(got.Text[at:], '\n')]
		path := strings.TrimSuffix(note[strings.LastIndex(note, " in ")+4:], " …]")
		whole, err := os.ReadFile(path)
		if err != nil || strings.Count(string(whole), "\n") != n {
			t.Fatalf("%s: %v", note, err)
		}
		// What is said to be missing is what is missing.
		var left int
		if _, err := fmt.Sscanf(note, "[… %d lines", &left); err != nil || left+len(lines)-3 != n {
			t.Errorf("%s with %d lines shown of %d", note, len(lines)-3, n)
		}
	}
}

func event(t *testing.T, r *rig) JobEvent {
	t.Helper()
	select {
	case e := <-r.jobs:
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("no job event")
		return JobEvent{}
	}
}

func TestACommandPastItsTimeGoesOnInTheBackground(t *testing.T) {
	posix(t)
	r := newRig(t)
	p, _ := r.Prepare("c1", "Bash", map[string]any{"command": "echo first; while [ ! -e go ]; do sleep 0.02; done; echo second; exit 2", "timeout": 1.0})
	got := p.Run(context.Background())
	has(t, got, false, "first", "in the background as bash_1")
	if e := event(t, r); e.State != JobRunning || e.ID != "bash_1" {
		t.Errorf("%+v", e)
	}
	has(t, r.call("BashOutput", map[string]any{"bash_id": "bash_1"}), false, "(no new output) [running")
	r.put("go", "")
	e := event(t, r)
	if e.State != JobFailed || *e.ExitCode != 2 || e.Tail != "first\nsecond" || e.Known {
		t.Errorf("%+v", e)
	}
	has(t, r.call("BashOutput", map[string]any{"bash_id": "bash_1"}), true, "second\n[exit code 2]")
}

func TestBackgroundJobs(t *testing.T) {
	posix(t)
	r := newRig(t)
	has(t, r.call("Bash", map[string]any{"command": "echo up; sleep 100", "run_in_background": true}), false, "bash_1")
	event(t, r)
	has(t, r.call("KillShell", map[string]any{"shell_id": "bash_1"}), false, "Ended bash_1")
	if e := event(t, r); e.State != JobKilled || !e.Known {
		t.Errorf("%+v", e)
	}
	has(t, r.call("BashOutput", map[string]any{"bash_id": "bash_9"}), true, "bash_1 (killed)")
	// Waiting for the end tells it, so the end is not told a second time.
	r.call("Bash", map[string]any{"command": "sleep 0.2; echo done", "run_in_background": true})
	event(t, r)
	has(t, r.call("BashOutput", map[string]any{"bash_id": "bash_2", "wait": 30.0}), false, "done")
	if e := event(t, r); !e.Known {
		t.Errorf("%+v", e)
	}
	// The person sends one there, and ends it: the agent has to hear of that.
	done := make(chan Result)
	go func() { done <- r.call("Bash", map[string]any{"command": "sleep 100"}) }()
	for r.Background() != nil {
		time.Sleep(time.Millisecond)
	}
	has(t, <-done, false, "bash_3")
	event(t, r)
	if err := r.KillJob("bash_3"); err != nil {
		t.Fatal(err)
	}
	if e := event(t, r); e.Known || e.State != JobKilled {
		t.Errorf("%+v", e)
	}
}

func TestInterruptingEndsTheCommandAndItsChildren(t *testing.T) {
	posix(t)
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	p, _ := r.Prepare("c1", "Bash", map[string]any{"command": "echo begun; sleep 100 & echo $! > pid; touch up; wait"})
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(r.dir, "up")); err == nil {
				cancel()
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	has(t, p.Run(ctx), true, "begun", "interrupted by the person")
	has(t, r.call("Bash", map[string]any{"command": "kill -0 $(cat pid) 2>/dev/null && echo alive || echo gone"}), false, "gone")
}

func TestRead(t *testing.T) {
	r := newRig(t)
	r.put("a.txt", "one\r\ntwo\nthree")
	if got := r.call("Read", map[string]any{"file_path": "a.txt"}); got.Text != "1\tone\n2\ttwo\n3\tthree" {
		t.Errorf("%q", got.Text)
	}
	if got := r.call("Read", map[string]any{"path": filepath.Join(r.dir, "a.txt"), "offset": "2", "limit": 1.0}); got.Text != "2\ttwo\n[lines 2-2 of 3; read on with offset 3]" {
		t.Errorf("%q", got.Text)
	}
	has(t, r.call("Read", map[string]any{"file_path": "a.txt", "offset": 9.0}), true, "only 3 lines")
	r.put("empty", "")
	has(t, r.call("Read", map[string]any{"file_path": "empty"}), false, "empty")
	r.put("bin", "a\x00b")
	has(t, r.call("Read", map[string]any{"file_path": "bin"}), true, "binary")
	has(t, r.call("Read", map[string]any{"file_path": "."}), false, "a.txt", "bin")
	r.put("src/store.go", "x")
	has(t, r.call("Read", map[string]any{"file_path": "src/stroe.go"}), true, "does not exist", "src/store.go")
	has(t, r.call("Read", map[string]any{"file_path": "lib/store.go"}), true, "src/store.go")
	r.put("long", strings.Repeat("x", 100_000)+"\n"+strings.Repeat("y\n", 5000))
	got := r.call("Read", map[string]any{"file_path": "long"})
	has(t, got, false, "more characters]", "[lines 1-2000 of 5001")
	r.put("nb.ipynb", `{"cells":[{"cell_type":"code","source":["a = 1\n","a"],"outputs":[{"data":{"text/plain":["1"]}}]},{"cell_type":"markdown","source":"# T","outputs":[]}]}`)
	has(t, r.call("Read", map[string]any{"file_path": "nb.ipynb"}), false, "cell 0 (code)\na = 1\na\n--- output\n1", "cell 1 (markdown)\n# T")
	r.put("wide", "\xff\xfeh\x00i\x00\n\x00")
	has(t, r.call("Read", map[string]any{"file_path": "wide"}), false, "1\thi")
}

func TestAPictureIsMadeToFit(t *testing.T) {
	r := newRig(t)
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 3136, 100))); err != nil {
		t.Fatal(err)
	}
	r.put("p.png", b.String())
	got := r.call("Read", map[string]any{"file_path": "p.png"})
	has(t, got, false, "3136x100", "1568x50")
	if len(got.Images) != 1 || got.Images[0].Mime != "image/png" {
		t.Errorf("%d pictures", len(got.Images))
	}
}

func TestWriteWantsTheFileToBeKnown(t *testing.T) {
	r := newRig(t)
	has(t, r.call("Write", map[string]any{"file_path": "new/a.txt", "content": "x\n"}), false, "Created new/a.txt")
	has(t, r.call("Write", map[string]any{"file_path": "new/a.txt", "content": "y\n"}), false, "Wrote")
	path := r.put("old.txt", "a\r\nb\r\n")
	has(t, r.call("Write", map[string]any{"file_path": "old.txt", "content": "x"}), true, "not read it")
	r.call("Read", map[string]any{"file_path": "old.txt"})
	r.put("old.txt", "a\r\nc\r\n")
	has(t, r.call("Write", map[string]any{"file_path": "old.txt", "content": "x"}), true, "has changed")
	r.call("Read", map[string]any{"file_path": "old.txt"})
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	has(t, r.call("Write", map[string]any{"file_path": "old.txt", "content": "x\ny\n"}), false, "before 2")
	if got := r.get("old.txt"); got != "x\r\ny\r\n" {
		t.Errorf("the line ends were lost: %q", got)
	}
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", st.Mode())
	}
	if strings.Join(r.log.before, " ") != "a.txt a.txt old.txt" || len(r.log.after) != 3 {
		t.Errorf("recorded %v %v", r.log.before, r.log.after)
	}
	big := strings.Repeat("a line of a large file\n", 2000)
	r.call("Write", map[string]any{"file_path": "big", "content": big})
	has(t, r.call("Write", map[string]any{"file_path": "big", "content": big + "one more\n"}), false, "Hint: 99%")
}

func TestEdit(t *testing.T) {
	code := "func a() {\n\treturn 1\n}\n\nfunc b() {\n\treturn 1\n}\n"
	cases := []struct {
		name  string
		input map[string]any
		want  string // the file after, or the part of an error that starts with !
	}{
		{"one", map[string]any{"old_string": "func a() {\n\treturn 1", "new_string": "func a() {\n\treturn 2"}, strings.Replace(code, "return 1", "return 2", 1)},
		{"all", map[string]any{"old_string": "return 1", "new_string": "return 2", "replace_all": true}, strings.ReplaceAll(code, "return 1", "return 2")},
		{"twice", map[string]any{"old_string": "return 1", "new_string": "return 2"}, "!2 times (lines 2, 6)"},
		{"same", map[string]any{"old_string": "return 1", "new_string": "return 1"}, "!the same"},
		{"numbers", map[string]any{"old_string": "5\tfunc b() {\n6\t\treturn 1", "new_string": "5\tfunc c() {\n6\t\treturn 1"}, strings.Replace(code, "func b", "func c", 1)},
		{"trailing spaces", map[string]any{"old_string": "func b() {  \n\treturn 1", "new_string": "func b() {\n\treturn 3"}, strings.Replace(code, "func b() {\n\treturn 1", "func b() {\n\treturn 3", 1)},
		{"other indent", map[string]any{"old_string": "func b() {\n    return 1", "new_string": "x"}, "!from line 5:\n5\tfunc b() {\n6\t\treturn 1\nLine 6 differs in its spaces from line 2"},
		{"nothing close", map[string]any{"old_string": "completely unrelated words", "new_string": "x"}, "!Nothing in it is close"},
		{"done already", map[string]any{"old_string": "func z() {", "new_string": "func b() {"}, "!there already, at line 5"},
		{"a whole line", map[string]any{"old_string": "func a() {\n\treturn 1\n}", "new_string": ""}, "\nfunc b() {\n\treturn 1\n}\n"},
		{"in order", map[string]any{"edits": []any{map[string]any{"old_string": "func a", "new_string": "func x"}, map[string]any{"old_string": "func x", "new_string": "func y"}}}, strings.Replace(code, "func a", "func y", 1)},
		{"all or none", map[string]any{"edits": []any{map[string]any{"old_string": "func a", "new_string": "func x"}, map[string]any{"old_string": "nowhere at all", "new_string": "q"}}}, "!edit 2 of 2"},
		{"other names", map[string]any{"old_str": "func a", "new_str": "func x"}, strings.Replace(code, "func a", "func x", 1)},
		{"a patch", map[string]any{"input": "*** Begin Patch\n*** Update File: a.go\n@@ func b() {\n-\treturn 1\n+\treturn 9\n*** End Patch"}, strings.TrimSuffix(code, "\treturn 1\n}\n") + "\treturn 9\n}\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.put("a.go", code)
			c.input["file_path"] = "a.go"
			got := r.call("Edit", c.input)
			if want, bad := strings.CutPrefix(c.want, "!"); bad {
				has(t, got, true, want)
				if r.get("a.go") != code || len(r.log.before) != 0 {
					t.Error("the file was changed")
				}
				return
			}
			has(t, got, false, "Changed a.go")
			if text := r.get("a.go"); text != c.want {
				t.Errorf("got\n%s\nwant\n%s", text, c.want)
			}
			if len(got.Changes) != 1 || got.Changes[0].Before != code || got.Changes[0].After != c.want {
				t.Errorf("changes %+v", got.Changes)
			}
		})
	}
}

func TestEditOverSeveralFilesAndEncodings(t *testing.T) {
	r := newRig(t)
	r.put("a", "\xef\xbb\xbfone\r\ntwo\r\n")
	r.put("b", "one\n")
	got := r.call("Edit", map[string]any{"edits": []any{
		map[string]any{"file_path": "a", "old_string": "one\ntwo", "new_string": "1\n2\n3"},
		map[string]any{"file_path": "b", "old_string": "one", "new_string": "1"},
		map[string]any{"file_path": "c", "old_string": "", "new_string": "new\n"},
	}})
	has(t, got, false, "Changed a", "Changed b", "Created c")
	if r.get("a") != "\xef\xbb\xbf1\r\n2\r\n3\r\n" || r.get("b") != "1\n" || r.get("c") != "new\n" {
		t.Errorf("%q %q %q", r.get("a"), r.get("b"), r.get("c"))
	}
	big := strings.Repeat("line\n", 100_000)
	r.put("big", big+"x\n"+big)
	got = r.call("Edit", map[string]any{"file_path": "big", "old_string": "x\n", "new_string": "y\n"})
	if c := got.Changes[0]; c.Before != "line\nline\nline\nx\nline\nline\nline\n" || c.Line != 99_998 {
		t.Errorf("%+v", c)
	}
}

func TestPatch(t *testing.T) {
	r := newRig(t)
	r.put("a.py", "import x\n\ndef f():\n    a = 1\n    return a\n\ndef g():\n    a = 1\n    return a\n")
	r.put("gone", "x\n")
	got := r.call("ApplyPatch", map[string]any{"patch": `*** Begin Patch
*** Update File: a.py
*** Move to: lib/b.py
@@
-import x
+import y
@@ def g():
     a = 1
-    return a
+    return a + 1
*** Add File: new.txt
+hello
+
+world
*** Delete File: gone
*** End Patch`})
	has(t, got, false, "Moved a.py to lib/b.py (+2 -2)", "Created new.txt", "Deleted gone")
	if text := r.get("lib/b.py"); text != "import y\n\ndef f():\n    a = 1\n    return a\n\ndef g():\n    a = 1\n    return a + 1\n" {
		t.Errorf("%s", text)
	}
	if r.get("new.txt") != "hello\n\nworld\n" {
		t.Errorf("%q", r.get("new.txt"))
	}
	for _, name := range []string{"gone", "a.py"} {
		if _, err := os.Stat(filepath.Join(r.dir, name)); err == nil {
			t.Errorf("%s is still there", name)
		}
	}
	before := r.get("lib/b.py")
	for patch, want := range map[string]string{
		"*** Update File: lib/b.py\n@@\n-import y\n+import z\n*** Update File: nope.py\n@@\n-a\n+b": "nope.py does not exist",
		"*** Update File: lib/b.py\n@@\n-import y\n+import z\n@@ def h():\n-a\n+b":                  `no line "def h():"`,
		"*** Update File: lib/b.py\n def f():\n-    a = 2\n+    a = 3":                              "does not fit. The closest text, from line 3",
		"*** Add File: new.txt\n+x":                  "exists already",
		"--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b":      "names no file",
		"*** Update File: lib/b.py\n@@\nimport y\n+": "neither a space",
	} {
		has(t, r.call("ApplyPatch", map[string]any{"input": patch}), true, want)
	}
	if r.get("lib/b.py") != before {
		t.Error("a patch that failed changed a file")
	}
	// At the end of a file, with spaces that differ, and the file's own kept.
	r.put("e", "a\nb  \nc\n")
	has(t, r.call("ApplyPatch", map[string]any{"input": "*** Update File: e\n@@\n b\n-c\n+d\n*** End of File"}), false, "Changed e")
	if r.get("e") != "a\nb  \nd\n" {
		t.Errorf("%q", r.get("e"))
	}
	has(t, r.call("ApplyPatch", map[string]any{"file_path": "e", "old_string": "a", "new_string": "z"}), false, "Changed e")
}

func TestGrepAndGlob(t *testing.T) {
	r := newRig(t)
	r.put("src/a.ts", "alpha\nBeta\nalpha beta\n")
	r.put("src/b.tsx", "beta\n")
	r.put("src/c.go", "alpha {\n}\n")
	r.put(".gitignore", "dist\n")
	r.put("dist/x.ts", "alpha\n")
	r.put("bin", "alpha\x00")
	r.put(".env", "alpha=1\n")
	old := time.Now().Add(-time.Hour)
	for _, f := range []string{"src/a.ts", ".gitignore"} {
		if err := os.Chtimes(filepath.Join(r.dir, filepath.FromSlash(f)), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(r.dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	keys := "\n[1 files that usually hold keys, or that a rule hides, were not searched; name one as path to search it]"
	cases := []struct {
		tool  string
		input map[string]any
		want  string
	}{
		{"Grep", map[string]any{"pattern": "alpha"}, "src/c.go\nsrc/a.ts" + keys},
		{"Grep", map[string]any{"pattern": "beta", "-i": true, "output_mode": "content", "glob": "*.{ts,tsx}"}, "src/a.ts\n2:Beta\n3:alpha beta\n\nsrc/b.tsx\n1:beta"},
		{"Grep", map[string]any{"pattern": "^alpha$", "output_mode": "content", "type": "ts", "-A": 1.0}, "src/a.ts\n1:alpha\n2-Beta"},
		{"Grep", map[string]any{"pattern": `alpha \{\n\}`, "multiline": true, "output_mode": "content", "path": "src"}, "src/c.go\n1:alpha {\n2:}"},
		{"Grep", map[string]any{"pattern": "alpha", "output_mode": "count", "path": "src"}, "src/a.ts:2\nsrc/c.go:1\n[3 matches in 2 files]"},
		{"Grep", map[string]any{"pattern": "a", "output_mode": "content", "head_limit": 1.0, "path": "src/a.ts"}, "src/a.ts\n1:alpha\n[cut after 1: narrow the search or raise head_limit]"},
		{"Grep", map[string]any{"pattern": "zzz", "path": "src"}, "No matches."},
		{"Glob", map[string]any{"pattern": "*.ts"}, "src/a.ts"},
		{"Glob", map[string]any{"pattern": "src/*.{ts,go}"}, "src/c.go\nsrc/a.ts"},
		{"Glob", map[string]any{"pattern": filepath.ToSlash(r.dir) + "/src/*.tsx"}, "src/b.tsx"},
		{"Glob", map[string]any{"pattern": "*.rs"}, "No files match. Files named in .gitignore are left out."},
	}
	for _, c := range cases {
		if got := r.call(c.tool, c.input); got.Text != c.want {
			t.Errorf("%s %v:\n%s\nwant\n%s", c.tool, c.input, got.Text, c.want)
		}
	}
	has(t, r.call("Grep", map[string]any{"pattern": "(?=x)"}), true, "no look-around")
	has(t, r.call("Grep", map[string]any{"pattern": "x", "path": "sr"}), true, "src")
}
