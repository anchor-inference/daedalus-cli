package scripts

// The check of a signature in install.sh, which awk does: against the vectors of RFC 8032, against
// crypto/ed25519 over random ones, and against everything that must not pass. It runs with every awk
// there is here under a name of its own, for they differ: mawk is Debian's, gawk Fedora's and Arch's,
// busybox Alpine's, and original-awk is how Debian calls the one of macOS.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// order is that of the base point, L in the RFC.
var order, _ = new(big.Int).SetString("7237005577332262213973186563042994240857116359379907606001950938285454250989", 10)

func reversed(b []byte) []byte {
	out := make([]byte, len(b))
	for i, v := range b {
		out[len(b)-1-i] = v
	}
	return out
}

func number(b []byte) *big.Int { return new(big.Int).SetBytes(reversed(b)) }

func scalar(n *big.Int) []byte { return reversed(n.FillBytes(make([]byte, 32))) }

// awks are folders that hold nothing but a name awk for each one there is.
func awks(t *testing.T) map[string]string {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for Linux and macOS")
	}
	found, seen := map[string]string{}, map[string]bool{}
	for _, name := range []string{"gawk", "mawk", "original-awk", "busybox", "awk"} {
		at, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		// awk itself is mostly one of the others.
		if program, err := filepath.EvalSymlinks(at); err != nil || seen[program] {
			continue
		} else {
			seen[program] = true
		}
		dir := t.TempDir()
		body := "#!/bin/sh\nexec " + at + " \"$@\"\n"
		if program, _ := filepath.EvalSymlinks(at); filepath.Base(program) == "busybox" {
			body = "#!/bin/sh\nexec " + at + " awk \"$@\"\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "awk"), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		found[name] = dir
	}
	if len(found) == 0 {
		t.Fatal("there is no awk")
	}
	return found
}

// checker is the part of install.sh that checks one signature, as a script of its own. It says whether
// the 64 bytes are a signature of the message by the key.
func checker(t *testing.T, awk string) func(key, message, sig []byte) bool {
	t.Helper()
	body, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	part := regexp.MustCompile(`(?ms)^if have sha256sum; then$.*?^verify\(\) \{$.*?^\}$`).Find(body)
	if part == nil {
		t.Fatal("install.sh has no verify")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "verify.sh")
	text := "set -eu\nwork=$1\nhave() { command -v \"$1\" >/dev/null 2>&1; }\n" + string(part) + "\nif verify \"$2\"; then echo yes; else echo no; fi\n"
	if err := os.WriteFile(script, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	record := func(b []byte) string {
		return base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), keyID...), b...))
	}
	return func(key, message, sig []byte) bool {
		t.Helper()
		for name, b := range map[string][]byte{"message": message, "sig.b64": []byte(record(sig))} {
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("sh", script, dir, record(key))
		cmd.Env = append(os.Environ(), "PATH="+awk+string(os.PathListSeparator)+os.Getenv("PATH"))
		var problems bytes.Buffer
		cmd.Stderr = &problems
		out, err := cmd.Output()
		said := strings.TrimSpace(string(out))
		if err != nil || said != "yes" && said != "no" || problems.Len() > 0 {
			t.Fatalf("%v: %q %s", err, said, &problems)
		}
		return said == "yes"
	}
}

func TestTheVectorsOfTheRFC(t *testing.T) {
	body, err := os.ReadFile("testdata/rfc8032.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, awk := range awks(t) {
		t.Run(name, func(t *testing.T) {
			valid, count := checker(t, awk), 0
			for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
				if strings.HasPrefix(line, "#") {
					continue
				}
				var parts [3][]byte
				for i, f := range strings.Fields(line) {
					if parts[i], err = hex.DecodeString(strings.Trim(f, "-")); err != nil {
						t.Fatal(err)
					}
				}
				count++
				if !ed25519.Verify(parts[0], parts[1], parts[2]) {
					t.Fatalf("vector %d is written down wrong", count)
				}
				if !valid(parts[0], parts[1], parts[2]) {
					t.Errorf("vector %d is refused", count)
				}
				if valid(parts[0], append(parts[1], 0), parts[2]) {
					t.Errorf("vector %d passes for another message", count)
				}
			}
			if count != 5 {
				t.Errorf("%d vectors", count)
			}
		})
	}
}

