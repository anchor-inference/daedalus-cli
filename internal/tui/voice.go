package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/voice"
)

// Voice listens to the person. It is a part of this terminal, wherever the agent runs.
type Voice interface {
	// Ready looks whether somebody can speak, and with which settings.
	Ready(ctx context.Context) voice.Ready
	Listen(ctx context.Context) voice.Dictation
}

const voiceAction = "voice:pushToTalk"

// A terminal that reports no releases repeats a key that is held: the first time after a while, then
// often. held is the longest pause before the first, gone the one after which the key is no longer down.
// A press shorter than tap is one to begin with, where releases are reported.
const (
	held = 700 * time.Millisecond
	gone = 400 * time.Millisecond
	tap  = 400 * time.Millisecond
)

// onlySilence is said when a microphone has given not one sound for quietFor. Even a quiet room has some.
const (
	onlySilence = "Nothing but silence. Is the microphone muted, or not allowed for this terminal?"
	quietFor    = 2 * time.Second
)

// talking is what the prompt knows about the person's voice.
type talking struct {
	ready voice.Ready
	// bound is the key that was given to it, so that it can be taken away again.
	bound string
	// spoken is the dictation under way, nil while nobody speaks.
	spoken voice.Dictation
	began  time.Time
	// code is the key that began it, 0 after /voice; repeated is when it last came again by itself.
	code     rune
	repeated time.Time
	// releases says that the terminal tells when a key is let go.
	releases bool
	// ended is set when the person has finished and the last words are awaited.
	ended bool
}

// lookAtVoice reads the state and the settings of the component, then does what is wanted with them.
func (m *Model) lookAtVoice(then func(m *Model) tea.Cmd) tea.Cmd {
	v := m.options.Voice
	if v == nil {
		return nil
	}
	return func() tea.Msg {
		ready := v.Ready(m.ctx)
		return thenMsg(func(m *Model) tea.Cmd {
			m.voiceIs(ready)
			if then != nil {
				return then(m)
			}
			return nil
		})
	}
}

// voiceIs binds the key of the settings while there is something behind it. A key the person has bound
// themselves stays what they made it.
func (m *Model) voiceIs(ready voice.Ready) {
	v := &m.voice
	v.ready = ready
	if v.bound != "" {
		delete(m.keys.actions["Chat"], v.bound)
		v.bound = ""
	}
	if _, taken := m.keys.actions["Chat"][ready.Key]; ready.Condition == feature.Ready && !taken {
		m.keys.set("Chat", ready.Key, voiceAction)
		v.bound = ready.Key
	}
}

// slashVoice is /voice: it begins and ends like the key, and says what is missing.
func (m *Model) slashVoice(line, args string) tea.Cmd {
	if args != "" && args != "test" {
		return m.answer(line, "It is /voice to speak, or /voice test to try the microphone.")
	}
	if m.voice.spoken != nil {
		m.finishTalk()
		return nil
	}
	return m.lookAtVoice(func(m *Model) tea.Cmd {
		ready := m.voice.ready
		switch _, here := m.backend.(ComponentKeeper); {
		case ready.Condition == feature.Ready && args == "test":
			return m.openVoiceTest()
		case ready.Condition == feature.Ready:
			return m.beginTalk(0)
		case here && ready.Condition != feature.Unavailable:
			return m.openComponents(voice.ID)
		case ready.Condition == feature.Missing:
			return m.answer(line, "Voice input is not installed on this machine. `dae components install voice` does that.")
		default:
			return m.answer(line, "Voice input cannot be used: "+ready.Text)
		}
	})
}

func (m *Model) beginTalk(code rune) tea.Cmd {
	if m.voice.spoken != nil || m.dialog != nil {
		return nil
	}
	m.suggestion.drop()
	v := &m.voice
	v.spoken, v.began, v.code, v.repeated, v.ended = m.options.Voice.Listen(m.ctx), m.now(), code, time.Time{}, false
	return m.tick()
}

func (m *Model) finishTalk() {
	if !m.voice.ended {
		m.voice.ended = true
		m.voice.spoken.Finish()
	}
}

// hush throws away what is being said.
func (m *Model) hush() tea.Cmd {
	spoken := m.voice.spoken
	m.voice.spoken = nil
	return func() tea.Msg {
		spoken.Cancel()
		return nil
	}
}

// talk is the key.
func (m *Model) talk(msg tea.KeyPressMsg) tea.Cmd {
	v := &m.voice
	now := m.now()
	switch {
	case v.spoken == nil && msg.IsRepeat:
		// It is still down after it has ended one.
	case v.spoken == nil && v.ready.Condition != feature.Ready:
		return m.slashVoice("/voice", "") // the person's own binding, before the component is here
	case v.spoken == nil:
		return m.beginTalk(msg.Code)
	case msg.IsRepeat:
	case !v.releases && msg.Code == v.code && (now.Sub(v.began) < held || now.Sub(v.repeated) < gone):
		v.repeated = now
	default:
		m.finishTalk()
	}
	return nil
}

