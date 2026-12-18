package searxng

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// here puts an archive of three files on a server and a Python that does nothing in the place of the
// real one. refuse names the step that fails.
func here(t *testing.T, refuse *string) *Feature {
	t.Helper()
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	w := tar.NewWriter(z)
	for _, name := range []string{"searx/webapp.py", "LICENSE", "docs/index.rst"} {
		_ = w.WriteHeader(&tar.Header{Name: "searxng-" + commit + "/" + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: 4})
		_, _ = w.Write([]byte("text"))
	}
	_, _ = w.Close(), z.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(packed.Bytes()) }))
	t.Cleanup(server.Close)
	sum := sha256.Sum256(packed.Bytes())

	oldSource, oldFind, oldRun := source, find, run
	t.Cleanup(func() { source, find, run = oldSource, oldFind, oldRun })
	source = fetch.File{URL: server.URL, SHA256: hex.EncodeToString(sum[:])}
	find = func(context.Context) (maker, error) {
		return maker{name: "Python", env: func(folder string) []string { return []string{"env", folder} },
			packages: func(_, list string) []string { return []string{"packages", list} }}, nil
	}
	run = func(_ context.Context, dir string, args []string, line func(string)) error {
		if args[0] == *refuse {
			return errors.New("no space left")
		}
		if args[0] == "env" {
			interpreter := python(args[1])
			_ = os.MkdirAll(filepath.Dir(interpreter), 0o755)
			return os.WriteFile(interpreter, nil, 0o755)
		}
		line("Collecting babel==2.18.0")
		return nil
	}
	return New(t.TempDir())
}

func TestItIsThereOnlyWhenEveryStepWasDone(t *testing.T) {
	refuse := "packages"
	f := here(t, &refuse)
	ctx := context.Background()
	if err := f.Install(ctx, func(feature.Progress) {}); err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Fatalf("a failed step was not told: %v", err)
	}
	if got := f.State(ctx).Condition; got != feature.Missing {
		t.Fatalf("half of it is %s", got)
	}
	refuse = ""
	var steps []string
	if err := f.Install(ctx, func(p feature.Progress) { steps = append(steps, p.Step) }); err != nil {
		t.Fatal(err)
	}
	if got := f.State(ctx); got.Condition != feature.Ready || len(steps) < 4 {
		t.Fatalf("%+v after %v", got, steps)
	}
	for name, there := range map[string]bool{"src/searx/webapp.py": true, "src/searx/version_frozen.py": true, "src/LICENSE": true, "serve.py": true, "download": false, "searxng.tar.gz": false} {
		if _, err := os.Stat(f.path(name)); (err == nil) != there {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := f.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.dir); err == nil {
		t.Error("something of it is left")
	}
}

func TestAnotherArchiveIsNotUnpacked(t *testing.T) {
	refuse := ""
	f := here(t, &refuse)
	source.SHA256 = digest
	err := f.Install(context.Background(), func(feature.Progress) {})
	if !errors.Is(err, fetch.ErrDigest) {
		t.Fatalf("it was taken: %v", err)
	}
	if _, err := os.Stat(f.path("src")); err == nil {
		t.Error("it was unpacked")
	}
}

func TestWithoutPythonItSaysWhatHelps(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	got := New(t.TempDir()).State(context.Background())
	if got.Condition != feature.Unavailable || !strings.Contains(got.Text, "uv") {
		t.Fatalf("%+v", got)
	}
}

// The instance that runs is told to end before its files go; another program on its port is told nothing.
func TestRemovingEndsTheInstanceAndNobodyElse(t *testing.T) {
	for hello, told := range map[string]string{"abc\n4321\n": "stop abc", "SSH-2.0\n": ""} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		heard := make(chan string, 1)
		go func() {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = c.Write([]byte(hello))
			line, _ := bufio.NewReader(c).ReadString('\n')
			heard <- strings.TrimSpace(line)
		}()
		f := New(t.TempDir())
		if err := os.MkdirAll(f.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		endpoint := fmt.Sprintf(`{"lease": %d, "mark": "abc"}`, listener.Addr().(*net.TCPAddr).Port)
		if err := os.WriteFile(f.path("endpoint.json"), []byte(endpoint), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.Remove(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := <-heard; got != told {
			t.Errorf("after %q it heard %q", hello, got)
		}
		listener.Close()
	}
}
