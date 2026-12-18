package config

import (
	"context"
	"errors"
	"os"
	"runtime"
	"time"
)

// staleLock is the age at which a lock is taken for one that a program left behind when it was
// killed. Whoever holds one must be done long before.
const staleLock = time.Minute

// Lock keeps other programs out of what the file at path stands for, until the returned function is
// called. The folder must be there.
func Lock(ctx context.Context, path string) (func(), error) {
	for denied := 0; ; {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		st, statErr := os.Stat(path)
		switch {
		case statErr == nil && time.Since(st.ModTime()) > staleLock:
			_ = os.Remove(path)
		case errors.Is(err, os.ErrExist):
		case runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) && denied < 250:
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
		case <-time.After(20 * time.Millisecond):
		}
	}
}
