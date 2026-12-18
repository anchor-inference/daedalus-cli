package engine

import (
	"crypto/x509"
	"os"
	"testing"
)

func TestTheRootsAreKeptWhereTheEngineReadsThem(t *testing.T) {
	path, err := writeRoots(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(text) || len(pool.Subjects()) < 80 {
		t.Errorf("%d roots", len(pool.Subjects()))
	}
}
