package scripts

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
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

// powerShell is the one of Windows, or where there is none pwsh, which runs all of install.ps1 but the
// change of the user's PATH.
func powerShell(t *testing.T) string {
	t.Helper()
	shell := "powershell"
	if runtime.GOOS != "windows" {
		shell = "pwsh"
	}
	if _, err := exec.LookPath(shell); err != nil {
		t.Skip(err)
	}
	return shell
}

// TestPowerShellChecksSignatures runs the check of install.ps1 over the vectors of the RFC, over random
// signatures, right and changed, and over another form of a right one.
func TestPowerShellChecksSignatures(t *testing.T) {
	shells := []string{powerShell(t)}
	if _, err := exec.LookPath("pwsh"); err == nil && shells[0] != "pwsh" {
		shells = append(shells, "pwsh")
	}
	body, err := os.ReadFile("install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	part := regexp.MustCompile(`(?ms)^function Add-Points\(.*?^\}$.*?^function Test-Ed25519\(.*?^\}$`).Find(body)
	if part == nil {
		t.Fatal("install.ps1 has no Test-Ed25519")
	}

	var cases []string
	var want []bool
	add := func(valid bool, key, message, sig []byte) {
		t.Helper()
		if ed25519.Verify(key, message, sig) != valid {
			t.Fatal("the case is wrong")
		}
		cases, want = append(cases, fmt.Sprintf("%x,%x,%x", key, message, sig)), append(want, valid)
	}
	vectors, err := os.ReadFile("testdata/rfc8032.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(vectors)), "\n")[1:] {
		var parts [3][]byte
		for i, f := range strings.Fields(line) {
			parts[i], _ = hex.DecodeString(strings.Trim(f, "-"))
		}
		add(true, parts[0], parts[1], parts[2])
		add(false, parts[0], append(parts[1], 0), parts[2])
	}
	for i := range 12 {
		key, message := newKey(t), bytes.Repeat([]byte{byte(i)}, 20*i+1)
		public, sig := key.Public().(ed25519.PublicKey), ed25519.Sign(key, message)
		add(true, public, message, sig)
		for _, at := range []int{i, 32 + i} {
			changed := bytes.Clone(sig)
			changed[at] ^= 1 << (i % 8)
			add(false, public, message, changed)
		}
		add(false, newKey(t).Public().(ed25519.PublicKey), message, sig)
		add(false, public, message, append(bytes.Clone(sig[:32]), scalar(new(big.Int).Add(number(sig[32:]), order))...))
		add(true, public, message, identity(key, neutral(1, 0, 0), message))
		add(false, public, message, identity(key, neutral(0xee, 0xff, 0x7f), message))
		add(false, public, message, identity(key, neutral(1, 0, 0x80), message))
	}

	dir := t.TempDir()
	list, script := filepath.Join(dir, "cases"), filepath.Join(dir, "check.ps1")
	text := string(part) + `
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 3
function Read-Hex([string]$text) {
    $out = [byte[]]::new($text.Length / 2)
    for ($i = 0; $i -lt $out.Length; $i++) { $out[$i] = [Convert]::ToByte($text.Substring(2 * $i, 2), 16) }
    return , $out
}
foreach ($line in [IO.File]::ReadAllLines($args[0])) {
    $parts = $line.Split(',')
    Write-Output "$(Test-Ed25519 (Read-Hex $parts[0]) (Read-Hex $parts[1]) (Read-Hex $parts[2]))"
}
`
	for path, body := range map[string]string{list: strings.Join(cases, "\n"), script: text} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, shell := range shells {
		t.Run(shell, func(t *testing.T) {
			began := time.Now()
			out, err := exec.Command(shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script, list).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			t.Logf("%s for one", (time.Since(began) / time.Duration(len(cases))).Round(time.Millisecond))
			said := strings.Fields(string(out))
			if len(said) != len(want) {
				t.Fatalf("%d answers to %d cases:\n%s", len(said), len(want), out)
			}
			for i, v := range want {
				if said[i] != map[bool]string{true: "True", false: "False"}[v] {
					t.Errorf("%s, want %v: %s", said[i], v, cases[i])
				}
			}
		})
	}
}

// userPath is the user's PATH as the registry has it, its type with it.
func userPath(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("reg", "query", `HKCU\Environment`, "/v", "Path").Output()
	if err != nil {
		return ""
	}
	_, value, _ := strings.Cut(string(out), "    Path    ")
	return strings.TrimRight(value, "\r\n")
}

func TestInstallPS1(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("the script is for Windows; on Linux PowerShell at least has a folder for programs, here it has another")
	}
	shell := powerShell(t)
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
		if kind, value, ok := strings.Cut(userPath(t), "    "); ok {
			t.Cleanup(func() {
				_ = exec.Command("reg", "add", `HKCU\Environment`, "/v", "Path", "/t", kind, "/d", value, "/f").Run()
			})
		}
		// A PATH as installers write it, whose variable must stay one.
		if out, err := exec.Command("reg", "add", `HKCU\Environment`, "/v", "Path", "/t", "REG_EXPAND_SZ", "/d", `%USERPROFILE%\its own;C:\other`, "/f").CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	key := newKey(t)
	script := filepath.Join(home, "install.ps1")
	keys := regexp.MustCompile(`(?m)^\$ReleaseKeys = .*$`).ReplaceAllLiteral(body, []byte("$ReleaseKeys = @('"+publicLine(key)+"')"))
	if err := os.WriteFile(script, keys, 0o600); err != nil {
		t.Fatal(err)
	}
	install := func(release files, args ...string) (string, error) {
		cmd := exec.Command(shell, append([]string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}, args...)...)
		cmd.Env = append(os.Environ(), "DAE_RELEASES="+serve(t, release), "NO_PROXY=*", "GITHUB_PATH="+filepath.Join(home, "github-path"))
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
	before := `REG_EXPAND_SZ    %USERPROFILE%\its own;C:\other`
	if runtime.GOOS == "windows" {
		if got := userPath(t); got != before+";"+dest {
			t.Errorf("the user's PATH is %s", got)
		}
		// What Explorer gives to a terminal it starts.
		terminal := exec.Command(shell, "-NoProfile", "-Command",
			"$env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User'); dae --version")
		terminal.Dir = home
		if out, err := terminal.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "dae 0.25.9" {
			t.Errorf("a new terminal: %v\n%s", err, out)
		}
	}

	refuse := func(release files, says string) {
		t.Helper()
		if out, err := install(release); err == nil || !strings.Contains(out, says) {
			t.Fatalf("%v, want %q in\n%s", err, says, out)
		}
		installed("0.25.9")
	}
	refuse(windowsRelease(t, newKey(t), "0.26.0", "0.26.0"), "is not the project's signature")
	for name, change := range map[string]func(files){
		"signature": func(f files) { f["SHA256SUMS.sig"] = signature(key, "v0.25.0", f["SHA256SUMS"]) },
		"message":   func(f files) { f["SHA256SUMS"] = append(f["SHA256SUMS"], '\n') },
		"empty":     func(f files) { f["SHA256SUMS.sig"] = nil },
		"base64":    func(f files) { f["SHA256SUMS.sig"] = []byte("untrusted comment: a test\n?\n") },
	} {
		t.Log(name)
		release := windowsRelease(t, key, "0.26.0", "0.26.0")
		change(release)
		refuse(release, "is not the project's signature")
	}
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
	if runtime.GOOS == "windows" {
		if got := userPath(t); got != before+";"+dest {
			t.Errorf("after the second time the user's PATH is %s", got)
		}
		if out, err := install(nil, "-Uninstall"); err == nil || !strings.Contains(out, "dae is running") {
			t.Errorf("%v\n%s", err, out)
		}
		installed("0.26.0")
	}
	_ = in.Close()
	if err := running.Wait(); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(filepath.Join(home, "github-path")); err != nil || string(list) != dest+"\n" {
		t.Errorf("%q, %v", list, err)
	}

	if out, err := install(nil, "-Uninstall"); err != nil || !strings.Contains(out, "Removed dae from") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Error("the folder is still there")
	}
	if runtime.GOOS == "windows" {
		if got := userPath(t); got != before {
			t.Errorf("after uninstalling the user's PATH is %s", got)
		}
	}
	if out, err := install(windowsRelease(t, key, "0.26.0", "0.26.0"), "-NoModifyPath"); err != nil || !strings.Contains(out, "PATH was left alone") {
		t.Fatalf("%v\n%s", err, out)
	}
	if runtime.GOOS == "windows" {
		if got := userPath(t); got != before {
			t.Errorf("with -NoModifyPath the user's PATH is %s", got)
		}
	}
}
