package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The programs of these releases are this test itself: under one of their names it says the version
// written behind its own end, or, with --wait, runs until its stdin closes.
func TestMain(m *testing.M) {
	self, _ := os.Executable()
	name := strings.TrimSuffix(filepath.Base(self), ".exe")
	if name != "dae" && name != "daedalus-cli" && name != "dae-engine" {
		os.Exit(m.Run())
	}
	if len(os.Args) > 1 && os.Args[1] == "--wait" {
		os.Stdout.WriteString("running\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	if name == "daedalus-cli" {
		name = "dae"
	}
	body, _ := os.ReadFile(self)
	os.Stdout.WriteString(name + " " + string(body[bytes.LastIndex(body, mark)+len(mark):]) + "\n")
	os.Exit(0)
}

var mark = []byte("the version is: ")

// fake is a program that says a version, which is written behind its end.
func fake(t *testing.T, version string) []byte {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	return append(append(body, mark...), version...)
}

func pack(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	check := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "windows" {
		z := zip.NewWriter(&out)
		for name, body := range files {
			w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
			check(err)
			_, err = w.Write(body)
			check(err)
		}
		check(z.Close())
		return out.Bytes()
	}
	g, _ := gzip.NewWriterLevel(&out, gzip.NoCompression)
	w := tar.NewWriter(g)
	for name, body := range files {
		check(w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}))
		_, err := w.Write(body)
		check(err)
	}
	check(w.Close())
	check(g.Close())
	return out.Bytes()
}

// signer makes releases with a key of its own, which stands in for the project's.
type signer struct{ key ed25519.PrivateKey }

func newSigner(t *testing.T) signer {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	project := releaseKey
	releaseKey = base64.StdEncoding.EncodeToString(append([]byte("Ed12345678"), public...))
	t.Cleanup(func() { releaseKey = project })
	return signer{key}
}

func (s signer) sign(tag string, sums []byte) []byte {
	signed := ed25519.Sign(s.key, append([]byte("daedalus-release "+tag+"\n"), sums...))
	line := base64.StdEncoding.EncodeToString(append([]byte("Ed12345678"), signed...))
	return []byte("untrusted comment: a test\n" + line + "\ntrusted comment: daedalus-release " + tag + "\nAAAA\n")
}

func (s signer) release(tag string, archive []byte) map[string][]byte {
	sum := sha256.Sum256(archive)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + asset() + "\n")
	return map[string][]byte{asset(): archive, "SHA256SUMS": sums, "SHA256SUMS.sig": s.sign(tag, sums)}
}

// publish serves releases by tag the way GitHub does, and makes them this program's source.
func publish(t *testing.T, latest string, releases map[string]map[string][]byte) *Source {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" && latest != "" {
			http.Redirect(w, r, "/tag/"+latest, http.StatusFound)
			return
		}
		tag, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/download/"), "/")
		if body, ok := releases[tag][name]; ok {
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv(Variable, server.URL)
	return Releases()
}

// installed is a folder with both programs in a version, under every name they have.
func installed(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{Client, Engine} {
		if err := os.WriteFile(filepath.Join(dir, name), fake(t, version), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := os.Symlink
	target := Client
	if runtime.GOOS == "windows" {
		link, target = os.Link, filepath.Join(dir, Client)
	}
	if err := link(target, filepath.Join(dir, short)); err != nil {
		t.Fatal(err)
	}
	return dir
}

func versions(t *testing.T, dir string) string {
	t.Helper()
	var all []string
	for _, name := range []string{short, Client, Engine} {
		out, err := exec.Command(filepath.Join(dir, name)).Output()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		all = append(all, strings.TrimSpace(string(out)))
	}
	return strings.Join(all, ", ")
}

func names(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, e := range entries {
		all = append(all, strings.TrimSuffix(e.Name(), ".exe"))
	}
	slices.Sort(all)
	return strings.Join(all, " ")
}

func TestUpdateReplacesBothProgramsWhileTheyRun(t *testing.T) {
	s := newSigner(t)
	body := fake(t, "0.27.0")
	source := publish(t, "v0.27.0", map[string]map[string][]byte{"v0.27.0": s.release("v0.27.0", pack(t, map[string][]byte{Client: body, Engine: body, "LICENSE": nil}))})
	folder := installed(t, "0.26.0")

	var running []*exec.Cmd
	var ends []io.Closer
	for _, name := range []string{short, Engine} {
		cmd := exec.Command(filepath.Join(folder, name), "--wait")
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "running\n" {
			t.Fatal(line, err)
		}
		running, ends = append(running, cmd), append(ends, in)
	}

	newest, err := source.Newest(t.Context())
	if err != nil || newest != "0.27.0" || !Newer(newest, "0.26.0") || Newer(newest, "0.27.0") {
		t.Fatal(newest, err)
	}
	staged, err := Stage(folder)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Fetch(t.Context(), newest, staged); err != nil {
		t.Fatal(err)
	}
	if err := Replace(staged, folder); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(staged)
	if got := versions(t, folder); got != "dae 0.27.0, dae 0.27.0, dae-engine 0.27.0" {
		t.Error(got)
	}
	for i, cmd := range running {
		_ = ends[i].Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("a program that ran through the update: %v", err)
		}
	}
	Tidy(folder)
	if got := names(t, folder); got != "dae dae-engine daedalus-cli" {
		t.Errorf("left behind: %s", got)
	}
}

func TestAReleaseThatIsNotWhatItSaysIsRefused(t *testing.T) {
	good := fake(t, "0.27.0")
	both := pack(t, map[string][]byte{Client: good, Engine: good})
	for name, c := range map[string]struct {
		archive []byte
		change  func(s signer, files map[string][]byte)
		says    string
	}{
		"another key": {both, func(_ signer, files map[string][]byte) {
			_, key, _ := ed25519.GenerateKey(rand.Reader)
			files["SHA256SUMS.sig"] = signer{key}.sign("v0.27.0", files["SHA256SUMS"])
		}, "not the project's"},
		"an old release under a new tag": {both, func(s signer, files map[string][]byte) {
			files["SHA256SUMS.sig"] = s.sign("v0.25.0", files["SHA256SUMS"])
		}, "not the project's"},
		"no signature":                  {both, func(_ signer, files map[string][]byte) { delete(files, "SHA256SUMS.sig") }, "404"},
		"another archive":               {both, func(_ signer, files map[string][]byte) { files[asset()] = pack(t, map[string][]byte{Client: good}) }, "checksum"},
		"one program":                   {pack(t, map[string][]byte{Client: good}), nil, "both programs"},
		"an engine of another version":  {pack(t, map[string][]byte{Client: good, Engine: fake(t, "0.26.0")}), nil, "0.26.0"},
		"a program that does not start": {pack(t, map[string][]byte{Client: good, Engine: []byte("not a program")}), nil, "does not start"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSigner(t)
			files := s.release("v0.27.0", c.archive)
			if c.change != nil {
				c.change(s, files)
			}
			source := publish(t, "v0.27.0", map[string]map[string][]byte{"v0.27.0": files})
			if err := source.Fetch(t.Context(), "0.27.0", t.TempDir()); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%v, want %q", err, c.says)
			}
		})
	}
}

