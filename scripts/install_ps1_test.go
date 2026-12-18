package scripts

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestMain lets this test binary be the programs of a release: a Windows program cannot be a script.
// Under one of their names it says the version written behind its own end, or, with --wait, runs until
// its stdin closes.
func TestMain(m *testing.M) {
	self, _ := os.Executable()
	says, ok := map[string]string{"dae.exe": "dae", "daedalus-cli.exe": "dae", "dae-engine.exe": "dae-engine"}[filepath.Base(self)]
	if !ok {
		os.Exit(m.Run())
	}
	if len(os.Args) > 1 && os.Args[1] == "--wait" {
		os.Stdout.WriteString("running\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	body, _ := os.ReadFile(self)
	os.Stdout.WriteString(says + " " + string(body[bytes.LastIndex(body, mark)+len(mark):]) + "\n")
	os.Exit(0)
}

var mark = []byte("the version is: ")

func windowsRelease(t *testing.T, key ed25519.PrivateKey, client, engine string) files {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for name, version := range map[string]string{"daedalus-cli.exe": client, "dae-engine.exe": engine} {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		h.SetMode(0o755)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range [][]byte{program, mark, []byte(version)} {
			if _, err := w.Write(part); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	asset := "daedalus-cli-windows-" + runtime.GOARCH + ".zip"
	sum := sha256.Sum256(out.Bytes())
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")
	return files{asset: out.Bytes(), "SHA256SUMS": sums, "SHA256SUMS.sig": signature(key, tag, sums)}
}

// TestInstallPS1 runs install.ps1 in the PowerShell of Windows, or where there is none in pwsh, which
// runs all of it but the change of the user's PATH.
func TestInstallPS1(t *testing.T) {
	shell := "powershell"
	if runtime.GOOS != "windows" {
		shell = "pwsh"
	}
	if _, err := exec.LookPath(shell); err != nil {
		t.Skip(err)
	}
	body, err := os.ReadFile("install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	// On Windows the folder is the real one of the user: the system names it, not a variable.
	home := t.TempDir()
	dest := filepath.Join(home, ".local", "share", "Programs", "daedalus-cli")
	if runtime.GOOS == "windows" {
		if os.Getenv("CI") == "" {
			t.Skip("it would replace the dae of who runs this")
		}
		dest = filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "daedalus-cli")
		t.Cleanup(func() { _ = os.RemoveAll(dest) })
	}
	key := newKey(t)
	script := filepath.Join(home, "install.ps1")
	keys := regexp.MustCompile(`(?m)^\$ReleaseKeys = .*$`).ReplaceAllLiteral(body, []byte("$ReleaseKeys = @('"+publicLine(key)+"')"))
	if err := os.WriteFile(script, keys, 0o600); err != nil {
		t.Fatal(err)
	}
	install := func(release files, args ...string) (string, error) {
		cmd := exec.Command(shell, append([]string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}, args...)...)
		cmd.Env = append(os.Environ(), "DAE_RELEASES="+serve(t, release), "NO_PROXY=*")
		if runtime.GOOS != "windows" {
			if err := os.MkdirAll(filepath.Join(home, ".local", "share"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd.Env = append(cmd.Env, "HOME="+home, "XDG_DATA_HOME=")
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	installed := func(version string) {
		t.Helper()
		for name, says := range map[string]string{"dae.exe": "dae ", "daedalus-cli.exe": "dae ", "dae-engine.exe": "dae-engine "} {
			if said, err := exec.Command(filepath.Join(dest, name)).Output(); err != nil || strings.TrimSpace(string(said)) != says+version {
				t.Fatalf("%s said %q (%v)", name, said, err)
			}
		}
	}

	if out, err := install(windowsRelease(t, key, "0.25.9", "0.25.9")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	installed("0.25.9")

	refuse := func(release files, says string) {
		t.Helper()
		if out, err := install(release); err == nil || !strings.Contains(out, says) {
			t.Fatalf("%v, want %q in\n%s", err, says, out)
		}
		installed("0.25.9")
	}
	refuse(windowsRelease(t, newKey(t), "0.26.0", "0.26.0"), "is not the project's signature")
	refuse(windowsRelease(t, key, "0.26.0", "0.25.0"), "different versions")
	refuse(nil, "ound no release")
	changed := windowsRelease(t, key, "0.26.0", "0.26.0")
	for name := range changed {
		if strings.HasSuffix(name, ".zip") {
			changed[name] = append(changed[name], 'x')
		}
	}
	refuse(changed, "does not match its checksum")

	// Over programs that run, which Windows neither deletes nor overwrites.
	running := exec.Command(filepath.Join(dest, "dae.exe"), "--wait")
	in, _ := running.StdinPipe()
	out, _ := running.StdoutPipe()
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(out, make([]byte, len("running\n"))); err != nil {
		t.Fatal(err)
	}
	if out, err := install(windowsRelease(t, key, "0.26.0", "0.26.0"), "-Tag", tag); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	installed("0.26.0")
	_ = in.Close()
	if err := running.Wait(); err != nil {
		t.Fatal(err)
	}
}
