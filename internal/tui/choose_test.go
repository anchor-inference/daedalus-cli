package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func press(m *chooser, keys ...tea.KeyPressMsg) (left bool) {
	for _, k := range keys {
		_, cmd := m.Update(k)
		left = cmd != nil
	}
	return left
}

func newChooser(n int) *chooser {
	m := &chooser{q: StartQuestion{Title: "Which one?", Body: []string{"a\x1b[2Jb"}}, dark: true, chosen: -1, width: 80, height: 24}
	for i := range n {
		m.q.Choices = append(m.q.Choices, Choice{Label: "row " + itoa(i+1)})
	}
	m.dress()
	return m
}

func TestAStartQuestionIsAnsweredWithArrowsOrANumber(t *testing.T) {
	down, enter, esc := tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyEscape}
	digit := func(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

	m := newChooser(3)
	if !press(m, down, down, down, enter) || m.chosen != 2 {
		t.Errorf("the arrows chose %d", m.chosen)
	}
	if m = newChooser(3); !press(m, digit('2')) || m.chosen != 1 {
		t.Errorf("the number chose %d", m.chosen)
	}
	if m = newChooser(12); press(m, digit('1'), digit('1')) || m.chosen != -1 || !press(m, enter) || m.chosen != 10 {
		t.Errorf("with twelve rows typing searches; it chose %d", m.chosen)
	}
	if m = newChooser(12); press(m, digit('q'), enter) || m.chosen != -1 {
		t.Error("something was chosen where nothing matches")
	}
	m = newChooser(3)
	m.q.Back = true
	if !press(m, esc) || !m.back {
		t.Error("esc did not go back")
	}
	if m = newChooser(3); !press(m, down, esc) || m.chosen != -1 {
		t.Error("esc chose something")
	}
}

func TestAStartQuestionFitsItsWindow(t *testing.T) {
	m := newChooser(40)
	m.height = 16
	m.cursor = 30
	view := m.View().Content
	if rows := strings.Split(strings.TrimRight(view, "\n"), "\n"); len(rows) > 16 {
		t.Errorf("%d rows in a window of 16", len(rows))
	}
	text := ansi.Strip(view)
	if !strings.Contains(text, "row 31") || strings.Contains(text, "\x1b") {
		t.Errorf("the chosen row is out of sight, or an escape came through:\n%s", text)
	}
	for _, row := range strings.Split(text, "\n") {
		if ansi.StringWidth(row) > 80 {
			t.Errorf("a row of %d cells", ansi.StringWidth(row))
		}
	}
}

func TestAChecklistSwitchesRows(t *testing.T) {
	m := &checker{chooser: newChooser(3), on: []bool{true, false, false}}
	press := func(keys ...string) (left bool) {
		for _, k := range keys {
			_, cmd := m.Update(keyMsg(k))
			left = cmd != nil
		}
		return left
	}
	if press("down", "space", "3", "up", "up", "space") {
		t.Error("it was left")
	}
	if m.on[0] || !m.on[1] || !m.on[2] {
		t.Errorf("%v", m.on)
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "❯ ☐ row 1") || !strings.Contains(view, "☒ row 2") {
		t.Error(view)
	}
	if !press("enter") || m.chosen < 0 || !strings.Contains(ansi.Strip(m.View().Content), "row 2, row 3") {
		t.Error(ansi.Strip(m.View().Content))
	}
	m = &checker{chooser: newChooser(1), on: []bool{false}}
	m.q.Back = true
	if !press("esc") || !m.back || m.chosen >= 0 {
		t.Error("esc did not go back")
	}
}
