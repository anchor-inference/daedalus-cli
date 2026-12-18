// Package memory is what the agent knows from earlier conversations: facts about the person, the same
// in every folder, and facts of a project. Each is a Markdown file with a few lines of front matter,
// so a person can read, correct and delete them with any program. There is no file with an index: it
// is made of the front matters each time, so it cannot say something else than the facts do, and two
// conversations have no common file to overwrite.
package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
)

// Scope is where a fact counts.
type Scope string

const (
	Everywhere Scope = "everywhere"
	Project    Scope = "project"
)

// The kinds of facts. They order the index and tell a person what they look at; nothing else depends
// on them.
const (
	Person     = "person"     // who the person is and what they know
	Preference = "preference" // how they want the work done, with the reason
	Decision   = "project"    // what is decided, planned or true of the project and stands in no file
	Reference  = "reference"  // where something is outside of the project
)

var kinds = []string{Preference, Person, Decision, Reference}

const (
	maxName        = 60
	maxDescription = 160
	maxText        = 8 << 10
	day            = "2006-01-02"
	// deletedFolder keeps what was deleted, for as long as keepDeleted.
	deletedFolder = "deleted"
	keepDeleted   = 30 * 24 * time.Hour
)

// Fact is one thing remembered.
type Fact struct {
	Scope Scope
	// Name is its name and, with .md, its file's.
	Name        string
	Description string
	Kind        string
	Text        string
	// Created and Updated are days; a person's own file may have none.
	Created, Updated string
	// Conversation is the id of the one it was last written in.
	Conversation string
	Path         string
	// version is a digest of the file, changed when the file was.
	version string
}

// Store is the facts that count in one folder.
type Store struct {
	dirs map[Scope]string
	now  func() time.Time
}

// Open names the folders. Nothing is made before there is a fact.
func Open(configDir, dataDir, cwd string) *Store {
	project := settings.Repository(cwd)
	sum := sha256.Sum256([]byte(project))
	name := strings.Trim(regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(filepath.Base(project), "-"), "-.")
	return &Store{now: time.Now, dirs: map[Scope]string{
		Everywhere: filepath.Join(configDir, "memory"),
		Project:    filepath.Join(dataDir, "memory", strings.TrimPrefix(name+"-"+hex.EncodeToString(sum[:4]), "-")),
	}}
}

// Folder is where the facts of a scope lie.
func (s *Store) Folder(scope Scope) string { return s.dirs[scope] }

// CleanName makes a file's name of a fact's: small letters and digits of any script, with hyphens.
func CleanName(name string) string {
	name = strings.TrimSuffix(strings.TrimSpace(strings.ToLower(name)), ".md")
	var b strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	name = strings.TrimRight(clip(b.String(), maxName), "-")
	switch name {
	// Windows has devices of these names in every folder.
	case "con", "prn", "aux", "nul", "com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9", "lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		name += "-fact"
	}
	return name
}

func clip(s string, runes int) string {
	if utf8.RuneCountInString(s) <= runes {
		return s
	}
	return string([]rune(s)[:runes])
}

