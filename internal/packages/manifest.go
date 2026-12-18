package packages

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

// manifest is `.claude-plugin/plugin.json`, the format of Claude Code's plugins. Every field may be
// missing, and so may the file: the folders say what there is.
type manifest struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Version     string `json:"version"`
	Description string `json:"description"`

	Skills     json.RawMessage `json:"skills"`
	Commands   json.RawMessage `json:"commands"`
	Agents     json.RawMessage `json:"agents"`
	Hooks      json.RawMessage `json:"hooks"`
	MCPServers json.RawMessage `json:"mcpServers"`

	UserConfig   map[string]option `json:"userConfig"`
	Dependencies json.RawMessage   `json:"dependencies"`

	LSPServers   json.RawMessage `json:"lspServers"`
	OutputStyles json.RawMessage `json:"outputStyles"`
	Themes       json.RawMessage `json:"themes"`
	Monitors     json.RawMessage `json:"monitors"`
	Workflows    json.RawMessage `json:"workflows"`
	Channels     json.RawMessage `json:"channels"`
	Settings     json.RawMessage `json:"settings"`
}

// option is a value the package asks the person for.
type option struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Default     any    `json:"default"`
	Required    bool   `json:"required"`
	Sensitive   bool   `json:"sensitive"`
}

// The events and the kinds of hooks the engine knows (engine/crates/extend/src/hooks.rs). Others are
// left out here and named to the person, so that no conversation begins with a warning about them.
var (
	events = []string{"PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionRequest", "UserPromptSubmit", "SessionStart",
		"SessionEnd", "Stop", "SubagentStart", "SubagentStop", "PreCompact", "Notification"}
	hookKinds = []string{"", "command", "http"}
)

var (
	packageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	userConfig  = regexp.MustCompile(`\$\{user_config\.([A-Za-z0-9_]+)\}`)
)

// reader takes one package apart. It reads only below root, which holds no links.
type reader struct {
	root string
	pack *Package
	seen map[string]bool
}

