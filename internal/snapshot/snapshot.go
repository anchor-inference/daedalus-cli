// Package snapshot keeps the files the agent's tools change as they were before, so that /rewind can
// put them back. Only those tools are covered: what a command changed is not seen here, and the person
// is told so.
//
// A session's store is a folder with the old contents, each once under its hash, and a journal that
// says which prompt they belong to.
package snapshot

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

// keep is how long the store of a session nobody opened again is kept.
const keep = 30 * 24 * time.Hour

// absent stands for the hash of a file that is not there.
const absent = "-"

// entry is a line of the journal. A line with only Prompt opens a prompt; Rewind takes back
// everything from that prompt on; the rest say what a file was before and after.
type entry struct {
	Prompt  string      `json:"prompt,omitempty"`
	Rewind  string      `json:"rewind,omitempty"`
	Path    string      `json:"path,omitempty"`
	Real    string      `json:"real,omitempty"`
	Before  string      `json:"before,omitempty"`
	After   string      `json:"after,omitempty"`
	Mode    os.FileMode `json:"mode,omitempty"`
	Added   int         `json:"added,omitempty"`
	Removed int         `json:"removed,omitempty"`
}

// File is one file changed during one prompt.
type File struct {
	Path           string
	Added, Removed int

	// real is where the path led when the file was changed.
	real, before, after string
	mode                os.FileMode
}

type prompt struct {
	id    string
	files []*File
}

// Store is one session's snapshots. It implements hands.Recorder.
type Store struct {
	mu      sync.Mutex
	dir     string
	prompts []*prompt
}

// Open reads a session's store; nothing is written before there is something to keep.
func Open(dir string) *Store {
	s := &Store{dir: dir}
	f, err := os.Open(s.journal())
	if err != nil {
		return s
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return s // a last line without its end was being written when the program died
		}
		var e entry
		if json.Unmarshal(line, &e) == nil {
			s.take(e)
		}
	}
}

func (s *Store) journal() string { return filepath.Join(s.dir, "journal.jsonl") }

func (s *Store) take(e entry) {
	switch {
	case e.Rewind != "":
		if at := s.index(e.Rewind); at >= 0 {
			s.prompts = s.prompts[:at]
		}
	case e.Path == "":
		if s.index(e.Prompt) < 0 {
			s.prompts = append(s.prompts, &prompt{id: e.Prompt})
		}
	default:
		if len(s.prompts) == 0 {
			s.prompts = append(s.prompts, &prompt{})
		}
		p := s.prompts[len(s.prompts)-1]
		f := p.find(e.Path)
		if f == nil {
			f = &File{Path: e.Path, real: e.Real, before: e.Before, mode: e.Mode}
			p.files = append(p.files, f)
		}
		if e.After != "" {
			f.after, f.Added, f.Removed = e.After, e.Added, e.Removed
		}
	}
}

func (p *prompt) find(path string) *File {
	for _, f := range p.files {
		if f.Path == path {
			return f
		}
	}
	return nil
}

func (s *Store) index(id string) int {
	return slices.IndexFunc(s.prompts, func(p *prompt) bool { return p.id == id })
}

func (s *Store) write(e entry) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.journal(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		s.take(e)
	}
	return err
}

// Begin opens a prompt: the changes from here on belong to it.
func (s *Store) Begin(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.prompts) > 0 && s.prompts[len(s.prompts)-1].id == id {
		return
	}
	// The journal is written with the first change; a conversation that changes nothing leaves none.
	s.prompts = append(s.prompts, &prompt{id: id})
}

func read(path string) (body []byte, hash string, mode os.FileMode, err error) {
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, absent, 0, nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	if body, err = os.ReadFile(path); err != nil {
		return nil, "", 0, err
	}
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:]), st.Mode().Perm(), nil
}

func (s *Store) blob(hash string) string { return filepath.Join(s.dir, "files", hash) }

// Before keeps a file as it is now, the first time it is changed for a prompt.
func (s *Store) Before(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.prompts) == 0 {
		s.prompts = append(s.prompts, &prompt{})
	}
	current := s.prompts[len(s.prompts)-1]
	if current.find(path) != nil {
		return nil
	}
	body, hash, mode, err := read(path)
	if err != nil {
		return err
	}
	if hash != absent {
		if _, err := os.Stat(s.blob(hash)); err != nil {
			if err := config.WriteFile(s.blob(hash), body, 0o600); err != nil {
				return err
			}
		}
	}
	if len(current.files) == 0 {
		if err := s.write(entry{Prompt: current.id}); err != nil {
			return err
		}
	}
	return s.write(entry{Path: path, Real: permission.Real(path), Before: hash, Mode: mode})
}

