package fetch

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Entry is one file, folder or link of an archive.
type Entry struct {
	// Name is the path in the archive as its author wrote it, with slashes. It is not to be trusted.
	Name string
	Mode fs.FileMode
	// Link is where a link leads; Hard says that it is another name of a file of the archive, given by
	// its path from the top.
	Link string
	Hard bool
	// Body is what a regular file holds, and good until each returns.
	Body io.Reader
}

// Entries goes through a .tar.gz, a .tar.bz2 or a .zip, told apart by how they begin. report may be nil.
func Entries(archive string, each func(Entry) error, report func(done, total int64)) error {
	if report == nil {
		report = func(int64, int64) {}
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return err
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(file, head); err != nil {
		return fmt.Errorf("%s is no archive", filepath.Base(archive))
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	switch {
	case bytes.HasPrefix(head, []byte("PK")):
		return zipped(file, st.Size(), each, report)
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		z, err := gzip.NewReader(&counted{from: file, total: st.Size(), report: report})
		if err != nil {
			return err
		}
		return tarred(z, each)
	case bytes.HasPrefix(head, []byte("BZh")):
		return tarred(bzip2.NewReader(&counted{from: file, total: st.Size(), report: report}), each)
	}
	return fmt.Errorf("%s is neither a .tar.gz, a .tar.bz2 nor a .zip", filepath.Base(archive))
}

// counted reports how much of a file was read.
type counted struct {
	from        io.Reader
	done, total int64
	report      func(done, total int64)
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.from.Read(p)
	c.done += int64(n)
	c.report(c.done, c.total)
	return n, err
}

func tarred(from io.Reader, each func(Entry) error) error {
	for t := tar.NewReader(from); ; {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		e := Entry{Name: h.Name, Mode: h.FileInfo().Mode(), Body: t}
		switch h.Typeflag {
		case tar.TypeLink:
			e.Link, e.Hard = h.Linkname, true
		case tar.TypeSymlink:
			e.Link = h.Linkname
		case tar.TypeXGlobalHeader:
			continue
		}
		if err := each(e); err != nil {
			return err
		}
	}
}

func zipped(file *os.File, size int64, each func(Entry) error, report func(done, total int64)) error {
	z, err := zip.NewReader(file, size)
	// Names that lead outside are refused by whoever writes files by them.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return err
	}
	var done, total int64
	for _, f := range z.File {
		total += int64(f.UncompressedSize64)
	}
	one := func(f *zip.File) error {
		body, err := f.Open()
		if err != nil {
			return err
		}
		defer body.Close()
		read := &counted{from: body, done: done, total: total, report: report}
		e := Entry{Name: f.Name, Mode: f.Mode(), Body: read}
		if e.Mode&fs.ModeSymlink != 0 {
			to, err := io.ReadAll(io.LimitReader(read, 4096))
			if err != nil {
				return err
			}
			e.Link = string(to)
		}
		err = each(e)
		done += int64(f.UncompressedSize64)
		return err
	}
	for _, f := range z.File {
		if err := one(f); err != nil {
			return err
		}
	}
	return nil
}

// Unpack puts what is in an archive into dir, in place of what was there. It is written beside dir and
// moved there when it is whole, so that an unpacking that was cut off never looks like one that is
// done. A name or a link that leads outside ends it.
func Unpack(ctx context.Context, archive, dir string, report func(done, total int64)) (err error) {
	fresh, old := dir+".part", dir+".old"
	for _, left := range []string{fresh, old} {
		if err := os.RemoveAll(left); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(fresh, 0o755); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(fresh)
		}
	}()
	if err := unpackInto(ctx, archive, fresh, report); err != nil {
		return err
	}
	err = Rename(dir, old)
	replaced := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := Rename(fresh, dir); err != nil {
		if replaced {
			err = errors.Join(err, Rename(old, dir))
		}
		return err
	}
	// What still runs from there keeps its files on Windows; the next unpacking clears them away.
	_ = os.RemoveAll(old)
	return nil
}

func unpackInto(ctx context.Context, archive, dir string, report func(done, total int64)) error {
	// Root holds where the checks of the names do not: a path through a link that was unpacked before.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return Entries(archive, func(e Entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		name, err := within(e.Name)
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if e.Mode.IsDir() {
			return root.MkdirAll(name, 0o755)
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		switch {
		case e.Hard:
			to, err := within(e.Link)
			if err != nil {
				return err
			}
			return root.Link(to, name)
		case e.Mode&fs.ModeSymlink != 0:
			if path.IsAbs(e.Link) || filepath.IsAbs(e.Link) {
				return outside(e.Link)
			}
			if _, err := within(path.Join(path.Dir(e.Name), e.Link)); err != nil {
				return err
			}
			return root.Symlink(filepath.FromSlash(e.Link), name)
		case !e.Mode.IsRegular():
			return fmt.Errorf("%q is neither a file nor a folder", e.Name)
		}
		f, err := root.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, e.Mode.Perm()|0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, e.Body)
		return errors.Join(err, f.Close())
	}, report)
}

// within is a name of an archive as a path below its folder.
func within(name string) (string, error) {
	local := filepath.FromSlash(strings.TrimSuffix(name, "/"))
	if !filepath.IsLocal(local) {
		return "", outside(name)
	}
	return filepath.Clean(local), nil
}

func outside(name string) error {
	return fmt.Errorf("the archive has %q, which leads outside its folder", name)
}
