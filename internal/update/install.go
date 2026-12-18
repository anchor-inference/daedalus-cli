package update

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// The files of an installation. dae itself is a second name of Client: a link on Unix, a hard link
// on Windows.
var (
	Client = program("daedalus-cli")
	Engine = program("dae-engine")
	short  = program("dae")
)

func program(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// aside is what a file being replaced is called until it can be deleted.
const aside = ".replaced-"

// Folder is where this program is installed, links followed.
func Folder() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return "", err
	}
	if base := filepath.Base(self); base != Client && base != short {
		return "", fmt.Errorf("%s is not an installed dae", self)
	}
	return filepath.Dir(self), nil
}

// Stage is a folder beside the installed programs for the new ones: the same file system, so that
// putting them in place is a rename. It fails where the installation cannot be written to, before
// anything is downloaded.
func Stage(folder string) (string, error) {
	Tidy(folder)
	dir, err := os.MkdirTemp(folder, ".dae-update-")
	if errors.Is(err, fs.ErrPermission) {
		return "", fmt.Errorf("%s is not yours to write to: update dae the way it was installed, as the same user", folder)
	}
	return dir, err
}

// Replace puts the programs in staged in the place of those in folder, both or neither.
//
// The old files are renamed, never written to: a running program keeps its file on every system, and
// Windows, which refuses to delete or overwrite one, does let it be renamed. What still runs goes on
// as the old version; should its engine have to start again, the new engine's version tells it so.
func Replace(staged, folder string) (err error) {
	type step struct{ from, to string }
	var done []step
	move := func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			return err
		}
		done = append(done, step{from, to})
		return nil
	}
	defer func() {
		if err == nil {
			Tidy(folder)
			return
		}
		for i := len(done) - 1; i >= 0; i-- {
			if back := os.Rename(done[i].to, done[i].from); back != nil {
				err = fmt.Errorf("%w; and %s could not be put back: %v. Run the install script again", err, done[i].from, back)
			}
		}
	}()
	mark := aside + filepath.Base(staged)
	names := []string{Engine, Client}
	if sameFile(filepath.Join(folder, short), filepath.Join(folder, Client)) {
		// The second name is the same file only as long as both are replaced.
		if err := os.Link(filepath.Join(staged, Client), filepath.Join(staged, short)); err != nil {
			return err
		}
		names = append(names, short)
	}
	for _, name := range names {
		at := filepath.Join(folder, name)
		if err := move(at, at+mark); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := move(filepath.Join(staged, name), at); err != nil {
			return err
		}
	}
	return nil
}

// sameFile reports whether short is the client itself under its second name, and not a link to it,
// which needs no replacing. In a folder shared with other programs, /usr/local/bin for one, it may be a
// program of somebody else's with that name. Windows has the folder to itself, and what is there by
// this name was this client, even when the two have come apart.
func sameFile(short, client string) bool {
	st, err := os.Lstat(short)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	of, err := os.Lstat(client)
	return runtime.GOOS == "windows" || err == nil && os.SameFile(st, of)
}

// Tidy deletes what earlier updates moved aside and could not delete, because it still ran.
func Tidy(folder string) {
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		name, _, old := strings.Cut(e.Name(), aside)
		if old && (name == Engine || name == Client || name == short) {
			_ = os.Remove(filepath.Join(folder, e.Name()))
		}
	}
}
