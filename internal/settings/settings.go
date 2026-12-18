// Package settings reads the permission rules and the environment from the layered settings files,
// the person's own, the project's and those Claude Code keeps, and writes ours. Other programs' files
// are read and never written.
//
// The engine reads the same files for what is its own: models, hooks, MCP servers.
package settings

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/chatgpt"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/glob"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

// Settings is what all files together say.
type Settings struct {
	Rules []permission.Rule
	// Folders are the additional working folders.
	Folders []string
	// Mode is the permission mode to start in, empty when no file of ours names one.
	Mode string
	// Env are variables for the commands the agent runs.
	Env map[string]string
	// Notices are what was wrong with a file, for a person.
	Notices []string
}

// Places says where to look.
type Places struct {
	Cwd       string
	ConfigDir string
	// Home is where ~/.claude is; empty is the person's home.
	Home string
	// Trusted lets a project widen what is allowed. A project nobody vouched for can still narrow it.
	Trusted bool
	// Extra are settings for this run alone, laid over all files.
	Extra *config.Object
}

// file is one settings file.
type file struct {
	path, scope string
	// base is the folder whose settings they are.
	base string
	ours bool
}

// Load reads every file. A broken one is a notice and not an error: the person must be able to start
// the program to mend it, but its rules are missing, so the notice must be shown.
func Load(p Places) Settings {
	s := Settings{Env: map[string]string{}}
	files := p.files()
	if p.Extra != nil {
		files = append(files, file{path: "--settings", scope: permission.ScopeFlag, base: p.Cwd, ours: true})
	}
	for _, f := range files {
		o, err := p.Extra, error(nil)
		if f.scope != permission.ScopeFlag {
			o, err = config.ReadObject(f.path)
		}
		if err != nil {
			s.Notices = append(s.Notices, err.Error()+": none of its rules are in force")
			continue
		}
		vouched := f.scope == permission.ScopeUser || f.scope == permission.ScopeFlag || p.Trusted
		rules, err := o.Object("permissions")
		if err != nil {
			s.Notices = append(s.Notices, fmt.Sprintf("%s: %v", f.path, err))
			continue
		}
		for _, kind := range []permission.Kind{permission.KindDeny, permission.KindAsk, permission.KindAllow} {
			if kind == permission.KindAllow && !vouched {
				continue
			}
			var texts []string
			rules.Get(string(kind), &texts)
			for _, text := range texts {
				r, ok := permission.Parse(kind, text, f.scope, f.base)
				if !ok {
					s.Notices = append(s.Notices, fmt.Sprintf("%s: %q is not a permission rule", f.path, text))
					continue
				}
				r.File = f.path
				s.Rules = append(s.Rules, r)
			}
		}
		if !vouched {
			continue
		}
		for _, key := range []string{"additional_directories", "additionalDirectories"} {
			var dirs []string
			rules.Get(key, &dirs)
			for _, d := range dirs {
				s.Folders = append(s.Folders, p.resolve(d, f.base))
			}
		}
		if f.ours {
			// Another program's mode was chosen for that program.
			for _, key := range []string{"default_mode", "defaultMode"} {
				rules.Get(key, &s.Mode)
			}
		}
		env := map[string]any{}
		o.Get("env", &env)
		for k, v := range env {
			s.Env[k] = fmt.Sprint(v)
		}
	}
	return s
}

func (p Places) home() string {
	if p.Home != "" {
		return p.Home
	}
	h, _ := os.UserHomeDir()
	return h
}

func (p Places) resolve(dir, base string) string {
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		return filepath.Join(p.home(), dir[1:])
	}
	if !filepath.IsAbs(dir) {
		return filepath.Join(base, dir)
	}
	return filepath.Clean(dir)
}

