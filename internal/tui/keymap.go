package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// The keys are a table of contexts, strokes and actions, with the names Claude Code gives them, so a
// keybindings.json written for it works here: a person who has moved their keys once should not have
// to do it again. Actions this program has no use for are accepted and do nothing.

type binding struct{ context, keys, action string }

var defaultBindings = []binding{
	{"Global", "ctrl+c", "app:interrupt"},
	{"Global", "ctrl+d", "app:exit"},
	{"Global", "ctrl+t", "app:toggleTodos"},
	{"Global", "ctrl+o", "app:toggleTranscript"},
	{"Global", "ctrl+r", "history:search"},
	{"Global", "ctrl+z", "app:suspend"},

	{"Chat", "esc", "chat:cancel"},
	{"Chat", "shift+tab", "chat:cycleMode"},
	{"Chat", "alt+p", "chat:modelPicker"},
	{"Chat", "alt+t", "chat:thinkingToggle"},
	{"Chat", "ctrl+x ctrl+=", "chat:increaseEffort"},
	{"Chat", "ctrl+x =", "chat:increaseEffort"},
	{"Chat", "shift+up", "chat:increaseEffort"},
	{"Chat", "ctrl+x ctrl+-", "chat:decreaseEffort"},
	{"Chat", "ctrl+x ctrl+_", "chat:decreaseEffort"},
	{"Chat", "ctrl+x -", "chat:decreaseEffort"},
	{"Chat", "shift+down", "chat:decreaseEffort"},
	{"Chat", "enter", "chat:submit"},
	{"Chat", "tab", "chat:queueSubmit"},
	{"Chat", "ctrl+x enter", "chat:queueSubmit"},
	{"Chat", "ctrl+x ctrl+s", "chat:sendNow"},
	{"Chat", "ctrl+enter", "chat:sendNow"},
	{"Chat", "ctrl+j", "chat:newline"},
	{"Chat", "ctrl+_", "chat:undo"},
	{"Chat", "ctrl+-", "chat:undo"},
	{"Chat", "ctrl+shift+-", "chat:undo"},
	{"Chat", "ctrl+shift+_", "chat:undo"},
	{"Chat", "ctrl+x ctrl+e", "chat:externalEditor"},
	{"Chat", "ctrl+g", "chat:externalEditor"},
	{"Chat", "ctrl+s", "chat:stash"},
	{"Chat", "ctrl+v", "chat:imagePaste"},
	// Windows terminals keep ctrl+v for their own paste, which cannot carry a picture.
	{"Chat", "alt+v", "chat:imagePaste"},
	{"Chat", "ctrl+l", "chat:clearInput"},

	{"Task", "ctrl+b", "task:background"},
	{"Task", "ctrl+x ctrl+b", "task:background"},

	{"Autocomplete", "tab", "autocomplete:accept"},
	{"Autocomplete", "esc", "autocomplete:dismiss"},
	{"Autocomplete", "up", "autocomplete:previous"},
	{"Autocomplete", "ctrl+p", "autocomplete:previous"},
	{"Autocomplete", "down", "autocomplete:next"},
	{"Autocomplete", "ctrl+n", "autocomplete:next"},

	{"Confirmation", "enter", "confirm:yes"},
	{"Confirmation", "esc", "confirm:no"},
	{"Confirmation", "up", "confirm:previous"},
	{"Confirmation", "down", "confirm:next"},
	{"Confirmation", "tab", "confirm:nextField"},
	{"Confirmation", "shift+tab", "confirm:cycleMode"},
	{"Confirmation", "space", "confirm:toggle"},

	{"HistorySearch", "ctrl+r", "historySearch:next"},
	{"HistorySearch", "tab", "historySearch:accept"},
	{"HistorySearch", "enter", "historySearch:execute"},
	{"HistorySearch", "esc", "historySearch:cancel"},
	{"HistorySearch", "ctrl+s", "historySearch:cycleScope"},

	{"Select", "up", "select:previous"},
	{"Select", "k", "select:previous"},
	{"Select", "ctrl+p", "select:previous"},
	{"Select", "down", "select:next"},
	{"Select", "j", "select:next"},
	{"Select", "ctrl+n", "select:next"},
	{"Select", "pgup", "select:pageUp"},
	{"Select", "pgdown", "select:pageDown"},
	{"Select", "home", "select:first"},
	{"Select", "end", "select:last"},
	{"Select", "enter", "select:accept"},
	{"Select", "esc", "select:cancel"},

	{"Tabs", "tab", "tabs:next"},
	{"Tabs", "right", "tabs:next"},
	{"Tabs", "shift+tab", "tabs:previous"},
	{"Tabs", "left", "tabs:previous"},

	{"Transcript", "ctrl+c", "transcript:exit"},
	{"Transcript", "esc", "transcript:exit"},
	{"Transcript", "q", "transcript:exit"},
	{"Transcript", "ctrl+o", "transcript:exit"},
	{"Transcript", "up", "scroll:lineUp"},
	{"Transcript", "k", "scroll:lineUp"},
	{"Transcript", "ctrl+p", "scroll:lineUp"},
	{"Transcript", "down", "scroll:lineDown"},
	{"Transcript", "j", "scroll:lineDown"},
	{"Transcript", "enter", "scroll:lineDown"},
	{"Transcript", "ctrl+n", "scroll:lineDown"},
	{"Transcript", "ctrl+u", "scroll:halfPageUp"},
	{"Transcript", "ctrl+d", "scroll:halfPageDown"},
	{"Transcript", "u", "scroll:halfPageUp"},
	{"Transcript", "d", "scroll:halfPageDown"},
	{"Transcript", "b", "scroll:fullPageUp"},
	{"Transcript", "ctrl+b", "scroll:fullPageUp"},
	{"Transcript", "pgup", "scroll:fullPageUp"},
	{"Transcript", "space", "scroll:fullPageDown"},
	{"Transcript", "f", "scroll:fullPageDown"},
	{"Transcript", "ctrl+f", "scroll:fullPageDown"},
	{"Transcript", "pgdown", "scroll:fullPageDown"},
	{"Transcript", "g", "scroll:top"},
	{"Transcript", "home", "scroll:top"},
	{"Transcript", "ctrl+home", "scroll:top"},
	{"Transcript", "G", "scroll:bottom"},
	{"Transcript", "end", "scroll:bottom"},
	{"Transcript", "ctrl+end", "scroll:bottom"},

	{"Scroll", "pgup", "scroll:pageUp"},
	{"Scroll", "pgdown", "scroll:pageDown"},
	{"Scroll", "ctrl+home", "scroll:top"},
	{"Scroll", "ctrl+end", "scroll:bottom"},
}

