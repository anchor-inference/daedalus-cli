package memory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
)

type m = map[string]any

type rig struct {
	t *testing.T
	s feature.Session
	*toolbox
}

func open(t *testing.T, root string, change ...func(*feature.Session)) *rig {
	t.Helper()
	s := feature.Session{ID: func() string { return "talk-1" }, Cwd: filepath.Join(root, "project"), ConfigDir: filepath.Join(root, "config"), DataDir: filepath.Join(root, "data"), Log: slog.New(slog.DiscardHandler)}
	for _, c := range change {
		c(&s)
	}
	_ = os.MkdirAll(s.Cwd, 0o755)
	box, err := Feature{}.Tools(s)
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t, s, box.(*toolbox)}
}

func (r *rig) call(name string, input m) hands.Result {
	r.t.Helper()
	p, err := r.Prepare("c", name, input)
	if err != nil {
		return hands.Result{Text: err.Error(), IsError: true}
	}
	return p.Run(context.Background())
}

func has(t *testing.T, r hands.Result, isError bool, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(r.Text, part) {
			t.Errorf("%q is missing in:\n%s", part, r.Text)
		}
	}
	if r.IsError != isError {
		t.Errorf("an error: %v\n%s", r.IsError, r.Text)
	}
}

func TestAFactIsKeptReadCorrectedAndForgotten(t *testing.T) {
	root := t.TempDir()
	r := open(t, root)
	if !strings.Contains(r.Brief(), "There are none yet") {
		t.Error(r.Brief())
	}
	has(t, r.call(Remember, m{"name": "Short Answers.md", "description": "Wants the result first", "kind": "preference", "text": "Wants the result first.\n\nWhy: reads on the phone."}), false, "Remembered everywhere: short-answers")
	has(t, r.call(Remember, m{"name": "freeze", "description": "Only fixes until 2026-03-20", "kind": "project", "text": "Only fixes until 2026-03-20."}), false, "this project: freeze")

	raw, err := os.ReadFile(filepath.Join(root, "config", "memory", "short-answers.md"))
	if err != nil || !strings.Contains(string(raw), "kind: preference\n") || !strings.Contains(string(raw), "conversation: talk-1\n") || !strings.Contains(string(raw), "created: "+time.Now().Format(day)) {
		t.Fatalf("%s %v", raw, err)
	}

	// The next conversation begins with it.
	next := open(t, root)
	brief := next.Brief()
	for _, part := range []string{"Everywhere:\n- short-answers: Wants the result first\n", "This project:\n- freeze: Only fixes"} {
		if !strings.Contains(brief, part) {
			t.Errorf("%q is missing in:\n%s", part, brief)
		}
	}
	// What it has not read it does not write over.
	better := m{"name": "short-answers", "description": "Wants the result first, in plain words", "kind": "preference", "text": "The result first."}
	has(t, next.call(Remember, better), true, "Not written", "Why: reads on the phone")
	has(t, next.call(Remember, better), false, "Remembered")
	// The first conversation knows an older one.
	has(t, r.call(Remember, better), true, "Not written", "plain words")

	has(t, next.call(Recall, m{"names": []any{"short-answers", "nothing"}}), false, "The result first.", "conversation talk-1", "Nothing is remembered as: nothing")
	has(t, next.call(Recall, m{"query": "FIXES phone"}), false, "freeze")
	has(t, next.call(Recall, m{"query": "zebra"}), true, "zebra")
	has(t, next.call(Recall, m{}), false, "short-answers", "freeze")

	has(t, next.call(Forget, m{"name": "freeze"}), false, "Forgotten: freeze")
	has(t, next.call(Forget, m{"name": "freeze"}), true, "there is no fact")
	if f, err := next.store.Undo(); err != nil || f.Name != "freeze" {
		t.Errorf("%v %v", f, err)
	}
	has(t, next.call(Recall, m{"names": []any{"freeze"}}), false, "Only fixes")
	if _, err := next.store.Undo(); err == nil {
		t.Error("there is nothing more to bring back")
	}
}

func TestWhatDoesNotBelongIsRefused(t *testing.T) {
	r := open(t, t.TempDir())
	has(t, r.call(Remember, m{"name": "key", "text": "the token is ghp_" + strings.Repeat("a1", 18)}), true, "/secrets")
	has(t, r.call(Remember, m{"name": "", "text": "x"}), true, "a name")
	has(t, r.call(Remember, m{"name": "long", "text": strings.Repeat("x", maxText+1)}), true, "8 KB")
	for _, name := range []string{"../../outside", "con", `a\b:c`} {
		f := CleanName(name)
		if strings.ContainsAny(f, `./\:`) || f == "con" || f == "" {
			t.Errorf("%q became %q", name, f)
		}
	}
	p, err := r.Prepare("c", Remember, m{"name": "a", "text": "b"})
	if err != nil || !p.MainOnly || !p.Call.ReadOnly {
		t.Errorf("%+v %v", p, err)
	}
	if p, _ := r.Prepare("c", Recall, m{}); p.MainOnly {
		t.Error("a subagent may recall")
	}
}

