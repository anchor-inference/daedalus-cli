package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
)

// ID is the component's name in the settings.
const ID = "memory"

// The tools.
const (
	Remember = "Remember"
	Recall   = "Recall"
	Forget   = "Forget"
)

// maxIndex is how many characters of names and descriptions stand at the beginning of every
// conversation, about 1500 tokens. What does not fit is counted, and Recall lists it.
const maxIndex = 6000

// Feature is the component.
type Feature struct{ Config feature.Config }

var _ interface {
	feature.Feature
	feature.Tooled
} = Feature{}

func (Feature) Info() feature.Info {
	return feature.Info{ID: ID, Title: "Memory", Summary: "The agent knows in later conversations what it learnt in earlier ones",
		Description: "The agent keeps short facts: who you are and how you want the work done, and what was decided in a project. Their names and descriptions stand at the beginning of each conversation, and it reads a fact when it needs it.\n\n" +
			"Each fact is a Markdown file on this machine that you can read, change and delete, in /memory or with any editor. Say “remember that …” to keep something, “forget that …” to drop it.\n\n" +
			"It costs about 300 tokens at the beginning of a conversation, and some 20 more for each fact."}
}

func (f Feature) State(context.Context) feature.State {
	if !f.Config.On(ID, true) {
		return feature.State{Condition: feature.Off, Text: "The agent begins every conversation anew"}
	}
	n := countFiles(filepath.Join(f.Config.Dir, "memory"))
	return feature.State{Condition: feature.Ready, Text: counted(n, "fact") + " about you"}
}

func countFiles(dir string) int {
	found, _ := os.ReadDir(dir)
	n := 0
	for _, e := range found {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".md") {
			n++
		}
	}
	return n
}

