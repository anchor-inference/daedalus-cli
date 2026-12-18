//go:build !linux

package voice

import "io"

func lend(sound []byte) (stdin io.Reader, name string, forget func(), err error) {
	return onDisk(sound)
}