// TestTheSameAsGo takes DAE_TEST_SIGNATURES random signatures, or a few: each costs a process or ten.
func TestTheSameAsGo(t *testing.T) {
	count := 5
	if v := os.Getenv("DAE_TEST_SIGNATURES"); v != "" {
		var err error
		if count, err = strconv.Atoi(v); err != nil {
			t.Fatal(err)
		}
	}
	random := func(n int) []byte {
		b := make([]byte, n)
		_, _ = rand.Read(b)
		return b
	}
	for name, awk := range awks(t) {
		t.Run(name, func(t *testing.T) {
			valid := checker(t, awk)
			for i := range count {
				key := newKey(t)
				public, message := key.Public().(ed25519.PublicKey), random(i%300)
				good := ed25519.Sign(key, message)
				// One changed in turn with each right one: a bit of R or of S, the message, the key, the
				// scalar written another way.
				k, m, s := []byte(public), message, bytes.Clone(good)
				switch at := random(1)[0]; i % 5 {
				case 0:
					s[at%32] ^= 1 << (at % 8)
				case 1:
					s[32+at%32] ^= 1 << (at % 8)
				case 2:
					m = append(bytes.Clone(m), at)
				case 3:
					k = newKey(t).Public().(ed25519.PublicKey)
				case 4:
					copy(s[32:], scalar(new(big.Int).Add(number(s[32:]), order)))
				}
				for what, c := range map[string][3][]byte{"right": {public, message, good}, "changed": {k, m, s}} {
					if want, got := ed25519.Verify(c[0], c[1], c[2]), valid(c[0], c[1], c[2]); got != want || want != (what == "right") {
						t.Fatalf("the %s signature: %v, Go says %v\nkey %x\nmessage %x\nsignature %x", what, got, want, c[0], c[1], c[2])
					}
				}
			}
		})
	}
}

// identity is a signature whose R is the neutral point, in the given bytes. Who has the key can make
// one for any R, so the equation holds and only the form of R is at fault.
func identity(key ed25519.PrivateKey, r, message []byte) []byte {
	secret := sha512.Sum512(key.Seed())
	a := secret[:32]
	a[0] &= 248
	a[31] = a[31]&127 | 64
	h := sha512.Sum512(append(append(bytes.Clone(r), key.Public().(ed25519.PublicKey)...), message...))
	s := new(big.Int).Mul(number(h[:]), number(a))
	return append(bytes.Clone(r), scalar(s.Mod(s, order))...)
}

func neutral(first, middle, last byte) []byte {
	r := bytes.Repeat([]byte{middle}, 32)
	r[0], r[31] = first, last
	return r
}

func TestAnotherFormOfTheSameSignatureIsRefused(t *testing.T) {
	key, message := newKey(t), []byte("a message")
	public := key.Public().(ed25519.PublicKey)
	for name, awk := range awks(t) {
		t.Run(name, func(t *testing.T) {
			valid := checker(t, awk)
			if !valid(public, message, identity(key, neutral(1, 0, 0), message)) {
				t.Error("the neutral point itself is refused, so the others prove nothing")
			}
			// y as 1 + p, and x = 0 called odd.
			if valid(public, message, identity(key, neutral(0xee, 0xff, 0x7f), message)) {
				t.Error("R is not the one way to write its point")
			}
			if valid(public, message, identity(key, neutral(1, 0, 0x80), message)) {
				t.Error("R has the sign of a number that has none")
			}
		})
	}
}

