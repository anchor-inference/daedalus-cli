package tui

import tea "charm.land/bubbletea/v2"

// clickable is a dialog the mouse works in. The rows are those the dialog drew, from 0.
type clickable interface {
	click(m *Model, x, y int) tea.Cmd
	// hovers reports whether a click there does something.
	hovers(x, y int) bool
	// wheel scrolls at a column by -1 or 1.
	wheel(m *Model, x, delta int)
}

// clickableDialog is the open dialog, if the mouse works in it.
func (m *Model) clickableDialog() (clickable, bool) {
	if m.pager != nil {
		return nil, false
	}
	d, ok := m.dialog.(clickable)
	return d, ok
}