func TestFilesOfAPersonAreReadAsTheyAre(t *testing.T) {
	root := t.TempDir()
	r := open(t, root)
	dir := r.store.Folder(Everywhere)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "My Editor.md"), []byte("# Uses vim\r\nand nothing else\r\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "odd.md"), []byte("---\ndescription: \"A: colon\"\nkind: something\n---\nText"), 0o644)
	brief := r.Brief()
	if !strings.Contains(brief, "- My Editor: Uses vim\n") || !strings.Contains(brief, "- odd: A: colon\n") {
		t.Error(brief)
	}
	has(t, r.call(Recall, m{"names": []any{"my-editor"}}), false, "nothing else")
	has(t, r.call(Remember, m{"name": "my-editor", "description": "Uses helix", "kind": "person", "text": "Uses helix."}), false)
	if entries, _ := filepath.Glob(filepath.Join(dir, "*.md")); len(entries) != 2 {
		t.Errorf("a second file was made beside the person's: %v", entries)
	}
}

func TestTheIndexHasALimitForEachPart(t *testing.T) {
	r := open(t, t.TempDir())
	for i := range 80 {
		for _, scope := range []string{"everywhere", "project"} {
			r.call(Remember, m{"name": fmt.Sprintf("%s-%d", scope, i), "scope": scope, "kind": "reference", "description": strings.Repeat("word ", 20), "text": "x"})
		}
	}
	brief := r.Brief()
	if len(brief) > maxIndex+2500 || !strings.Contains(brief, "- project-") || !strings.Contains(brief, "- everywhere-") || !strings.Contains(brief, "more are not listed here") {
		t.Errorf("%d characters\n%s", len(brief), brief)
	}
	if n := strings.Count(r.call(Recall, m{}).Text, "\n- "); n != 160 {
		t.Errorf("Recall lists %d of 160", n)
	}
}

func TestTwoProgramsWriteAtOnce(t *testing.T) {
	root := t.TempDir()
	var wg sync.WaitGroup
	for p := range 4 {
		r := open(t, root)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 10 {
				r.call(Remember, m{"name": fmt.Sprintf("p%d-%d", p, i), "description": "x", "kind": "person", "text": "x"})
				// All of them want this one. Each adds a line to what is there, as a model is told to.
				for {
					text := "seen"
					if f, ok := r.store.Find("common"); ok {
						r.call(Recall, m{"names": []any{"common"}})
						text = f.Text
						// Written with the version Recall saw, which may be newer than f: take the text of that.
						if g, _ := r.store.Find("common"); g.version != f.version || r.seen[r.store.path(Everywhere, "common")] != f.version {
							continue
						}
					}
					if !r.call(Remember, m{"name": "common", "description": "x", "kind": "person", "scope": "everywhere", "text": text + fmt.Sprintf("\np%d-%d", p, i)}).IsError {
						break
					}
				}
			}
		}()
	}
	wg.Wait()
	r := open(t, root)
	facts, _ := r.store.List(Everywhere)
	if len(facts) != 41 {
		t.Errorf("%d of 41 facts are there", len(facts))
	}
	if f, _ := r.store.Find("common"); strings.Count(f.Text, "\n") != 40 {
		t.Errorf("a line was lost:\n%s", f.Text)
	}
}

func TestOffAndEphemeral(t *testing.T) {
	root := t.TempDir()
	r := open(t, root)
	if err := Switch(r.s.DataDir, "talk-1", false); err != nil {
		t.Fatal(err)
	}
	if r.Specs() != nil || r.Brief() != "" || !r.call(Recall, m{}).IsError {
		t.Error("it is still there")
	}
	if other := open(t, root, func(s *feature.Session) { s.ID = func() string { return "talk-2" } }); len(other.Specs()) != 3 {
		t.Error("the other conversation lost it too")
	}
	if err := Switch(r.s.DataDir, "talk-1", true); err != nil || len(r.Specs()) != 3 {
		t.Errorf("%v", err)
	}
	once := open(t, root, func(s *feature.Session) { s.Ephemeral = true })
	if len(once.Specs()) != 1 || strings.Contains(once.Brief(), "Keep a fact") || !once.call(Remember, m{"name": "a", "text": "b"}).IsError {
		t.Error("a conversation that is not kept keeps facts")
	}
	for _, s := range r.Specs() {
		if first, _, _ := strings.Cut(s.Description, "\n"); len(first) > 120 || !s.Deferred {
			t.Errorf("%s: %d", s.Name, len(first))
		}
	}
}

// Two conversations that forget the same fact leave one that can be brought back, and neither takes
// away what the other has corrected.
func TestAFactIsForgottenOnce(t *testing.T) {
	r := open(t, t.TempDir())
	add := m{"name": "tea", "description": "Likes tea", "kind": "person", "text": "Likes tea."}
	has(t, r.call(Remember, add), false)
	f, _ := r.store.Find("tea")
	if err := r.store.Delete(f); err != nil {
		t.Fatal(err)
	}
	if r.store.Delete(f) == nil {
		t.Error("it was deleted twice")
	}
	if back, err := r.store.Undo(); err != nil || back.Text != "Likes tea." {
		t.Fatalf("%+v %v", back, err)
	}
	now := f
	now.Text = "Likes coffee."
	if _, err := r.store.Put(now, f.version); err != nil {
		t.Fatal(err)
	}
	var changed Changed
	if err := r.store.Delete(f); !errors.As(err, &changed) || changed.Now.Text != "Likes coffee." {
		t.Errorf("a fact somebody has corrected was deleted: %v", err)
	}
}
