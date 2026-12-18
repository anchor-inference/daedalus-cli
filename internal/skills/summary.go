package skills

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/sources"
)

// Summary is what a person reads before they say yes, without the text of the skill itself.
func (o *Offer) Summary() string {
	lines := []string{o.Name + ": " + o.Description, ""}
	from := "written in this conversation"
	if o.Source != nil {
		from = o.Source.String()
		if o.Commit != "" {
			from += ", commit " + o.Commit
		}
	}
	lines = append(lines, "From: "+from)
	switch {
	case o.Changed:
		lines = append(lines, "Takes the place of the skill "+o.Name+" you have, which did not come from there or was changed since: that text is lost")
	case o.Before != nil:
		lines = append(lines, "Takes the place of the skill "+o.Name+" you have")
	}
	if o.Before != nil {
		lines = append(lines, Changes(o.Before, o.Files)...)
	} else {
		names := make([]string, len(o.Files))
		for i, f := range o.Files {
			names[i] = f.Path
		}
		lines = append(lines, "Files: "+Few(names))
	}
	if programs := o.Programs(); len(programs) > 0 {
		lines = append(lines, "Programs in it, which the agent may run: "+Few(programs))
	}
	if o.Head.Tools != "" {
		lines = append(lines, "While it is in use the agent needs no permission for: "+o.Head.Tools)
	}
	if o.Head.Hooks {
		lines = append(lines, "Brings hooks: commands that run by themselves while it is in use")
	}
	return strings.Join(lines, "\n")
}

// Asks says whether an update brings something that runs and that the person has not seen: a program, a
// right or a hook that is new or different.
func (o *Offer) Asks() bool {
	added, changed, _ := sources.Difference(o.Before, o.Files)
	for _, f := range append(added, changed...) {
		if f.Program {
			return true
		}
	}
	return o.Head.Tools != o.old.Tools || o.Head.Hooks
}

// Place is where it will lie.
func (s Store) Place(o *Offer) string { return filepath.Join(s.OwnDir(), o.Name) }

// Changes says in lines which files differ.
func Changes(before, after []sources.File) []string {
	added, changed, removed := sources.Difference(before, after)
	var lines []string
	for _, part := range []struct {
		word  string
		files []sources.File
	}{{"New files", added}, {"Changed files", changed}, {"Files that go", removed}} {
		names := make([]string, len(part.files))
		for i, f := range part.files {
			names[i] = f.Path
		}
		if len(names) > 0 {
			lines = append(lines, part.word+": "+Few(names))
		}
	}
	return lines
}

// Few names the first of many.
func Few(names []string) string {
	const most = 15
	if len(names) > most {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
	}
	return strings.Join(names, ", ")
}
