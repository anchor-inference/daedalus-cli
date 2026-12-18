package skills

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

// The skills that come with dae. They are part of the program, so they are there without a network and
// always fit its version; together they weigh less than half a megabyte.
//
//go:embed all:set
var bundled embed.FS

// bundledFiles are the files of each skill of the set.
var bundledFiles = sync.OnceValues(func() (map[string][]sources.File, string) {
	skills, sum := map[string][]sources.File{}, ""
	entries, _ := fs.ReadDir(bundled, "set")
	for _, e := range entries {
		files := list(path.Join("set", e.Name()))
		skills[e.Name()] = files
		sum += e.Name() + " " + sources.Digest(files) + "\n"
	}
	return skills, sources.Sum([]byte(sum))
})

func list(root string) []sources.File {
	var files []sources.File
	_ = fs.WalkDir(bundled, root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		body, err := bundled.ReadFile(p)
		rel := strings.TrimPrefix(p, root+"/")
		files = append(files, sources.File{Path: rel, Size: int64(len(body)), Sum: sources.Sum(body), Program: sources.IsProgram(rel, body)})
		return err
	})
	// The order of Files, by the whole path.
	slices.SortFunc(files, func(a, b sources.File) int { return strings.Compare(a.Path, b.Path) })
	return files
}

// Bundled reports whether a skill of this name comes with dae.
func Bundled(name string) bool {
	skills, _ := bundledFiles()
	return skills[name] != nil
}

// Sync lays the set out, the first time and after an update of dae. A skill the person changed stays as
// they left it, and one they removed stays away.
func (s Store) Sync(ctx context.Context) error {
	skills, sum := bundledFiles()
	b, err := s.read()
	if err != nil {
		return err
	}
	if b.Set == sum {
		return nil
	}
	return s.change(ctx, func(b *book) error {
		for name := range skills {
			r, place := b.Bundle[name], filepath.Join(s.SetDir(), name)
			if r != nil {
				if _, err := os.Stat(place); err != nil {
					r.Removed = true
				}
				if r.Removed || altered(place, r) {
					continue
				}
			}
			if err := s.layOut(b, name); err != nil {
				return err
			}
		}
		for name, r := range b.Bundle {
			if place := filepath.Join(s.SetDir(), name); skills[name] == nil && !r.Removed && !altered(place, r) {
				delete(b.Bundle, name)
				if err := os.RemoveAll(place); err != nil {
					return err
				}
			}
		}
		b.Set = sum
		return nil
	})
}

// Restore brings a skill of the set back, as it comes with this version.
func (s Store) Restore(ctx context.Context, name string) error {
	if !Bundled(name) {
		return fmt.Errorf("no skill %s comes with dae", name)
	}
	return s.change(ctx, func(b *book) error { return s.layOut(b, name) })
}

func (s Store) layOut(b *book, name string) error {
	if err := os.MkdirAll(s.SetDir(), 0o700); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(filepath.Dir(s.SetDir()), ".set-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	skills, _ := bundledFiles()
	for _, f := range skills[name] {
		body, err := bundled.ReadFile(path.Join("set", name, f.Path))
		if err != nil {
			return err
		}
		target := filepath.Join(temp, name, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(target, body, 0o600); err != nil {
			return err
		}
	}
	if err := sources.Put(filepath.Join(temp, name), filepath.Join(s.SetDir(), name)); err != nil {
		return err
	}
	b.Bundle[name] = &Record{Digest: sources.Digest(skills[name]), Time: time.Now().UTC().Truncate(time.Second)}
	return nil
}
