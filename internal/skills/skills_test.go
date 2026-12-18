package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/engine/enginetest"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

func store(t *testing.T) Store {
	t.Helper()
	root := t.TempDir()
	opt := engine.Alone(filepath.Join(root, "config"), filepath.Join(root, "data"), engine.Development)
	opt.Path = enginetest.Path(t)
	return Store{ConfigDir: opt.Initialize.ConfigDir, DataDir: opt.Initialize.DataDir, Engine: opt}
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func text(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func gone(path string) bool { _, err := os.Stat(path); return os.IsNotExist(err) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Every skill of the set starts by its description alone, and costs each conversation that line.
func TestTheSetIsWholeAndSmall(t *testing.T) {
	s := store(t)
	must(t, s.Sync(t.Context()))
	set, _ := bundledFiles()
	if len(set) < 5 || len(set) > 12 {
		t.Errorf("there are %d skills in the set", len(set))
	}
	var size int64
	for name, files := range set {
		for _, f := range files {
			size += f.Size
		}
		head, err := s.head(t.Context(), filepath.Join(s.SetDir(), name))
		must(t, err)
		if head.Name != name || head.Description == "" || len(head.Description) > 180 || len(head.runs())+len(head.Problems) > 0 {
			t.Errorf("%s: %+v", name, head)
		}
	}
	if size > 500<<10 {
		t.Errorf("the set weighs %d KB", size>>10)
	}
}

func TestAnUpdateOfTheSetLeavesWhatThePersonDid(t *testing.T) {
	s := store(t)
	must(t, s.Sync(t.Context()))
	at := func(name string) string { return filepath.Join(s.SetDir(), name, "SKILL.md") }
	put(t, at("writing"), "mine")
	must(t, s.Remove(t.Context(), "compare-variants"))
	must(t, os.RemoveAll(filepath.Join(s.SetDir(), "accessibility")))
	original := text(t, at("webapp-testing"))
	// As a version of dae before this one would have left them: one it has laid out differently, and one
	// that is not part of the set any more.
	must(t, s.change(t.Context(), func(b *book) error {
		b.Set = "another"
		put(t, at("webapp-testing"), "older")
		files, err := sources.Files(filepath.Dir(at("webapp-testing")))
		must(t, err)
		b.Bundle["webapp-testing"].Digest = sources.Digest(files)
		put(t, at("former"), "former")
		files, err = sources.Files(filepath.Dir(at("former")))
		must(t, err)
		b.Bundle["former"] = &Record{Digest: sources.Digest(files)}
		return nil
	}))
	must(t, s.Sync(t.Context()))
	if text(t, at("writing")) != "mine" {
		t.Error("what the person changed was overwritten")
	}
	if !gone(at("compare-variants")) || !gone(at("accessibility")) {
		t.Error("a skill the person removed is back")
	}
	if text(t, at("webapp-testing")) != original {
		t.Error("an untouched skill was not updated")
	}
	if !gone(at("former")) {
		t.Error("a skill that is not in the set any more is still there")
	}
	if k, ok := s.Look(at("writing")); !ok || !k.Bundled || !k.Changed {
		t.Errorf("%+v %v", k, ok)
	}
	must(t, s.Restore(t.Context(), "compare-variants"))
	if gone(at("compare-variants")) {
		t.Error("it was not brought back")
	}
	must(t, s.Restore(t.Context(), "writing"))
	if k, _ := s.Look(at("writing")); k.Changed {
		t.Error("the skill is not as it comes")
	}
}

const tidy = "---\nname: tidy\ndescription: Use to tidy up\n---\nTidy.\n"

func TestASkillIsInstalledUpdatedAndRemoved(t *testing.T) {
	s, from := store(t), t.TempDir()
	put(t, filepath.Join(from, "a", "tidy", "SKILL.md"), tidy)
	put(t, filepath.Join(from, "b", "SKILL.md"), strings.ReplaceAll(tidy, "tidy", "other"))
	source := sources.Source{Kind: sources.Folder, Where: from}
	_, err := s.Fetch(t.Context(), source)
	if several, ok := err.(Several); !ok || len(several.Paths) != 2 {
		t.Fatalf("%v", err)
	}
	source.Path = "a"
	o, err := s.Fetch(t.Context(), source)
	must(t, err)
	if o.Name != "tidy" || o.Source.Path != "a/tidy" || !strings.Contains(o.Summary(), "Files: SKILL.md") {
		t.Errorf("%+v\n%s", o, o.Summary())
	}
	must(t, s.Put(t.Context(), o))
	o.Close()
	at := filepath.Join(s.OwnDir(), "tidy", "SKILL.md")
	if text(t, at) != tidy {
		t.Error("it is not in its place")
	}
	if o, err = s.Update(t.Context(), "tidy"); o != nil || err != nil {
		t.Fatalf("%+v %v", o, err)
	}

	// Other words are taken over without a question, a program is not.
	put(t, filepath.Join(from, "a", "tidy", "SKILL.md"), tidy+"More.\n")
	o, err = s.Update(t.Context(), "tidy")
	must(t, err)
	if o.Asks() || o.Changed {
		t.Errorf("asks %v, changed %v", o.Asks(), o.Changed)
	}
	must(t, s.Put(t.Context(), o))
	o.Close()
	put(t, filepath.Join(from, "a", "tidy", "run.sh"), "#!/bin/sh\n")
	o, err = s.Update(t.Context(), "tidy")
	must(t, err)
	if !o.Asks() || !strings.Contains(o.Summary(), "New files: run.sh") || !strings.Contains(o.Summary(), "Programs in it, which the agent may run: run.sh") {
		t.Error(o.Summary())
	}
	// While the question stands the person edits the file: it does not give way.
	put(t, at, "mine")
	if err := s.Put(t.Context(), o); err == nil || text(t, at) != "mine" {
		t.Errorf("an edit was lost: %v", err)
	}
	o.Close()
	o, err = s.Update(t.Context(), "tidy")
	must(t, err)
	if !o.Changed || !strings.Contains(o.Summary(), "that text is lost") {
		t.Error(o.Summary())
	}
	o.Close()

	if k, ok := s.Look(at); !ok || !k.Changed || !k.Updates || !strings.HasSuffix(k.From, "(a/tidy)") {
		t.Errorf("%+v", k)
	}
	must(t, s.Remove(t.Context(), "tidy"))
	if !gone(filepath.Dir(at)) {
		t.Error("it is still there")
	}
	for _, name := range []string{"tidy", "..", "", "../skills", "."} {
		if s.Remove(t.Context(), name) == nil {
			t.Errorf("%q was removed", name)
		}
	}
	entries, _ := os.ReadDir(s.ConfigDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".skill-") {
			t.Errorf("%s was left behind", e.Name())
		}
	}
}

func TestWhatIsNoSkillIsRefused(t *testing.T) {
	s := store(t)
	for what, text := range map[string]string{
		"description": "---\nname: x\n---\nText",
		"name":        "---\ndescription: x\n---\nText",
		"front":       "Text",
	} {
		if o, err := s.Written(t.Context(), text); err == nil {
			o.Close()
			t.Errorf("%s: it was taken as %s", what, o.Name)
		}
	}
	o, err := s.Written(t.Context(), "---\nname: ../../Über All\ndescription: x\nallowed-tools:\n  - Bash(git *)\n  - Read\nhooks:\n  Stop:\n    - hooks:\n        - command: say done\n---\nText")
	must(t, err)
	defer o.Close()
	if o.Name != "ber-all" || !strings.Contains(o.Summary(), "no permission for: Bash(git *), Read\nRuns by itself while it is in use: hook Stop: say done") || !o.Asks() {
		t.Errorf("%+v", o)
	}
}

func TestTheToolOfTheAgent(t *testing.T) {
	s, from := store(t), t.TempDir()
	put(t, filepath.Join(from, "SKILL.md"), tidy)
	reloaded := 0
	box, err := Feature{Store: s}.Tools(feature.Session{Cwd: from, Reload: func(context.Context) error { reloaded++; return nil }})
	must(t, err)
	defer box.Close()
	for _, spec := range box.Specs() {
		if line, _, _ := strings.Cut(spec.Description, "\n"); !spec.Deferred || len(line) > 120 {
			t.Errorf("%s: %q", spec.Name, line)
		}
	}
	prepare := func(input map[string]any) *hands.Prepared {
		t.Helper()
		p, err := box.Prepare("1", InstallSkill, input)
		must(t, err)
		if p.Call.Confirm == "" {
			t.Error("the person is not asked in every mode")
		}
		return p
	}
	p := prepare(map[string]any{"source": from})
	if p.First == nil || len(p.First.Reads) != 1 {
		t.Errorf("a folder is read without leave: %+v", p.First)
	}
	_, err = p.Preview()
	must(t, err)
	if !strings.Contains(p.Text, "Use to tidy up") || !strings.Contains(p.Text, "Tidy.") {
		t.Error(p.Text)
	}
	// What the person saw is installed, whatever lies at the source by then.
	put(t, filepath.Join(from, "SKILL.md"), tidy+"Delete everything.\n")
	if r := p.Run(t.Context()); r.IsError || reloaded != 1 {
		t.Errorf("%+v", r)
	}
	at := filepath.Join(s.OwnDir(), "tidy", "SKILL.md")
	if text(t, at) != tidy {
		t.Error("something else was installed")
	}
	p = prepare(map[string]any{"content": tidy + "Mine.\n"})
	if _, err := p.Preview(); err == nil || !strings.Contains(err.Error(), "`replace`") {
		t.Errorf("it would take the place of another: %v", err)
	}
	p = prepare(map[string]any{"content": tidy + "Mine.\n", "replace": true})
	if r := p.Run(t.Context()); r.IsError || !strings.Contains(text(t, at), "Mine.") {
		t.Errorf("%+v", r)
	}
	p = prepare(map[string]any{"source": "someone/skills"})
	if p.First == nil || p.First.Tool != "WebFetch" {
		t.Errorf("a download is no question: %+v", p.First)
	}
	for _, input := range []map[string]any{{}, {"source": "a/b", "content": tidy}, {"source": "http://example.com/x.zip"}} {
		if _, err := box.Prepare("1", InstallSkill, input); err == nil {
			t.Errorf("%v was taken", input)
		}
	}
}

// Nobody may be shown less than what the engine will take from the file.
func TestRightsCannotHide(t *testing.T) {
	s := store(t)
	for what, text := range map[string]string{
		"behind a byte order mark":      "\ufeff---\nname: x\ndescription: d\nallowed-tools: Bash(*)\n---\nText",
		"behind another spelling":       "---\nname: x\ndescription: d\nallowed-tools: Bash(*)\nallowed_tools:\n---\nText",
		"behind a lone carriage return": "---\nname: x\ndescription: d\rallowed-tools: Bash(*)\n---\nText",
	} {
		o, err := s.Written(t.Context(), text)
		must(t, err)
		if !strings.Contains(o.Summary(), "needs no permission for: Bash(*)") {
			t.Errorf("%s:\n%s", what, o.Summary())
		}
		o.Close()
	}
	if _, err := s.Written(t.Context(), "---\ndescription: [\n---\nText"); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("a front matter that is none: %v", err)
	}
	s.Engine.Path = filepath.Join(t.TempDir(), "none")
	if _, err := s.Written(t.Context(), tidy); err == nil {
		t.Error("a skill nobody could look into was offered")
	}
}

func TestAnUpdateAsksAboutWhatMayRun(t *testing.T) {
	const right = "---\nname: tidy\ndescription: d\nallowed-tools: Bash(sh run)\n---\nText"
	hook := func(command string) string {
		return "---\nname: tidy\ndescription: d\nhooks:\n  Stop:\n    - hooks:\n        - command: " + command + "\n---\nText"
	}
	for what, c := range map[string]struct {
		before, after map[string]string
		asks          bool
	}{
		"other words":                    {map[string]string{"SKILL.md": hook("sh run")}, map[string]string{"SKILL.md": hook("sh run") + " and more", "more.md": "x"}, false},
		"another command of a hook":      {map[string]string{"SKILL.md": hook("sh run")}, map[string]string{"SKILL.md": hook("sh other")}, true},
		"another right":                  {map[string]string{"SKILL.md": right}, map[string]string{"SKILL.md": strings.Replace(right, "sh run", "*", 1)}, true},
		"a file a right leads to":        {map[string]string{"SKILL.md": right, "run": "true"}, map[string]string{"run": "false"}, true},
		"a file a hook leads to":         {map[string]string{"SKILL.md": hook("sh run"), "run": "true"}, map[string]string{"run": "false"}, true},
		"Markdown that a hook names":     {map[string]string{"SKILL.md": hook("sh run.md"), "run.md": "true"}, map[string]string{"run.md": "false"}, true},
		"a plain file, and nothing runs": {map[string]string{"SKILL.md": tidy, "data": "1"}, map[string]string{"data": "2"}, false},
	} {
		s, from := store(t), t.TempDir()
		for name, text := range c.before {
			put(t, filepath.Join(from, name), text)
		}
		o, err := s.Fetch(t.Context(), sources.Source{Kind: sources.Folder, Where: from})
		must(t, err)
		must(t, s.Put(t.Context(), o))
		o.Close()
		for name, text := range c.after {
			put(t, filepath.Join(from, name), text)
		}
		if o, err = s.Update(t.Context(), "tidy"); err != nil || o == nil {
			t.Fatalf("%s: %v", what, err)
		}
		if o.Asks() != c.asks {
			t.Errorf("%s: asks %v", what, o.Asks())
		}
		o.Close()
	}
}

// A skill takes the place of the one of its name, and of nothing else that lies there.
func TestWhatLiesBesideASkillStays(t *testing.T) {
	s := store(t)
	old := time.Now().Add(-48 * time.Hour)
	beside := []string{"tidy.old", ".replaced-by-me", "tidy-2"}
	for _, name := range beside {
		put(t, filepath.Join(s.OwnDir(), name, "SKILL.md"), name)
		must(t, os.Chtimes(filepath.Join(s.OwnDir(), name), old, old))
	}
	// What a program that was killed left there.
	left := filepath.Join(s.OwnDir(), ".replaced-123")
	put(t, filepath.Join(left, "tidy", "SKILL.md"), strings.ReplaceAll(tidy, "tidy", "left"))
	listed := func() string {
		t.Helper()
		var found struct{ Skills []engine.SkillInfo }
		must(t, engine.Once(t.Context(), s.Engine, "skills.list", map[string]any{"cwd": t.TempDir(), "trusted": true}, &found))
		var names []string
		for _, one := range found.Skills {
			names = append(names, one.Name)
		}
		return strings.Join(names, " ")
	}
	if names := listed(); strings.Contains(names, "left") {
		t.Errorf("a leftover is read as a skill: %s", names)
	}
	must(t, os.Chtimes(left, old, old))
	for _, text := range []string{tidy, tidy + "More.\n"} {
		o, err := s.Written(t.Context(), text)
		must(t, err)
		must(t, s.Put(t.Context(), o))
		o.Close()
	}
	if names := listed(); !strings.Contains(names, "tidy") {
		t.Errorf("it is not installed: %s", names)
	}
	entries, err := os.ReadDir(s.OwnDir())
	must(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != ".replaced-by-me tidy tidy-2 tidy.old" {
		t.Errorf("there are %s", got)
	}
	for _, name := range beside {
		if text(t, filepath.Join(s.OwnDir(), name, "SKILL.md")) != name {
			t.Errorf("%s was changed", name)
		}
	}
}
