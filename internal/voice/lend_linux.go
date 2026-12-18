package voice

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// lend gives the engine a recording as a file that is only in memory, so that it never touches the
// disk. The engine takes nothing but a regular file, which a pipe is not and this is.
func lend(sound []byte) (stdin io.Reader, name string, forget func(), err error) {
	fd, err := unix.MemfdCreate("dae-voice", unix.MFD_CLOEXEC)
	if err != nil {
		return onDisk(sound)
	}
	f := os.NewFile(uintptr(fd), "dae-voice")
	if _, err := f.WriteAt(sound, 0); err != nil {
		_ = f.Close()
		return nil, "", nil, err
	}
	return f, "/dev/stdin", func() { _ = f.Close() }, nil
}
