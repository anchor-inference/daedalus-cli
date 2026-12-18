package hands

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/glob"
)

// textFile is a file as it is edited: lines end with \n whatever the disk has, and what the disk has
// is put back when it is written.
type textFile struct {
	text string
	raw  []byte
	mode os.FileMode
	// crlf, mark and wide are how it was stored: Windows line ends, a byte order mark, UTF-16.
	crlf bool
	mark bool
	wide binary.ByteOrder
}

// openRegular opens a file that is one. A FIFO would block for ever, a device is endless, and a
// socket cannot be read.
func openRegular(path string) (*os.File, os.FileInfo, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if st.IsDir() {
		return nil, st, fmt.Errorf("%s is a folder", path)
	}
	if !st.Mode().IsRegular() {
		return nil, st, fmt.Errorf("%s is %s, not a file", path, kindOf(st.Mode()))
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, st, err
	}
	// It may have been replaced between the look and the opening.
	if st, err = f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, st, fmt.Errorf("%s is not a file", path)
	}
	return f, st, nil
}

func kindOf(m fs.FileMode) string {
	switch {
	case m&fs.ModeNamedPipe != 0:
		return "a pipe"
	case m&fs.ModeSocket != 0:
		return "a socket"
	case m&fs.ModeDevice != 0:
		return "a device"
	}
	return "something special"
}

// load reads a whole text file.
func load(path string) (*textFile, error) {
	f, st, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxReadFile+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxReadFile {
		return nil, fmt.Errorf("%s is larger than %s: change it with a command", path, sizeOf(maxReadFile))
	}
	t := &textFile{raw: raw, mode: st.Mode().Perm()}
	body := raw
	switch {
	case bytes.HasPrefix(body, []byte{0xff, 0xfe}):
		t.wide, t.mark = binary.LittleEndian, true
	case bytes.HasPrefix(body, []byte{0xfe, 0xff}):
		t.wide, t.mark = binary.BigEndian, true
	case bytes.HasPrefix(body, []byte("\xef\xbb\xbf")):
		t.mark, body = true, body[3:]
	}
	if t.wide != nil {
		body = body[2:]
		units := make([]uint16, len(body)/2)
		for i := range units {
			units[i] = t.wide.Uint16(body[2*i:])
		}
		t.text = string(utf16.Decode(units))
	} else {
		if isBinary(body) {
			return nil, fmt.Errorf("%s is a binary file (%s)", path, sizeOf(int64(len(raw))))
		}
		t.text = string(body)
	}
	// Mixed line ends stay as they are: putting them all right would change lines nobody asked about.
	if n := strings.Count(t.text, "\n"); n > 0 && strings.Count(t.text, "\r\n") == n {
		t.crlf = true
		t.text = strings.ReplaceAll(t.text, "\r\n", "\n")
	}
	return t, nil
}

func isBinary(b []byte) bool {
	b = b[:min(len(b), 8<<10)]
	return bytes.IndexByte(b, 0) >= 0
}

// bytes is text stored the way the file was.
func (t *textFile) bytes(text string) []byte {
	if t.crlf {
		text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	}
	if t.wide != nil {
		units := append([]uint16{0xfeff}, utf16.Encode([]rune(text))...)
		out := make([]byte, 2*len(units))
		for i, u := range units {
			t.wide.PutUint16(out[2*i:], u)
		}
		return out
	}
	if t.mark {
		return append([]byte("\xef\xbb\xbf"), text...)
	}
	return []byte(text)
}

// remember notes what a file held when the agent last saw it.
func (h *Hands) remember(path string, raw []byte) {
	sum := sha256.Sum256(raw)
	h.mu.Lock()
	h.seen[path] = sum
	h.mu.Unlock()
}

// store writes one file, with the recorder told before and after.
func (h *Hands) store(path string, body []byte, mode os.FileMode) error {
	if h.opt.Record != nil {
		if err := h.opt.Record.Before(path); err != nil {
			return fmt.Errorf("%s was not changed, because its present state could not be kept for /rewind: %w", h.show(path), err)
		}
	}
	if err := config.WriteFile(path, body, mode); err != nil {
		return err
	}
	if h.opt.Record != nil {
		h.opt.Record.After(path)
	}
	h.remember(path, body)
	return nil
}

func (h *Hands) remove(path string) error {
	if h.opt.Record != nil {
		if err := h.opt.Record.Before(path); err != nil {
			return fmt.Errorf("%s was not deleted, because it could not be kept for /rewind: %w", h.show(path), err)
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	if h.opt.Record != nil {
		h.opt.Record.After(path)
	}
	return nil
}

// explain turns a failure to open a file into what helps with the next call: the names that are
// nearly the one asked for.
func (h *Hands) explain(path string, err error) string {
	if errors.Is(err, fs.ErrPermission) {
		return h.show(path) + ": permission denied"
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err.Error()
	}
	text := h.show(path) + " does not exist."
	if near := h.nearest(path); len(near) > 0 {
		return text + " Did you mean " + strings.Join(near, ", ") + "?"
	}
	return text
}

// nearest are up to three files that may be the one meant: a similar name in the same folder, or the
// same name elsewhere in the project.
func (h *Hands) nearest(path string) []string {
	want := strings.ToLower(filepath.Base(path))
	type near struct {
		path     string
		distance int
	}
	var found []near
	if entries, err := os.ReadDir(filepath.Dir(path)); err == nil {
		for _, e := range entries {
			name := strings.ToLower(e.Name())
			d := distance(want, name)
			if stem := strings.TrimSuffix(name, filepath.Ext(name)); stem != "" && stem == strings.TrimSuffix(want, filepath.Ext(want)) {
				d = min(d, 1)
			}
			if d <= max(1, len(want)/4) {
				found = append(found, near{filepath.Join(filepath.Dir(path), e.Name()), d})
			}
		}
	}
	if len(found) == 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, _ = glob.Walk(ctx, h.opt.Cwd, func(p, _ string, e fs.DirEntry) bool {
			if strings.EqualFold(e.Name(), want) {
				found = append(found, near{p, 0})
			}
			return len(found) < 3
		})
	}
	slices.SortStableFunc(found, func(a, b near) int { return a.distance - b.distance })
	var out []string
	for _, n := range found[:min(len(found), 3)] {
		out = append(out, h.show(n.path))
	}
	return out
}

// distance is how many letters must change to make one name of the other.
func distance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) > 200 || len(rb) > 200 {
		return 200
	}
	row := make([]int, len(rb)+1)
	for j := range row {
		row[j] = j
	}
	for i, ca := range ra {
		prev := row[0]
		row[0] = i + 1
		for j, cb := range rb {
			cost := prev
			if ca != cb {
				cost = min(prev, row[j], row[j+1]) + 1
			}
			prev, row[j+1] = row[j+1], cost
		}
	}
	return row[len(rb)]
}

func validText(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}
