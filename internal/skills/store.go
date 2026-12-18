// Package skills keeps the skills of the person: those that come with dae, and those they or the agent
// put there. Reading them is the engine's part; this one brings them, updates and removes them.
package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

// limits are more than any skill needs. A link is refused: what it leads to is not part of the skill.
var limits = sources.Limits{Files: 1000, Bytes: 20 << 20}

// Store is the skills of one person.
type Store struct {
	ConfigDir, DataDir string
	// Engine reads what a skill brings, before it is installed.
	Engine engine.Options
}

// Head is what the front matter of a skill says that a person has to know before it is installed.
type Head struct {
	Name, Description string
	// Tools are those it may use without asking, Hooks the commands it brings that run by themselves.
	Tools, Hooks []string
	// Problems are what cannot be read in it.
	Problems []string
}

// head has the SKILL.md in dir read by the engine, so that what is shown is what will count.
func (s Store) head(ctx context.Context, dir string) (Head, error) {
	b, err := engine.Inspect(ctx, s.Engine, map[string]any{"root": dir, "skills": []map[string]string{{"name": "skill", "path": "SKILL.md"}}})
	if err != nil {
		return Head{}, err
	}
	f := b.Files[0]
	return Head{Name: f.Name, Description: f.Description, Tools: f.Tools, Hooks: f.Hooks, Problems: b.Problems}, nil
}

// Record is one skill that was put there, so that it can be updated.
type Record struct {
	// Source is where it came from; nil for one that comes with dae or that was written here.
	Source *sources.Source `json:"source,omitempty"`
	Commit string          `json:"commit,omitempty"`
	// Digest is of its files as they were put there: whoever changed them since is not overwritten.
	Digest string    `json:"digest"`
	Time   time.Time `json:"time"`
	// Removed keeps a skill of the set from coming back with the next version of dae.
	Removed bool `json:"removed,omitempty"`
}

// book is what is written down.
type book struct {
	// Set is the digest of the set that was last laid out.
	Set    string             `json:"set"`
	Bundle map[string]*Record `json:"bundle"`
	Own    map[string]*Record `json:"own"`
}

func (s Store) bookPath() string { return filepath.Join(s.DataDir, "skills", "installed.json") }

// SetDir holds the skills that come with dae, OwnDir those of the person.
func (s Store) SetDir() string { return filepath.Join(s.DataDir, "skills", "set") }
func (s Store) OwnDir() string { return filepath.Join(s.ConfigDir, "skills") }

func (s Store) read() (*book, error) {
	b := &book{}
	raw, err := os.ReadFile(s.bookPath())
	if err == nil {
		err = json.Unmarshal(raw, b)
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", s.bookPath(), err)
	}
	if b.Bundle == nil {
		b.Bundle = map[string]*Record{}
	}
	if b.Own == nil {
		b.Own = map[string]*Record{}
	}
	return b, nil
}

// change reads the book, lets one program at a time change it, and writes it.
func (s Store) change(ctx context.Context, do func(*book) error) error {
	if err := os.MkdirAll(filepath.Dir(s.bookPath()), 0o700); err != nil {
		return err
	}
	done, err := config.Lock(ctx, s.bookPath()+".lock")
	if err != nil {
		return err
	}
	defer done()
	b, err := s.read()
	if err != nil {
		return err
	}
	if err := do(b); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFile(s.bookPath(), append(raw, '\n'), 0o600)
}

// Kept is what is known of a skill beyond what the engine says of it.
type Kept struct {
	// From is one line about where it is from, Version the commit it is at, shortened.
	From, Version string
	// Bundled is one that comes with dae. Changed was edited since it was put there.
	Bundled, Changed bool
	// Updates says that its source can be asked for a newer one.
	Updates bool
}

// Look tells about the skill whose SKILL.md lies at path, and false for one that is not kept here: it
// belongs to a project, a package or another program.
func (s Store) Look(path string) (Kept, bool) {
	dir := filepath.Dir(filepath.Clean(path))
	b, err := s.read()
	if err != nil {
		return Kept{}, false
	}
	name := filepath.Base(dir)
	switch filepath.Dir(dir) {
	case s.SetDir():
		if r := b.Bundle[name]; r != nil {
			return Kept{From: "comes with dae", Bundled: true, Changed: altered(dir, r)}, true
		}
	case s.OwnDir():
		r := b.Own[name]
		if r == nil {
			return Kept{From: "yours"}, true
		}
		k := Kept{From: "written by the agent", Version: short(r.Commit), Changed: altered(dir, r)}
		if r.Source != nil {
			k.From, k.Updates = r.Source.String(), true
		}
		return k, true
	}
	return Kept{}, false
}

func altered(dir string, r *Record) bool {
	files, err := sources.Files(dir)
	return err != nil || sources.Digest(files) != r.Digest
}

