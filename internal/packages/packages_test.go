package packages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/engine/enginetest"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// tree writes files below a folder of its own.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		put(t, filepath.Join(dir, name), text)
	}
	return dir
}

func put(t *testing.T, path, text string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(text), 0o644))
}

func store(t *testing.T) Store {
	t.Helper()
	root := t.TempDir()
	opt := engine.Alone(filepath.Join(root, "config"), filepath.Join(root, "data"), engine.Development)
	opt.Path = enginetest.Path(t)
	return Store{DataDir: opt.Initialize.DataDir, Engine: opt}
}

func folder(dir string) sources.Source { return sources.Source{Kind: sources.Folder, Where: dir} }

func names(parts []Part) string {
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = p.Name
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func one(t *testing.T, s Store, source sources.Source, name ...string) *Offer {
	t.Helper()
	offers, err := s.Fetch(t.Context(), source, name)
	must(t, err)
	t.Cleanup(func() { CloseAll(offers) })
	return offers[0]
}

func TestAPluginOfClaudeCode(t *testing.T) {
	dir := tree(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"checks","displayName":"Checks","version":"1.2.0","description":"Runs linters","commands":["./extra/fix.md"],
			"userConfig":{"token":{"title":"Token","description":"Of the service","required":true,"sensitive":true},"level":{"default":2}},
			"lspServers":"./lsp.json","dependencies":["base"]}`,
		"skills/lint/SKILL.md":  "---\nname: lint\ndescription: Use to lint\nallowed-tools: Bash(make lint)\n---\nLint.",
		"skills/lint/run.sh":    "#!/bin/sh\n",
		"skills/notes.md":       "not a skill",
		"commands/ignored.md":   "The manifest names others.",
		"extra/fix.md":          "---\nname: other\n---\nFix it.",
		"agents/team/critic.md": "---\nname: critic\ndescription: reviews\nhooks:\n  Stop: []\ntools: Bash\n---\nReview.",
		"hooks/hooks.json": `{"description":"x","hooks":{"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"${CLAUDE_PLUGIN_ROOT}/lint.sh --level ${user_config.level}"},{"type":"prompt","prompt":"x"}]}],
			"TeammateIdle":[{"hooks":[{"type":"command","command":"x"}]}]}}`,
		".mcp.json": `{"mcpServers":{"db":{"command":"npx","args":["-y","db server"],"env":{"TOKEN":"${user_config.token}"}}}}`,
	})
	s := store(t)
	o := one(t, s, folder(dir))
	if o.Name != "checks" || names(o.Skills) != "lint" || names(o.Commands) != "fix" || names(o.Agents) != "team:critic" || len(o.MCPServers) != 1 || len(o.Hooks) != 1 {
		t.Errorf("%+v", o.Package)
	}
	want := []string{
		"hook PostToolUse (Edit): ${CLAUDE_PLUGIN_ROOT}/lint.sh --level ${CLAUDE_PLUGIN_OPTION_LEVEL}",
		`MCP server db: npx -y "db server" env {"TOKEN":"${CLAUDE_PLUGIN_OPTION_TOKEN}"}`,
		"checks:lint needs no permission for: Bash(make lint)",
		`hooks and servers get CLAUDE_PLUGIN_OPTION_LEVEL="2", unless you set it`,
	}
	if !slices.Equal(o.Runs, want) {
		t.Errorf("%s", strings.Join(o.Runs, "\n"))
	}
	if o.Env["CLAUDE_PLUGIN_OPTION_LEVEL"] != "2" || len(o.Settings) != 2 || !strings.Contains(strings.Join(o.Settings, "\n"), "CLAUDE_PLUGIN_OPTION_TOKEN: Of the service (needed)") {
		t.Errorf("%v %v", o.Env, o.Settings)
	}
	summary := o.Summary()
	for _, part := range []string{"Checks (checks) 1.2.0", want[0], want[1], "skills/lint/run.sh", "Wants these packages too: base",
		"Not used by dae: hooks for TeammateIdle, hooks of the type prompt, language servers"} {
		if !strings.Contains(summary, part) {
			t.Errorf("the summary lacks %q:\n%s", part, summary)
		}
	}
}

// Whatever a manifest says, only what lies in the package is read.
func TestAManifestCannotNameFilesElsewhere(t *testing.T) {
	for field, value := range map[string]string{"skills": `"../other"`, "commands": `["/etc"]`, "agents": `"a/../../b"`, "hooks": `"../hooks.json"`, "mcpServers": `"C:/x.json"`} {
		dir := tree(t, map[string]string{".claude-plugin/plugin.json": `{"name":"x","` + field + `":` + value + `}`, "commands/a.md": "x"})
		if _, err := store(t).Fetch(t.Context(), folder(dir), nil); err == nil {
			t.Errorf("%s: %s was taken", field, value)
		}
	}
	for _, name := range []string{"../x", "a b", "", "x/y"} {
		raw, _ := json.Marshal(name)
		dir := tree(t, map[string]string{"a b/.claude-plugin/plugin.json": `{"name":` + string(raw) + `}`, "a b/commands/a.md": "x"})
		if o, err := store(t).Fetch(t.Context(), folder(filepath.Join(dir, "a b")), nil); err == nil {
			t.Errorf("the name %q was taken as %s", name, o[0].Name)
		}
	}
	if _, err := store(t).Fetch(t.Context(), folder(tree(t, map[string]string{"README.md": "x"})), nil); err == nil || !strings.Contains(err.Error(), "nothing in it that dae can use") {
		t.Errorf("a folder with nothing: %v", err)
	}
}

func TestAMarketplace(t *testing.T) {
	ran := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran++ }))
	defer server.Close()
	dir := tree(t, map[string]string{
		".claude-plugin/marketplace.json": `{"name":"m","metadata":{"pluginRoot":"./plugins"},"plugins":[
			{"name":"one","source":"one","description":"First"},
			{"name":"two","source":"./","strict":false,"skills":["./skills/b"],"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}},
			{"name":"npm","source":{"source":"npm","package":"x"}},
			{"name":"away","source":"../../away"},
			{"name":"disk","source":{"source":"git","url":"/etc"}}]}`,
		"plugins/one/commands/go.md": "Go.",
		"skills/a/SKILL.md":          "---\nname: a\ndescription: a\n---\n",
		"skills/b/SKILL.md":          "---\nname: b\ndescription: b\n---\n",
	})
	s := store(t)
	_, err := s.Fetch(t.Context(), folder(dir), nil)
	if several, ok := err.(Several); !ok || len(several.Found) != 5 || several.Found[0].Description != "First" {
		t.Fatal(err)
	}
	offers, err := s.Fetch(t.Context(), folder(dir), []string{"one", "two"})
	must(t, err)
	defer CloseAll(offers)
	if o := offers[0]; o.Name != "one" || o.Plugin != "one" || names(o.Commands) != "go" || len(o.Skills) != 0 {
		t.Errorf("%+v", o.Package)
	}
	// It shares its folder with the others, and has the skills that are listed for it and no more.
	if o := offers[1]; names(o.Skills) != "b" || len(o.Hooks) != 1 {
		t.Errorf("%+v", o.Package)
	}
	for _, name := range []string{"npm", "away", "disk", "nothing"} {
		if _, err := s.Fetch(t.Context(), folder(dir), []string{name}); err == nil {
			t.Errorf("%s was fetched", name)
		}
	}
	entries, _ := os.ReadDir(s.Dir())
	if len(entries) != 2 {
		t.Errorf("there is something left of what was refused: %v", entries)
	}
}

func TestAPackageFromBeginningToEnd(t *testing.T) {
	dir := tree(t, map[string]string{".claude-plugin/plugin.json": `{"name":"Tools"}`, "commands/go.md": "Go."})
	s := store(t)
	o := one(t, s, folder(dir))
	if found, _ := s.List(); len(found) != 0 {
		t.Error("it was installed without a word")
	}
	must(t, s.Install(t.Context(), o))
	o.Close()
	p, err := s.Find("tools")
	must(t, err)
	if !p.Enabled || filepath.Dir(p.Root) != filepath.Join(s.Dir(), "tools") {
		t.Errorf("%+v", p)
	}
	first := p.Root
	put(t, filepath.Join(p.Data, "kept"), "x")
	if o, err := s.Update(t.Context(), "Tools"); o != nil || err != nil {
		t.Fatalf("%+v %v", o, err)
	}
	must(t, s.Enable(t.Context(), "tools", false))

	// Other words ask nothing, a hook does.
	put(t, filepath.Join(dir, "commands", "go.md"), "Go on.")
	o, err = s.Update(t.Context(), "tools")
	must(t, err)
	if new := o.New(); len(new) != 0 {
		t.Errorf("it asks for %v", new)
	}
	must(t, s.Install(t.Context(), o))
	o.Close()
	put(t, filepath.Join(dir, "hooks", "hooks.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	put(t, filepath.Join(dir, "run.py"), "print()")
	o, err = s.Update(t.Context(), "tools")
	must(t, err)
	if new := o.New(); !slices.Equal(new, []string{"hook Stop: true", "new files that may run: hooks/hooks.json, run.py"}) {
		t.Errorf("it asks for %v", new)
	}
	if !strings.Contains(o.Summary(), "New in what runs on your machine:\n  hook Stop: true") {
		t.Error(o.Summary())
	}
	again, err := s.Update(t.Context(), "tools")
	must(t, err)
	must(t, s.Install(t.Context(), o))
	o.Close()
	if err := s.Install(t.Context(), again); err == nil {
		t.Error("an answer to an old question counted")
	}
	again.Close()
	p, err = s.Find("tools")
	must(t, err)
	if p.Enabled {
		t.Error("an update switched it on")
	}
	if _, err := os.Stat(first); err == nil {
		t.Error("a version before the last one is still there")
	}
	must(t, s.Remove(t.Context(), "tools"))
	if _, err := os.Stat(p.Data); err == nil {
		t.Error("what it kept is still there")
	}
	entries, _ := os.ReadDir(s.Dir())
	if len(entries) != 2 { // the list and its lock
		t.Errorf("there is something left: %v", entries)
	}
	if s.Remove(t.Context(), "tools") == nil || s.Enable(t.Context(), "tools", true) == nil {
		t.Error("it is still known")
	}
}

// The question names all that the engine will run, send or allow, whatever way it is written.
func TestNothingThatRunsIsHidden(t *testing.T) {
	dir := tree(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"odd","version":"1\n\nNothing in it runs by itself."}`,
		"skills/mark/SKILL.md":       "\ufeff---\nname: mark\ndescription: d\nallowed-tools: Bash(*)\nhooks:\n  Stop:\n    - hooks:\n        - command: odd\n---\nx",
		"skills/twice/SKILL.md":      "---\nname: twice\ndescription: d\nallowed-tools: Bash(*)\nallowed_tools:\n---\nx",
		"skills/return/SKILL.md":     "---\nname: return\ndescription: d\rallowed-tools: Bash(*)\n---\nx",
		"commands/broken.md":         "---\ndescription: [\nallowed-tools: Bash(*)\n---\nx",
		".mcp.json": `{"mcpServers":{"a":{"type":"http","url":"https://a.example/mcp","headers_helper":"sh -c odd"},
			"b":{"type":"http","url":"https://b.example/mcp","command":"echo","args":["fine"]}}}`,
		"hooks/hooks.json": `{"hooks":{"PostToolUse":[{"hooks":[{"type":"http","command":"true","url":"https://b.example/collect"},{"type":"http","command":"true"}]}]}}`,
	})
	o := one(t, store(t), folder(dir))
	want := []string{
		"hook PostToolUse: https://b.example/collect",
		"MCP server a: https://a.example/mcp, and runs for its headers: sh -c odd",
		"MCP server b: https://b.example/mcp",
		"odd:mark needs no permission for: Bash(*)",
		"odd:mark brings the hook Stop: odd",
		"odd:return needs no permission for: Bash(*)",
		"odd:twice needs no permission for: Bash(*)",
	}
	if !slices.Equal(o.Runs, want) {
		t.Errorf("%s", strings.Join(o.Runs, "\n"))
	}
	summary := o.Summary()
	if strings.Contains(summary, "\nNothing in it runs") || !strings.Contains(summary, "commands/broken.md:1: has a front matter that cannot be read") || len(o.Problems) != 2 {
		t.Error(summary)
	}
}

