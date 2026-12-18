package foreign

import (
	"bytes"
	"encoding/base64"
	"image"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/ptyd/sidechan/sessions"
)

const (
	// keptPictures is how many pictures come along, the latest ones. All of them are sent with every
	// request, and providers refuse a request with too many.
	keptPictures = 20
	// maxPicture is the largest file a picture is read from.
	maxPicture = 20 << 20
)

// converter takes the turns of a conversation in order and makes messages of them at the end, when the
// result of every call is known.
type converter struct {
	name  string // the program's
	cwd   string
	model string

	said []said
	// open are the calls without a result so far, by the program's id.
	open     map[string]*call
	lastPlan *call
	// command is a line typed with a slash that nothing followed yet.
	command  string
	pictures []*picture
	left     Left
	at       int64
}

// said is a message in the making. Its parts are in the order they came: string, *call or *picture.
type said struct {
	role  string
	at    int64
	parts []any
}

type call struct {
	name     string
	kind     string
	input    map[string]any
	output   *string
	isError  bool
	pictures []*picture
}

type picture struct {
	mime, data, path string
}

func (c *converter) take(t sessions.Turn) {
	if !t.At.IsZero() {
		c.at = t.At.UnixMilli()
	}
	if t.Model == "<synthetic>" {
		return // the program's own words for an error of the provider, which no model said
	}
	if t.Role == sessions.RoleAssistant && t.Model != "" {
		c.model = t.Model
	}
	role := map[string]string{sessions.RoleUser: engine.ImportUser, sessions.RoleAssistant: engine.ImportAssistant}[t.Role]
	m := said{role: role, at: c.at}
	for _, p := range t.Parts {
		switch p.Kind {
		case sessions.KindText:
			text := p.Text
			if role == engine.ImportUser {
				text = plain(text)
			}
			if strings.TrimSpace(text) != "" {
				m.parts = append(m.parts, text)
			}
		case sessions.KindThinking:
			c.left.Thinking = true
		case sessions.KindImage:
			m.parts = append(m.parts, c.picture(p.Mime, p.DataB64, p.Path))
		case sessions.KindToolCall:
			made := &call{name: p.Name, kind: p.ToolKind, input: object(p.Input)}
			c.open[p.CallID] = made
			if isPlan(made) {
				c.lastPlan = made
			}
			m.parts = append(m.parts, made)
		case sessions.KindToolResult:
			c.answer(p)
		case sessions.KindCompaction:
			// Codex keeps some of its summaries encrypted: then everything before it stays.
			if strings.TrimSpace(p.Summary) != "" {
				c.said = append(c.said, said{role: engine.ImportSummary, at: c.at, parts: []any{p.Summary}})
				c.command = ""
			}
		case sessions.KindMeta:
			if line := typed(p); line != "" {
				c.command = line
			}
		}
	}
	if role == "" || len(m.parts) == 0 {
		return
	}
	// A command that only did something in the program needs no mention. One that is answered was the
	// person's message.
	if role == engine.ImportAssistant && c.command != "" {
		c.said = append(c.said, said{role: engine.ImportUser, at: c.at, parts: []any{c.command}})
	}
	c.command = ""
	c.said = append(c.said, m)
}

// answer gives a result to its call. A result nobody asked for is left out: the record of the call was
// lost, and no provider takes one without the other.
func (c *converter) answer(p sessions.Part) {
	asked := c.open[p.CallID]
	if asked == nil {
		return
	}
	delete(c.open, p.CallID)
	output := p.Output
	asked.output, asked.isError = &output, p.IsError
	for _, i := range p.Images {
		asked.pictures = append(asked.pictures, c.picture(i.Mime, i.DataB64, ""))
	}
}

// picture notes one down. Only the latest keep their bytes, so a long conversation does not have to fit
// into memory with all of them.
func (c *converter) picture(mime, data, path string) *picture {
	p := &picture{mime, data, path}
	c.pictures = append(c.pictures, p)
	if old := len(c.pictures) - 1 - keptPictures; old >= 0 {
		*c.pictures[old] = picture{}
	}
	return p
}