func counted(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func (f Feature) Settings(context.Context) []feature.Setting {
	return []feature.Setting{
		{Key: feature.Enabled, Label: "Use memory", Kind: feature.Toggle, Value: f.Config.On(ID, true),
			Help: "Off, the agent neither reads nor writes facts. Those there are stay. One conversation alone can go without it: see /memory."},
		{Key: "open", Label: "What it remembers", Kind: feature.Open, Value: "/memory"},
	}
}

func (f Feature) Set(_ context.Context, key string, value any) error {
	on, ok := value.(bool)
	if key != feature.Enabled || !ok {
		return fmt.Errorf("memory has no setting %q with such a value", key)
	}
	return f.Config.Set(ID, feature.Enabled, on)
}

// Tools are those of one conversation.
func (f Feature) Tools(s feature.Session) (feature.Toolbox, error) {
	return &toolbox{store: Open(s.ConfigDir, s.DataDir, s.Cwd), session: s, seen: map[string]string{}}, nil
}

// off is the file that says a conversation goes without memory. It is kept, so that one that is taken
// up again tomorrow is as it was left.
func off(dataDir, conversation string) string {
	return filepath.Join(dataDir, "memory", "off", filepath.Base(conversation))
}

// OffFor reports that memory is switched off for one conversation.
func OffFor(dataDir, conversation string) bool {
	if conversation == "" {
		return false
	}
	_, err := os.Stat(off(dataDir, conversation))
	return err == nil
}

// Switch turns memory off for one conversation, or on again.
func Switch(dataDir, conversation string, on bool) error {
	if conversation == "" {
		return errors.New("no conversation is open")
	}
	path := off(dataDir, conversation)
	if on {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

type toolbox struct {
	store   *Store
	session feature.Session

	mu sync.Mutex
	// seen is the version of each fact, by its path, that the model has read or written here. Only
	// over that one does it write without a question.
	seen map[string]string
}

func (t *toolbox) Close() {}

// Specs are the three tools. None of them stands in the model's list: how to call them is said where
// the index is, with their arguments, so that no request is spent on asking for a schema. In the list
// they would cost about 600 tokens in every request of every conversation, for something most
// conversations do once or never.
func (t *toolbox) Specs() []engine.ToolSpec {
	if OffFor(t.session.DataDir, t.session.ID()) {
		return nil
	}
	recall := engine.ToolSpec{Name: Recall, Deferred: true, ReadOnly: true, Parallel: true,
		Description: "Read what is remembered from earlier conversations: a list of all facts, or some of them whole.",
		InputSchema: object(map[string]any{
			"names": map[string]any{"type": "array", "items": text(""), "description": "The facts to read whole"},
			"query": text("Words to look for in all facts. Without names and query, the list of all is given."),
		})}
	if t.session.Ephemeral {
		return []engine.ToolSpec{recall} // nothing of this conversation is to stay
	}
	return []engine.ToolSpec{recall,
		{Name: Remember, Deferred: true,
			Description: "Keep a fact for later conversations, or put a better text in the place of one.",
			InputSchema: object(map[string]any{
				"name":        text("Two to five words with hyphens. An existing name replaces that fact."),
				"description": text("The fact in one line: it is all a later conversation sees at first"),
				"kind":        map[string]any{"type": "string", "enum": kinds, "description": "person: who they are; preference: how they want the work done; project: what is decided or planned; reference: where something is outside of the project"},
				"scope":       scopeSchema("project: this one only; everywhere: all the person's projects"),
				"text":        text("The whole of it in Markdown: the fact, and why; for a preference also when it counts"),
			}, "name", "description", "kind", "text")},
		{Name: Forget, Deferred: true,
			Description: "Delete a fact that is wrong, or that the person wants forgotten.",
			InputSchema: object(map[string]any{"name": text("The fact"), "scope": scopeSchema("Needed when both have one of this name")}, "name")},
	}
}

func object(properties map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

func text(description string) map[string]any {
	if description == "" {
		return map[string]any{"type": "string"}
	}
	return map[string]any{"type": "string", "description": description}
}

func scopeSchema(description string) map[string]any {
	return map[string]any{"type": "string", "enum": []Scope{Project, Everywhere}, "description": description}
}

// Brief is what stands at the end of the system prompt.
func (t *toolbox) Brief() string {
	if OffFor(t.session.DataDir, t.session.ID()) {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Memory\n\nFacts from earlier conversations with this person. Before you rely on one, read it with CallTool Recall {\"names\": [\"…\"]}, and check what may have changed since.\n")
	index := t.index(maxIndex)
	if index == "" {
		index = "\nThere are none yet.\n"
	}
	b.WriteString(index)
	if t.session.Ephemeral {
		return b.String()
	}
	b.WriteString(`
Keep a fact with CallTool Remember {"name": "…", "description": "…", "kind": "person|preference|project|reference", "scope": "everywhere|project", "text": "…"}:
- at once when the person asks for it;
- unasked, when you learn who they are, how they want the work done (a correction, with its reason), what is decided or planned and stands in no file, or where something outside of the project is.

Not what code, history or instruction files tell, not what matters only today, and nothing secret. Write dates out (2026-03-05). One fact in each; correct the one there is under its name. Forget {"name": "…"} drops a wrong one.
`)
	return b.String()
}

// index is the facts in a line each, up to a number of characters.
func (t *toolbox) index(limit int) string {
	var b strings.Builder
	left := 0
	for _, part := range []struct {
		scope Scope
		title string
	}{{Everywhere, "Everywhere:"}, {Project, "This project:"}} {
		facts, err := t.store.List(part.scope)
		if err != nil {
			t.session.Log.Warn("the memory could not be read", "folder", t.store.Folder(part.scope), "err", err)
		}
		titled := false
		for _, f := range facts {
			line := "- " + f.Name + ": " + oneLine(f.Description, maxDescription) + "\n"
			// Half of the room is for each part, and what the first leaves is for the second.
			room := limit
			if part.scope == Everywhere {
				room = limit / 2
			}
			if b.Len()+len(line) > room {
				left++
				continue
			}
			if !titled {
				b.WriteString("\n" + part.title + "\n")
				titled = true
			}
			b.WriteString(line)
		}
	}
	if left > 0 {
		fmt.Fprintf(&b, "\n%d more are not listed here; Recall {} lists all, {\"query\": \"…\"} searches them.\n", left)
	}
	return b.String()
}

func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > limit {
		s = strings.TrimSpace(clip(s, limit-1)) + "…"
	}
	return s
}

func (t *toolbox) Prepare(_, name string, input map[string]any) (*hands.Prepared, error) {
	// Off since the model was told of them, or a tool it was never offered.
	if !slices.ContainsFunc(t.Specs(), func(s engine.ToolSpec) bool { return s.Name == name }) {
		return nil, errors.New("memory is switched off for this conversation")
	}
	str := func(key string) string { s, _ := input[key].(string); return strings.TrimSpace(s) }
	scope := Scope(str("scope"))
	if scope != "" && scope != Project && scope != Everywhere {
		return nil, fmt.Errorf("scope is project or everywhere, not %q", scope)
	}
	// None of these asks the person: what is written is their own memory, in which a conversation shows
	// each change, and /memory lists them and brings back what was deleted.
	call := permission.Call{ReadOnly: true}
	switch name {
	case Recall:
		names, query := list(input["names"]), str("query")
		if one := str("name"); one != "" {
			names = append(names, one)
		}
		return &hands.Prepared{Call: call, Text: strings.Join(append(names, query), " "), Run: func(context.Context) hands.Result { return t.recall(names, query) }}, nil
	case Forget:
		f, err := t.one(str("name"), scope)
		if err != nil {
			return nil, err
		}
		return &hands.Prepared{Call: call, Text: f.Name, MainOnly: true, Run: func(context.Context) hands.Result {
			if err := t.store.Delete(f); err != nil {
				return failed(err)
			}
			return hands.Result{Text: "Forgotten: " + f.Name + " (" + where(f.Scope) + "). The person can bring it back in /memory."}
		}}, nil
	}
	f := Fact{Scope: scope, Name: CleanName(str("name")), Description: oneLine(str("description"), maxDescription), Kind: str("kind"), Text: str("text"), Conversation: t.session.ID()}
	switch {
	case f.Name == "":
		return nil, errors.New("a fact needs a name")
	case f.Text == "" && f.Description == "":
		return nil, errors.New("the fact itself is missing: text")
	case len(f.Text) > maxText:
		return nil, fmt.Errorf("a fact is at most %d KB: keep what a later conversation needs to know, and say where the rest is", maxText>>10)
	case secrets.LooksLikeKey(f.Text + f.Description):
		return nil, errors.New("this has a key in it, and memory is read into every conversation. Leave it out. The person can keep it for your commands with /secrets")
	}
	if f.Description == "" {
		first, _, _ := strings.Cut(f.Text, "\n")
		f.Description = oneLine(strings.TrimLeft(first, "#-* "), maxDescription)
	}
	if f.Text == "" {
		f.Text = f.Description
	}
	if f.Scope == "" {
		// The one there is, or where this kind usually belongs.
		f.Scope = Project
		if f.Kind == Person || f.Kind == Preference {
			f.Scope = Everywhere
		}
		if old, ok := t.store.Find(f.Name); ok {
			f.Scope = old.Scope
		}
	}
	if !slices.Contains(kinds, f.Kind) {
		f.Kind = map[Scope]string{Everywhere: Preference, Project: Decision}[f.Scope]
	}
	return &hands.Prepared{Call: call, Text: f.Name + ": " + f.Description, MainOnly: true, Run: func(context.Context) hands.Result { return t.remember(f) }}, nil
}

func list(v any) []string {
	var out []string
	switch v := v.(type) {
	case string:
		out = append(out, v)
	case []any:
		for _, one := range v {
			if s, ok := one.(string); ok {
				out = append(out, s)
			}
		}
	}
	return slices.DeleteFunc(out, func(s string) bool { return strings.TrimSpace(s) == "" })
}

func failed(err error) hands.Result { return hands.Result{Text: err.Error(), IsError: true} }

func where(s Scope) string {
	if s == Everywhere {
		return "everywhere"
	}
	return "this project"
}

func (t *toolbox) one(name string, scope Scope) (Fact, error) {
	scopes := []Scope{Project, Everywhere}
	if scope != "" {
		scopes = []Scope{scope}
	}
	var found []Fact
	for _, s := range scopes {
		if f, ok := t.store.Find(name, s); ok {
			found = append(found, f)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return Fact{}, fmt.Errorf("there is no fact %q. Recall {} lists them", name)
	}
	return Fact{}, fmt.Errorf("there are two facts named %q: say the scope, project or everywhere", name)
}

func (t *toolbox) remember(f Fact) hands.Result {
	t.mu.Lock()
	defer t.mu.Unlock()
	before := t.seen[t.store.path(f.Scope, f.Name)]
	kept, err := t.store.Put(f, before)
	var changed Changed
	if errors.As(err, &changed) {
		t.seen[t.store.path(f.Scope, f.Name)] = changed.Now.version
		return hands.Result{IsError: true, Text: "Not written: there is a fact of this name already, which you have not read as it is now. Put what still holds of it into yours and call Remember again, or take another name.\n\n" + whole(changed.Now)}
	}
	if err != nil {
		return failed(err)
	}
	t.seen[t.store.path(f.Scope, f.Name)] = kept.version
	return hands.Result{Text: "Remembered " + where(kept.Scope) + ": " + kept.Name}
}

func whole(f Fact) string {
	about := []string{where(f.Scope), f.Kind}
	if f.Updated != "" {
		about = append(about, "written "+f.Updated)
	}
	if f.Conversation != "" {
		about = append(about, "conversation "+f.Conversation)
	}
	s := "## " + f.Name + " (" + strings.Join(about, ", ") + ")\n"
	if f.Description != "" && !strings.HasPrefix(f.Text, f.Description) {
		s += f.Description + "\n\n"
	}
	return s + f.Text
}

func (t *toolbox) recall(names []string, query string) hands.Result {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(names) == 0 && query == "" {
		index := strings.TrimSpace(t.index(40 << 10))
		if index == "" {
			index = "Nothing is remembered yet."
		}
		return hands.Result{Text: index}
	}
	var out []string
	var missing []string
	take := func(f Fact) {
		t.seen[t.store.path(f.Scope, CleanName(f.Name))] = f.version
		out = append(out, whole(f))
	}
	for _, name := range names {
		found := false
		for _, scope := range []Scope{Project, Everywhere} {
			if f, ok := t.store.Find(name, scope); ok {
				take(f)
				found = true
			}
		}
		if !found {
			missing = append(missing, name)
		}
	}
	if query != "" {
		const most = 8
		found := t.search(query)
		for _, f := range found[:min(len(found), most)] {
			take(f)
		}
		if len(found) > most {
			var rest []string
			for _, f := range found[most:] {
				rest = append(rest, f.Name)
			}
			out = append(out, "Also found: "+strings.Join(rest, ", "))
		}
		if len(found) == 0 {
			missing = append(missing, query)
		}
	}
	if len(missing) > 0 {
		out = append(out, "Nothing is remembered as: "+strings.Join(missing, ", ")+". Recall {} lists all facts.")
	}
	return hands.Result{Text: strings.Join(out, "\n\n"), IsError: len(missing) > 0 && len(out) == 1}
}

// search finds the facts with the most of the words in them.
func (t *toolbox) search(query string) []Fact {
	words := strings.Fields(strings.ToLower(query))
	type hit struct {
		fact Fact
		n    int
	}
	var hits []hit
	for _, scope := range []Scope{Project, Everywhere} {
		facts, _ := t.store.List(scope)
		for _, f := range facts {
			text := strings.ToLower(f.Name + " " + f.Description + " " + f.Text)
			n := 0
			for _, w := range words {
				if strings.Contains(text, w) {
					n++
				}
			}
			if n > 0 {
				hits = append(hits, hit{f, n})
			}
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return b.n - a.n })
	out := make([]Fact, len(hits))
	for i, h := range hits {
		out[i] = h.fact
	}
	return out
}
