package fetch

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func content(n int) []byte {
	body := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(body)
	return body
}

func sumOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func quick(t *testing.T) {
	before, silence := pause, quiet
	pause = time.Millisecond
	t.Cleanup(func() { pause, quiet = before, silence })
}

func serve(t *testing.T, h http.HandlerFunc) string {
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return server.URL + "/file"
}

func TestADownloadGoesOnWhereItWasCutOff(t *testing.T) {
	quick(t)
	body := content(1 << 20)
	var asked []string
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Header.Get("Range"))
		if len(asked) < 3 {
			// The line breaks in the middle of what was announced.
			from := 0
			if len(asked) == 2 {
				from = 300_000
				w.Header().Set("Content-Range", "bytes 300000-1048575/1048576")
				w.WriteHeader(http.StatusPartialContent)
			} else {
				w.Header().Set("Content-Length", "1048576")
			}
			_, _ = w.Write(body[from : from+300_000])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
	to := filepath.Join(t.TempDir(), "deep", "file")
	var last, total int64
	f := File{URL: url, SHA256: strings.ToUpper(sumOf(body)), Size: int64(len(body))}
	if err := f.Get(t.Context(), to, func(done, of int64) {
		if done < last {
			t.Errorf("went back from %d to %d", last, done)
		}
		last, total = done, of
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(to); !bytes.Equal(got, body) || last != 1<<20 || total != 1<<20 {
		t.Fatalf("%d bytes, reported %d of %d", len(got), last, total)
	}
	if strings.Join(asked, ",") != ",bytes=300000-,bytes=600000-" {
		t.Fatalf("asked for %q", asked)
	}
	// What is there is not brought again.
	if err := f.Get(t.Context(), to, nil); err != nil || len(asked) != 3 {
		t.Fatal(err, asked)
	}
}

func TestWhatWasLeftOfAnotherFileIsThrownAway(t *testing.T) {
	quick(t)
	body := content(5000)
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
	for name, left := range map[string][]byte{"shorter": []byte("something else"), "as long": content(5001)[1:], "longer": content(9000)} {
		to := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(to+".part", left, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := (File{URL: url, SHA256: sumOf(body)}).Get(t.Context(), to, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(to + ".part"); err == nil {
			t.Errorf("%s: the half is still there", name)
		}
	}
}

func TestAWrongFileIsNotHandedOver(t *testing.T) {
	quick(t)
	var asked atomic.Int32
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write([]byte("evil"))
	})
	to := filepath.Join(t.TempDir(), "file")
	if err := (File{URL: url, SHA256: sumOf([]byte("good"))}).Get(t.Context(), to, nil); !errors.Is(err, ErrDigest) || asked.Load() != 1 {
		t.Fatal(err, asked.Load())
	}
	if err := (File{URL: url}).Get(t.Context(), to, nil); err == nil || asked.Load() != 1 {
		t.Fatal("a file without a checksum was asked for")
	}
	if err := (File{URL: url, SHA256: sumOf([]byte("evil")), Size: 3}).Get(t.Context(), to, nil); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatal(err)
	}
	if _, err := os.Stat(to); err == nil {
		t.Fatal("it is there all the same")
	}
}

func TestWhatWillNotPassIsNotTriedAgain(t *testing.T) {
	quick(t)
	for status, want := range map[int]int32{http.StatusNotFound: 1, http.StatusBadGateway: int32(tries)} {
		var asked atomic.Int32
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			w.WriteHeader(status)
		})
		err := File{URL: url, SHA256: sumOf(nil)}.Get(t.Context(), filepath.Join(t.TempDir(), "file"), nil)
		if err == nil || !strings.Contains(err.Error(), http.StatusText(status)) || asked.Load() != want {
			t.Errorf("%d: asked %d times, %v", status, asked.Load(), err)
		}
	}
}

func TestAServerThatFallsSilentIsAskedAgain(t *testing.T) {
	quick(t)
	quiet = 200 * time.Millisecond
	body := content(1000)
	var asked atomic.Int32
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) == 1 {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write(body[:400])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
	if err := (File{URL: url, SHA256: sumOf(body)}).Get(t.Context(), filepath.Join(t.TempDir(), "file"), nil); err != nil {
		t.Fatal(err)
	}
}

func TestADownloadEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, 100))
		w.(http.Flusher).Flush()
		cancel()
		<-r.Context().Done()
	})
	if err := (File{URL: url, SHA256: sumOf(nil)}).Get(ctx, filepath.Join(t.TempDir(), "file"), nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// member is an entry of a test's archive: a link when to is set.
type member struct {
	name, body, to string
	mode           fs.FileMode
	hard           bool
}

func tarball(t *testing.T, members ...member) string {
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w := tar.NewWriter(z)
	for _, m := range members {
		h := &tar.Header{Name: m.name, Mode: int64(m.mode.Perm()), Size: int64(len(m.body)), Typeflag: tar.TypeReg, Linkname: m.to}
		switch {
		case m.hard:
			h.Typeflag = tar.TypeLink
		case m.to != "":
			h.Typeflag = tar.TypeSymlink
		case m.mode.IsDir():
			h.Typeflag = tar.TypeDir
		case m.mode&fs.ModeNamedPipe != 0:
			h.Typeflag = tar.TypeFifo
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, m.body)
	}
	_, _ = w.Close(), z.Close()
	return keep(t, out.Bytes())
}

func zipball(t *testing.T, members ...member) string {
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for _, m := range members {
		h := &zip.FileHeader{Name: m.name, Method: zip.Deflate}
		body := m.body
		if m.to != "" {
			body, m.mode = m.to, fs.ModeSymlink|0o777
		}
		h.SetMode(m.mode)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, body)
	}
	_ = z.Close()
	return keep(t, out.Bytes())
}

