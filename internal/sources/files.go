package sources

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// Limits are what may be taken over from a tree.
type Limits struct {
	Files int
	Bytes int64
	// Links takes what a link leads to for the link, when that lies in the same tree. Otherwise a link
	// is refused.
	Links bool
}

// File is one that was taken over.
type File struct {
	// Path is relative, with forward slashes.
	Path string
	Size int64
	// Sum is the digest of what it holds.
	Sum string
	// Program says that it can be run: by its mode, its first line or its ending.
	Program bool
}

// Files are those below a folder that is one's own, in order.
func Files(dir string) ([]File, error) {
	w := walk{top: dir, limits: Limits{Files: maxEntries, Bytes: maxUnpacked}}
	err := w.folder(dir, "", 0)
	return w.files, err
}

// Copy takes a folder of the tree over into dest, which must not be there yet. What leaves the tree is
// refused, and so is what is neither a file nor a folder. The history of a repository stays behind.
func (t *Tree) Copy(sub, dest string, limits Limits) ([]File, error) {
	sub, err := Inside(sub)
	if err != nil {
		return nil, err
	}
	top, err := filepath.EvalSymlinks(t.Dir)
	if err != nil {
		return nil, err
	}
	from, err := filepath.EvalSymlinks(filepath.Join(top, filepath.FromSlash(sub)))
	if err != nil || !within(top, from) {
		return nil, fmt.Errorf("there is no folder %s in it", sub)
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return nil, err
	}
	w := walk{top: top, dest: dest, limits: limits}
	err = w.folder(from, "", 0)
	return w.files, err
}

// Digest is one for a whole folder: which files there are and what they hold.
func Digest(files []File) string {
	sum := sha256.New()
	for _, f := range files {
		fmt.Fprintf(sum, "%s\x00%s\n", f.Path, f.Sum)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// Sum is the digest of one file.
func Sum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// Difference names what is new, changed and gone between two states of a folder.
func Difference(before, after []File) (added, changed, removed []File) {
	old := map[string]File{}
	for _, f := range before {
		old[f.Path] = f
	}
	for _, f := range after {
		was, ok := old[f.Path]
		delete(old, f.Path)
		if !ok {
			added = append(added, f)
		} else if was.Sum != f.Sum || was.Program != f.Program {
			changed = append(changed, f)
		}
	}
	for _, f := range before {
		if _, ok := old[f.Path]; ok {
			removed = append(removed, f)
		}
	}
	return added, changed, removed
}

type walk struct {
	top, dest string
	limits    Limits
	files     []File
	bytes     int64
}

func within(top, path string) bool {
	rel, err := filepath.Rel(top, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

func (w *walk) folder(dir, rel string, depth int) error {
	// Links may lead around in a circle.
	if depth > 40 {
		return fmt.Errorf("%s lies too deep", rel)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name, full := path.Join(rel, entry.Name()), filepath.Join(dir, entry.Name())
		if entry.Name() == ".git" {
			continue
		}
		if strings.ContainsFunc(entry.Name(), func(r rune) bool { return unicode.IsControl(r) || r == '\\' || r == unicode.ReplacementChar }) {
			return fmt.Errorf("%q is no name for a file here", name)
		}
		kind := entry.Type()
		if kind&os.ModeSymlink != 0 {
			if !w.limits.Links {
				return fmt.Errorf("%s is a link, and links are not taken over", name)
			}
			if full, err = filepath.EvalSymlinks(full); err != nil || !within(w.top, full) {
				return fmt.Errorf("the link %s leads out of it or nowhere", name)
			}
			st, err := os.Stat(full)
			if err != nil {
				return err
			}
			kind = st.Mode().Type()
		}
		switch {
		case kind.IsDir():
			err = w.folder(full, name, depth+1)
		case kind.IsRegular():
			err = w.file(full, name)
		default:
			err = fmt.Errorf("%s is neither a file nor a folder", name)
		}
		if err != nil {
			return err
		}
	}
	if depth == 0 {
		slices.SortFunc(w.files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	}
	return nil
}

func (w *walk) file(full, name string) error {
	if len(w.files) >= w.limits.Files {
		return fmt.Errorf("it holds more than %d files", w.limits.Files)
	}
	in, err := os.Open(full)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	start := make([]byte, 256)
	n, err := io.ReadFull(in, start)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	f := File{Path: name, Program: st.Mode()&0o111 != 0 || IsProgram(name, start[:n])}
	sum := sha256.New()
	to := io.Writer(sum)
	if w.dest != "" {
		target := filepath.Join(w.dest, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if st.Mode()&0o111 != 0 {
			mode = 0o700
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		defer out.Close()
		to = io.MultiWriter(sum, out)
	}
	f.Size, err = io.Copy(to, io.LimitReader(io.MultiReader(bytes.NewReader(start[:n]), in), w.limits.Bytes-w.bytes+1))
	if err != nil {
		return err
	}
	if w.bytes += f.Size; w.bytes > w.limits.Bytes {
		return fmt.Errorf("it is larger than %d MB", w.limits.Bytes>>20)
	}
	f.Sum = hex.EncodeToString(sum.Sum(nil))
	w.files = append(w.files, f)
	return nil
}

var programs = []string{".sh", ".bash", ".zsh", ".fish", ".py", ".js", ".mjs", ".cjs", ".ts", ".rb", ".pl", ".php", ".lua", ".ps1", ".psm1", ".bat", ".cmd", ".exe", ".com", ".dll", ".so", ".dylib", ".jar", ".vbs", ".command"}

// IsProgram tells by its name and its first bytes whether a file can be run. Windows keeps no mode
// that says so, and an interpreter needs none.
func IsProgram(name string, start []byte) bool {
	if slices.Contains(programs, strings.ToLower(path.Ext(name))) {
		return true
	}
	for _, magic := range []string{"#!", "\x7fELF", "MZ", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe"} {
		if bytes.HasPrefix(start, []byte(magic)) {
			return true
		}
	}
	return false
}

// Temp makes an empty folder in dir for what is not in its place yet. What a program that was killed
// left there is swept away after a day.
func Temp(dir, prefix string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if st, err := e.Info(); err == nil && e.IsDir() && strings.HasPrefix(e.Name(), prefix) && time.Since(st.ModTime()) > 24*time.Hour {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	return os.MkdirTemp(dir, prefix)
}

// Put moves a folder to its place, where an earlier one gives way. Nobody meets half of it.
func Put(dir, place string) error {
	if err := os.MkdirAll(filepath.Dir(place), 0o700); err != nil {
		return err
	}
	old := place + ".old"
	_ = os.RemoveAll(old)
	if err := fetch.Rename(place, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := fetch.Rename(dir, place); err != nil {
		_ = fetch.Rename(old, place)
		return err
	}
	return os.RemoveAll(old)
}