// read finds out what the folder of a package holds. entry is its line in a marketplace, if it came by
// one; whole says that the package is the marketplace's own folder. fallback is its name when it gives
// none.
func read(root, fallback string, entry *entry, whole bool) (*Package, error) {
	r := reader{root: root, pack: &Package{Root: root, Env: map[string]string{}, Skills: []Part{}, Commands: []Part{}, Agents: []Part{}, Hooks: map[string][]any{}, MCPServers: map[string]map[string]any{}}, seen: map[string]bool{}}
	var m manifest
	raw, err := os.ReadFile(filepath.Join(root, ".claude-plugin", "plugin.json"))
	found := err == nil
	if found {
		if err := json.Unmarshal(clean(raw), &m); err != nil {
			return nil, fmt.Errorf("its .claude-plugin/plugin.json cannot be read: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	parts := []manifest{m}
	if entry != nil {
		of := entry.manifest
		m.Name = of.Name
		m.DisplayName, m.Version, m.Description = first(m.DisplayName, of.DisplayName), first(m.Version, of.Version), first(m.Description, of.Description)
		// With `strict: false` the marketplace says what the package is, and its own manifest does not.
		if strict := entry.Strict == nil || *entry.Strict; !found || !strict {
			parts = []manifest{of}
			m.UserConfig, m.Dependencies = of.UserConfig, of.Dependencies
		} else {
			parts = append(parts, of)
		}
	}
	p := r.pack
	p.Name, p.Title, p.Version, p.Description = first(m.Name, fallback), m.DisplayName, m.Version, m.Description
	// A marketplace whose packages share one folder lists for each the skills that are its own.
	listed := whole && entry != nil && len(entry.manifest.Skills) > 0
	if err := r.skills(parts, !listed); err != nil {
		return nil, err
	}
	if err := r.documents(parts, "commands", func(m manifest) json.RawMessage { return m.Commands }, &p.Commands); err != nil {
		return nil, err
	}
	if err := r.documents(parts, "agents", func(m manifest) json.RawMessage { return m.Agents }, &p.Agents); err != nil {
		return nil, err
	}
	if err := r.hooks(parts); err != nil {
		return nil, err
	}
	if err := r.servers(parts); err != nil {
		return nil, err
	}
	r.options(m.UserConfig)
	r.leftOver(parts)
	p.Needs = needs(m.Dependencies)
	// Nothing the publisher writes may look like a line of the question.
	for _, texts := range [][]string{p.Settings, p.Unused, p.Needs} {
		for i := range texts {
			texts[i] = sources.Line(texts[i])
		}
	}
	p.Title, p.Version, p.Description = sources.Line(p.Title), sources.Line(p.Version), sources.Line(p.Description)
	return p, nil
}

// clean takes away the mark some editors put at the start of a file.
func clean(raw []byte) []byte { return []byte(strings.TrimPrefix(string(raw), "\ufeff")) }

func first(texts ...string) string {
	for _, t := range texts {
		if strings.TrimSpace(t) != "" {
			return t
		}
	}
	return ""
}

// paths reads a field that is one path or a list of them. Anything else in a list is given to other.
func paths(raw json.RawMessage, field string, other func(json.RawMessage) error) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		items = []json.RawMessage{raw}
	}
	var out []string
	for _, item := range items {
		var text string
		if json.Unmarshal(item, &text) != nil {
			if other == nil {
				return nil, fmt.Errorf("`%s` of its manifest is not a path", field)
			}
			if err := other(item); err != nil {
				return nil, err
			}
			continue
		}
		at, err := sources.Inside(text)
		if err != nil {
			return nil, fmt.Errorf("`%s` of its manifest: %w", field, err)
		}
		out = append(out, at)
	}
	return out, nil
}

func (r *reader) is(rel string) bool {
	st, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(rel)))
	return err == nil && st.Mode().IsRegular()
}

func (r *reader) children(rel string) []fs.DirEntry {
	entries, _ := os.ReadDir(filepath.Join(r.root, filepath.FromSlash(rel)))
	return entries
}

func (r *reader) text(rel string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(rel)))
	return string(raw), err
}

func (r *reader) skills(parts []manifest, scan bool) error {
	var places []string
	if scan {
		places = append(places, "skills")
	}
	named := false
	for _, m := range parts {
		more, err := paths(m.Skills, "skills", nil)
		if err != nil {
			return err
		}
		named = named || len(more) > 0
		places = append(places, more...)
	}
	for _, place := range places {
		if r.is(path.Join(place, "SKILL.md")) {
			if err := r.skill(place); err != nil {
				return err
			}
			continue
		}
		for _, e := range r.children(place) {
			if e.IsDir() && r.is(path.Join(place, e.Name(), "SKILL.md")) {
				if err := r.skill(path.Join(place, e.Name())); err != nil {
					return err
				}
			}
		}
	}
	if len(r.pack.Skills) == 0 && !named && r.is("SKILL.md") {
		return r.skill("")
	}
	return nil
}

func (r *reader) skill(dir string) error {
	name := path.Base(dir)
	if dir == "" {
		name = r.pack.Name
	}
	return r.add(&r.pack.Skills, name, path.Join(dir, "SKILL.md"))
}

// add takes up a Markdown file under the name its place gives it.
func (r *reader) add(to *[]Part, name, file string) error {
	if r.seen[file] {
		return nil
	}
	r.seen[file] = true
	if name = usable(name); name == "" {
		return fmt.Errorf("%s has no name", file)
	}
	*to = append(*to, Part{Name: name, Path: file})
	return nil
}

func usable(name string) string { return strings.Trim(strange.ReplaceAllString(name, "-"), "-") }

