package tui

// source is what a viewport shows: entries of lines, with one blank row between two that have any.
type source interface {
	count() int
	lines(i int) []string
}

// viewport is a window onto a long list of entries. It holds its place by entry and row, not by a
// number of rows from an end, for two reasons: only the entries near the window are ever drawn, so a
// conversation of thousands opens at once; and what arrives below, or a resize that wraps everything
// anew, does not move what the person is reading.
type viewport struct {
	// follow keeps the end in view. Otherwise entry and row name the first row of the window; row
	// counts from the blank row above the entry.
	follow     bool
	entry, row int
}

// rowsOf is an entry with the blank row that parts it from the one before.
func rowsOf(s source, i int) []string {
	lines := s.lines(i)
	if i == 0 || len(lines) == 0 {
		return lines
	}
	out := make([]string, 0, len(lines)+1)
	return append(append(out, ""), lines...)
}

// window is the rows in view and the entry each belongs to. It may be shorter than height: the
// caller fills up.
func (v *viewport) window(s source, height int) (rows []string, entries []int) {
	if !v.follow {
		v.clamp(s)
		for i, skip := v.entry, v.row; i < s.count() && len(rows) < height; i++ {
			lines := rowsOf(s, i)
			for _, line := range lines[min(skip, len(lines)):] {
				rows, entries = append(rows, line), append(entries, i)
			}
			skip = 0
		}
		if len(rows) > height {
			return rows[:height], entries[:height]
		}
		if len(rows) == height || (v.entry == 0 && v.row == 0) {
			return rows, entries
		}
		// What was under the window has gone (a rewind, a fold that closed): show the end.
		v.follow = true
	}
	top, skip := v.end(s, height)
	rows, entries = nil, nil
	for i := top; i < s.count(); i++ {
		lines := rowsOf(s, i)
		for _, line := range lines[min(skip, len(lines)):] {
			rows, entries = append(rows, line), append(entries, i)
		}
		skip = 0
	}
	return rows, entries
}

// end is where a window of height rows that shows the end begins.
func (v *viewport) end(s source, height int) (entry, row int) {
	left := height
	for i := s.count() - 1; i >= 0; i-- {
		n := len(rowsOf(s, i))
		if n >= left {
			return i, n - left
		}
		left -= n
	}
	return 0, 0
}

func (v *viewport) clamp(s source) {
	if v.entry >= s.count() {
		v.entry, v.row = max(s.count()-1, 0), 0
	}
	v.entry, v.row = max(v.entry, 0), max(v.row, 0)
}

// scroll moves the window by delta rows, down when positive, and follows the end once it is reached.
func (v *viewport) scroll(s source, height, delta int) {
	endEntry, endRow := v.end(s, height)
	if v.follow {
		if delta >= 0 {
			return
		}
		v.entry, v.row = endEntry, endRow
	}
	v.clamp(s)
	v.follow = false
	for ; delta < 0; delta++ {
		if v.row > 0 {
			v.row--
			continue
		}
		for v.entry > 0 {
			v.entry--
			if n := len(rowsOf(s, v.entry)); n > 0 {
				v.row = n - 1
				break
			}
		}
	}
	for ; delta > 0; delta-- {
		v.row++
		for v.entry < s.count() && v.row >= len(rowsOf(s, v.entry)) {
			v.entry, v.row = v.entry+1, 0
		}
		if v.entry > endEntry || (v.entry == endEntry && v.row >= endRow) {
			v.follow = true
			return
		}
	}
	if v.entry > endEntry || (v.entry == endEntry && v.row >= endRow) {
		v.follow = true
	}
}

func (v *viewport) top() { v.follow, v.entry, v.row = false, 0, 0 }

// show brings a row of an entry into the window, a third from its top.
func (v *viewport) show(s source, height, entry, row int) {
	v.follow, v.entry, v.row = false, entry, row
	v.scroll(s, height, -height/3)
}