// TestNothingIsInstalledWithoutASignature runs the whole installer over every kind of wrong one.
func TestNothingIsInstalledWithoutASignature(t *testing.T) {
	asset := assetName(t)
	key, path := newKey(t), os.Getenv("PATH")
	whole := release(t, key, archive(t, "0.26.0", "0.26.0"))
	message := append([]byte("daedalus-release "+tag+"\n"), whole["SHA256SUMS"]...)
	good := ed25519.Sign(key, message)
	signed := func(prefix string, sig []byte) []byte {
		return []byte("untrusted comment: a test\n" + base64.StdEncoding.EncodeToString(append(append([]byte(prefix), keyID...), sig...)) + "\n")
	}
	flipped := func(at int) []byte {
		s := bytes.Clone(good)
		s[at] ^= 1
		return signed("Ed", s)
	}
	with := func(name string, body []byte) files {
		f := files{asset: whole[asset], "SHA256SUMS": whole["SHA256SUMS"], "SHA256SUMS.sig": whole["SHA256SUMS.sig"]}
		f[name] = body
		return f
	}
	install(t, serve(t, with("SHA256SUMS.sig", signed("Ed", good))), key, path).installed(t, "0.26.0")
	for name, sig := range map[string][]byte{
		"a bit of R":         flipped(3),
		"a bit of S":         flipped(40),
		"S and the order":    signed("Ed", append(bytes.Clone(good[:32]), scalar(new(big.Int).Add(number(good[32:]), order))...)),
		"R not canonical":    signed("Ed", identity(key, neutral(0xee, 0xff, 0x7f), message)),
		"a byte too few":     signed("Ed", good[:63]),
		"a byte too many":    signed("Ed", append(bytes.Clone(good), 0)),
		"half of it":         signed("Ed", good[:32]),
		"twice":              signed("Ed", append(bytes.Clone(good), good...)),
		"another algorithm":  signed("ED", good),
		"all zeros":          signed("Ed", make([]byte, 64)),
		"an empty file":      {},
		"only a comment":     []byte("untrusted comment: a test\n"),
		"not base64":         []byte("untrusted comment: a test\n" + strings.Repeat("?", 99) + "=\n"),
		"the word":           []byte("valid\n"),
		"an old tag":         signature(key, "v0.25.0", whole["SHA256SUMS"]),
		"of another message": signature(key, tag, append([]byte("x"), whole["SHA256SUMS"]...)),
	} {
		t.Run(name, func(t *testing.T) {
			install(t, serve(t, with("SHA256SUMS.sig", sig)), key, path).refused(t, "is not the project's signature")
		})
	}
	t.Run("a bit of the message", func(t *testing.T) {
		sums := bytes.Clone(whole["SHA256SUMS"])
		sums[0] ^= 1
		install(t, serve(t, with("SHA256SUMS", sums)), key, path).refused(t, "is not the project's signature")
	})
	t.Run("another key", func(t *testing.T) {
		install(t, serve(t, whole), newKey(t), path).refused(t, "is not the project's signature")
	})
}

// TestAnAwkThatFailsIsNotAYes: the signature is right in all of these, and the awk is not.
func TestAnAwkThatFailsIsNotAYes(t *testing.T) {
	assetName(t)
	real, err := exec.LookPath("awk")
	if err != nil {
		t.Fatal(err)
	}
	key := newKey(t)
	url := serve(t, release(t, key, archive(t, "0.26.0", "0.26.0")))
	// The call that decides is the only one that is given the hash.
	last := "#!/bin/sh\ncase \"$*\" in *hash=*) %s ;; esac\nexec " + real + " \"$@\"\n"
	for name, body := range map[string]string{
		"says nothing":               strings.ReplaceAll(last, "%s", "exit 0"),
		"fails after the word":       strings.ReplaceAll(last, "%s", "echo valid; exit 1"),
		"crashes after the word":     strings.ReplaceAll(last, "%s", "echo valid; kill -9 $$"),
		"complains and calls it 0":   strings.ReplaceAll(last, "%s", "echo 'awk: syntax error'; exit 0"),
		"the word and then some":     strings.ReplaceAll(last, "%s", "echo valid; echo not"),
		"always fails":               "#!/bin/sh\nexit 2\n",
		"always says the word":       "#!/bin/sh\necho valid\n",
		"says the word, reading all": "#!/bin/sh\ncat >/dev/null\necho valid\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "awk"), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			install(t, url, key, dir+string(os.PathListSeparator)+os.Getenv("PATH")).refused(t, "is not the project's signature")
		})
	}
	t.Run("missing", func(t *testing.T) {
		install(t, url, key, only(t, "curl")).refused(t, "awk is needed")
	})
}

// only is a PATH with what install.sh uses and no awk, and of the programs that are named here too only
// those asked for.
func only(t *testing.T, more ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range append([]string{"sh", "id", "mktemp", "rm", "rmdir", "mkdir", "mv", "cp", "ln", "chmod", "cat", "cut", "dirname", "grep", "gzip", "head",
		"od", "readlink", "sed", "sha256sum", "sha512sum", "shasum", "sysctl", "tail", "tar", "tr", "uname"}, more...) {
		if at, err := exec.LookPath(name); err == nil {
			if err := os.Symlink(at, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}
