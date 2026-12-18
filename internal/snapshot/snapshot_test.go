package snapshot

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type folder struct {
	t   *testing.T
	dir string
	s   *Store
}

func (f folder) path(name string) string { return filepath.Join(f.dir, name) }

// edit is what a tool does: before, the change, after. An empty text deletes.
func (f folder) edit(name, text string) {
	f.t.Helper()
	if err := f.s.Before(f.path(name)); err != nil {
		f.t.Fatal(err)
	}
	f.by(name, text)
	f.s.After(f.path(name))
}

// by changes a file without the store hearing of it.
func (f folder) by(name, text string) {
	f.t.Helper()
	var err error
	if text == "" {
		err = os.Remove(f.path(name))
	} else {
		err = os.WriteFile(f.path(name), []byte(text), 0o644)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f folder) state() string {
	entries, _ := os.ReadDir(f.dir)
	var out []string
	for _, e := range entries {
		b, _ := os.ReadFile(f.path(e.Name()))
		out = append(out, e.Name()+"="+string(b))
	}
	return strings.Join(out, " ")
}

func TestRewind(t *testing.T) {
	store := filepath.Join(t.TempDir(), "session")
	f := folder{t, t.TempDir(), Open(store)}
	f.by("a", "a0")
	f.by("gone", "g0")
	if err := os.Chmod(f.path("a"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.s.Begin("p1")
	f.edit("a", "a1")
	f.edit("a", "a1b")
	f.s.Begin("p2")
	f.edit("a", "a2")
	f.edit("new", "n")
	f.edit("gone", "")
	f.s.Begin("p3")
	if _, err := os.Stat(store); err != nil {
		t.Fatal(err)
	}

	f.s = Open(store) // another run of the program
	if files, ok := f.s.Files("p2"); !ok || len(files) != 3 || files[0].Added != 1 || files[0].Removed != 1 {
		t.Errorf("files %+v %v", files, ok)
	}
	show := filepath.Base
	out, err := f.s.Rewind("p2", show)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.state(); got != "a=a1b gone=g0" {
		t.Errorf("after p2: %s", got)
	}
	if out.String() != "Put back a, gone. Removed new, which did not exist then." {
		t.Errorf("said %s", out)
	}
	if _, ok := f.s.Files("p2"); ok {
		t.Error("p2 can be rewound twice")
	}
	f.s = Open(store)
	if _, err := f.s.Rewind("p1", show); err != nil {
		t.Fatal(err)
	}
	if got := f.state(); got != "a=a0 gone=g0" {
		t.Errorf("after p1: %s", got)
	}
	if st, _ := os.Stat(f.path("a")); runtime.GOOS != "windows" && st.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", st.Mode())
	}
}

func TestSomebodyElsesWorkIsKept(t *testing.T) {
	f := folder{t, t.TempDir(), Open(filepath.Join(t.TempDir(), "s"))}
	f.by("a", "a0")
	f.by("b", "b0")
	f.s.Begin("p1")
	f.edit("a", "a1")
	f.edit("b", "b1")
	f.edit("new", "n1")
	f.by("a", "mine")
	f.by("new", "mine too")
	out, err := f.s.Rewind("p1", filepath.Base)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.state(); got != "a=mine b=b0 new=mine too" {
		t.Errorf("%s", got)
	}
	if len(out.Kept) != 2 || !strings.Contains(out.String(), "a (changed since") {
		t.Errorf("said %s", out)
	}
}

func TestAConversationThatChangesNothingLeavesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s")
	s := Open(dir)
	s.Begin("p1")
	out, err := s.Rewind("p1", filepath.Base)
	if err != nil || !strings.HasPrefix(out.String(), "No file") {
		t.Errorf("%s %v", out, err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("a folder was made")
	}
}

func TestRewindFollowsNoLinkPutThereSince(t *testing.T) {
	f := folder{t, t.TempDir(), Open(filepath.Join(t.TempDir(), "session"))}
	other := t.TempDir()
	if err := os.Mkdir(f.path("sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.by("sub/a", "theirs")
	f.s.Begin("one")
	f.edit("sub/a", "known")
	f.edit("sub/new", "known")
	for _, name := range []string{"a", "new"} {
		if err := os.WriteFile(filepath.Join(other, name), []byte("known"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(f.path("sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, f.path("sub")); err != nil {
		t.Skip(err)
	}
	out, err := f.s.Rewind("one", filepath.Base)
	if err != nil || len(out.Kept) != 2 {
		t.Errorf("%+v %v", out, err)
	}
	for _, name := range []string{"a", "new"} {
		if raw, err := os.ReadFile(filepath.Join(other, name)); string(raw) != "known" {
			t.Errorf("%s outside became %q %v", name, raw, err)
		}
	}
}
