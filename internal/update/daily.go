package update

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Daily looks once a day for a version newer than current, and sends it. Nothing is sent when there
// is none, when it was asked less than a day ago, or when the question failed: being told of an
// update is worth neither a wait nor an error. The channel is closed when the answer is known.
//
// The day is kept as the time of a file in dataDir, set before asking, so that several terminals
// opened at once ask once.
func Daily(ctx context.Context, dataDir, current string) <-chan string {
	found := make(chan string, 1)
	go func() {
		defer close(found)
		mark := filepath.Join(dataDir, "update-check")
		st, err := os.Stat(mark)
		if err == nil && time.Since(st.ModTime()) < 24*time.Hour || err != nil && !errors.Is(err, fs.ErrNotExist) {
			return
		}
		if os.MkdirAll(dataDir, 0o700) != nil || os.WriteFile(mark, nil, 0o600) != nil {
			return
		}
		if folder, err := Folder(); err == nil {
			Tidy(folder)
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if newest, err := Releases().Newest(ctx); err == nil && Newer(newest, current) {
			found <- newest
		}
	}()
	return found
}
