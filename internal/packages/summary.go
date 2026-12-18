package packages

import (
	"fmt"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/skills"
	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

// Ref says in short which version it is.
func (p *Package) Ref() string {
	commit := p.Commit
	if len(commit) > 7 {
		commit = commit[:7]
	}
	switch {
	case p.Version != "" && commit != "":
		return p.Version + " (" + commit + ")"
	case p.Version != "":
		return p.Version
	}
	return commit
}

// Contents says in a few words what it brings.
func (p *Package) Contents() string {
	var out []string
	for _, part := range []struct {
		n    int
		what string
	}{{len(p.Skills), "skill"}, {len(p.Commands), "command"}, {len(p.Agents), "agent"}, {p.hooks(), "hook"}, {len(p.MCPServers), "MCP server"}} {
		if part.n == 1 {
			out = append(out, "1 "+part.what)
		} else if part.n > 1 {
			out = append(out, fmt.Sprintf("%d %ss", part.n, part.what))
		}
	}
	return strings.Join(out, ", ")
}

func (p *Package) hooks() int {
	n := 0
	for _, groups := range p.Hooks {
		for _, group := range groups {
			g, _ := group.(map[string]any)
			list, _ := g["hooks"].([]any)
			n += len(list)
		}
	}
	return n
}

// New are the lines about what runs that the installed version does not have, and the files that may run
// and are new or different. An update that has some asks the person again.
func (o *Offer) New() []string {
	var before []string
	if o.Was != nil {
		before = o.Was.Runs
	}
	var out []string
	for _, line := range o.Runs {
		if !slices.Contains(before, line) {
			out = append(out, line)
		}
	}
	added, changed := sources.MayRun(o.Before, o.Files, o.Runs)
	if len(added) > 0 {
		out = append(out, "new files that may run: "+skills.Few(added))
	}
	if len(changed) > 0 {
		out = append(out, "changed files that may run: "+skills.Few(changed))
	}
	return out
}

func programs(files []sources.File) []string {
	var out []string
	for _, f := range files {
		if f.Program {
			out = append(out, f.Path)
		}
	}
	return out
}

// Summary is what a person reads before they say yes. What runs on their machine comes first.
func (o *Offer) Summary() string {
	p := o.Package
	head := first(p.Title, p.Name)
	if p.Title != "" && p.Title != p.Name {
		head += " (" + p.Name + ")"
	}
	if p.Version != "" {
		head += " " + p.Version
	}
	lines := []string{head}
	if p.Description != "" {
		lines = append(lines, p.Description)
	}
	from := "From: " + p.Source.String()
	if p.Plugin != "" && p.Plugin != p.Name {
		from += ", " + p.Plugin
	}
	if p.Commit != "" {
		from += ", commit " + p.Commit
	}
	lines = append(lines, "", from)
	if o.Was != nil {
		lines = append(lines, "Takes the place of "+o.Was.Name+" "+first(o.Was.Ref(), "that you have")+" from "+o.Was.Source.String())
		lines = append(lines, skills.Changes(o.Before, o.Files)...)
	}
	add := func(title string, items []string) {
		if len(items) > 0 {
			lines = append(lines, "", title)
			for _, item := range items {
				lines = append(lines, "  "+item)
			}
		}
	}
	if o.Was != nil {
		add("New in what runs on your machine:", o.New())
	}
	running := p.Runs
	if len(running) > 0 {
		add("Runs on your machine, or has rights there, with your account:", running)
	} else {
		lines = append(lines, "", "Nothing in it runs by itself.")
	}
	if list := programs(o.Files); len(list) > 0 {
		lines = append(lines, "Programs in it, which the agent or a hook may run: "+skills.Few(list))
	}
	names := func(parts []Part) []string {
		out := make([]string, len(parts))
		for i, part := range parts {
			out[i] = part.Name
		}
		return out
	}
	lines = append(lines, "")
	for _, part := range []struct {
		title string
		parts []Part
	}{{"Skills", p.Skills}, {"Commands", p.Commands}, {"Agents", p.Agents}} {
		if len(part.parts) > 0 {
			lines = append(lines, part.title+": "+skills.Few(names(part.parts)))
		}
	}
	add("Settings it reads, given in `env` of config.json:", p.Settings)
	add("Cannot be read, and is not used:", o.Problems)
	if len(p.Needs) > 0 {
		lines = append(lines, "Wants these packages too: "+strings.Join(p.Needs, ", "))
	}
	if len(p.Unused) > 0 {
		lines = append(lines, "Not used by dae: "+strings.Join(p.Unused, ", "))
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}
