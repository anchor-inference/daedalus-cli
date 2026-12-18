package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Lock keeps other programs out of what the file at path stands for, until the returned function is
// called. The folder must be there. The system lets go of it when its holder dies, and the file stays:
// another program may have opened it already, and would lock a file that nobody finds.
func Lock(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		mine, err := TryLock(f, true)
		if mine {
			return func() { _ = f.Close() }, nil
		}
		if err == nil {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(20 * time.Millisecond):
				continue
			}
		}
		_ = f.Close()
		return nil, err
	}
}

// Alone runs change while no other program changes the file at path, for a file that is read, changed
// and written back.
func Alone(path string, change func() error) error {
	lock := path + ".lock"
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unlock, err := Lock(ctx, lock)
	if err != nil {
		return fmt.Errorf("%s: %w", lock, err)
	}
	defer unlock()
	return change()
}
