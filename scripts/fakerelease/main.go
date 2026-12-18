// fakerelease serves two releases on loopback as GitHub does, and runs a command against them:
//
//	go run ./scripts/fakerelease <folder of scripts/package.sh> <command> [argument...]
//
// The first release is the archive of this system with its engine as it was built, the second the same
// with a higher version written into the engine's answer to --version: enough for an update, and no
// second build. Their signatures are made with a key that everybody can see here, and the clients are
// built to trust that key instead of the project's: nobody but the maintainer can sign for the real
// one, and so nothing else could try `dae update`.
//
// The command gets DAE_RELEASES, the address; TEST_KEY, the public key; TEST_VERSION and TEST_NEXT;
// and TEST_ARCHIVE, the archive as it was packed.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

var (
	key   = ed25519.NewKeyFromSeed([]byte("a key for tests, trusted nowhere"))
	keyID = "Ed-a-test-"
	exe   = map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]
	asset = "daedalus-cli-" + runtime.GOOS + "-" + runtime.GOARCH + map[bool]string{true: ".zip", false: ".tar.gz"}[runtime.GOOS == "windows"]
)

func record(body []byte) string {
	return base64.StdEncoding.EncodeToString(append([]byte(keyID), body...))
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: fakerelease <folder of scripts/package.sh> <command> [argument...]")
		os.Exit(2)
	}
	err := run(os.Args[1], os.Args[2:])
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakerelease:", err)
		os.Exit(1)
	}
}

func run(folder string, command []string) error {
	archive, err := filepath.Abs(filepath.Join(folder, asset))
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "fakerelease-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	engine, err := take(archive, "dae-engine"+exe)
	if err != nil {
		return err
	}
	said, err := start(work, engine)
	if err != nil {
		return err
	}
	version := strings.TrimSpace(strings.TrimPrefix(said, "dae-engine "))
	// Of the same length, or it would not fit where the old one stood.
	next := "9" + version[1:]
	newer := bytes.ReplaceAll(engine, []byte(version), []byte(next))
	if runtime.GOOS == "darwin" {
		// The number is under the signature without which an Apple processor does not start it.
		if newer, err = sign(work, newer); err != nil {
			return err
		}
	}

	files := map[string][]byte{}
	for v, engine := range map[string][]byte{version: engine, next: newer} {
		client := filepath.Join(work, "daedalus-cli"+exe)
		build := exec.Command("go", "build", "-trimpath", "-o", client, "-ldflags",
			"-s -w -X main.version="+v+" -X github.com/anchor-inference/daedalus-cli/internal/update.releaseKey="+record(key.Public().(ed25519.PublicKey)), "./cmd/daedalus-cli")
		build.Env, build.Stderr = append(os.Environ(), "CGO_ENABLED=0"), os.Stderr
		if err := build.Run(); err != nil {
			return fmt.Errorf("build the client: %w", err)
		}
		body, err := os.ReadFile(client)
		if err != nil {
			return err
		}
		packed, err := pack(map[string][]byte{"daedalus-cli" + exe: body, "dae-engine" + exe: engine})
		if err != nil {
			return err
		}
		sum, at := sha256.Sum256(packed), "/download/v"+v+"/"
		sums := hex.EncodeToString(sum[:]) + "  " + asset + "\n"
		files[at+asset], files[at+"SHA256SUMS"] = packed, []byte(sums)
		files[at+"SHA256SUMS.sig"] = []byte("untrusted comment: a test\n" + record(ed25519.Sign(key, []byte("daedalus-release v"+v+"\n"+sums))) + "\n")
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	go func() {
		_ = http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/latest" {
				http.Redirect(w, r, "/tag/v"+next, http.StatusFound)
			} else if body, ok := files[r.URL.Path]; ok {
				_, _ = w.Write(body)
			} else {
				http.NotFound(w, r)
			}
		}))
	}()
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "DAE_RELEASES=http://"+listener.Addr().String(), "TEST_KEY="+record(key.Public().(ed25519.PublicKey)),
		"TEST_VERSION="+version, "TEST_NEXT="+next, "TEST_ARCHIVE="+archive)
	return cmd.Run()
}

// take is one file of an archive.
func take(archive, name string) ([]byte, error) {
	if strings.HasSuffix(archive, ".zip") {
		z, err := zip.OpenReader(archive)
		if err != nil {
			return nil, err
		}
		defer z.Close()
		f, err := z.Open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return io.ReadAll(f)
	}
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	for t := tar.NewReader(z); ; {
		h, err := t.Next()
		if err != nil {
			return nil, fmt.Errorf("%s in %s: %w", name, archive, err)
		}
		if h.Name == name {
			return io.ReadAll(t)
		}
	}
}

func pack(files map[string][]byte) ([]byte, error) {
	var out bytes.Buffer
	if runtime.GOOS == "windows" {
		z := zip.NewWriter(&out)
		for name, body := range files {
			w, err := z.Create(name)
			if err != nil {
				return nil, err
			}
			if _, err := w.Write(body); err != nil {
				return nil, err
			}
		}
		err := z.Close()
		return out.Bytes(), err
	}
	g := gzip.NewWriter(&out)
	t := tar.NewWriter(g)
	for name, body := range files {
		if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := t.Write(body); err != nil {
			return nil, err
		}
	}
	err := errors.Join(t.Close(), g.Close())
	return out.Bytes(), err
}

// start is what an engine says its version is.
func start(work string, engine []byte) (string, error) {
	path := filepath.Join(work, "dae-engine"+exe)
	if err := os.WriteFile(path, engine, 0o755); err != nil {
		return "", err
	}
	out, err := exec.Command(path, "--version").Output()
	return string(out), err
}

func sign(work string, program []byte) ([]byte, error) {
	path := filepath.Join(work, "to-sign")
	if err := os.WriteFile(path, program, 0o755); err != nil {
		return nil, err
	}
	if out, err := exec.Command("codesign", "--force", "--sign", "-", path).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("codesign: %w\n%s", err, out)
	}
	return os.ReadFile(path)
}
