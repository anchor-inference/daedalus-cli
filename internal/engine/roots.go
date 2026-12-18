package engine

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"golang.org/x/crypto/x509roots/fallback/bundle"
)

// rootsVariable names a file of root certificates to every TLS library there is.
const rootsVariable = "SSL_CERT_FILE"

// systemHasRoots is asked once, before the fallback is registered: afterwards the answer is always yes.
var systemHasRoots = sync.OnceValue(func() bool {
	// Only on Linux is it usual to have none: a container image without ca-certificates.
	if runtime.GOOS != "linux" {
		return true
	}
	pool, err := x509.SystemCertPool()
	if err == nil && !pool.Equal(x509.NewCertPool()) {
		return true
	}
	own := x509.NewCertPool()
	for root := range bundle.Roots() {
		c, err := x509.ParseCertificate(root.Certificate)
		if err != nil {
			continue
		}
		if root.Constraint != nil {
			own.AddCertWithConstraint(c, root.Constraint)
		} else {
			own.AddCert(c)
		}
	}
	x509.SetFallbackRoots(own)
	return false
})

// UseRoots makes the TLS connections of this process work where the system has no root certificates. It
// is for a process that starts no engine.
func UseRoots() { systemHasRoots() }

// withRoots gives the engine Mozilla's root certificates when the system has none. Its HTTP client
// cannot be made without any, and the engine ended there with no word of why.
func withRoots(environ []string, dataDir string) ([]string, error) {
	if systemHasRoots() {
		return environ, nil
	}
	path, err := writeRoots(dataDir)
	if err != nil {
		return nil, fmt.Errorf("keep the root certificates: %w", err)
	}
	return append(environ, rootsVariable+"="+path), nil
}

func writeRoots(dataDir string) (string, error) {
	path := filepath.Join(dataDir, "roots.pem")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	// Written anew by each start, in one step: another dae may be reading it, and an update brings
	// newer ones.
	f, err := os.CreateTemp(dataDir, "roots-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	for root := range bundle.Roots() {
		// One that is trusted under a condition is left out: a file cannot say the condition.
		if root.Constraint != nil {
			continue
		}
		if err := pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: root.Certificate}); err != nil {
			f.Close()
			return "", err
		}
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return path, os.Rename(f.Name(), path)
}