// take adds what the engine says of the files: the names that skills and agents give themselves, and
// the lines about what runs. A command goes by its file, whatever its front matter says.
func (p *Package) take(b engine.Brought) {
	p.Runs = []string{}
	for _, line := range b.Hooks {
		p.Runs = append(p.Runs, "hook "+line)
	}
	for _, line := range b.Servers {
		p.Runs = append(p.Runs, "MCP server "+line)
	}
	starts := len(b.Hooks) + len(b.Servers)
	for i, f := range b.Files {
		var part *Part
		if commands := len(p.Skills); i < commands {
			part = &p.Skills[i]
		} else if agents := commands + len(p.Commands); i < agents {
			part = &p.Commands[i-commands]
		} else {
			part = &p.Agents[i-agents]
		}
		if own := usable(f.Name); own != "" && (i < len(p.Skills) || i >= len(p.Skills)+len(p.Commands)) {
			group, _ := cutLast(part.Name)
			part.Name = group + own
		}
		if len(f.Tools) > 0 {
			p.Runs = append(p.Runs, p.Name+":"+part.Name+" needs no permission for: "+strings.Join(f.Tools, ", "))
		}
		for _, line := range f.Hooks {
			p.Runs = append(p.Runs, p.Name+":"+part.Name+" brings the hook "+line)
		}
		starts += len(f.Hooks)
	}
	// A hook may hold nothing but such a variable, and then its default is the command.
	if starts > 0 {
		for _, name := range slices.Sorted(maps.Keys(p.Env)) {
			p.Runs = append(p.Runs, fmt.Sprintf("hooks and servers get %s=%q, unless you set it", sources.Line(name), p.Env[name]))
		}
	}
}

var strange = regexp.MustCompile(`[^\p{L}\p{N}:._-]+`)

// cutLast divides a name at its last colon: what is before it, with the colon, and what comes after.
func cutLast(name string) (string, string) {
	i := strings.LastIndex(name, ":")
	return name[:i+1], name[i+1:]
}

