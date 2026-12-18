// Package packages installs what others publish for agents: a repository or a folder with skills,
// commands, agents, hooks and MCP servers, in the format of Claude Code's plugins.
//
// Nothing of a package runs while it is installed. What it holds is read here once, put before the
// person, and written down; the engine uses what is written down and looks for nothing else.
package packages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

// limits are more than a package needs. Plugins link to files they share with their neighbours in a
// marketplace, so a link within the repository is followed and its file taken over.
var limits = sources.Limits{Files: 20_000, Bytes: 200 << 20, Links: true}

// Package is one that is installed, as the engine reads it.
type Package struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	// Source is what was given, and Plugin the name in the marketplace that lies there, if one does.
	Source  sources.Source `json:"source"`
	Plugin  string         `json:"plugin,omitempty"`
	Commit  string         `json:"commit,omitempty"`
	Time    time.Time      `json:"time"`
	Enabled bool           `json:"enabled"`
	// Root holds its files, Data what it keeps between conversations and updates.
	Root string `json:"root"`
	Data string `json:"data"`
	// Env are the variables of its settings with their defaults.
	Env        map[string]string         `json:"env"`
	Skills     []Part                    `json:"skills"`
	Commands   []Part                    `json:"commands"`
	Agents     []Part                    `json:"agents"`
	Hooks      map[string][]any          `json:"hooks"`
	MCPServers map[string]map[string]any `json:"mcp_servers"`
	// Runs are the lines about what runs by itself on the machine of the person or has rights there: the
	// hooks, the MCP servers, and the tools and hooks of skills. They are what the person was shown.
	Runs []string `json:"runs"`
	// Settings are lines about the variables it wants, Unused what dae has no use for, Needs the
	// packages it asks for beside itself.
	Settings []string `json:"settings,omitempty"`
	Unused   []string `json:"unused,omitempty"`
	Needs    []string `json:"needs,omitempty"`
}

// Part is a skill, a command or an agent of it.
type Part struct {
	// Name is without that of the package, Path relative to its root.
	Name string `json:"name"`
	Path string `json:"path"`
}

// Store is the packages of one person.
type Store struct {
	DataDir string
	// Engine reads what a package brings, before it is installed.
	Engine engine.Options
}

type registry struct {
	Packages []*Package `json:"packages"`
}

// Dir holds the packages, each in a folder for each of its versions.
func (s Store) Dir() string  { return filepath.Join(s.DataDir, "packages") }
func (s Store) path() string { return filepath.Join(s.Dir(), "packages.json") }

func (s Store) read() (*registry, error) {
	r := &registry{}
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, r)
	}
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", s.path(), err)
	}
	return r, nil
}

// List are the installed packages, by name.
func (s Store) List() ([]*Package, error) {
	r, err := s.read()
	if err != nil {
		return nil, err
	}
	slices.SortFunc(r.Packages, func(a, b *Package) int { return strings.Compare(a.Name, b.Name) })
	return r.Packages, nil
}

func (r *registry) find(name string) *Package {
	i := slices.IndexFunc(r.Packages, func(p *Package) bool { return strings.EqualFold(p.Name, name) })
	if i < 0 {
		return nil
	}
	return r.Packages[i]
}

// Find is the installed package of this name, nil when there is none.
func (s Store) Find(name string) (*Package, error) {
	r, err := s.read()
	if err != nil {
		return nil, err
	}
	return r.find(name), nil
}

func (s Store) change(ctx context.Context, do func(*registry) error) error {
	if err := os.MkdirAll(filepath.Dir(s.path()), 0o700); err != nil {
		return err
	}
	done, err := config.Lock(ctx, s.path()+".lock")
	if err != nil {
		return err
	}
	defer done()
	r, err := s.read()
	if err != nil {
		return err
	}
	if err := do(r); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFile(s.path(), append(raw, '\n'), 0o600)
}

// Offer is a package that was fetched and read and is not installed. Close it in any case.
type Offer struct {
	*Package
	Files []sources.File
	// Was is the installed one it would take the place of, with its files.
	Was    *Package
	Before []sources.File
	// Problems are what cannot be read in it and is not used.
	Problems []string
	temp     string
}