// keymap finds the action of a stroke in a context.
type keymap struct {
	actions map[string]map[string]string
	// problems are the lines of the person's file that could not be used.
	problems []string
}

// fixedKeys cannot be moved: the first two are the way out of the program, and a terminal sends the
// others as the same byte as enter, escape, tab and backspace.
var fixedKeys = []string{"ctrl+c", "ctrl+d", "ctrl+m", "ctrl+[", "ctrl+i", "ctrl+h"}

func newKeymap(file string) *keymap {
	k := &keymap{actions: map[string]map[string]string{}}
	for _, b := range defaultBindings {
		k.set(b.context, b.keys, b.action)
	}
	if file == "" {
		return k
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return k
	}
	var config struct {
		Bindings []struct {
			Context  string             `json:"context"`
			Bindings map[string]*string `json:"bindings"`
		} `json:"bindings"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		k.problems = append(k.problems, err.Error())
		return k
	}
	for _, group := range config.Bindings {
		for keys, action := range group.Bindings {
			normal, err := normalKeys(keys)
			if err != nil {
				k.problems = append(k.problems, err.Error())
				continue
			}
			if slices.Contains(fixedKeys, normal) {
				k.problems = append(k.problems, keys+" cannot be changed")
				continue
			}
			if action == nil {
				k.set(group.Context, normal, "")
				continue
			}
			k.set(group.Context, normal, *action)
		}
	}
	slices.Sort(k.problems)
	return k
}

func (k *keymap) set(context, keys, action string) {
	if k.actions[context] == nil {
		k.actions[context] = map[string]string{}
	}
	k.actions[context][keys] = action
}

// normalKeys writes a stroke, or a chord of several, the way a key press names itself here.
func normalKeys(keys string) (string, error) {
	var out []string
	for _, stroke := range strings.Fields(keys) {
		parts := strings.Split(stroke, "+")
		if strings.HasSuffix(stroke, "++") || stroke == "+" {
			parts = append(strings.Split(strings.TrimSuffix(strings.TrimSuffix(stroke, "+"), "+"), "+"), "+")
			if stroke == "+" {
				parts = []string{"+"}
			}
		}
		key := parts[len(parts)-1]
		mods := map[string]bool{}
		for _, mod := range parts[:len(parts)-1] {
			switch strings.ToLower(mod) {
			case "ctrl", "control":
				mods["ctrl"] = true
			case "alt", "opt", "option", "meta":
				mods["alt"] = true
			case "shift":
				mods["shift"] = true
			case "cmd", "command", "super", "win":
				mods["super"] = true
			default:
				return "", fmt.Errorf("%q is not a modifier, so %q is ignored", mod, keys)
			}
		}
		if len([]rune(key)) > 1 {
			key = strings.ToLower(key)
		}
		if name, ok := map[string]string{"escape": "esc", "return": "enter", "pageup": "pgup", "pagedown": "pgdown"}[key]; ok {
			key = name
		}
		if mods["shift"] && len(mods) == 1 && len(key) == 1 {
			// A shifted letter arrives as the capital it types.
			out = append(out, strings.ToUpper(key))
			continue
		}
		var b strings.Builder
		for _, mod := range []string{"ctrl", "alt", "shift", "super"} {
			if mods[mod] {
				b.WriteString(mod + "+")
			}
		}
		out = append(out, b.String()+key)
	}
	if len(out) == 0 {
		return "", fmt.Errorf("an empty key is ignored")
	}
	return strings.Join(out, " "), nil
}

// strokeOf names a key press. One that types is named by what it types: `?` is shift+/ on one keyboard
// and a key of its own on another.
func strokeOf(msg tea.KeyPressMsg) string {
	if msg.Text != "" && msg.Mod&^tea.ModShift == 0 {
		if msg.Text == " " {
			return "space"
		}
		return msg.Text
	}
	return msg.Keystroke()
}

// find looks a stroke up in the contexts in order. prefix is true when it begins a chord instead.
func (k *keymap) find(keys string, contexts ...string) (action string, bound, prefix bool) {
	for _, context := range contexts {
		if action, ok := k.actions[context][keys]; ok {
			return action, true, false
		}
	}
	for _, context := range contexts {
		for other, action := range k.actions[context] {
			if action != "" && strings.HasPrefix(other, keys+" ") {
				return "", false, true
			}
		}
	}
	return "", false, false
}

// chordWait is how long a chord's first stroke waits for the second.
const chordWait = 3 * time.Second

// action is what a key press means in the contexts. taken is true when the press belongs to a chord,
// whether or not that chord does anything: the second half of a mistyped one must not land in the
// prompt.
func (m *Model) action(msg tea.KeyPressMsg, contexts ...string) (action string, taken bool) {
	stroke := strokeOf(msg)
	if m.chord != "" {
		keys := m.chord + " " + stroke
		late := m.now().Sub(m.chordAt) > chordWait
		m.chord = ""
		if !late {
			action, _, prefix := m.keys.find(keys, contexts...)
			if prefix {
				m.chord, m.chordAt = keys, m.now()
			}
			return action, true
		}
	}
	action, bound, prefix := m.keys.find(stroke, contexts...)
	if prefix && !bound {
		m.chord, m.chordAt = stroke, m.now()
		return "", true
	}
	return action, false
}

// keyFor is the stroke to show for an action, the first of the defaults that still means it.
func (m *Model) keyFor(context, action string) string {
	for _, b := range defaultBindings {
		if b.context == context && b.action == action && m.keys.actions[context][b.keys] == action {
			return b.keys
		}
	}
	for _, keys := range sortedKeys(m.keys.actions[context]) {
		if m.keys.actions[context][keys] == action {
			return keys
		}
	}
	return ""
}

// configHome is the folder of the person's own files for this program, "" when there is none.
func (m *Model) configHome() string {
	if s, ok := m.store.(interface{ ConfigDir() string }); ok {
		return s.ConfigDir()
	}
	return ""
}

func (m *Model) keysFile() string {
	if dir := m.configHome(); dir != "" {
		return filepath.Join(dir, "keybindings.json")
	}
	return ""
}

const keysTemplate = `{
  "$schema": "https://www.schemastore.org/claude-code-keybindings.json",
  "bindings": [
    {
      "context": "Chat",
      "bindings": {
      }
    }
  ]
}
`