func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// Offer is a skill that was fetched and checked and is not in place yet. Close it in any case.
type Offer struct {
	Name, Description string
	// Text is its SKILL.md, whole: it is what the agent will be told to do.
	Text   string
	Head   Head
	Files  []sources.File
	Source *sources.Source
	Commit string
	// Before is what it takes the place of, nil when nothing is there.
	Before []sources.File
	// Changed says that the person edited what it takes the place of.
	Changed bool

	old Head   // of what it takes the place of
	dir string // in a temporary folder beside the skills
	// was is the digest of what it takes the place of, so that only that gives way.
	was string
}

// Close removes what was not put in place.
func (o *Offer) Close() {
	if o != nil && o.dir != "" {
		_ = os.RemoveAll(filepath.Dir(o.dir))
	}
}

// Several is a source with more than one skill in it, of which one has to be named.
type Several struct {
	Source sources.Source
	// Paths lead to them within the source.
	Paths []string
}

func (e Several) Error() string {
	lines := make([]string, len(e.Paths))
	for i, p := range e.Paths {
		one := e.Source
		one.Path = p
		lines[i] = "  " + one.String()
		if e.Source.Kind == sources.Folder {
			lines[i] = "  " + filepath.Join(e.Source.Where, filepath.FromSlash(p))
		}
	}
	return fmt.Sprintf("there are %d skills in it. Name one:\n%s", len(e.Paths), strings.Join(lines, "\n"))
}

// Fetch gets a skill from where somebody publishes it.
func (s Store) Fetch(ctx context.Context, source sources.Source) (*Offer, error) {
	tree, err := sources.Get(ctx, source)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	at, err := find(tree, source)
	if err != nil {
		return nil, err
	}
	source.Path = at
	o, err := s.stage(func(dest string) ([]sources.File, error) { return tree.Copy(at, dest, limits) })
	if err != nil {
		return nil, err
	}
	o.Source, o.Commit = &source, tree.Commit
	base := path.Base(at)
	if at == "" {
		base = strings.TrimSuffix(path.Base(filepath.ToSlash(source.Where)), ".git")
		if source.Kind == sources.Archive {
			base = ""
		}
	}
	return s.check(ctx, o, base)
}