// List is every fact of a scope: by kind, and the newest first.
func (s *Store) List(scope Scope) ([]Fact, error) {
	entries, err := os.ReadDir(s.dirs[scope])
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Fact
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".md") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if f, err := read(scope, filepath.Join(s.dirs[scope], e.Name())); err == nil {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(a, b Fact) int {
		if d := slices.Index(kinds, a.Kind) - slices.Index(kinds, b.Kind); d != 0 {
			return d
		}
		if a.Updated != b.Updated {
			return strings.Compare(b.Updated, a.Updated)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// Find looks a fact up by its name, in the project first.
func (s *Store) Find(name string, scopes ...Scope) (Fact, bool) {
	if len(scopes) == 0 {
		scopes = []Scope{Project, Everywhere}
	}
	name = CleanName(name)
	for _, scope := range scopes {
		if f, err := read(scope, s.path(scope, name)); err == nil && name != "" {
			return f, true
		}
	}
	// A person's own file may be named as they like.
	for _, scope := range scopes {
		facts, _ := s.List(scope)
		for _, f := range facts {
			if CleanName(f.Name) == name {
				return f, true
			}
		}
	}
	return Fact{}, false
}

func (s *Store) path(scope Scope, name string) string {
	return filepath.Join(s.dirs[scope], name+".md")
}

func read(scope Scope, path string) (Fact, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Fact{}, err
	}
	base := filepath.Base(path)
	f := Fact{Scope: scope, Name: strings.TrimSuffix(base, filepath.Ext(base)), Path: path, version: digest(raw)}
	text := strings.ReplaceAll(strings.TrimPrefix(string(raw), "\ufeff"), "\r\n", "\n")
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if head, body, ok := strings.Cut(rest, "\n---"); ok {
			text = body
			for _, line := range strings.Split(head, "\n") {
				key, v, _ := strings.Cut(line, ":")
				if v = strings.TrimSpace(v); len(v) > 1 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
					v = v[1 : len(v)-1]
				}
				switch strings.TrimSpace(key) {
				case "description":
					f.Description = v
				case "kind":
					f.Kind = v
				case "created":
					f.Created = v
				case "updated":
					f.Updated = v
				case "conversation":
					f.Conversation = v
				}
			}
		}
	}
	f.Text = strings.TrimSpace(text)
	if f.Description == "" {
		// A file somebody wrote by hand, with no more than the fact in it.
		first, _, _ := strings.Cut(f.Text, "\n")
		f.Description = clip(strings.TrimSpace(strings.TrimLeft(first, "#-* ")), maxDescription)
	}
	if !slices.Contains(kinds, f.Kind) {
		f.Kind = map[Scope]string{Everywhere: Preference, Project: Decision}[scope]
	}
	return f, nil
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (f Fact) file() []byte {
	var b strings.Builder
	b.WriteString("---\n")
	for _, line := range [][2]string{{"name", f.Name}, {"description", f.Description}, {"kind", f.Kind}, {"created", f.Created}, {"updated", f.Updated}, {"conversation", f.Conversation}} {
		if line[1] != "" {
			fmt.Fprintf(&b, "%s: %s\n", line[0], line[1])
		}
	}
	b.WriteString("---\n\n" + f.Text + "\n")
	return []byte(b.String())
}

// Changed is a fact that is not as whoever writes it believes: there is one already, or somebody else
// has changed it.
type Changed struct{ Now Fact }

func (e Changed) Error() string { return "the fact " + e.Now.Name + " is another one by now" }

// Put writes a fact. before is the version it takes the place of, empty for a new one: what another
// conversation, or the person, wrote in the meantime is not lost under it.
func (s *Store) Put(f Fact, before string) (Fact, error) {
	unlock, err := s.lock(f.Scope)
	if err != nil {
		return f, err
	}
	defer unlock()
	today := s.now().Format(day)
	f.Created, f.Updated = today, today
	f.Path = s.path(f.Scope, f.Name)
	if old, ok := s.Find(f.Name, f.Scope); ok {
		if old.version != before {
			return f, Changed{old}
		}
		f.Name, f.Path = old.Name, old.Path
		if old.Created != "" {
			f.Created = old.Created
		}
	}
	raw := f.file()
	f.version = digest(raw)
	return f, config.WriteFile(f.Path, raw, 0o600)
}

func (s *Store) lock(scope Scope) (func(), error) {
	if err := os.MkdirAll(s.dirs[scope], 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return config.Lock(ctx, filepath.Join(s.dirs[scope], ".lock"))
}

// Delete puts a fact aside, from where Undo brings it back.
func (s *Store) Delete(f Fact) error {
	unlock, err := s.lock(f.Scope)
	if err != nil {
		return err
	}
	defer unlock()
	switch now, err := read(f.Scope, f.Path); {
	case errors.Is(err, os.ErrNotExist):
		// Another conversation was faster, and its copy is the one that Undo brings back.
		return errors.New("the fact " + f.Name + " is deleted already")
	case err == nil && now.version != f.version:
		return Changed{now}
	}
	aside := filepath.Join(s.dirs[f.Scope], deletedFolder)
	if err := os.MkdirAll(aside, 0o700); err != nil {
		return err
	}
	old, _ := os.ReadDir(aside)
	for _, e := range old {
		if info, err := e.Info(); err == nil && s.now().Sub(info.ModTime()) > keepDeleted {
			_ = os.Remove(filepath.Join(aside, e.Name()))
		}
	}
	to := filepath.Join(aside, filepath.Base(f.Path))
	// Windows does not put a file in the place of another that somebody has open; nobody has this one.
	_ = os.Remove(to)
	if err := os.Rename(f.Path, to); err != nil {
		return err
	}
	// The time says what was deleted last, and how long it has been there.
	now := s.now()
	return os.Chtimes(to, now, now)
}

// Deleted is the fact that Undo would bring back.
func (s *Store) Deleted() (Fact, bool) {
	var last Fact
	var at time.Time
	for _, scope := range []Scope{Everywhere, Project} {
		aside := filepath.Join(s.dirs[scope], deletedFolder)
		entries, _ := os.ReadDir(aside)
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || !info.ModTime().After(at) {
				continue
			}
			if f, err := read(scope, filepath.Join(aside, e.Name())); err == nil {
				last, at = f, info.ModTime()
			}
		}
	}
	return last, !at.IsZero()
}

// Undo brings back what was deleted last, by the person or by the agent.
func (s *Store) Undo() (Fact, error) {
	f, ok := s.Deleted()
	if !ok {
		return f, errors.New("nothing was deleted lately")
	}
	unlock, err := s.lock(f.Scope)
	if err != nil {
		return f, err
	}
	defer unlock()
	to := filepath.Join(s.dirs[f.Scope], filepath.Base(f.Path))
	if _, err := os.Lstat(to); err == nil {
		return f, fmt.Errorf("there is a new fact named %s: the deleted one stays in %s", f.Name, filepath.Dir(f.Path))
	}
	if err := os.Rename(f.Path, to); err != nil {
		return f, err
	}
	f.Path = to
	return f, nil
}
