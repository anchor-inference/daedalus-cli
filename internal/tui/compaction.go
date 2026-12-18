package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// Compaction is when a conversation is summarised without being asked.
type Compaction struct {
	// Off leaves it to /compact.
	Off bool
	// At is a share of the window up to 1, or a number of tokens; 0 is the agent's own choice.
	At float64
}

// Compactor is a backend where the person says when a conversation is summarised.
type Compactor interface {
	// SetCompaction chooses for this session, and with always for every new one as well. nil goes
	// back to the choice for every session, or to the agent's own.
	SetCompaction(ctx context.Context, chosen *Compaction, always bool) (ContextUsage, error)
}

const compactionHelp = "Give a share of the window (70%), a number of tokens (200k), off or default; add always to keep it for new sessions."

// parseCompaction reads the arguments of /autocompact. ok is false for what makes no sense.
func parseCompaction(args string) (chosen *Compaction, always, ok bool) {
	words := strings.Fields(strings.ToLower(args))
	if n := len(words); n > 1 && (words[n-1] == "always" || words[n-1] == "--global" || words[n-1] == "global") {
		always, words = true, words[:n-1]
	}
	if len(words) != 1 {
		return nil, false, false
	}
	word := words[0]
	switch word {
	case "off", "never":
		return &Compaction{Off: true}, always, true
	case "default", "on", "auto":
		return nil, always, true
	}
	unit := 1.0
	for suffix, by := range map[string]float64{"%": 0.01, "k": 1e3, "m": 1e6} {
		if rest, found := strings.CutSuffix(word, suffix); found {
			word, unit = rest, by
			break
		}
	}
	at, err := strconv.ParseFloat(word, 64)
	at *= unit
	// The same bounds as the engine's.
	if err != nil || !(at >= 0.1 && at <= 1 || at >= 20_000 && at < 1e9) {
		return nil, false, false
	}
	return &Compaction{At: at}, always, true
}

func (m *Model) setCompaction(line, args string) tea.Cmd {
	_, tells := m.backend.(ContextSource)
	if _, ok := m.backend.(Compactor); !ok || !tells {
		return m.answer(line, "The server decides when this conversation is summarised.")
	}
	if args == "" {
		return m.openCompaction(line)
	}
	chosen, always, ok := parseCompaction(args)
	if !ok {
		return m.answer(line, compactionHelp)
	}
	return m.keepCompaction(line, chosen, always)
}

func (m *Model) keepCompaction(line string, chosen *Compaction, always bool) tea.Cmd {
	keeper := m.backend.(Compactor)
	return m.side(firstOf(line, "/autocompact"), func(ctx context.Context) (string, error) {
		usage, err := keeper.SetCompaction(ctx, chosen, always)
		if err != nil {
			return "", err
		}
		text := "The conversation is summarised only when you ask with /compact"
		if chosen == nil || !chosen.Off {
			text = "The conversation is summarised by itself at " + formatTokens(usage.CompactAt) + " of " + formatTokens(usage.Window) + " tokens"
		}
		if always {
			return text + ", in this session and in new ones.", nil
		}
		return text + ", in this session.", nil
	})
}

// openCompaction offers the usual thresholds, in tokens of the model at work.
func (m *Model) openCompaction(line string) tea.Cmd {
	sep := " " + m.theme.Glyphs.Separator + " "
	p := &picker{title: "Summarise by itself", loading: true, footer: "enter for this session" + sep + "a for every session" + sep + "esc to cancel"}
	p.loaded = func(m *Model, p *picker, data any) {
		u, ok := data.(ContextUsage)
		if !ok {
			return
		}
		p.subtitle = "Now at " + formatTokens(u.CompactAt) + " of " + formatTokens(u.Window) + " tokens. An exact number: /autocompact 200k"
		p.items = []pickItem{{label: "Default", detail: "near the end of the window", value: (*Compaction)(nil)}}
		for _, percent := range []int{90, 80, 70, 60, 50, 40, 30} {
			share := float64(percent) / 100
			p.items = append(p.items, pickItem{label: fmt.Sprintf("%d%%", percent), detail: formatTokens(int(float64(u.Window)*share)) + " tokens", value: &Compaction{At: share}})
		}
		p.items = append(p.items, pickItem{label: "Never", detail: "only /compact does it", value: &Compaction{Off: true}})
	}
	choose := func(m *Model, item pickItem, always bool) tea.Cmd {
		m.closeDialog()
		return m.keepCompaction(line, item.value.(*Compaction), always)
	}
	p.choose = func(m *Model, item pickItem) tea.Cmd { return choose(m, item, false) }
	p.extra = func(m *Model, msg tea.KeyPressMsg, item *pickItem) (tea.Cmd, bool) {
		if msg.String() != "a" || item == nil {
			return nil, false
		}
		return choose(m, *item, true), true
	}
	m.dialog = p
	return m.load("compaction", func(ctx context.Context) (any, error) { return m.backend.(ContextSource).Context(ctx) })
}