// find is the folder of the one skill that is meant.
func find(tree *sources.Tree, source sources.Source) (string, error) {
	at, err := sources.Inside(source.Path)
	if err != nil {
		return "", err
	}
	var found []string
	var look func(rel string, depth int)
	look = func(rel string, depth int) {
		dir := filepath.Join(tree.Dir, filepath.FromSlash(rel))
		if st, err := os.Lstat(filepath.Join(dir, "SKILL.md")); err == nil && st.Mode().IsRegular() {
			found = append(found, rel)
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil || depth == 4 {
			return
		}
		for _, e := range entries {
			if e.IsDir() && e.Name() != ".git" && e.Name() != "node_modules" {
				look(path.Join(rel, e.Name()), depth+1)
			}
		}
	}
	look(at, 0)
	switch len(found) {
	case 0:
		return "", fmt.Errorf("there is no skill in %s: no folder with a SKILL.md", source)
	case 1:
		return found[0], nil
	}
	return "", Several{Source: source, Paths: found}
}

// Written is a skill the agent or the person wrote, as the text of its SKILL.md.
func (s Store) Written(ctx context.Context, text string) (*Offer, error) {
	o, err := s.stage(func(dest string) ([]sources.File, error) {
		if err := os.Mkdir(dest, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte(text), 0o600); err != nil {
			return nil, err
		}
		return sources.Files(dest)
	})
	if err != nil {
		return nil, err
	}
	return s.check(ctx, o, "")
}

func (s Store) stage(fill func(dest string) ([]sources.File, error)) (*Offer, error) {
	// Beside its later place, since only within one file system a folder is moved in one step. The name
	// begins with a dot, and nothing there is read as a skill.
	temp, err := sources.Temp(s.ConfigDir, ".skill-")
	if err != nil {
		return nil, err
	}
	o := &Offer{dir: filepath.Join(temp, "skill")}
	if o.Files, err = fill(o.dir); err != nil {
		o.Close()
		return nil, err
	}
	return o, nil
}

var (
	// Name is what a skill may be called: it is a folder, and typed behind a slash.
	name    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	strange = regexp.MustCompile(`[^a-z0-9_-]+`)
)

// check reads the SKILL.md and settles the name.
func (s Store) check(ctx context.Context, o *Offer, folder string) (*Offer, error) {
	refuse := func(format string, a ...any) (*Offer, error) {
		o.Close()
		return nil, fmt.Errorf(format, a...)
	}
	raw, err := os.ReadFile(filepath.Join(o.dir, "SKILL.md"))
	if err != nil {
		return refuse("it has no SKILL.md")
	}
	o.Text = string(raw)
	if o.Head, err = s.head(ctx, o.dir); err != nil {
		return refuse("what it brings cannot be told: %w", err)
	}
	if o.Description = sources.Line(o.Head.Description); o.Description == "" {
		if len(o.Head.Problems) > 0 {
			return refuse("%s", o.Head.Problems[0])
		}
		return refuse("its SKILL.md has no `description` in a front matter, so the agent would never know when to use it")
	}
	if o.Name = strings.Trim(strange.ReplaceAllString(strings.ToLower(o.Head.Name), "-"), "-"); o.Name == "" {
		o.Name = strings.Trim(strange.ReplaceAllString(strings.ToLower(folder), "-"), "-")
	}
	if !name.MatchString(o.Name) {
		return refuse("its SKILL.md has no `name` of letters, digits and hyphens, at most 64 of them")
	}
	place := filepath.Join(s.OwnDir(), o.Name)
	if _, err := os.Lstat(place); err == nil {
		if o.Before, err = sources.Files(place); err != nil {
			return refuse("there is a skill %s already, and it cannot be read: %v", o.Name, err)
		}
		o.was = sources.Digest(o.Before)
		// One that cannot be read has brought nothing, and all of the new one counts as new.
		o.old, _ = s.head(ctx, place)
		b, err := s.read()
		if err != nil {
			return refuse("%v", err)
		}
		r := b.Own[o.Name]
		o.Changed = r == nil || r.Digest != o.was
	}
	return o, nil
}

// Same says that the skill is there already, just as it is offered.
func (o *Offer) Same() bool { return o.was != "" && o.was == sources.Digest(o.Files) }

// Programs are its files that can be run, by their paths.
func (o *Offer) Programs() []string {
	var out []string
	for _, f := range o.Files {
		if f.Program {
			out = append(out, f.Path)
		}
	}
	return out
}

// Put puts an offer in its place. What lies there must still be what it was when the offer was made.
func (s Store) Put(ctx context.Context, o *Offer) error {
	return s.change(ctx, func(b *book) error {
		place := filepath.Join(s.OwnDir(), o.Name)
		was := ""
		if _, err := os.Lstat(place); err == nil {
			files, err := sources.Files(place)
			if err != nil {
				return err
			}
			was = sources.Digest(files)
		}
		if was != o.was {
			return fmt.Errorf("the skill %s was changed just now: look at it again", o.Name)
		}
		if err := sources.Put(o.dir, place); err != nil {
			return err
		}
		b.Own[o.Name] = &Record{Source: o.Source, Commit: o.Commit, Digest: sources.Digest(o.Files), Time: time.Now().UTC().Truncate(time.Second)}
		return nil
	})
}

// Update fetches a skill of the person again. Nil is that there is nothing newer.
func (s Store) Update(ctx context.Context, name string) (*Offer, error) {
	b, err := s.read()
	if err != nil {
		return nil, err
	}
	r := b.Own[name]
	if r == nil || r.Source == nil {
		if b.Bundle[name] != nil {
			return nil, fmt.Errorf("the skill %s comes with dae and is updated with it", name)
		}
		return nil, fmt.Errorf("nothing is known of where the skill %s came from, so it cannot be updated", name)
	}
	o, err := s.Fetch(ctx, *r.Source)
	if err != nil {
		return nil, err
	}
	if o.Name != name {
		o.Close()
		return nil, fmt.Errorf("the skill %s goes by the name %s now: remove it and add that one", name, o.Name)
	}
	if o.Same() || r.Digest == sources.Digest(o.Files) {
		o.Close()
		return nil, nil
	}
	return o, nil
}

// Updatable are the names of the skills that came from somewhere.
func (s Store) Updatable() ([]string, error) {
	b, err := s.read()
	var out []string
	if err == nil {
		for name, r := range b.Own {
			if r.Source != nil {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return out, err
}

// Remove takes a skill away: one of the person with its folder, one that comes with dae for good.
func (s Store) Remove(ctx context.Context, name string) error {
	return s.change(ctx, func(b *book) error {
		// The name is a key of the book or a folder that is there, never a path.
		if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
			return fmt.Errorf("%q is not the name of a skill", name)
		}
		place := filepath.Join(s.OwnDir(), name)
		if _, err := os.Lstat(place); err == nil {
			delete(b.Own, name)
			return os.RemoveAll(place)
		}
		if r := b.Bundle[name]; r != nil && !r.Removed {
			r.Removed = true
			return os.RemoveAll(filepath.Join(s.SetDir(), name))
		}
		return fmt.Errorf("there is no skill %s among yours", name)
	})
}
