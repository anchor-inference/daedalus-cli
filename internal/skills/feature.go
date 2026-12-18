package skills

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

// Feature is the row of the components screen, and gives the agent the tool to install a skill.
type Feature struct{ Store Store }

func (Feature) Info() feature.Info {
	return feature.Info{
		ID: "skills", Title: "Skills and packages",
		Summary: "Know-how the agent reads when a task needs it, and what others publish for agents",
		Description: "A skill is a folder with instructions, and often examples and scripts, for one kind of work. The agent sees one line of each and reads the rest when it needs it. " +
			"A package brings several of them, and also commands, agents, hooks and MCP servers.\n\n" +
			"A few skills come with dae. You can ask the agent to install another, and it shows you what it brings before it does.",
	}
}

func (f Feature) State(context.Context) feature.State { return feature.State{Condition: feature.Ready} }

func (Feature) Settings(context.Context) []feature.Setting {
	return []feature.Setting{
		{Key: "skills", Label: "Skills", Kind: feature.Open, Value: "skills", Help: "What there is, switched on and off, installed, updated and removed."},
		{Key: "packages", Label: "Packages", Kind: feature.Open, Value: "packages", Help: "What you installed from others, and what of it runs on your machine."},
	}
}

func (Feature) Set(_ context.Context, key string, _ any) error {
	return fmt.Errorf("there is no setting %s", key)
}

func (f Feature) Tools(s feature.Session) (feature.Toolbox, error) {
	ctx, stop := context.WithCancel(context.Background())
	return &toolbox{store: f.Store, session: s, ctx: ctx, stop: stop}, nil
}

// InstallSkill is the name of the tool.
const InstallSkill = "InstallSkill"

type toolbox struct {
	store   Store
	session feature.Session
	ctx     context.Context
	stop    func()
}

func (t *toolbox) Close() { t.stop() }

func (t *toolbox) Specs() []engine.ToolSpec {
	text := func(about string) map[string]any { return map[string]any{"type": "string", "description": about} }
	return []engine.ToolSpec{{
		Name: InstallSkill,
		Description: "Install a skill for the person, in all their projects: from a folder, GitHub or an address, or one you wrote.\n" +
			"They see all of it and decide. It can be used at once. Nothing in it is run, so say afterwards what it needs on this machine. " +
			"For a skill of one project only, write it to .agents/skills/<name>/SKILL.md there instead.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"source":  text("A folder, owner/repo[/path][@version] at GitHub, or the address of a git repository, a .zip or a .tar.gz"),
			"content": text("Instead of a source: the whole SKILL.md, with `name` and `description` in its front matter"),
			"replace": map[string]any{"type": "boolean", "description": "Take the place of the skill of that name, when the person wants it changed"},
		}},
		Deferred: true,
	}}
}

func (t *toolbox) Prepare(_, _ string, input map[string]any) (*hands.Prepared, error) {
	from, _ := input["source"].(string)
	content, _ := input["content"].(string)
	replace, _ := input["replace"].(bool)
	if (from == "") == (content == "") {
		return nil, errors.New("give either `source` or `content`")
	}
	p := &hands.Prepared{Call: permission.Call{Confirm: "it brings instructions for every conversation of yours"}, Text: from}
	get := func() (*Offer, error) { return t.store.Written(t.ctx, content) }
	if from != "" {
		home, _ := os.UserHomeDir()
		source, err := sources.Parse(from, t.session.Cwd, home)
		if err != nil {
			return nil, err
		}
		p.Text = source.String()
		if source.Kind == sources.Folder {
			p.First, p.FirstText = &permission.Call{Tool: "Read", Input: map[string]any{"file_path": source.Where}, Reads: []string{source.Where}}, "Read "+source.Where
		} else {
			p.First, p.FirstText = &permission.Call{Tool: "WebFetch", Input: map[string]any{"url": source.Where}}, "Download "+source.String()
		}
		get = func() (*Offer, error) { return t.store.Fetch(t.ctx, source) }
	}
	// What the person saw is what is installed, so it is fetched once.
	var once sync.Mutex
	var offer *Offer
	p.Preview = func() ([]hands.Change, error) {
		once.Lock()
		defer once.Unlock()
		if offer != nil {
			return nil, nil
		}
		o, err := get()
		if err != nil {
			return nil, err
		}
		if o.Before != nil && !replace {
			o.Close()
			return nil, fmt.Errorf("there is a skill %s already. Ask the person whether it should be replaced, and then set `replace`", o.Name)
		}
		offer = o
		context.AfterFunc(t.ctx, o.Close)
		p.Text = o.Summary() + "\n\nSKILL.md:\n\n" + o.Text
		return nil, nil
	}
	p.Run = func(ctx context.Context) hands.Result {
		// Without a question, as in bypass mode, nobody has looked yet.
		if _, err := p.Preview(); err != nil {
			return hands.Result{Text: err.Error(), IsError: true}
		}
		defer offer.Close()
		if err := t.store.Put(ctx, offer); err != nil {
			return hands.Result{Text: err.Error(), IsError: true}
		}
		said := fmt.Sprintf("The skill %s is installed in %s and can be used now.", offer.Name, t.store.Place(offer))
		if err := t.session.Reload(ctx); err != nil {
			said = fmt.Sprintf("The skill %s is installed in %s. This conversation could not take it up (%v); the next one will.", offer.Name, t.store.Place(offer), err)
		}
		return hands.Result{Text: said}
	}
	return p, nil
}