func (c *converter) messages() ([]engine.ImportMessage, Left) {
	var out []engine.ImportMessage
	for _, s := range c.said {
		m := engine.ImportMessage{Role: s.role, At: s.at}
		add := func(text string) {
			if len(m.Calls) > 0 {
				// What is said after a call is another message than what was said before it.
				out = append(out, m)
				m = engine.ImportMessage{Role: s.role, At: s.at}
			}
			if m.Text != "" {
				m.Text += "\n\n"
			}
			m.Text += text
		}
		for _, part := range s.parts {
			switch part := part.(type) {
			case string:
				add(part)
			case *picture:
				if fitted, ok := c.fit(part); ok {
					m.Images = append(m.Images, fitted)
				} else {
					add("[image: " + part.name() + "unavailable]")
				}
			case *call:
				if isPlan(part) {
					if part == c.lastPlan {
						add(planText(part.input))
					}
					continue
				}
				name, input, ok := native(part, c.cwd)
				if !ok {
					c.left.Told++
					c.left.Pictures += len(part.pictures)
					add(c.told(part))
					continue
				}
				made := engine.ImportCall{Name: name, Input: input, Output: part.output, IsError: part.isError}
				for _, p := range part.pictures {
					if fitted, ok := c.fit(p); ok {
						made.Images = append(made.Images, fitted)
					} else {
						text := strings.TrimSpace(*made.Output + "\n[image: unavailable]")
						made.Output = &text
					}
				}
				m.Calls = append(m.Calls, made)
			}
		}
		if m.Text != "" || len(m.Images) > 0 || len(m.Calls) > 0 {
			out = append(out, m)
		}
	}
	return out, c.left
}

// told is a call as text: what was asked and what came of it, short.
func (c *converter) told(made *call) string {
	what, arguments := made.name, short(compactJSON(made.input), toldInput)
	if isAgent(made) {
		what = "sub-agent"
		if d := word(made.input, "description", "agent_type", "subagent_type"); d != "" {
			what += " " + short(d, 80)
		}
		arguments = short(word(made.input, "prompt", "message", "task"), toldInput)
	} else if plan := word(made.input, "plan"); plan != "" {
		arguments = clip(plan, toldOutput)
	}
	text := "[" + c.name + " · " + what + "] " + arguments
	if made.output == nil {
		return text + " → no result"
	}
	result := clip(strings.TrimSpace(*made.output), toldOutput)
	if result == "" {
		result = "done"
	}
	if made.isError {
		result = "failed: " + result
	}
	return text + " → " + result
}

// fit is the picture as a provider takes it. Its pixels are decoded here, because one that is cut or
// broken would have every later request refused.
func (c *converter) fit(p *picture) (engine.Image, bool) {
	raw, err := base64.StdEncoding.DecodeString(p.data)
	if p.data == "" && p.path != "" {
		path := strings.TrimPrefix(p.path, "file://")
		if st, e := os.Stat(path); filepath.IsAbs(path) && e == nil && st.Mode().IsRegular() && st.Size() <= maxPicture {
			raw, err = os.ReadFile(path)
		}
	}
	if err == nil && len(raw) > 0 {
		mime := p.mime
		if _, format, e := image.Decode(bytes.NewReader(raw)); e == nil {
			mime = "image/" + format
		} else if mime != "image/webp" { // the one kind that is not decoded here
			err = e
		}
		if err == nil {
			if data, mime, _, err := hands.FitImage(raw, mime); err == nil {
				return engine.Image{Mime: mime, DataB64: base64.StdEncoding.EncodeToString(data), Name: filepath.Base(strings.TrimSuffix(p.name(), ", "))}, true
			}
		}
	}
	c.left.Pictures++
	return engine.Image{}, false
}

// name is the file's, with a comma for what comes after it; empty when there is none.
func (p *picture) name() string {
	if p.path == "" || strings.HasPrefix(p.path, "data:") {
		return ""
	}
	return filepath.Base(p.path) + ", "
}

var (
	reminder    = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	wrapper     = regexp.MustCompile(`(?s)\A\s*<(environment_context|user_instructions|local-command-stdout|local-command-stderr|task-notification|user-prompt-submit-hook)\b.*</(?:environment_context|user_instructions|local-command-stdout|local-command-stderr|task-notification|user-prompt-submit-hook)>\s*\z`)
	commandName = regexp.MustCompile(`(?s)<command-name>\s*(.*?)\s*</command-name>`)
	commandArgs = regexp.MustCompile(`(?s)<command-args>\s*(.*?)\s*</command-args>`)
)

// plain is what the person wrote, without what their program wrapped around it.
func plain(text string) string {
	text = reminder.ReplaceAllString(text, "")
	if wrapper.MatchString(text) {
		return ""
	}
	return strings.TrimSpace(text)
}

// typed is the line of a command in a note the program made of it.
func typed(p sessions.Part) string {
	data, _ := p.Data.(map[string]any)
	text, _ := data["text"].(string)
	name := commandName.FindStringSubmatch(text)
	if name == nil || name[1] == "" {
		return ""
	}
	line := "/" + strings.TrimPrefix(name[1], "/")
	if args := commandArgs.FindStringSubmatch(text); args != nil && args[1] != "" {
		line += " " + args[1]
	}
	return line
}
