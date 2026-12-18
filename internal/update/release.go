package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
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

// file downloads url to a path and gives its SHA-256.
func (s *Source) file(ctx context.Context, url, to string) (string, error) {
	body, err := s.get(ctx, url)
	if err != nil {
		return "", err
	}
	defer body.Close()
	sum := sha256.New()
	if err := write(to, io.TeeReader(body, sum), 0o600); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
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
	if strings.HasSuffix(archive, ".zip") {
		z, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer z.Close()
		for _, f := range z.File {
			if !wanted[f.Name] || !f.Mode().IsRegular() {
				continue
			}
			r, err := f.Open()
			if err != nil {
				return err
			}
			err = take(f.Name, r)
			_ = r.Close()
			if err != nil {
				return err
			}
		}
	} else {
		f, err := os.Open(archive)
		if err != nil {
			return err
		}
		defer f.Close()
		z, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		for t := tar.NewReader(z); ; {
			h, err := t.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if wanted[h.Name] && h.Typeflag == tar.TypeReg {
				if err := take(h.Name, t); err != nil {
					return err
				}
			}
		}
	}
	if len(wanted) > 0 {
		return errors.New("it does not hold both programs")
	}
	return nil
}