// talkKey takes the keys that mean something else while the person speaks; the others work as always.
func (m *Model) talkKey(msg tea.KeyPressMsg) (cmd tea.Cmd, done bool) {
	if m.voice.spoken == nil {
		return nil, false
	}
	switch msg.String() {
	case "enter":
		m.finishTalk()
		return nil, true
	case "esc", "ctrl+c":
		return m.hush(), true
	case "ctrl+z":
		// Nothing listens behind a program that is put aside.
		aside, _ := m.act("app:suspend", msg)
		return tea.Sequence(m.hush(), aside), true
	}
	return nil, false
}

// released is a key let go. The key alone counts: whoever lets go of ctrl first has let go as well.
func (m *Model) released(msg tea.KeyReleaseMsg) {
	v := &m.voice
	if v.spoken != nil && v.code != 0 && msg.Code == v.code && m.now().Sub(v.began) >= tap {
		m.finishTalk()
	}
}

// listen looks at a dictation, once a tick.
func (m *Model) listen() tea.Cmd {
	v := &m.voice
	if v.spoken == nil {
		return nil
	}
	if !v.repeated.IsZero() && m.now().Sub(v.repeated) >= gone || m.dialog != nil || m.pager != nil {
		m.finishTalk()
	}
	now := v.spoken.Now()
	if now.Stage != voice.Done {
		return nil
	}
	asked := v.ended
	v.spoken = nil
	if now.Err != nil {
		m.addNotice(NoticeWarning, "Voice input: "+now.Err.Error())
	}
	if now.Text == "" {
		if now.Err == nil {
			m.flash("Nothing was understood")
		}
		return m.commit()
	}
	m.insertSpoken(now.Text)
	m.refreshCompletion()
	if v.ready.Send && asked && now.Err == nil && m.dialog == nil {
		return m.submit(SendDefault)
	}
	return m.commit()
}

// insertSpoken puts words at the cursor, apart from what is around them.
func (m *Model) insertSpoken(text string) {
	buffer, at := []rune(m.editor.Value()), m.editor.Cursor()
	if at > 0 && !unicode.IsSpace(buffer[at-1]) && !strings.ContainsRune("([{\"'`«“", buffer[at-1]) {
		text = " " + text
	}
	if at < len(buffer) && (unicode.IsLetter(buffer[at]) || unicode.IsDigit(buffer[at])) {
		text += " "
	}
	m.editor.InsertText(text)
}

// talkRows stand above the prompt while the person speaks: the loudness, the time and the keys, and
// under them the last of what was understood.
func (m *Model) talkRows() []string {
	v := &m.voice
	if v.spoken == nil {
		return nil
	}
	t := m.theme
	sep := " " + t.Glyphs.Separator + " "
	now := v.spoken.Now()
	var head string
	switch {
	case v.ended:
		head = m.spin() + " " + m.shimmer("Writing it down"+t.Glyphs.Ellipsis, m.frame) + t.Dim().Render(" esc to throw it away")
	case now.Stage == voice.Opening:
		head = t.Faint().Render(t.Glyphs.Bullet) + " " + t.Dim().Render("Opening the microphone"+t.Glyphs.Ellipsis+sep+"esc to stop")
	default:
		hints := "enter to end" + sep + "esc to throw it away"
		cells := 8
		if m.width >= 76 {
			cells = 16
			if key := m.keyFor("Chat", voiceAction); key != "" {
				hints = key + " or " + hints
			}
		}
		head = t.Fg(t.Palette.Error).Render(t.Glyphs.Bullet) + " " + m.loudness(now.Levels, cells) + " " +
			t.Fg(t.Palette.Text).Render(formatElapsed(m.now().Sub(v.began))) + t.Dim().Render(sep+hints)
	}
	out := []string{"", ansi.Truncate(head, m.width, t.Glyphs.Ellipsis)}
	room := max(m.width-resultIndent-1, 8)
	lead := hangPrefix(renderContext{theme: t})
	switch {
	case now.Text != "":
		rows := wrapPlain(now.Text, room)
		if over := len(rows) - 3; over > 0 {
			rows = rows[over:]
			_, rest, _ := strings.Cut(rows[0], " ")
			rows[0] = t.Glyphs.Ellipsis + " " + rest
		}
		for _, row := range rows {
			out = append(out, lead+t.Dim().Render(row))
			lead = strings.Repeat(" ", resultIndent)
		}
	case !v.ended && now.Silent && m.now().Sub(v.began) > quietFor:
		for _, row := range wrapPlain(onlySilence, room) {
			out = append(out, lead+t.Fg(t.Palette.Warning).Render(row))
			lead = strings.Repeat(" ", resultIndent)
		}
	}
	return out
}

