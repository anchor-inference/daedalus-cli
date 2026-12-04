package scripts

// install.sh against a release served on loopback. The script installs daedalus-cli from a desktop
// release only after the release's signature over its tag and SHA256SUMS verifies and the archive
// matches SHA256SUMS. These run it end to end with a key made here written into its release_keys
// line, where the project's key stands, and a release signed the way the Daedalus repository's
// desktop/sign-release.sh signs (minisign's legacy Ed25519 over the message).
//
// The script's key must stay the one the Daedalus desktop installers trust: one release, one
// signature. That check needs both repositories and lives nowhere now; a rotated key is a change to
// make here by hand.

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

const tag = "desktop-v0.23.0"

var keyID = []byte{1, 2, 3, 4, 5, 6, 7, 8}

func TestInstallScriptIsPlainASCII(t *testing.T) {
	// macOS /bin/sh (bash 3.2) folds a multibyte character after an unbraced $name into the name,
	// which the desktop installer once turned into an "unbound variable" abort on every Mac.
	body, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range bytes.Split(body, []byte("\n")) {
		for _, b := range line {
			if b > 0x7f {
				t.Errorf("non-ASCII byte on line %d", i+1)
				break
			}
		}
	}
}

func assetName(t *testing.T) string {
	system := map[string]string{"linux": "linux", "darwin": "darwin"}[runtime.GOOS]
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64"}[runtime.GOARCH]
	if system == "" || arch == "" {
		t.Skipf("install.sh has no build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	return "daedalus-cli-" + system + "-" + arch + ".tar.gz"
}

// archive is a release archive whose program is a script that names a version.
func archive(t *testing.T) []byte {
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	packed := tar.NewWriter(zipped)
	for _, f := range []struct {
		name string
		body string
		mode int64
	}{{"daedalus-cli", "#!/bin/sh\necho 'daedalus-cli 0.23.0'\n", 0o755}, {"LICENSE", "MIT\n", 0o644}} {
		if err := packed.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		packed.Write([]byte(f.body))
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
func signature(key ed25519.PrivateKey, sums []byte) []byte {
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

// release is a release folder and the API listing that names it, served on loopback.
type release struct {
	files map[string][]byte // by name, under /dl/<tag>/
	url   string
}

// serve serves a release signed by key, after change has had its way with the files: the server's
// goroutines read them, so they are settled before it starts.
func serve(t *testing.T, key ed25519.PrivateKey, change func(files map[string][]byte)) *release {
	asset := assetName(t)
	body := archive(t)
	digest := sha256.Sum256(body)
	sums := []byte(hex.EncodeToString(digest[:]) + "  " + asset + "\n" + strings.Repeat("0", 64) + "  daedalus-desktop-linux-amd64.tar.gz\n")
	r := &release{files: map[string][]byte{asset: body, "SHA256SUMS": sums, "SHA256SUMS.sig": signature(key, sums)}}
	// The newest plain tag wins over a draft, a prerelease and an older release listed first.
	listing := `[{"tag_name":"desktop-v0.22.0","draft":false,"prerelease":false},` +
		`{"tag_name":"desktop-v0.24.0","draft":true,"prerelease":false},` +
		`{"tag_name":"desktop-v0.25.0-rc1","draft":false,"prerelease":true},` +
		`{"tag_name":"` + tag + `","draft":false,"prerelease":false,"author":{"login":"someone"}}]`
	if change != nil {
		change(r.files)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/releases" {
			w.Write([]byte(listing))
			return
		}
		if body, ok := r.files[strings.TrimPrefix(req.URL.Path, "/dl/"+tag+"/")]; ok {
			w.Write(body)
			return
		}
		http.NotFound(w, req)
	}))
	t.Cleanup(server.Close)
	r.url = server.URL
	return r
}

type outcome struct {
	err            error
	stdout, stderr string
	bin            string
}

// install runs install.sh with its release_keys line holding the given key in place of the
// project's, exactly where the project's is written.
func install(t *testing.T, r *release, key ed25519.PrivateKey) outcome {
	for _, tool := range []string{"sh", "curl", "openssl", "tar", "awk", "od", "dd"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("the installer needs %s", tool)
		}
	}
	// The Ed25519 check needs OpenSSL 3; macOS ships LibreSSL under the same name, which the script
	// refuses to verify with, so there these would test the refusal and not the release.
	if version, _ := exec.Command("openssl", "version").Output(); !strings.HasPrefix(string(version), "OpenSSL 3") {
		t.Skipf("the installer needs OpenSSL 3, and openssl here is %q", strings.TrimSpace(string(version)))
	}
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
	filled := line.ReplaceAllLiteral(body, []byte("\nrelease_keys=\""+publicLine(key)+"\"\n"))
	if err := os.WriteFile(script, filled, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script)
	for _, entry := range os.Environ() {
		if !strings.Contains(strings.ToLower(strings.SplitN(entry, "=", 2)[0]), "proxy") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	bin := filepath.Join(dir, "bin")
	cmd.Env = append(cmd.Env, "PREFIX="+bin, "HOME="+dir, "NO_PROXY=*",
		"DAEDALUS_RELEASES_API="+r.url+"/api", "DAEDALUS_DOWNLOAD_BASE="+r.url+"/dl")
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

func TestInstallsTheNewestSignedReleaseUnderBothNames(t *testing.T) {
	key := newKey(t)
	done := install(t, serve(t, key, nil), key)
	if done.err != nil {
		t.Fatalf("%v\n%s", done.err, done.stderr)
	}
	if !strings.Contains(done.stdout, "for "+tag) || !strings.Contains(done.stdout, "Checksum matches.") {
		t.Fatalf("install.sh said:\n%s", done.stdout)
	}
	if link, err := os.Readlink(filepath.Join(done.bin, "dae")); err != nil || link != "daedalus-cli" {
		t.Fatalf("dae links to %q (%v), not daedalus-cli", link, err)
	}
	said, err := exec.Command(filepath.Join(done.bin, "dae"), "version").Output()
	if err != nil || strings.TrimSpace(string(said)) != "daedalus-cli 0.23.0" {
		t.Fatalf("dae version said %q (%v)", said, err)
	}
}

func TestAnArchiveThatDoesNotMatchItsChecksumIsNotInstalled(t *testing.T) {
	key := newKey(t)
	asset := assetName(t)
	r := serve(t, key, func(files map[string][]byte) { files[asset] = append(files[asset], 'x') })
	install(t, r, key).refused(t, "does not match its checksum")
}

func TestAReleaseSignedByAnotherKeyIsRefused(t *testing.T) {
	install(t, serve(t, newKey(t), nil), newKey(t)).refused(t, "does not verify")
}

func TestChecksumsChangedAfterSigningAreRefused(t *testing.T) {
	key := newKey(t)
	r := serve(t, key, func(files map[string][]byte) {
		files["SHA256SUMS"] = bytes.Replace(files["SHA256SUMS"], []byte(strings.Repeat("0", 64)), []byte(strings.Repeat("1", 64)), 1)
	})
	install(t, r, key).refused(t, "does not verify")
}

func TestAnUnsignedReleaseIsRefused(t *testing.T) {
	key := newKey(t)
	r := serve(t, key, func(files map[string][]byte) { delete(files, "SHA256SUMS.sig") })
	install(t, r, key).refused(t, "only installs signed releases")
}