func keep(t *testing.T, body []byte) string {
	path := filepath.Join(t.TempDir(), "archive")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnpack(t *testing.T) {
	members := []member{
		{name: "./", mode: fs.ModeDir | 0o755},
		{name: "app/", mode: fs.ModeDir | 0o755},
		{name: "app/bin/run", body: "#!/bin/sh\n", mode: 0o755},
		{name: "app/notes.txt", body: "words", mode: 0o444},
	}
	if runtime.GOOS != "windows" { // where making a link is a privilege
		members = append(members, member{name: "app/current", to: "bin/run"}, member{name: "app/bin/up", to: "../notes.txt"})
	}
	for kind, archive := range map[string]string{"tar": tarball(t, append(members, member{name: "app/same", to: "app/notes.txt", hard: true})...), "zip": zipball(t, members[1:]...)} {
		dir := filepath.Join(t.TempDir(), "here")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "old"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var done, total int64
		if err := Unpack(t.Context(), archive, dir, func(d, of int64) { done, total = d, of }); err != nil {
			t.Fatal(kind, err)
		}
		if done == 0 || done != total {
			t.Errorf("%s: reported %d of %d", kind, done, total)
		}
		for name, want := range map[string]string{"app/bin/run": "#!/bin/sh\n", "app/notes.txt": "words"} {
			if got, err := os.ReadFile(filepath.Join(dir, name)); string(got) != want {
				t.Errorf("%s: %s is %q, %v", kind, name, got, err)
			}
		}
		if runtime.GOOS != "windows" {
			if got, err := os.ReadFile(filepath.Join(dir, "app/bin/up")); string(got) != "words" {
				t.Errorf("%s: through a link: %q, %v", kind, got, err)
			}
			if st, err := os.Stat(filepath.Join(dir, "app/current")); err != nil || st.Mode()&0o100 == 0 {
				t.Errorf("%s: the program cannot be run: %v", kind, err)
			}
		}
		if kind == "tar" {
			if got, _ := os.ReadFile(filepath.Join(dir, "app/same")); string(got) != "words" {
				t.Errorf("the hard link is %q", got)
			}
		}
		beside, _ := os.ReadDir(filepath.Dir(dir))
		if _, err := os.Stat(filepath.Join(dir, "old")); err == nil || len(beside) != 1 {
			t.Errorf("%s: what was there is left: %v", kind, beside)
		}
	}
}

// The standard library only reads bzip2, so this one was made with tar: a program and a link to it.
func TestUnpackBzip2(t *testing.T) {
	body, _ := base64.StdEncoding.DecodeString("QlpoOTFBWSZTWYKH6RMAAOv7hcmQAEBAAP+ABkZyJ94AAACAAgEIMAC5oYNNGmmExMmAgaYMlPU0AABpoAAFSSpk8psiYho2kabUaepmdeuxWG9rmkwokteQnHj6LpWI3LVGwuG8ohYPmx4GZY3M6qVq8SSfGWWV4ENECIa3nJG/S5RYVLAxIVyukKoQG4AIedzvP3M5+8x5H2S4wOxj69++JeMD+16Vtmk02kP8XckU4UJCCh+kTA==")
	dir := filepath.Join(t.TempDir(), "here")
	err := Unpack(t.Context(), keep(t, body), dir, nil)
	if err != nil && runtime.GOOS != "windows" { // where making a link is a privilege
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "top/bin/run")); runtime.GOOS != "windows" && string(got) != "run me\n" {
		t.Errorf("%q, %v", got, err)
	}
}

func TestAnArchiveDoesNotReachOutside(t *testing.T) {
	archives := map[string]string{
		"a name with dots":          tarball(t, member{name: "../evil", body: "x", mode: 0o644}),
		"dots in the middle":        tarball(t, member{name: "a/../../evil", body: "x", mode: 0o644}),
		"an absolute name":          tarball(t, member{name: "/evil", body: "x", mode: 0o644}),
		"a link to outside":         tarball(t, member{name: "in/link", to: "../../evil"}),
		"an absolute link":          tarball(t, member{name: "link", to: "/etc"}),
		"a hard link to outside":    tarball(t, member{name: "link", to: "../evil", hard: true}),
		"a pipe":                    tarball(t, member{name: "pipe", mode: fs.ModeNamedPipe | 0o644}),
		"a zip's name with dots":    zipball(t, member{name: "../evil", body: "x", mode: 0o644}),
		"a zip's link":              zipball(t, member{name: "link", to: "../evil"}),
		"something that is no file": keep(t, []byte("<html>not found</html>")),
		"nothing":                   keep(t, nil),
	}
	for name, archive := range archives {
		home := t.TempDir()
		dir := filepath.Join(home, "here")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Unpack(t.Context(), archive, dir, nil); err == nil {
			t.Errorf("%s was unpacked", name)
		}
		left, _ := os.ReadDir(home)
		if len(left) != 1 || left[0].Name() != "here" {
			t.Errorf("%s left %v", name, left)
		}
	}
}

func TestAnUnpackingThatIsStoppedLeavesWhatWasThere(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "here")
	if err := os.MkdirAll(filepath.Join(dir, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Unpack(ctx, tarball(t, member{name: "new", mode: 0o644}), dir, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
}
