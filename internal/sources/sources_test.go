package sources

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWhatAPersonNames(t *testing.T) {
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, "tools", "lint"), 0o755); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]Source{
		"./tools/lint":                                         {Kind: Folder, Where: filepath.Join(cwd, "tools", "lint")},
		"tools/lint":                                           {Kind: Folder, Where: filepath.Join(cwd, "tools", "lint")},
		"tools/lint@v2":                                        {Kind: Git, Where: filepath.Join(cwd, "tools", "lint"), Ref: "v2"},
		"someone/skills":                                       {Kind: Git, Where: "https://github.com/someone/skills"},
		"someone/skills@v1.2.0":                                {Kind: Git, Where: "https://github.com/someone/skills", Ref: "v1.2.0"},
		"someone/skills/a/b@feature/x":                         {Kind: Git, Where: "https://github.com/someone/skills", Path: "a/b@feature", Ref: ""},
		"https://github.com/s/r.git":                           {Kind: Git, Where: "https://github.com/s/r"},
		"https://github.com/s/r/@main":                         {Kind: Git, Where: "https://github.com/s/r", Ref: "main"},
		"https://example.com/r.git@v1":                         {Kind: Git, Where: "https://example.com/r.git", Ref: "v1"},
		"git@example.com:s/r.git":                              {Kind: Git, Where: "git@example.com:s/r.git"},
		"git@example.com:s/r.git@v1":                           {Kind: Git, Where: "git@example.com:s/r.git", Ref: "v1"},
		"ssh://git@example.com/s/r.git":                        {Kind: Git, Where: "ssh://git@example.com/s/r.git"},
		"https://example.com/a.tar.gz":                         {Kind: Archive, Where: "https://example.com/a.tar.gz"},
		"https://github.com/s/r/tree/main/skills/pdf":          {Kind: Git, Where: "https://github.com/s/r", Path: "skills/pdf", Ref: "main"},
		"https://github.com/s/r/blob/main/skills/pdf/SKILL.md": {Kind: Git, Where: "https://github.com/s/r", Path: "skills/pdf", Ref: "main"},
		"https://github.com/s/r/archive/refs/tags/v1.zip":      {Kind: Archive, Where: "https://github.com/s/r/archive/refs/tags/v1.zip"},
	} {
		if strings.Contains(text, "feature/x") {
			want = Source{Kind: Git, Where: "https://github.com/someone/skills", Path: "a/b", Ref: "feature/x"}
		}
		got, err := Parse(text, cwd, "")
		if err != nil || got != want {
			t.Errorf("%s is %+v, %v", text, got, err)
		}
	}
	for _, text := range []string{"", "word", "a b/c", "http://example.com/r.git", "file:///etc", "ext::sh -c true", "someone/skills/../../x", "someone/skills@-x",
		"https://you:secret@example.com/r.git", "https://example.com/a.zip@v1", "someone/skills@a..b", "-x/y"} {
		if got, err := Parse(text, cwd, ""); err == nil {
			t.Errorf("%q was taken for %+v", text, got)
		}
	}
}

type entry struct {
	name, body, link string
	mode             int64
}