// files are the settings files that exist, the weakest first: the order the engine lays them in as
// well (docs/engine-design.md). A project's are the nearest ones from the working folder up to the
// repository's root. `read_claude_settings: false` in the person's own file leaves Claude Code's out.
func (p Places) files() []file {
	home := p.home()
	theirs := file{path: filepath.Join(home, ".claude", "settings.json"), scope: permission.ScopeUser, base: home}
	found := []file{theirs, {path: p.userFile(), scope: permission.ScopeUser, base: home, ours: true}}
	for _, name := range []struct {
		folder, file, scope string
	}{
		{".claude", "settings.json", permission.ScopeProject},
		{".claude", "settings.local.json", permission.ScopeLocal},
		{".daedalus", "settings.json", permission.ScopeProject},
		{".daedalus", "settings.local.json", permission.ScopeLocal},
	} {
		for dir := range p.projectFolders() {
			path := filepath.Join(dir, name.folder, name.file)
			if _, err := os.Stat(path); err == nil && path != theirs.path {
				found = append(found, file{path: path, scope: name.scope, base: dir, ours: name.folder == ".daedalus"})
				break
			}
		}
	}
	claude := p.ReadsClaude()
	return slices.DeleteFunc(found, func(f file) bool {
		_, err := os.Stat(f.path)
		return err != nil || !f.ours && !claude
	})
}

// ReadsClaude reports whether Claude Code's own files count here.
func (p Places) ReadsClaude() bool {
	claude := true
	if o, err := config.ReadObject(p.userFile()); err == nil {
		o.Get("read_claude_settings", &claude)
	}
	return claude
}

// ClaudeFile is where Claude Code keeps the MCP servers of the person and of single folders.
func (p Places) ClaudeFile() string { return filepath.Join(p.home(), ".claude.json") }

func (p Places) userFile() string { return filepath.Join(p.ConfigDir, "config.json") }

// Project is the folder the project's settings are kept in: the one that has a .daedalus already, or
// the repository's root, or the working folder outside one.
func (p Places) Project() string {
	for dir := range p.projectFolders() {
		if st, err := os.Stat(filepath.Join(dir, ".daedalus")); err == nil && st.IsDir() {
			return dir
		}
	}
	if root := glob.RepositoryRoot(p.Cwd); root != "" {
		return root
	}
	return p.Cwd
}

func (p Places) projectFolders() func(func(string) bool) {
	return func(yield func(string) bool) {
		root := glob.RepositoryRoot(p.Cwd)
		for dir := p.Cwd; ; dir = filepath.Dir(dir) {
			if !yield(dir) || root == "" || dir == root {
				return
			}
		}
	}
}

// HasProjectSettings reports files that act on the machine once the folder is trusted.
func (p Places) HasProjectSettings() bool {
	for _, f := range p.files() {
		if f.scope != permission.ScopeUser {
			return true
		}
	}
	for dir := range p.projectFolders() {
		if _, err := os.Stat(filepath.Join(dir, ".mcp.json")); err == nil {
			return true
		}
	}
	return false
}

// File is the settings file of ours a scope is written to.
func (p Places) File(scope string) (string, error) {
	switch scope {
	case permission.ScopeUser:
		return p.userFile(), nil
	case permission.ScopeProject:
		return filepath.Join(p.Project(), ".daedalus", "settings.json"), nil
	case permission.ScopeLocal:
		return filepath.Join(p.Project(), ".daedalus", "settings.local.json"), nil
	}
	return "", fmt.Errorf("there is no settings file for %q: one of user, project, local", scope)
}

// Edit changes the settings file of a scope.
func (p Places) Edit(scope string, change func(*config.Object) error) error {
	path, err := p.File(scope)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if scope == permission.ScopeUser {
		mode = 0o600
	}
	// One lock for all of them, so that none appears in a project.
	err = config.Alone(p.userFile(), func() error {
		o, err := config.ReadObject(path)
		if err != nil {
			return err
		}
		if err := change(o); err != nil {
			return err
		}
		return o.Write(path, mode)
	})
	if err != nil {
		return err
	}
	if scope == permission.ScopeLocal {
		p.keepOutOfGit(path)
	}
	return nil
}

// keepOutOfGit hides the local settings from the repository through its own exclude file: they are
// one person's, and adding a line to a shared .gitignore is a change nobody asked for.
func (p Places) keepOutOfGit(path string) {
	root := glob.RepositoryRoot(p.Cwd)
	if root == "" || glob.IgnoreAt(filepath.Dir(path)).Ignored(path, false) {
		return
	}
	exclude := filepath.Join(root, ".git", "info", "exclude")
	if st, err := os.Stat(filepath.Join(root, ".git")); err != nil || !st.IsDir() {
		return // a worktree's exclude file lies in the main repository, which is not ours to look for
	}
	raw, err := os.ReadFile(exclude)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		raw = append(raw, '\n')
	}
	_ = config.WriteFile(exclude, append(raw, "**/.daedalus/settings.local.json\n"...), 0o644)
}

