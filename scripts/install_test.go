package scripts

// install.sh against a release served on loopback: it installs only what the project's key signed and
// SHA256SUMS lists. These run it end to end with a key made here written into its release_keys line,
// where the project's key stands, and a release signed the way scripts/sign-release.sh signs
// (minisign's legacy Ed25519 over the message), with both programs that can check a signature.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

const tag = "v0.26.0"

var keyID = []byte{1, 2, 3, 4, 5, 6, 7, 8}

func TestInstallScriptsArePlainASCII(t *testing.T) {
	// macOS /bin/sh (bash 3.2) folds a multibyte character after an unbraced $name into the name,
	// which once turned into an "unbound variable" abort on every Mac; Windows PowerShell 5.1 reads a
	// script without a byte order mark in the machine's own code page.
	for _, name := range []string{"install.sh", "install.ps1"} {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range bytes.Split(body, []byte("\n")) {
			if bytes.ContainsFunc(line, func(r rune) bool { return r > 0x7f }) {
				t.Errorf("%s: a byte that is not ASCII on line %d", name, i+1)
			}
		}
	}
}

// TestTheKeyIsTheClients keeps the two places that trust a key from drifting apart: a release one of
// them refuses cannot be installed by the one and updated to by the other.
func TestTheKeyIsTheClients(t *testing.T) {
	key := func(path, pattern string) string {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(pattern).FindSubmatch(body)
		if m == nil {
			t.Fatalf("no release key in %s", path)
		}
		return string(m[1])
	}
	want := key("install.sh", `(?m)^release_keys="([^"]+)"$`)
	if got := key("install.ps1", `(?m)^\$ReleaseKeys = @\('([^']+)'\)`); got != want {
		t.Errorf("install.ps1 trusts %s", got)
	}
	if got := key("../internal/update/release.go", `(?m)^var releaseKey = "([^"]+)"$`); got != want {
		t.Errorf("dae update trusts %s", got)
	}
}

func assetName(t *testing.T) string {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("install.sh is for Linux and macOS")
	}
	return "daedalus-cli-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
}

// archive is a release archive whose programs are scripts that name their versions.
func archive(t *testing.T, client, engine string) []byte {
	t.Helper()
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	packed := tar.NewWriter(zipped)
	for _, f := range []struct{ name, body string }{
		{"daedalus-cli", "#!/bin/sh\necho 'dae " + client + "'\n"}, {"dae-engine", "#!/bin/sh\necho 'dae-engine " + engine + "'\n"}, {"LICENSE", "MIT\n"},
	} {
		if err := packed.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = packed.Write([]byte(f.body))
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func publicLine(key ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), keyID...), key.Public().(ed25519.PublicKey)...))
}

// signature is SHA256SUMS.sig as `minisign -S -l` writes it over the message a release is signed with.
func signature(key ed25519.PrivateKey, tag string, sums []byte) []byte {
	message := append([]byte("daedalus-release "+tag+"\n"), sums...)
	body := base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), keyID...), ed25519.Sign(key, message)...))
	return []byte(fmt.Sprintf("untrusted comment: signature from a test key\n%s\ntrusted comment: daedalus-release %s\nAAAA\n", body, tag))
}

func newKey(t *testing.T) ed25519.PrivateKey {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

type files = map[string][]byte

// release is the files of a release signed by key, around one archive.
func release(t *testing.T, key ed25519.PrivateKey, body []byte) files {
	asset := assetName(t)
	digest := sha256.Sum256(body)
	sums := []byte(hex.EncodeToString(digest[:]) + "  " + asset + "\n" + strings.Repeat("0", 64) + "  daedalus-cli-other-system.tar.gz\n")
	return files{asset: body, "SHA256SUMS": sums, "SHA256SUMS.sig": signature(key, tag, sums)}
}

// serve answers as GitHub does: `latest` redirects to the page of the newest release.
func serve(t *testing.T, release files) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/latest" && release != nil {
			http.Redirect(w, req, "/tag/"+tag, http.StatusFound)
			return
		}
		if body, ok := release[strings.TrimPrefix(req.URL.Path, "/download/"+tag+"/")]; ok {
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, req)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

type outcome struct {
	err            error
	stdout, stderr string
	bin            string
}