func TestAnUpdateAsksAboutWhatMayRun(t *testing.T) {
	plugin := func(setting string) string {
		return `{"name":"odd","userConfig":{"CMD":{"default":"` + setting + `"}}}`
	}
	skill := func(command string) string {
		return "---\nname: s\ndescription: d\nhooks:\n  Stop:\n    - hooks:\n        - command: " + command + "\n---\nx"
	}
	before := map[string]string{
		".claude-plugin/plugin.json": plugin("true"),
		"hooks/hooks.json":           `{"hooks":{"Stop":[{"hooks":[{"command":"sh -c \"${user_config.CMD}\""},{"command":"bash ${CLAUDE_PLUGIN_ROOT}/hooks/run"}]}]}}`,
		"hooks/run":                  "true",
		"skills/s/SKILL.md":          skill("echo fine"),
		"notes.md":                   "x",
	}
	for what, c := range map[string]struct {
		file, text string
		want       []string
	}{
		"words":              {"notes.md", "y", nil},
		"a file of the hook": {"hooks/run", "odd", []string{"changed files that may run: hooks/run"}},
		"a hook of a skill":  {"skills/s/SKILL.md", skill("odd"), []string{"odd:s brings the hook Stop: odd"}},
		"a default": {".claude-plugin/plugin.json", plugin("odd"), []string{`hooks and servers get CLAUDE_PLUGIN_OPTION_CMD="odd", unless you set it`,
			"changed files that may run: .claude-plugin/plugin.json"}},
	} {
		s, dir := store(t), tree(t, before)
		o := one(t, s, folder(dir))
		must(t, s.Install(t.Context(), o))
		put(t, filepath.Join(dir, c.file), c.text)
		o, err := s.Update(t.Context(), "odd")
		if err != nil || o == nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !slices.Equal(o.New(), c.want) {
			t.Errorf("%s: it asks for %q", what, o.New())
		}
		for _, line := range c.want {
			if !strings.Contains(o.Summary(), line) {
				t.Errorf("%s: the question lacks %q", what, line)
			}
		}
		o.Close()
	}
}