// AddRule writes a rule into a scope's file.
func (p Places) AddRule(scope string, kind permission.Kind, text string) error {
	return p.editRules(scope, kind, func(rules []string) []string {
		if slices.Contains(rules, text) {
			return rules
		}
		return append(rules, text)
	})
}

// RemoveRule takes it out again.
func (p Places) RemoveRule(scope string, kind permission.Kind, text string) error {
	return p.editRules(scope, kind, func(rules []string) []string {
		return slices.DeleteFunc(rules, func(r string) bool { return r == text })
	})
}

func (p Places) editRules(scope string, kind permission.Kind, change func([]string) []string) error {
	return p.Edit(scope, func(o *config.Object) error {
		rules, err := o.Object("permissions")
		if err != nil {
			return err
		}
		list := []string{}
		rules.Get(string(kind), &list)
		if err := rules.Set(string(kind), change(list)); err != nil {
			return err
		}
		return o.Set("permissions", rules)
	})
}

// State is what the program remembers by itself, apart from the settings a person edits.
type State struct {
	// Trusted are the folders the person vouched for, with everything below them.
	Trusted []string `json:"trusted,omitempty"`
	// Providers are those with a key in the credential store. The store cannot be listed on every
	// system, so their names are kept here.
	Providers []string `json:"providers,omitempty"`
	// ChatGPT is what this program is registered as with the person's account.
	ChatGPT chatgpt.Account `json:"chatgpt,omitzero"`

	path string
}

// LoadState reads it. A broken file is an empty state: the questions are asked again.
func LoadState(configDir string) *State {
	s := &State{path: filepath.Join(configDir, "state.json")}
	if o, err := config.ReadObject(s.path); err == nil {
		s.read(o)
	}
	return s
}

// KeepChatGPT remembers the registration.
func (s *State) KeepChatGPT(a chatgpt.Account) error {
	return s.change(func() { s.ChatGPT = a })
}

// HasProvider remembers that a provider's key was stored, or that it was taken away.
func (s *State) HasProvider(id string, has bool) error {
	return s.change(func() {
		s.Providers = slices.DeleteFunc(s.Providers, func(p string) bool { return p == id })
		if has {
			s.Providers = append(s.Providers, id)
		}
	})
}

// change makes one change to the file as it is now: another terminal may have changed the rest since
// this one read it.
func (s *State) change(change func()) error {
	return config.Alone(s.path, func() error {
		o, err := config.ReadObject(s.path)
		if err != nil {
			o, _ = config.ParseObject(nil)
		}
		s.read(o)
		change()
		for key, v := range map[string]any{"trusted": s.Trusted, "providers": s.Providers, "chatgpt": s.ChatGPT} {
			if err := o.Set(key, v); err != nil {
				return err
			}
		}
		return o.Write(s.path, 0o600)
	})
}

func (s *State) read(o *config.Object) {
	s.Trusted, s.Providers, s.ChatGPT = nil, nil, chatgpt.Account{}
	o.Get("trusted", &s.Trusted)
	o.Get("providers", &s.Providers)
	o.Get("chatgpt", &s.ChatGPT)
}

// Trusts reports whether the person vouched for the folder or one it lies in.
func (s *State) Trusts(dir string) bool {
	dir = permission.Real(dir)
	for _, t := range s.Trusted {
		if dir == t || strings.HasPrefix(dir, strings.TrimSuffix(t, string(filepath.Separator))+string(filepath.Separator)) {
			return true
		}
		if runtime.GOOS == "windows" && strings.EqualFold(dir, t) {
			return true
		}
	}
	return false
}

// Trust remembers the folder. The home folder and the root are trusted for one run only: remembered,
// they would vouch for every download below them.
func (s *State) Trust(dir string) error {
	dir = permission.Real(dir)
	home, _ := os.UserHomeDir()
	if dir == filepath.Dir(dir) || home != "" && dir == permission.Real(home) || s.Trusts(dir) {
		return nil
	}
	return s.change(func() { s.Trusted = append(s.Trusted, dir) })
}
