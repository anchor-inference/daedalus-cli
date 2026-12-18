package update

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// releaseKey is the project's public release key, the same line scripts/install.sh carries. The
// private half is on the maintainer's own machine and in no workflow, so whoever takes over the
// repository still cannot make this program install anything. A variable only for the tests, which
// link in a key of their own.
var releaseKey = "RWTfU1OT+iSFoaxGzNfGzkwHdVs2o8WmnCzBUo/LBUw2L4ssGN4xYx/2"

// record is a key or a signature as minisign and signify write them: "Ed", the key's id, the bytes.
func record(line string, size int) (id, body []byte, ok bool) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
	if err != nil || len(raw) != 10+size || string(raw[:2]) != "Ed" {
		return nil, nil, false
	}
	return raw[2:10], raw[10:], true
}

// verify checks SHA256SUMS.sig: a plain Ed25519 signature over "daedalus-release <tag>\n" and
// SHA256SUMS. The tag is signed with it so that an old release cannot be offered as a new one.
func verify(key, tag string, sums, signature []byte) error {
	keyID, public, ok := record(key, ed25519.PublicKeySize)
	if !ok {
		return errors.New("this program carries no release key")
	}
	line := ""
	for l := range strings.Lines(string(signature)) {
		// Only the first: minisign follows it with a comment of its own and a second signature.
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "untrusted comment:") {
			line = l
			break
		}
	}
	id, signed, ok := record(line, ed25519.SignatureSize)
	if !ok {
		return errors.New("SHA256SUMS.sig is not an Ed25519 signature")
	}
	message := append([]byte("daedalus-release "+tag+"\n"), sums...)
	if !bytes.Equal(id, keyID) || !ed25519.Verify(public, message, signed) {
		return errors.New("its signature is not the project's")
	}
	return nil
}

// listed is the checksum SHA256SUMS gives for a file, empty when it names none.
func listed(sums []byte, name string) string {
	for l := range strings.Lines(string(sums)) {
		if f := strings.Fields(l); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0])
		}
	}
	return ""
}

func write(path string, from io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(from, largest))
	if err == nil && n == largest {
		err = errors.New("it is too large")
	}
	return errors.Join(err, f.Close())
}

// unpack takes the two programs out of an archive by their exact names: nothing in it is written to
// a path of its own choosing.
func unpack(archive, dir string) error {
	wanted := map[string]bool{Client: true, Engine: true}
	take := func(name string, from io.Reader) error {
		delete(wanted, name)
		return write(filepath.Join(dir, name), from, 0o755)
	}
	err := fetch.Entries(archive, func(e fetch.Entry) error {
		if !wanted[e.Name] || !e.Mode.IsRegular() || e.Hard {
			return nil
		}
		return take(e.Name, e.Body)
	}, nil)
	if err != nil {
		return err
	}
	if len(wanted) > 0 {
		return errors.New("it does not hold both programs")
	}
	return nil
}