// Close removes what was not installed.
func (o *Offer) Close() {
	if o != nil && o.temp != "" {
		_ = os.RemoveAll(o.temp)
	}
}

// CloseAll closes several.
func CloseAll(offers []*Offer) {
	for _, o := range offers {
		o.Close()
	}
}

// Fetch gets the packages a source has: the one that it is, or those of its marketplace that are
// named. The error is a Several when there is a choice and nothing was named.
func (s Store) Fetch(ctx context.Context, source sources.Source, names []string) ([]*Offer, error) {
	tree, err := sources.Get(ctx, source)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	top, err := filepath.EvalSymlinks(filepath.Join(tree.Dir, filepath.FromSlash(source.Path)))
	if rel, outside := filepath.Rel(real(tree.Dir), top); err != nil || outside != nil || rel != "." && !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("there is no folder %s in it", source.Path)
	}
	market, err := readMarketplace(top)
	if err != nil {
		return nil, err
	}
	if market == nil || len(market.entries) == 0 {
		if len(names) > 0 {
			return nil, fmt.Errorf("%s lists no packages to choose from: leave out %s", source, strings.Join(names, ", "))
		}
		o, err := s.offer(ctx, tree, source.Path, source, nil)
		if err != nil {
			return nil, err
		}
		return []*Offer{o}, nil
	}
	if len(names) == 0 {
		if len(market.entries) > 1 {
			return nil, Several{Source: source, Found: market.listed()}
		}
		names = []string{market.entries[0].manifest.Name}
	}
	var offers []*Offer
	for _, name := range names {
		o, err := s.entry(ctx, tree, source, market, name)
		if err != nil {
			CloseAll(offers)
			return nil, err
		}
		offers = append(offers, o)
	}
	return offers, nil
}

func real(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	return path
}

func (s Store) entry(ctx context.Context, tree *sources.Tree, source sources.Source, market *marketplace, name string) (*Offer, error) {
	e := market.find(name)
	if e == nil {
		return nil, fmt.Errorf("%s has no package %s", source, name)
	}
	within, other, err := market.place(e)
	if err != nil {
		return nil, err
	}
	if other == nil {
		at := within
		if source.Path != "" {
			at = source.Path + "/" + within
		}
		return s.offer(ctx, tree, at, source, e)
	}
	theirs, err := sources.Get(ctx, *other)
	if err != nil {
		return nil, err
	}
	defer theirs.Close()
	return s.offer(ctx, theirs, other.Path, source, e)
}

// offer takes the files over into the folder of the packages and reads them there: what was looked at
// is what will be installed.
func (s Store) offer(ctx context.Context, tree *sources.Tree, at string, source sources.Source, e *entry) (*Offer, error) {
	temp, err := sources.Temp(s.Dir(), ".new-")
	if err != nil {
		return nil, err
	}
	o := &Offer{temp: temp}
	failed := func(err error) (*Offer, error) {
		o.Close()
		return nil, fmt.Errorf("%s cannot be installed: %w", source, err)
	}
	root := filepath.Join(temp, "root")
	if _, err = tree.Copy(at, root, limits); err != nil {
		return failed(err)
	}
	at, _ = sources.Inside(at)
	fallback := strings.TrimSuffix(filepath.Base(filepath.FromSlash(first(at, source.Where))), ".git")
	if o.Package, err = read(root, fallback, e, e != nil && at == source.Path); err != nil {
		return failed(err)
	}
	p := o.Package
	if !packageName.MatchString(p.Name) {
		return failed(fmt.Errorf("%q is no name for a package", p.Name))
	}
	if len(p.Skills)+len(p.Commands)+len(p.Agents)+len(p.Hooks)+len(p.MCPServers) == 0 {
		return failed(errors.New("there is nothing in it that dae can use: no skills, commands, agents, hooks or MCP servers"))
	}
	brought, err := engine.Inspect(ctx, s.Engine, p)
	if err != nil {
		return failed(fmt.Errorf("what it brings cannot be told: %w", err))
	}
	p.take(brought)
	o.Problems = brought.Problems
	p.Source, p.Commit = source, tree.Commit
	if e != nil {
		p.Plugin = e.manifest.Name
	}
	// Read again, since a command may have been written as a file.
	if o.Files, err = sources.Files(root); err != nil {
		return failed(err)
	}
	was, err := s.Find(p.Name)
	if err != nil {
		return failed(err)
	}
	if o.Was = was; was != nil {
		p.Enabled = was.Enabled
		o.Before, _ = sources.Files(was.Root)
	}
	return o, nil
}

