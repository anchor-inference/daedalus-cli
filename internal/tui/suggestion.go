package tui

import tea "charm.land/bubbletea/v2"

// suggestion is the next prompt the backend predicts, dim in the empty input. Tab or Right takes it
// over, where it can be changed before it is sent; typing anything else forgets it.
type suggestion struct {
	text string
	// asked counts the questions and what made their answer useless: a late one finds another number.
	asked int
}

func (s *suggestion) drop() { s.text, s.asked = "", s.asked+1 }

// suggest asks for the next prompt, when there is an empty input to show it in.
func (m *Model) suggest() tea.Cmd {
	m.suggestion.drop()
	suggester, ok := m.backend.(Suggester)
	if !ok || m.looking || !m.prefs.SuggestionsOn() || m.shell || !m.editor.Empty() || len(m.queue) > 0 {
		return nil
	}
	asked := m.suggestion.asked
	return func() tea.Msg {
		// It is a convenience: when it fails there is none, and nobody is told.
		text, err := suggester.Suggest(m.ctx)
		if err != nil {
			return nil
		}
		return thenMsg(func(m *Model) tea.Cmd {
			if asked == m.suggestion.asked && m.editor.Empty() {
				text, _ = withoutInvisible(printableLine(text))
				m.suggestion.text = text
			}
			return nil
		})
	}
}

// takeSuggestion puts the predicted prompt into the input, and says whether there was one.
func (m *Model) takeSuggestion() bool {
	text := m.suggestion.text
	if text == "" || m.shell || m.running || !m.editor.Empty() {
		return false
	}
	m.suggestion.drop()
	m.editor.SetValue(text)
	return true
}