// loudness draws the last moments, the newest at the right.
func (m *Model) loudness(levels []float64, cells int) string {
	t := m.theme
	steps := t.Glyphs.Loudness
	var b strings.Builder
	for i := range cells {
		level := 0.0
		if at := len(levels) - cells + i; at >= 0 {
			level = levels[at]
		}
		b.WriteString(steps[min(int(level*float64(len(steps))), len(steps)-1)])
	}
	return t.Fg(t.Palette.Accent).Render(b.String())
}

// voiceTest listens once and shows what came of it, without touching the prompt.
type voiceTest struct {
	spoken voice.Dictation
	began  time.Time
	length time.Duration
}

func (m *Model) openVoiceTest() tea.Cmd {
	d := &voiceTest{}
	m.dialog = d
	return d.listen(m)
}

func (d *voiceTest) listen(m *Model) tea.Cmd {
	d.spoken, d.began, d.length = m.options.Voice.Listen(m.ctx), m.now(), 0
	return m.tick()
}

func (d *voiceTest) runs() bool { return d.spoken.Now().Stage != voice.Done }

func (d *voiceTest) finish(m *Model) {
	if d.length == 0 {
		d.length = m.now().Sub(d.began)
		d.spoken.Finish()
	}
}

func (d *voiceTest) view(m *Model) []string {
	t := m.theme
	sep := " " + t.Glyphs.Separator + " "
	now := d.spoken.Now()
	width := max(m.width-4, 10)
	rows := []string{t.Dim().Render("With " + m.voice.ready.With), ""}
	hint := "r to try again" + sep + "esc to close"
	switch {
	case now.Stage == voice.Done && now.Err != nil:
		for _, row := range wrapPlain(now.Err.Error(), width) {
			rows = append(rows, t.Fg(t.Palette.Warning).Render(row))
		}
	case now.Stage == voice.Done:
		rows = append(rows, t.Fg(t.Palette.Success).Render(t.Glyphs.Check)+" "+t.Dim().Render(fmt.Sprintf("%s of sound%sthe words came %.1f s after it", formatElapsed(d.length), sep, now.Took.Seconds())))
	case d.length > 0:
		hint = "esc to close"
		rows = append(rows, m.spin()+" "+m.shimmer("Writing it down"+t.Glyphs.Ellipsis, m.frame))
	case now.Stage == voice.Opening:
		hint = "esc to close"
		rows = append(rows, t.Faint().Render(t.Glyphs.Bullet)+" "+t.Dim().Render("Opening the microphone"+t.Glyphs.Ellipsis))
	default:
		hint = "enter to end" + sep + "esc to close"
		rows = append(rows, t.Fg(t.Palette.Error).Render(t.Glyphs.Bullet)+" "+m.loudness(now.Levels, min(width-12, 32))+" "+formatElapsed(m.now().Sub(d.began)))
	}
	rows = append(rows, "")
	switch {
	case now.Text != "":
		for _, row := range wrapPlain(now.Text, width) {
			rows = append(rows, t.Fg(t.Palette.Text).Render(row))
		}
	case now.Err != nil:
		rows = rows[:len(rows)-1]
	case now.Stage == voice.Done:
		rows = append(rows, t.Dim().Render("Nothing was understood."))
	case now.Stage == voice.Hearing && now.Silent && m.now().Sub(d.began) > quietFor:
		for _, row := range wrapPlain(onlySilence, width) {
			rows = append(rows, t.Fg(t.Palette.Warning).Render(row))
		}
	default:
		rows = append(rows, t.Dim().Render("Say something, in any language the model knows."))
	}
	return m.framed("Voice input", nil, 0, rows, hint)
}

func (d *voiceTest) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch strokeOf(msg) {
	case "enter", "space", m.voice.bound:
		if d.runs() {
			d.finish(m)
			return nil
		}
		if strokeOf(msg) == "enter" {
			return d.cancel(m)
		}
	case "r":
		if !d.runs() {
			return d.listen(m)
		}
	case "esc", "q":
		return d.cancel(m)
	}
	return nil
}

func (d *voiceTest) cancel(m *Model) tea.Cmd {
	spoken := d.spoken
	m.closeDialog()
	return func() tea.Msg {
		spoken.Cancel()
		return nil
	}
}

func (d *voiceTest) update(*Model, dialogMsg) tea.Cmd { return nil }
