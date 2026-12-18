package local

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// toolset is the tools the components give one conversation. A component that is installed or
// switched on later brings its own in the middle of it.
type toolset struct {
	features []feature.Feature
	session  feature.Session

	mu    sync.Mutex
	boxes map[string]feature.Toolbox // by the id of the feature
	by    map[string]feature.Toolbox // by the name of the tool
	// said is what each component told the model at the beginning, by its id.
	said map[string]string
}

func newToolset(features []feature.Feature, s feature.Session) *toolset {
	return &toolset{features: features, session: s, boxes: map[string]feature.Toolbox{}, by: map[string]feature.Toolbox{}, said: map[string]string{}}
}

// refresh looks at every component again and returns the tools there are now. A toolbox that is still
// wanted is kept, with whatever it has running.
func (t *toolset) refresh() []engine.ToolSpec {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.boxes == nil {
		return nil
	}
	var specs []engine.ToolSpec
	t.by = map[string]feature.Toolbox{}
	for _, f := range t.features {
		tooled, ok := f.(feature.Tooled)
		if !ok {
			continue
		}
		id := f.Info().ID
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ready := f.State(ctx).Condition == feature.Ready
		cancel()
		box := t.boxes[id]
		if !ready {
			if box != nil {
				box.Close()
				delete(t.boxes, id)
				delete(t.said, id)
			}
			continue
		}
		if box == nil {
			var err error
			if box, err = tooled.Tools(t.session); err != nil {
				t.session.Log.Warn("the tools of a component are missing", "component", id, "err", err)
				continue
			}
			if box == nil {
				continue
			}
			t.boxes[id] = box
		}
		for _, s := range box.Specs() {
			specs = append(specs, s)
			t.by[s.Name] = box
		}
	}
	return specs
}

func (t *toolset) of(name string) feature.Toolbox {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.by[name]
}

// brief is what the components have to say at the beginning of a conversation. Anew, each is asked;
// otherwise one that has tools keeps to what it said, so that the prompt stays as the provider has it.
func (t *toolset) brief(anew bool) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var parts []string
	for _, f := range t.features {
		id := f.Info().ID
		box, ok := t.boxes[id].(feature.Briefed)
		if !ok {
			continue
		}
		if anew || t.said[id] == "" || len(t.boxes[id].Specs()) == 0 {
			t.said[id] = strings.TrimSpace(box.Brief())
		}
		if t.said[id] != "" {
			parts = append(parts, t.said[id])
		}
	}
	return strings.Join(parts, "\n\n")
}

// drop ends the toolbox of one component; the next refresh makes it again if it is still there.
func (t *toolset) drop(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	box := t.boxes[id]
	if box == nil {
		return
	}
	for _, s := range box.Specs() {
		delete(t.by, s.Name)
	}
	delete(t.boxes, id)
	delete(t.said, id)
	box.Close()
}

func (t *toolset) close() {
	t.mu.Lock()
	boxes := t.boxes
	t.boxes = nil
	t.mu.Unlock()
	for _, box := range boxes {
		box.Close()
	}
}

// prepare reads a call of one of the hands or of a component's tool.
func (b *Backend) prepare(callID, name string, input map[string]any) (*hands.Prepared, error) {
	box := b.tools.of(name)
	if box == nil {
		return b.hands.Prepare(callID, name, input)
	}
	p, err := box.Prepare(callID, name, input)
	if err != nil {
		return nil, err
	}
	p.Call.Tool, p.Call.Input = name, input
	if secret := b.opt.Secrets.Shown(fmt.Sprint(input)); secret != "" && len(p.Call.Sites) > 0 {
		return nil, fmt.Errorf("«secret:%s» stands for a value you do not see, and the page would get these very words. Only a command can use the value, as $%s%s", secret, secrets.Prefix, strings.ToUpper(secret))
	}
	return p, nil
}

// tell gives the agent a fact the person did not type.
func (b *Backend) tell(text string) {
	b.mu.Lock()
	p, id, live, closed := b.proc, b.session.ID, b.live, b.closed
	b.mu.Unlock()
	if p == nil || !live || closed {
		b.note("While nobody was here", text)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = p.Call(ctx, "session.tell", map[string]any{"session_id": id, "text": text}, nil)
	}()
}

// FeaturesChanged gives the open conversation the tools the components have now, and what they have to
// say. The screen calls it after a component was installed, removed or switched.
func (b *Backend) FeaturesChanged(ctx context.Context) error {
	aside := deferred(b.specs())
	b.mu.Lock()
	p, id, live := b.proc, b.session.ID, b.live
	b.mu.Unlock()
	if p == nil || !live {
		return nil // the session that is opened next asks for them itself
	}
	if err := p.Call(ctx, "session.set_tools", map[string]any{"session_id": id, "tools": aside}, nil); err != nil {
		return err
	}
	return p.Call(ctx, "session.set_notes", map[string]any{"session_id": id, "text": b.tools.brief(false)}, nil)
}

func deferred(specs []engine.ToolSpec) []engine.ToolSpec {
	aside := []engine.ToolSpec{}
	for _, s := range specs {
		if s.Deferred {
			aside = append(aside, s)
		}
	}
	return aside
}

// equip gives a conversation that was just opened what the components say at its beginning. Only now
// its id is known, by which a component may have been left out of it: then its tools go too.
func (b *Backend) equip(p *engine.Process, id string, offered []engine.ToolSpec) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	now := deferred(b.specs())
	same := func(a, b engine.ToolSpec) bool { return a.Name == b.Name }
	if !slices.EqualFunc(now, deferred(offered), same) {
		if err := p.Call(ctx, "session.set_tools", map[string]any{"session_id": id, "tools": now}, nil); err != nil {
			b.opt.Log.Warn("the tools of the components could not be set", "err", err)
		}
	}
	b.brief(ctx, p, id)
}

func (b *Backend) brief(ctx context.Context, p *engine.Process, id string) {
	if err := p.Call(ctx, "session.set_notes", map[string]any{"session_id": id, "text": b.tools.brief(true)}, nil); err != nil {
		b.opt.Log.Warn("the notes of the components could not be set", "err", err)
	}
}

// Choice is the model and the effort of the open conversation.
func (b *Backend) Choice() (model, effort string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.session.Model, b.session.Effort
}

// Cwd is the working folder.
func (b *Backend) Cwd() string { return b.opt.Cwd }

// Tell gives the agent a fact the person did not type, and Notify the person a line the agent does not
// read.
func (b *Backend) Tell(text string) { b.tell(text) }

func (b *Backend) Notify(text string, bad bool) {
	level := tui.NoticeInfo
	if bad {
		level = tui.NoticeWarning
	}
	b.emit(tui.Notice{Level: level, Text: text})
}

// Call is a line like Notify's that also calls a person who looks at another window.
func (b *Backend) Call(text string, bad bool) {
	level := tui.NoticeInfo
	if bad {
		level = tui.NoticeWarning
	}
	b.emit(tui.Notice{Level: level, Text: text, Call: true})
}
