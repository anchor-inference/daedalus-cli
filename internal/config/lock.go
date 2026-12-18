package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// stale is the age at which a lock is taken for one that a program left behind when it was killed:
// whoever holds one keeps it fresh or is done long before.
const stale = time.Minute

// Lock waits until no other program holds the file, takes it and returns what lets it go. Its folder
// is made when it is missing.
func Lock(ctx context.Context, path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	for denied := 0; ; {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		st, statErr := os.Stat(path)
		switch {
		case statErr == nil && time.Since(st.ModTime()) > stale:
			_ = os.Remove(path)
		case errors.Is(err, os.ErrExist):
		case runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) && denied < 25:
			// Windows refuses a name whose file is just being removed, as it refuses a folder one may not
			// write to. The first is over in a moment, so five seconds tell them apart.
			denied++
		default:
			// Nothing can be made there, and waiting would not change it.
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