// documents are the commands or the agents: Markdown files, whose folders are part of their names. A
// path in the manifest is used instead of the usual folder.
func (r *reader) documents(parts []manifest, folder string, field func(manifest) json.RawMessage, to *[]Part) error {
	var places []string
	named := false
	for _, m := range parts {
		more, err := paths(field(m), folder, func(raw json.RawMessage) error {
			named = true
			return r.written(raw, folder, to)
		})
		if err != nil {
			return err
		}
		named = named || len(more) > 0
		places = append(places, more...)
	}
	if !named {
		places = []string{folder}
	}
	var look func(dir, group string, depth int) error
	look = func(dir, group string, depth int) error {
		for _, e := range r.children(dir) {
			at := path.Join(dir, e.Name())
			name, markdown := strings.CutSuffix(e.Name(), ".md")
			switch {
			case e.IsDir() && depth < 8:
				if err := look(at, group+e.Name()+":", depth+1); err != nil {
					return err
				}
			case markdown && e.Type().IsRegular():
				if err := r.add(to, group+name, at); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, place := range places {
		if r.is(place) {
			if err := r.add(to, strings.TrimSuffix(path.Base(place), ".md"), place); err != nil {
				return err
			}
		} else if err := look(place, "", 0); err != nil {
			return err
		}
	}
	return nil
}

// written are commands the manifest has as a map from the name to a file or to the text itself.
func (r *reader) written(raw json.RawMessage, folder string, to *[]Part) error {
	var items map[string]struct {
		Source       string          `json:"source"`
		Content      string          `json:"content"`
		Description  string          `json:"description"`
		ArgumentHint string          `json:"argumentHint"`
		Model        string          `json:"model"`
		AllowedTools json.RawMessage `json:"allowedTools"`
	}
	if err := json.Unmarshal(raw, &items); err != nil || folder != "commands" {
		return fmt.Errorf("`%s` of its manifest cannot be read", folder)
	}
	names := make([]string, 0, len(items))
	for name := range items {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		item := items[name]
		if item.Source != "" {
			at, err := sources.Inside(item.Source)
			if err != nil {
				return err
			}
			if !r.is(at) {
				return fmt.Errorf("the command %s of its manifest has no file %s", name, item.Source)
			}
			if err := r.add(to, name, at); err != nil {
				return err
			}
			continue
		}
		// The engine reads files, so the text becomes one. JSON is YAML, so its strings need no care.
		plain := strings.Trim(strange.ReplaceAllString(name, "-"), "-.:")
		if plain == "" {
			return fmt.Errorf("a command of its manifest has no name")
		}
		text := "---\n"
		for _, field := range [][2]string{{"description", item.Description}, {"argument-hint", item.ArgumentHint}, {"model", item.Model}} {
			if field[1] != "" {
				value, _ := json.Marshal(field[1])
				text += field[0] + ": " + string(value) + "\n"
			}
		}
		if len(item.AllowedTools) > 0 {
			text += "allowed-tools: " + string(item.AllowedTools) + "\n"
		}
		at := path.Join(".dae", "commands", strings.ReplaceAll(plain, ":", "/")+".md")
		full := filepath.Join(r.root, filepath.FromSlash(at))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(text+"---\n"+item.Content), 0o600); err != nil {
			return err
		}
		if err := r.add(to, plain, at); err != nil {
			return err
		}
	}
	return nil
}

// objects reads a field that may be an object, a file with one, or a list of either.
func (r *reader) objects(parts []manifest, usual, field string, of func(manifest) json.RawMessage, take func(json.RawMessage) error) error {
	files := []string{usual}
	for _, m := range parts {
		more, err := paths(of(m), field, take)
		if err != nil {
			return err
		}
		files = append(files, more...)
	}
	done := map[string]bool{}
	for i, file := range files {
		if done[file] {
			continue
		}
		done[file] = true
		if !r.is(file) {
			if i > 0 {
				return fmt.Errorf("`%s` of its manifest names %s, which is not there", field, file)
			}
			continue
		}
		if strings.HasSuffix(file, ".mcpb") || strings.HasSuffix(file, ".dxt") {
			r.unused("the packed MCP server " + file)
			continue
		}
		text, err := r.text(file)
		if err != nil {
			return err
		}
		if !json.Valid(clean([]byte(text))) {
			return fmt.Errorf("its %s is not JSON", file)
		}
		if err := take(clean([]byte(text))); err != nil {
			return fmt.Errorf("its %s cannot be read: %w", file, err)
		}
	}
	return nil
}

func (r *reader) unused(what string) {
	if !slices.Contains(r.pack.Unused, what) {
		r.pack.Unused = append(r.pack.Unused, what)
	}
}

func (r *reader) hooks(parts []manifest) error {
	return r.objects(parts, "hooks/hooks.json", "hooks", func(m manifest) json.RawMessage { return m.Hooks }, func(raw json.RawMessage) error {
		var wrapped struct {
			Hooks json.RawMessage `json:"hooks"`
		}
		if json.Unmarshal(raw, &wrapped) == nil && len(wrapped.Hooks) > 0 {
			raw = wrapped.Hooks
		}
		var table map[string]json.RawMessage
		if err := json.Unmarshal(raw, &table); err != nil {
			return errors.New("its hooks are not a map of events")
		}
		for event, raw := range table {
			if event == "description" || event == "$schema" {
				continue
			}
			if !slices.Contains(events, event) {
				r.unused("hooks for " + event)
				continue
			}
			var groups []map[string]any
			if err := json.Unmarshal(raw, &groups); err != nil {
				return fmt.Errorf("its hooks for %s are not a list", event)
			}
			for _, group := range groups {
				r.group(event, group)
			}
		}
		return nil
	})
}

func (r *reader) group(event string, group map[string]any) {
	list, _ := group["hooks"].([]any)
	var kept []any
	for _, one := range list {
		hook, _ := one.(map[string]any)
		kind, _ := hook["type"].(string)
		if hook == nil || !slices.Contains(hookKinds, kind) {
			r.unused("hooks of the type " + kind)
			continue
		}
		if args, _ := json.Marshal(hook["args"]); userConfig.Match(args) {
			r.unused("a hook for " + event + " that wants a setting among its arguments")
			continue
		}
		kept = append(kept, settings(hook))
	}
	if len(kept) > 0 {
		group["hooks"] = kept
		r.pack.Hooks[event] = append(r.pack.Hooks[event], group)
	}
}

// settings writes `${user_config.key}` as the variable that holds the value here.
func settings(value any) any {
	switch value := value.(type) {
	case string:
		return userConfig.ReplaceAllStringFunc(value, func(m string) string { return "${" + variable(userConfig.FindStringSubmatch(m)[1]) + "}" })
	case []any:
		for i := range value {
			value[i] = settings(value[i])
		}
	case map[string]any:
		for k := range value {
			value[k] = settings(value[k])
		}
	}
	return value
}

func variable(key string) string { return "CLAUDE_PLUGIN_OPTION_" + strings.ToUpper(key) }

func (r *reader) servers(parts []manifest) error {
	return r.objects(parts, ".mcp.json", "mcpServers", func(m manifest) json.RawMessage { return m.MCPServers }, func(raw json.RawMessage) error {
		var wrapped struct {
			Servers json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal(raw, &wrapped) == nil && len(wrapped.Servers) > 0 {
			raw = wrapped.Servers
		}
		var servers map[string]json.RawMessage
		if err := json.Unmarshal(raw, &servers); err != nil {
			return errors.New("its MCP servers are not a map")
		}
		for name, raw := range servers {
			var server map[string]any
			if json.Unmarshal(raw, &server) == nil && server != nil {
				r.pack.MCPServers[name] = settings(server).(map[string]any)
			}
		}
		return nil
	})
}

func (r *reader) options(options map[string]option) {
	for key, o := range options {
		name := variable(key)
		if o.Default != nil {
			text, ok := o.Default.(string)
			if !ok {
				raw, _ := json.Marshal(o.Default)
				text = string(raw)
			}
			r.pack.Env[name] = text
		}
		line := name + ": " + first(o.Description, o.Title, key)
		if o.Required && o.Default == nil {
			line += " (needed)"
		}
		r.pack.Settings = append(r.pack.Settings, line)
	}
	slices.Sort(r.pack.Settings)
}

// leftOver names the parts dae has no use for, so that nobody waits for them.
func (r *reader) leftOver(parts []manifest) {
	for _, m := range parts {
		for _, part := range []struct {
			raw  json.RawMessage
			what string
		}{{m.LSPServers, "language servers"}, {m.OutputStyles, "output styles"}, {m.Themes, "themes"}, {m.Monitors, "monitors"},
			{m.Workflows, "workflows"}, {m.Channels, "channels"}, {m.Settings, "settings"}} {
			if len(part.raw) > 0 && string(part.raw) != "null" {
				r.unused(part.what)
			}
		}
	}
	for file, what := range map[string]string{".lsp.json": "language servers", "output-styles": "output styles", "themes": "themes", "monitors": "monitors",
		"workflows": "workflows", "bin": "programs in bin/ for the PATH", "settings.json": "settings"} {
		if _, err := os.Stat(filepath.Join(r.root, file)); err == nil {
			r.unused(what)
		}
	}
	slices.Sort(r.pack.Unused)
}

// needs are the names of other packages it wants.
func needs(raw json.RawMessage) []string {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		var named map[string]json.RawMessage
		_ = json.Unmarshal(raw, &named)
		var out []string
		for name := range named {
			out = append(out, name)
		}
		slices.Sort(out)
		return out
	}
	var out []string
	for _, item := range items {
		var name string
		var object struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(item, &name) != nil && json.Unmarshal(item, &object) == nil {
			name = object.Name
		}
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}