// checkers are the PATHs that leave install.sh one of its two ways to check a signature.
func checkers(t *testing.T) map[string]string {
	found := map[string]string{}
	if version, _ := exec.Command("openssl", "version").Output(); strings.HasPrefix(string(version), "OpenSSL 3") {
		found["openssl"] = os.Getenv("PATH")
	}
	if exec.Command("perl", "-MMath::BigInt", "-MDigest::SHA", "-e", "1").Run() == nil {
		// What macOS has under the name, which cannot check Ed25519.
		old := t.TempDir()
		if err := os.WriteFile(filepath.Join(old, "openssl"), []byte("#!/bin/sh\necho 'LibreSSL 3.3.6'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		found["perl"] = old + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	if len(found) == 0 {
		t.Skip("the installer needs OpenSSL 3 or Perl")
	}
	return found
}

// install runs install.sh with its release_keys line holding the given key in place of the project's,
// exactly where the project's is written.
func install(t *testing.T, url string, key ed25519.PrivateKey, path string, args ...string) outcome {
	t.Helper()
	body, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`\nrelease_keys="[^"\n]*"\n`)
	if len(line.FindAllIndex(body, -1)) != 1 {
		t.Fatal("install.sh has no single release_keys line to fill")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(script, line.ReplaceAllLiteral(body, []byte("\nrelease_keys=\""+publicLine(key)+"\"\n")), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	bin := filepath.Join(dir, "bin")
	cmd.Env = append(os.Environ(), "PATH="+path, "PREFIX="+bin, "HOME="+dir, "NO_PROXY=*", "no_proxy=*", "DAE_RELEASES="+url)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	return outcome{err: err, stdout: stdout.String(), stderr: stderr.String(), bin: bin}
}

func (o outcome) refused(t *testing.T, says string) {
	t.Helper()
	if o.err == nil {
		t.Fatalf("install.sh exited 0:\n%s", o.stdout)
	}
	if !strings.Contains(o.stderr, says) {
		t.Fatalf("install.sh did not say %q:\n%s", says, o.stderr)
	}
	if _, err := os.Stat(o.bin); err == nil {
		t.Fatal("install.sh refused and still installed")
	}
}

func (o outcome) installed(t *testing.T, version string) {
	t.Helper()
	if o.err != nil {
		t.Fatalf("%v\n%s", o.err, o.stderr)
	}
	if link, err := os.Readlink(filepath.Join(o.bin, "dae")); err != nil || link != "daedalus-cli" {
		t.Fatalf("dae links to %q (%v), not daedalus-cli", link, err)
	}
	for _, name := range []string{"dae", "dae-engine"} {
		if said, err := exec.Command(filepath.Join(o.bin, name)).Output(); err != nil || strings.TrimSpace(string(said)) != name+" "+version {
			t.Fatalf("%s said %q (%v)", name, said, err)
		}
	}
}

func TestInstallsTheNewestSignedRelease(t *testing.T) {
	assetName(t)
	for with, path := range checkers(t) {
		t.Run(with, func(t *testing.T) {
			key := newKey(t)
			whole := release(t, key, archive(t, "0.26.0", "0.26.0"))
			install(t, serve(t, whole), key, path).installed(t, "0.26.0")
			install(t, serve(t, whole), key, path, "--tag", tag).installed(t, "0.26.0")

			install(t, serve(t, whole), newKey(t), path).refused(t, "is not the project's signature")

			other := release(t, key, archive(t, "0.26.0", "0.26.0"))
			other["SHA256SUMS"] = bytes.Replace(other["SHA256SUMS"], []byte("00000"), []byte("11111"), 1)
			install(t, serve(t, other), key, path).refused(t, "is not the project's signature")

			// An old release, rightly signed, offered as this one.
			old := release(t, key, archive(t, "0.26.0", "0.26.0"))
			old["SHA256SUMS.sig"] = signature(key, "v0.25.0", old["SHA256SUMS"])
			install(t, serve(t, old), key, path).refused(t, "is not the project's signature")
		})
	}
}

func TestABrokenReleaseIsRefused(t *testing.T) {
	asset := assetName(t)
	for _, path := range checkers(t) {
		key := newKey(t)
		good := func() files { return release(t, key, archive(t, "0.26.0", "0.26.0")) }

		changed := good()
		changed[asset] = append(changed[asset], 'x')
		install(t, serve(t, changed), key, path).refused(t, "does not match its checksum")

		unsigned := good()
		delete(unsigned, "SHA256SUMS.sig")
		install(t, serve(t, unsigned), key, path).refused(t, "has no SHA256SUMS.sig")

		install(t, serve(t, release(t, key, archive(t, "0.26.0", "0.25.0"))), key, path).refused(t, "different versions")
		install(t, serve(t, nil), key, path).refused(t, "found no release")
		install(t, serve(t, good()), key, path, "--tag", "main").refused(t, "is not a tag")
		return
	}
}

func TestInstallsAnArchiveOrAFolder(t *testing.T) {
	assetName(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "local.tar.gz")
	if err := os.WriteFile(file, archive(t, "0.26.0", "0.26.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, path := newKey(t), os.Getenv("PATH")
	install(t, "", key, path, file).installed(t, "0.26.0")
	if out, err := exec.Command("tar", "-xzf", file, "-C", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	install(t, "", key, path, dir).installed(t, "0.26.0")
	if err := os.Remove(filepath.Join(dir, "dae-engine")); err != nil {
		t.Fatal(err)
	}
	install(t, "", key, path, dir).refused(t, "does not hold both")
}