func tarball(t *testing.T, commit string, entries ...entry) []byte {
	t.Helper()
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	w := tar.NewWriter(zipped)
	if commit != "" {
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": commit}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644 | e.mode, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.link != "" {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, e.link, 0
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	_ = w.Close()
	_ = zipped.Close()
	return out.Bytes()
}

func serve(t *testing.T, name string, body []byte) Source {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	t.Cleanup(s.Close)
	source, err := Parse(s.URL+"/"+name, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func TestAnArchive(t *testing.T) {
	commit := strings.Repeat("ab", 20)
	source := serve(t, "x.tar.gz", tarball(t, commit, entry{name: "repo-1/SKILL.md", body: "text"}, entry{name: "repo-1/run.sh", body: "#!/bin/sh", mode: 0o111}))
	tree, err := Get(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if tree.Commit != commit {
		t.Errorf("the commit is %q", tree.Commit)
	}
	dest := filepath.Join(t.TempDir(), "it")
	files, err := tree.Copy("", dest, Limits{Files: 10, Bytes: 100})
	if err != nil || len(files) != 2 || files[0].Path != "SKILL.md" || files[0].Program || !files[1].Program {
		t.Fatalf("%+v, %v", files, err)
	}
	tree.Close()
	if _, err := os.Stat(tree.Dir); err == nil {
		t.Error("what was fetched is still there")
	}

	source.SHA256 = strings.Repeat("0", 64)
	if _, err := Get(t.Context(), source); err == nil || !strings.Contains(err.Error(), "not what its publisher says") {
		t.Errorf("another archive than the one that was meant: %v", err)
	}

	var packed bytes.Buffer
	w := zip.NewWriter(&packed)
	f, _ := w.Create("SKILL.md")
	_, _ = f.Write([]byte("text"))
	_ = w.Close()
	tree, err = Get(t.Context(), serve(t, "x.zip", packed.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if raw, _ := os.ReadFile(filepath.Join(tree.Dir, "SKILL.md")); string(raw) != "text" {
		t.Errorf("the zip holds %q", raw)
	}
}

func TestAnArchiveCannotWriteElsewhere(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, entries := range map[string][]entry{
		"a path upwards":    {{name: "a/../../../x", body: "x"}},
		"an absolute path":  {{name: "/x", body: "x"}},
		"a link and a file": {{name: "a/link", link: outside}, {name: "a/link/x", body: "x"}},
	} {
		tree, err := Get(t.Context(), serve(t, "x.tar.gz", tarball(t, "", entries...)))
		if err == nil {
			tree.Close()
			t.Errorf("%s was unpacked", name)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("there are files outside: %v", entries)
	}
}

func TestLinksAndLimits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a right there that a test does not have")
	}
	dir := t.TempDir()
	write := func(name, text string) {
		path := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("shared/rules.md", "rules")
	write("skill/SKILL.md", "text")
	write("skill/.git/config", "secret")
	if err := os.Symlink("../shared/rules.md", filepath.Join(dir, "skill", "rules.md")); err != nil {
		t.Fatal(err)
	}
	copied := func(sub string, l Limits) ([]File, error) {
		return (&Tree{Dir: dir}).Copy(sub, filepath.Join(t.TempDir(), "it"), l)
	}
	if _, err := copied("skill", Limits{Files: 10, Bytes: 100}); err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Errorf("a link was taken over: %v", err)
	}
	files, err := copied("skill", Limits{Files: 10, Bytes: 100, Links: true})
	if err != nil || len(files) != 2 || files[1].Path != "rules.md" || files[1].Size != 5 {
		t.Errorf("%+v, %v", files, err)
	}
	if _, err := copied("skill", Limits{Files: 1, Bytes: 100, Links: true}); err == nil {
		t.Error("more files than allowed")
	}
	if _, err := copied("skill", Limits{Files: 10, Bytes: 5, Links: true}); err == nil {
		t.Error("more bytes than allowed")
	}
	if _, err := copied("../", Limits{Files: 10, Bytes: 100}); err == nil {
		t.Error("a folder outside was copied")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "skill", "away")); err != nil {
		t.Fatal(err)
	}
	if _, err := copied("skill", Limits{Files: 10, Bytes: 100, Links: true}); err == nil || !strings.Contains(err.Error(), "leads out of it") {
		t.Errorf("a link out of it was followed: %v", err)
	}
	if _, err := copied("skill/away", Limits{Files: 10, Bytes: 100, Links: true}); err == nil {
		t.Error("a folder behind a link out of it was copied")
	}
}

func TestARepositoryIsFetchedAndNothingOfItRuns(t *testing.T) {
	program, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	repo, mark := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	run := func(args ...string) string {
		t.Helper()
		out, err := git(t.Context(), program, repo, append([]string{"-c", "user.name=someone", "-c", "user.email=someone@example.com"}, args...)...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(out)
	}
	run("init", "--quiet", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "SKILL.md"), []byte("one\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "--quiet", "-m", "one")
	run("tag", "-a", "v1", "-m", "one")
	first := run("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "SKILL.md"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("commit", "--quiet", "-am", "two")

	// The person's own template folder brings a hook that git would run after a checkout.
	templates := t.TempDir()
	if err := os.MkdirAll(filepath.Join(templates, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	hook := "#!/bin/sh\ntouch '" + filepath.ToSlash(mark) + "'\n"
	if err := os.WriteFile(filepath.Join(templates, "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TEMPLATE_DIR", templates)
	for ref, want := range map[string]string{"": "two", "v1": "one\r\n", "main": "two"} {
		tree, err := Get(t.Context(), Source{Kind: Git, Where: repo, Ref: ref})
		if err != nil {
			t.Fatal(ref, err)
		}
		raw, _ := os.ReadFile(filepath.Join(tree.Dir, "SKILL.md"))
		if string(raw) != want || len(tree.Commit) != 40 || ref == "v1" && tree.Commit != first {
			t.Errorf("%q is %q at %s", ref, raw, tree.Commit)
		}
		if _, err := os.Stat(filepath.Join(tree.Dir, ".git")); err == nil {
			t.Error("the history came along")
		}
		tree.Close()
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a hook ran")
	}
	if _, err := Get(t.Context(), Source{Kind: Git, Where: repo, Ref: "v9"}); err == nil || !strings.Contains(err.Error(), "has no version v9") {
		t.Errorf("a version that is not there: %v", err)
	}
}
