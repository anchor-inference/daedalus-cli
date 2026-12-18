package packages

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

// marketplace is `.claude-plugin/marketplace.json`: a repository that lists packages, its own and
// those of others.
type marketplace struct {
	Name     string `json:"name"`
	Metadata struct {
		PluginRoot string `json:"pluginRoot"`
	} `json:"metadata"`
	Plugins []json.RawMessage `json:"plugins"`

	entries []*entry
}

// entry is one line of it. The same object may say what a manifest says.
type entry struct {
	manifest manifest
	Strict   *bool           `json:"strict"`
	Source   json.RawMessage `json:"source"`
}

// Several is a repository with more than one package, of which the wanted ones have to be named.
type Several struct {
	Source sources.Source
	Found  []Listed
}

// Listed is a package a marketplace has.
type Listed struct{ Name, Description string }

func (e Several) Error() string {
	text := fmt.Sprintf("there are %d packages in %s. Name those you want behind it:", len(e.Found), e.Source)
	for _, l := range e.Found {
		about := strings.Join(strings.Fields(l.Description), " ")
		if r := []rune(about); len(r) > 100 {
			about = string(r[:99]) + "…"
		}
		text += "\n  " + l.Name + "  " + about
	}
	return text
}

func readMarketplace(dir string) (*marketplace, error) {
	file := filepath.Join(dir, ".claude-plugin", "marketplace.json")
	// It is read where it was fetched to, and a link there may lead anywhere.
	if st, err := os.Lstat(file); err != nil || !st.Mode().IsRegular() {
		return nil, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var m marketplace
	if err := json.Unmarshal(clean(raw), &m); err != nil {
		return nil, fmt.Errorf("its .claude-plugin/marketplace.json cannot be read: %w", err)
	}
	for _, raw := range m.Plugins {
		e := &entry{}
		if json.Unmarshal(raw, e) == nil && json.Unmarshal(raw, &e.manifest) == nil && e.manifest.Name != "" {
			m.entries = append(m.entries, e)
		}
	}
	return &m, nil
}

func (m *marketplace) find(name string) *entry {
	for _, e := range m.entries {
		if strings.EqualFold(e.manifest.Name, name) {
			return e
		}
	}
	return nil
}

func (m *marketplace) listed() []Listed {
	out := make([]Listed, len(m.entries))
	for i, e := range m.entries {
		out[i] = Listed{e.manifest.Name, e.manifest.Description}
	}
	return out
}

// place says where a package of the marketplace lies: a folder within it, or another source.
func (m *marketplace) place(e *entry) (within string, other *sources.Source, err error) {
	var text string
	if len(e.Source) == 0 || json.Unmarshal(e.Source, &text) == nil {
		if text != "" && !strings.HasPrefix(text, ".") && m.Metadata.PluginRoot != "" {
			text = path.Join(m.Metadata.PluginRoot, text)
		}
		within, err = sources.Inside(text)
		return within, nil, err
	}
	var o struct {
		Source, Repo, URL, Path, Ref, SHA, SHA256 string
	}
	if err := json.Unmarshal(e.Source, &o); err != nil {
		return "", nil, fmt.Errorf("the source of %s cannot be read", e.manifest.Name)
	}
	address := first(o.URL, o.Repo)
	switch o.Source {
	case "github", "url", "git", "git-subdir", "archive":
	default:
		return "", nil, fmt.Errorf("%s comes from %q, which dae does not fetch from: to install it would run a program", e.manifest.Name, o.Source)
	}
	source, err := sources.Parse(address, os.DevNull, "")
	if err != nil {
		return "", nil, fmt.Errorf("the source of %s: %w", e.manifest.Name, err)
	}
	if source.Kind == sources.Folder || (source.Kind == sources.Archive) != (o.Source == "archive") {
		return "", nil, fmt.Errorf("the source of %s is not an address", e.manifest.Name)
	}
	if source.Path, err = sources.Inside(first(o.Path, source.Path)); err != nil {
		return "", nil, err
	}
	// The commit is what the marketplace has looked at; a branch may have moved since.
	source.Ref, source.SHA256 = first(o.SHA, o.Ref, source.Ref), o.SHA256
	if strings.HasPrefix(source.Ref, "-") {
		return "", nil, fmt.Errorf("the version of %s is not one", e.manifest.Name)
	}
	return "", &source, nil
}
