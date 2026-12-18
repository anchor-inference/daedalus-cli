package packages

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/sources"
	"github.com/anchor-inference/daedalus-cli/internal/skills"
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

// Runs are the lines about what runs by itself on the machine of the person or has rights there: the
// hooks, the MCP servers, and the tools and hooks of skills.
func (p *Package) Runs() []string {
	var out []string
	for _, event := range slices.Sorted(maps.Keys(p.Hooks)) {
		for _, group := range p.Hooks[event] {
			g, _ := group.(map[string]any)
			when := event
			if matcher, _ := g["matcher"].(string); matcher != "" {
				when += " (" + matcher + ")"
			}
			list, _ := g["hooks"].([]any)
			for _, one := range list {
				hook, _ := one.(map[string]any)
				line := first(str(hook["command"]), str(hook["url"]))
				if args, ok := hook["args"].([]any); ok {
					line = words(append([]any{line}, args...))
				}
				if names, ok := hook["allowedEnvVars"].([]any); ok && len(names) > 0 {
					line += " with your variables " + words(names)
				}
				out = append(out, "hook "+when+": "+line)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.MCPServers)) {
		server := p.MCPServers[name]
		line := str(server["url"])
		if command := str(server["command"]); command != "" {
			args, _ := server["args"].([]any)
			line = words(append([]any{command}, args...))
		}
		for _, part := range []string{"env", "headers", "headersHelper"} {
			if v, ok := server[part]; ok {
				raw, _ := json.Marshal(v)
				line += " " + part + " " + string(raw)
			}
		}
		out = append(out, "MCP server "+name+": "+line)
	}
	for _, part := range slices.Concat(p.Skills, p.Commands) {
		if part.Tools != "" {
			out = append(out, p.Name+":"+part.Name+" needs no permission for: "+part.Tools)
		}
		if part.Hooks {
			out = append(out, p.Name+":"+part.Name+" brings hooks of its own, in "+part.Path)
		}
	}
	return out
}

func str(v any) string { s, _ := v.(string); return s }

// words writes a command as it is called, with quotes where a word has spaces.
func words(items []any) string {
	out := make([]string, len(items))
	for i, item := range items {
		word := fmt.Sprint(item)
		if word == "" || strings.ContainsAny(word, " \t\n\"'") {
			raw, _ := json.Marshal(word)
			word = string(raw)
		}
		out[i] = word
	}
	return strings.Join(out, " ")
}

func equal(a, b []string) bool { return slices.Equal(a, b) }

// New are the lines about what runs that the installed version does not have, and the programs that
// are new or different. An update that has some asks the person again.
func (o *Offer) New() []string {
	var before []string
	if o.Was != nil {
		before = o.Was.Runs()
	}
	var out []string
	for _, line := range o.Runs() {
		if !slices.Contains(before, line) {
			out = append(out, line)
		}
	}
	added, changed, _ := sources.Difference(o.Before, o.Files)
	if list := programs(added); len(list) > 0 {
		out = append(out, "new programs: "+skills.Few(list))
	}
	if list := programs(changed); len(list) > 0 {
		out = append(out, "changed programs: "+skills.Few(list))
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
	running := p.Runs()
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
	if len(p.Needs) > 0 {
		lines = append(lines, "Wants these packages too: "+strings.Join(p.Needs, ", "))
	}
	if len(p.Unused) > 0 {
		lines = append(lines, "Not used by dae: "+strings.Join(p.Unused, ", "))
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}
