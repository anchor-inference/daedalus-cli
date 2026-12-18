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
	s := Store{DataDir: t.TempDir()}
	o := one(t, s, folder(dir))
	if o.Name != "checks" || names(o.Skills) != "lint" || names(o.Commands) != "fix" || names(o.Agents) != "team:critic" || len(o.MCPServers) != 1 || len(o.Hooks) != 1 {
		t.Errorf("%+v", o.Package)
	}
	want := []string{
		"hook PostToolUse (Edit): ${CLAUDE_PLUGIN_ROOT}/lint.sh --level ${CLAUDE_PLUGIN_OPTION_LEVEL}",
		`MCP server db: npx -y "db server" env {"TOKEN":"${CLAUDE_PLUGIN_OPTION_TOKEN}"}`,
		"checks:lint needs no permission for: Bash(make lint)",
	}
	if !slices.Equal(o.Runs(), want) {
		t.Errorf("%s", strings.Join(o.Runs(), "\n"))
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
		if _, err := (Store{DataDir: t.TempDir()}).Fetch(t.Context(), folder(dir), nil); err == nil {
			t.Errorf("%s: %s was taken", field, value)
		}
	}
	for _, name := range []string{"../x", "a b", "", "x/y"} {
		raw, _ := json.Marshal(name)
		dir := tree(t, map[string]string{"a b/.claude-plugin/plugin.json": `{"name":` + string(raw) + `}`, "a b/commands/a.md": "x"})
		if o, err := (Store{DataDir: t.TempDir()}).Fetch(t.Context(), folder(filepath.Join(dir, "a b")), nil); err == nil {
			t.Errorf("the name %q was taken as %s", name, o[0].Name)
		}
	}
	if _, err := (Store{DataDir: t.TempDir()}).Fetch(t.Context(), folder(tree(t, map[string]string{"README.md": "x"})), nil); err == nil || !strings.Contains(err.Error(), "nothing in it that dae can use") {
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
	s := Store{DataDir: t.TempDir()}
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
	s := Store{DataDir: t.TempDir()}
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
	if new := o.New(); !slices.Equal(new, []string{"hook Stop: true", "new programs: run.py"}) {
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