func TestAReplacementThatFailsLeavesTheOldPrograms(t *testing.T) {
	folder := installed(t, "0.26.0")
	staged, err := Stage(folder)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, Engine), fake(t, "0.27.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Replace(staged, folder); err == nil {
		t.Fatal("half an update was installed")
	}
	_ = os.RemoveAll(staged)
	if got := versions(t, folder); got != "dae 0.26.0, dae 0.26.0, dae-engine 0.26.0" {
		t.Error(got)
	}
	if got := names(t, folder); got != "dae dae-engine daedalus-cli" {
		t.Error(got)
	}
}

// Another program called dae, in a folder the installation shares with it.
func TestAnotherProgramOfTheSameNameIsLeftAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the folder is the installation's own there")
	}
	folder := installed(t, "0.26.0")
	at := filepath.Join(folder, short)
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte("another"), 0o755); err != nil {
		t.Fatal(err)
	}
	staged, err := Stage(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{Client, Engine} {
		if err := os.WriteFile(filepath.Join(staged, name), fake(t, "0.27.0"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := Replace(staged, folder); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(at); err != nil || string(body) != "another" {
		t.Errorf("%v, %d bytes", err, len(body))
	}
}

func TestNewestWithoutARelease(t *testing.T) {
	if _, err := publish(t, "", nil).Newest(t.Context()); !errors.Is(err, ErrNone) {
		t.Error(err)
	}
}

func TestVersions(t *testing.T) {
	for _, c := range []struct{ a, b string }{{"0.26.1", "0.26.0"}, {"0.30.0", "0.4.0"}, {"1.0.0", "1.0.0-rc.2"}, {"1.0.0-rc.10", "1.0.0-rc.2"}} {
		if !Newer(c.a, c.b) || Newer(c.b, c.a) {
			t.Errorf("%s is newer than %s", c.a, c.b)
		}
	}
	for _, text := range []string{"v0.26.0", "0.26.0", "1.0.0-rc.1"} {
		if v, err := Parse(text); err != nil || v != strings.TrimPrefix(text, "v") {
			t.Error(text, v, err)
		}
	}
	for _, text := range []string{"", "main", "1.0", "../../x", "1.0.0/../x", "vv1.0.0"} {
		if v, err := Parse(text); err == nil {
			t.Errorf("%q is %q", text, v)
		}
	}
}

func TestAskedOnceADay(t *testing.T) {
	publish(t, "v0.27.0", nil)
	data := filepath.Join(t.TempDir(), "data")
	ask := func(current string) string {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		select {
		case v, open := <-Daily(ctx, data, current):
			if !open {
				return ""
			}
			return v
		case <-ctx.Done():
			return "no answer"
		}
	}
	if got := ask("0.26.0"); got != "0.27.0" {
		t.Fatalf("told of %q", got)
	}
	if got := ask("0.26.0"); got != "" {
		t.Errorf("told again of %q", got)
	}
	yesterday := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(filepath.Join(data, "update-check"), yesterday, yesterday); err != nil {
		t.Fatal(err)
	}
	if got := ask("0.27.0"); got != "" {
		t.Errorf("told of %q, which runs", got)
	}
}