// Same says that this very version is installed.
func (o *Offer) Same() bool {
	if o.Was == nil || sources.Digest(o.Files) != sources.Digest(o.Before) {
		return false
	}
	return slices.Equal(o.Runs, o.Was.Runs)
}

// Install puts an offer in its place. The version before stays until the next one, because a
// conversation that is open elsewhere may still use it.
func (s Store) Install(ctx context.Context, o *Offer) error {
	return s.change(ctx, func(r *registry) error {
		p, old := o.Package, r.find(o.Name)
		if (old == nil) != (o.Was == nil) || old != nil && old.Root != o.Was.Root {
			return fmt.Errorf("the package %s was changed just now: look at it again", p.Name)
		}
		folder := filepath.Join(s.Dir(), strings.ToLower(p.Name))
		root := filepath.Join(folder, sources.Digest(o.Files)[:12])
		if old == nil {
			p.Enabled = true
		}
		if old == nil || old.Root != root {
			if err := sources.Put(p.Root, root); err != nil {
				return err
			}
		}
		p.Root, p.Data, p.Time = root, filepath.Join(s.DataDir, "package-data", strings.ToLower(p.Name)), time.Now().UTC().Truncate(time.Second)
		if err := os.MkdirAll(p.Data, 0o700); err != nil {
			return err
		}
		r.Packages = slices.DeleteFunc(r.Packages, func(it *Package) bool { return it == old })
		r.Packages = append(r.Packages, p)
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			if at := filepath.Join(folder, e.Name()); at != root && (old == nil || at != old.Root) {
				_ = os.RemoveAll(at)
			}
		}
		return nil
	})
}

// Update fetches an installed package again. Nil is that there is nothing newer.
func (s Store) Update(ctx context.Context, name string) (*Offer, error) {
	p, err := s.Find(name)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, missing(name)
	}
	var names []string
	if p.Plugin != "" {
		names = []string{p.Plugin}
	}
	offers, err := s.Fetch(ctx, p.Source, names)
	if err != nil {
		return nil, err
	}
	o := offers[0]
	switch {
	case !strings.EqualFold(o.Name, p.Name):
		o.Close()
		return nil, fmt.Errorf("the package %s goes by the name %s now: remove it and add that one", p.Name, o.Name)
	case o.Same():
		o.Close()
		return nil, nil
	}
	return o, nil
}

func missing(name string) error { return fmt.Errorf("there is no package %s", name) }

// Enable switches a package on or off. What is off brings nothing and runs nothing.
func (s Store) Enable(ctx context.Context, name string, on bool) error {
	return s.change(ctx, func(r *registry) error {
		p := r.find(name)
		if p == nil {
			return missing(name)
		}
		p.Enabled = on
		return nil
	})
}

// Remove deletes a package with what it kept.
func (s Store) Remove(ctx context.Context, name string) error {
	return s.change(ctx, func(r *registry) error {
		p := r.find(name)
		if p == nil {
			return missing(name)
		}
		r.Packages = slices.DeleteFunc(r.Packages, func(it *Package) bool { return it == p })
		// The names were checked when it was installed; the file they stand in may have been edited.
		if !packageName.MatchString(p.Name) {
			return nil
		}
		return errors.Join(os.RemoveAll(filepath.Join(s.Dir(), strings.ToLower(p.Name))), os.RemoveAll(filepath.Join(s.DataDir, "package-data", strings.ToLower(p.Name))))
	})
}