// After notes what the file holds now: a later rewind tells by it whether somebody else has changed
// the file since.
func (s *Store) After(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.prompts) == 0 {
		return
	}
	f := s.prompts[len(s.prompts)-1].find(path)
	if f == nil {
		return
	}
	body, hash, _, err := read(path)
	if err != nil {
		return
	}
	var old []byte
	if f.before != absent {
		old, _ = os.ReadFile(s.blob(f.before))
	}
	added, removed := count(old, body)
	_ = s.write(entry{Path: path, After: hash, Added: added, Removed: removed})
}

// count is how many lines came and went.
func count(before, after []byte) (added, removed int) {
	had := map[string]int{}
	for l := range bytes.Lines(before) {
		had[string(l)]++
	}
	for l := range bytes.Lines(after) {
		if had[string(l)] > 0 {
			had[string(l)]--
		} else {
			added++
		}
	}
	for _, n := range had {
		removed += n
	}
	return added, removed
}

// Files are the files changed during a prompt. ok is false when nothing can be put back from that
// prompt on.
func (s *Store) Files(id string) (files []File, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := s.index(id)
	if at < 0 {
		return nil, false
	}
	for _, f := range s.prompts[at].files {
		files = append(files, *f)
	}
	for _, p := range s.prompts[at:] {
		ok = ok || len(p.files) > 0
	}
	return files, ok
}

// Outcome is what a rewind did with each file.
type Outcome struct {
	Restored, Deleted []string
	// Kept were changed by somebody else since, or could not be written, with the reason.
	Kept []string
}

// String is the outcome for a person.
func (o Outcome) String() string {
	var parts []string
	if n := len(o.Restored); n > 0 {
		parts = append(parts, fmt.Sprintf("Put back %s.", strings.Join(o.Restored, ", ")))
	}
	if n := len(o.Deleted); n > 0 {
		parts = append(parts, fmt.Sprintf("Removed %s, which did not exist then.", strings.Join(o.Deleted, ", ")))
	}
	if n := len(o.Kept); n > 0 {
		parts = append(parts, fmt.Sprintf("Left as they are: %s.", strings.Join(o.Kept, "; ")))
	}
	if len(parts) == 0 {
		return "No file had been changed by the agent's tools since then."
	}
	return strings.Join(parts, " ")
}

// Rewind puts every file back as it was before a prompt. A file that holds something else than what
// the agent last wrote into it is left alone and named: the change is somebody's work. show turns a
// path into what the person reads.
func (s *Store) Rewind(id string, show func(string) string) (Outcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out Outcome
	at := s.index(id)
	if at < 0 {
		return out, nil
	}
	files := map[string]*File{}
	var order []string
	for _, p := range s.prompts[at:] {
		for _, f := range p.files {
			if first := files[f.Path]; first != nil {
				if f.after != "" {
					first.after = f.after
				}
				continue
			}
			whole := *f
			files[f.Path] = &whole
			order = append(order, f.Path)
		}
	}
	for _, path := range order {
		f := files[path]
		_, now, _, err := read(path)
		switch {
		case err != nil:
			out.Kept = append(out.Kept, show(path)+" ("+err.Error()+")")
		case f.real != permission.Real(path):
			// Nobody was asked about the place a link has been put to since.
			out.Kept = append(out.Kept, show(path)+" (the path leads somewhere else now)")
		case now == f.before:
		case f.after != "" && now != f.after:
			out.Kept = append(out.Kept, show(path)+" (changed since by someone or something else)")
		case f.before == absent:
			if err := os.Remove(path); err != nil {
				out.Kept = append(out.Kept, show(path)+" ("+err.Error()+")")
				continue
			}
			out.Deleted = append(out.Deleted, show(path))
		default:
			body, err := os.ReadFile(s.blob(f.before))
			if err == nil {
				err = config.WriteFile(path, body, f.mode)
			}
			if err != nil {
				out.Kept = append(out.Kept, show(path)+" ("+err.Error()+")")
				continue
			}
			out.Restored = append(out.Restored, show(path))
		}
	}
	if len(order) == 0 {
		s.prompts = s.prompts[:at]
		return out, nil
	}
	return out, s.write(entry{Rewind: id})
}

// Prune removes the stores below root that were not touched for a month.
func Prune(root string) {
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if st, err := os.Stat(filepath.Join(dir, "journal.jsonl")); err == nil && time.Since(st.ModTime()) > keep {
			_ = os.RemoveAll(dir)
		}
	}
}
