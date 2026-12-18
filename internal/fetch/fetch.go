// Package fetch brings large files from the network and takes them apart: what an update of this
// program and every component that has to be downloaded need alike.
//
// A download goes on where an earlier one was cut off, and nothing is handed over before it matches a
// digest that came with the program or under a signature. An archive is unpacked whole or not at all,
// and never outside its folder.
package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// File is one file to download.
type File struct {
	URL string
	// SHA256 is its digest in hex. Without one nothing is downloaded: where a file came from says
	// nothing about what is in it.
	SHA256 string
	// Size is how long it is, 0 when that is not known. A server that sends more is cut off.
	Size int64
}

// largest bounds a file whose size is not known, so that a server that never ends does not fill the disk.
const largest = 4 << 30

// How often a download is tried again without having got any further, and how long a silent
// connection is waited for. A try that brought something is not counted: a bad line that gets there in
// twenty pieces gets there. Variables for the tests.
var (
	tries = 5
	pause = 500 * time.Millisecond
	quiet = 45 * time.Second
)

// ErrDigest is a file that is not the one that was asked for.
var ErrDigest = errors.New("it does not match its checksum")

// passing is a failure that may be over at the next try.
type passing struct{ error }

func (p passing) Unwrap() error { return p.error }

// Get downloads the file to a path. What is there already and matches is kept; half of it lies beside
// the path as <to>.part until it is whole, and the next call goes on from there. report may be nil; it
// is called often, with total 0 while the length is not known.
func (f File) Get(ctx context.Context, to string, report func(done, total int64)) error {
	if report == nil {
		report = func(int64, int64) {}
	}
	want := strings.ToLower(f.SHA256)
	if len(want) != sha256.Size*2 {
		return fmt.Errorf("%s has no checksum to check it by", f.URL)
	}
	if sum, n, err := digest(to); err == nil && sum == want {
		report(n, n)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	part := to + ".part"
	again := false
	for failed := 0; ; {
		before := length(part)
		err := f.more(ctx, part, report)
		if err == nil {
			sum, _, err := digest(part)
			if err != nil {
				return err
			}
			if sum == want {
				return Rename(part, to)
			}
			if err := os.Remove(part); err != nil {
				return err
			}
			if before == 0 || again {
				return fmt.Errorf("%s: %w", f.URL, ErrDigest)
			}
			// What an earlier try had left may have been of another file. From the beginning, once.
			again = true
			continue
		}
		var p passing
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case !errors.As(err, &p):
			return err
		case length(part) > before:
			failed = 0
		default:
			if failed++; failed == tries {
				return p.error
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause << failed):
		}
	}
}

// more asks for what is missing and puts it behind what is there.
func (f File) more(ctx context.Context, part string, report func(done, total int64)) error {
	file, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	done, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if f.Size > 0 && done == f.Size {
		return nil
	}
	if f.Size > 0 && done > f.Size {
		if done, err = 0, restart(file); err != nil {
			return err
		}
	}

	asked, cancel := context.WithCancel(ctx)
	defer cancel()
	// A connection that has died without saying so never ends by itself.
	silent := time.AfterFunc(quiet, cancel)
	defer silent.Stop()
	req, err := http.NewRequestWithContext(asked, http.MethodGet, f.URL, nil)
	if err != nil {
		return err
	}
	// The bytes as they are: a server that packs them would make the lengths mean something else.
	req.Header.Set("Accept-Encoding", "identity")
	if done > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", done))
	}
	silence := fmt.Errorf("%s has sent nothing for %s", f.URL, quiet)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		if asked.Err() != nil {
			err = silence
		}
		return passing{err}
	}
	defer res.Body.Close()
	switch code := res.StatusCode; {
	case code == http.StatusPartialContent && done > 0 && strings.HasPrefix(res.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", done)):
	case code == http.StatusRequestedRangeNotSatisfiable && done > 0:
		return nil // there is nothing more; whether it is the right file the digest says
	case code == http.StatusOK:
		if done, err = 0, restart(file); err != nil {
			return err
		}
	case code == http.StatusPartialContent:
		if err := restart(file); err != nil {
			return err
		}
		return passing{fmt.Errorf("%s answered with another part than the one asked for", f.URL)}
	case code == http.StatusRequestTimeout, code == http.StatusTooManyRequests, code >= 500:
		return passing{fmt.Errorf("%s answered %s", f.URL, res.Status)}
	default:
		return fmt.Errorf("%s answered %s", f.URL, res.Status)
	}
	total, most := f.Size, int64(largest)
	if res.ContentLength >= 0 {
		total = done + res.ContentLength
	}
	if f.Size > 0 {
		most = f.Size
	}
	if total > most {
		return fmt.Errorf("%s is larger than it should be", f.URL)
	}
	report(done, total)
	buffer := make([]byte, 64<<10)
	for {
		n, err := res.Body.Read(buffer)
		silent.Reset(quiet)
		if done += int64(n); done > most {
			return fmt.Errorf("%s is larger than it should be", f.URL)
		}
		if _, err := file.Write(buffer[:n]); err != nil {
			return err
		}
		if n > 0 {
			report(done, total)
		}
		switch {
		case errors.Is(err, io.EOF):
			if done < total {
				return passing{io.ErrUnexpectedEOF}
			}
			return file.Close()
		case err != nil && asked.Err() != nil:
			return passing{silence}
		case err != nil:
			return passing{err}
		}
	}
}

func restart(file *os.File) error {
	if err := file.Truncate(0); err != nil {
		return err
	}
	_, err := file.Seek(0, io.SeekStart)
	return err
}

func length(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

func digest(path string) (sum string, size int64, err error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	h := sha256.New()
	size, err = io.Copy(h, file)
	return hex.EncodeToString(h.Sum(nil)), size, err
}

// Rename moves a file or a folder. On Windows a scanner of viruses holds what was just written open for
// a moment, and the move is refused for as long.
func Rename(from, to string) error {
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		err := os.Rename(from, to)
		if err == nil || runtime.GOOS != "windows" || errors.Is(err, fs.ErrNotExist) || time.Now().After(deadline) {
			return err
		}
	}
}
