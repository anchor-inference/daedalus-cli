package sessions

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"
)

// What a reader on the same machine uses instead of the pages of sessions.read: it wants every
// session of a program at once, and a session with nothing cut out of it.

// All lists every session of a program, the newest first, by the headers a listing groups them with:
// a title that stands deep inside a long file is missing there, and the counts are.
func (s *Service) All(ctx context.Context, harness string) ([]Header, error) {
	p, err := s.parser(harness)
	if err != nil {
		return nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(time.Hour)
	}
	entries, _ := s.lightPass(p, deadline)
	var out []Header
	for _, e := range entries {
		if e.header.parent == "" { // a sub-agent belongs to its parent
			out = append(out, e.header)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt.Time) })
	return out, nil
}

// Whole is a session with its full header.
type Whole struct {
	Header Header
	// Mark changes whenever one of the session's files does.
	Mark string
	// Masked counts the secrets that were taken out of its texts.
	Masked int
}

// ReadWhole gives take every turn of a session's own conversation, without those of its sub-agents, in
// order and uncut. The program may go on writing meanwhile: the mark is of the files as they were
// before they were read, so what came later makes a difference to it.
func (s *Service) ReadWhole(ctx context.Context, harness, id string, take func(Turn)) (Whole, error) {
	p, err := s.parser(harness)
	if err != nil {
		return Whole{}, err
	}
	e, err := s.find(p, id, false)
	if err != nil {
		return Whole{}, err
	}
	c := s.withChildren(e)
	whole := Whole{Mark: itoa(c.Size) + ":" + strconv.FormatInt(c.Mtime.UnixMilli(), 10)}
	idx, err := s.index(p, &c, false, false)
	if err != nil {
		return Whole{}, err
	}
	whole.Header = idx.Header
	files := map[int]*os.File{}
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	for i := range idx.Turns {
		if ctx.Err() != nil {
			return Whole{}, ctx.Err()
		}
		t, masked, err := s.turn(p, idx, i, files)
		if err != nil {
			s.forget(&c)
			return Whole{}, err
		}
		whole.Masked += masked
		take(t)
	}
	return whole, nil
}

// turn builds one turn of an index, masked. Its files stay open in files for the next one.
func (s *Service) turn(p Parser, idx *Index, at int, files map[int]*os.File) (Turn, int, error) {
	ref := &idx.Turns[at]
	records := make([][]byte, 0, len(ref.Spans))
	for _, sp := range ref.Spans {
		if sp.File >= len(idx.Files) {
			continue
		}
		f, ok := files[sp.File]
		if !ok {
			var err error
			if f, _, err = s.openAny(p, idx.Files[sp.File]); err != nil {
				return Turn{}, 0, err
			}
			files[sp.File] = f
		}
		record, err := readSpan(f, sp)
		if err != nil {
			return Turn{}, 0, fmt.Errorf("%w: the session changed while it was read; read again", ErrBusy)
		}
		records = append(records, record)
	}
	t := Turn{Seq: at, ExtID: ref.ExtID, Parent: ref.Parent, Role: ref.Role, At: Stamp{ref.At}, Sidechain: ref.Sidechain,
		Model: ref.Model, Usage: ref.Usage, Parts: p.Build(s.env, idx, ref, records)}
	var red Redactor
	red.Turn(&t)
	return t, red.Count, nil
}
