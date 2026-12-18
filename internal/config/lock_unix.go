//go:build unix

package config

import (
	"errors"
	"os"
	"syscall"
)

// TryLock takes the lock of an open file without waiting, for this holder alone or beside others that
// do not want it alone. It is held until the file is closed, also by the end of the process.
func TryLock(f *os.File, alone bool) (bool, error) {
	how := syscall.LOCK_SH
	if alone {
		how = syscall.LOCK_EX
	}
	for {
		err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		case !errors.Is(err, syscall.EINTR):
			return false, err
		}
	}
}
