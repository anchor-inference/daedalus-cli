package main

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
)

const skillSet = "internal/skills/set"

// skillSources are the skills that come with dae and are from others, by their folder in the set. They
// are changed here: shortened, and worded for the tools of dae.
var skillSources = map[string]part{
	"accessibility":              {version: "afbb609", licence: "MIT", source: "https://github.com/PracticalSwan/agent-skills"},
	"frontend-design":            {version: "41bbe19", licence: "Apache-2.0", source: "https://github.com/anthropics/skills"},
	"frontend-design/references": {version: "516dee7", licence: "MIT", source: "https://github.com/joshuadavidthomas/agent-skills"},
	"react-best-practices":       {version: "afbb609", licence: "MIT", source: "https://github.com/PracticalSwan/agent-skills, whose rules are those of https://github.com/vercel-labs/agent-skills"},
	"webapp-testing":             {version: "41bbe19", licence: "Apache-2.0", source: "https://github.com/anthropics/skills"},
	"writing":                    {version: "516dee7", licence: "MIT", source: "https://github.com/joshuadavidthomas/agent-skills"},
	"writing/references":         {licence: "zlib, and CC-BY-SA-4.0 for tropes.md", source: "https://github.com/Xe/site, https://en.wikipedia.org/wiki/Wikipedia:Signs_of_AI_writing"},
	"writing-error-messages":     {version: "516dee7", licence: "MIT", source: "https://github.com/joshuadavidthomas/agent-skills"},
}

// skills are the parts of the set that are from others. A licence nobody has listed above is an error,
// and so is an entry whose licence does not travel with it.
func skills() ([]part, error) {
	licensed := map[string]bool{}
	err := filepath.WalkDir(skillSet, func(file string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && strings.HasPrefix(e.Name(), "LICENSE") {
			in, _ := filepath.Rel(skillSet, filepath.Dir(file))
			licensed[filepath.ToSlash(in)] = true
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	var parts []part
	for name, p := range skillSources {
		if !licensed[name] {
			err = errors.Join(err, fmt.Errorf("%s has no LICENSE beside it", path.Join(skillSet, name)))
		}
		delete(licensed, name)
		p.name, p.dir = name, filepath.Join(skillSet, filepath.FromSlash(name))
		parts = append(parts, p)
	}
	for name := range licensed {
		err = errors.Join(err, fmt.Errorf("%s has a licence and no source in scripts/licences/skills.go", path.Join(skillSet, name)))
	}
	return parts, err
}
