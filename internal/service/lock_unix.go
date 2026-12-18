//go:build unix

package service

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// take locks an open file for as long as this process lives, and reports false when another holds it.
func take(f *os.File) (bool, error) {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}
