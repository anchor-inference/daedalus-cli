package installs

import "os"

// TryLock takes the lock of a file for this process alone, without waiting. It ends with the process,
// however that goes, or when the file is closed.
func TryLock(f *os.File) (bool, error) { return tryLock(f, true) }
