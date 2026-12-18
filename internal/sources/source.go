// Package sources gets what other people publish: a folder, a git repository or an archive. It brings
// files and nothing else: no program of what it fetches is run, no hook, no filter, no submodule.
package sources

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Kind is how a source is reached.
type Kind string

const (
	Folder  Kind = "folder"
	Git     Kind = "git"
	Archive Kind = "archive"
)

// Source is where something comes from, as it is written down for an update.
type Source struct {
	Kind Kind `json:"kind"`
	// Where is the folder, the address of the repository or that of the archive.
	Where string `json:"where"`
	// Path is the part of it that is wanted, with forward slashes; empty is all.
	Path string `json:"path,omitempty"`
	// Ref is the branch, tag or commit of a repository; empty is its default branch.
	Ref string `json:"ref,omitempty"`
	// SHA256 is what an archive must be, when its publisher says so.
	SHA256 string `json:"sha256,omitempty"`
}

const gitHub = "https://github.com/"

// repository is the owner and the name when it lies at GitHub.
func (s Source) repository() (string, bool) {
	rest, ok := strings.CutPrefix(s.Where, gitHub)
	return strings.TrimSuffix(rest, ".git"), ok && s.Kind == Git
}

// String is the source as a person writes it.
func (s Source) String() string {
	out := s.Where
	if repo, ok := s.repository(); ok {
		out = repo
		if s.Path != "" {
			out += "/" + s.Path
		}
	} else if s.Path != "" {
		out += " (" + s.Path + ")"
	}
	if s.Ref != "" {
		out += "@" + s.Ref
	}
	return out
}

// Page is where the publisher can be looked at, or empty.
func (s Source) Page() string {
	if repo, ok := s.repository(); ok {
		return gitHub + repo
	}
	return ""
}

var (
	ownerRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+(/.*)?$`)
	scpLike   = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[^\\]+$`)
	refName   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/+-]*$`)
	archives  = []string{".tar.gz", ".tgz", ".zip"}
)

// Parse reads what a person or the agent names: a folder, `owner/repo[/path][@version]` at GitHub, the
// address of a git repository or of an archive. Relative folders are taken from cwd.
func Parse(text, cwd, home string) (Source, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Source{}, errors.New("a source is missing: a folder, owner/repo or an address")
	}
	if s, ok := folder(text, cwd, home); ok {
		return s, nil
	}
	rest, ref := text, ""
	// The @ of a name, as in `git@host:…` or `ssh://git@host/…`, is not one of a version: that one comes
	// behind the host.
	host := strings.LastIndex(text, ":")
	if at := strings.Index(text, "://"); at >= 0 {
		host = len(text)
		if slash := strings.Index(text[at+3:], "/"); slash >= 0 {
			host = at + 3 + slash
		}
	}
	if i := strings.LastIndex(text, "@"); i > host && i > 0 {
		rest, ref = text[:i], text[i+1:]
		if !refName.MatchString(ref) || strings.Contains(ref, "..") {
			return Source{}, fmt.Errorf("%q is not the name of a version", ref)
		}
	}
	switch {
	case strings.Contains(rest, "://"):
		return address(rest, ref)
	case scpLike.MatchString(rest):
		return Source{Kind: Git, Where: rest, Ref: ref}, nil
	case ownerRepo.MatchString(rest):
		parts := strings.SplitN(rest, "/", 3)
		s := Source{Kind: Git, Where: gitHub + parts[0] + "/" + strings.TrimSuffix(parts[1], ".git"), Ref: ref}
		if len(parts) == 3 {
			var err error
			if s.Path, err = Inside(parts[2]); err != nil {
				return Source{}, err
			}
		}
		return s, nil
	}
	return Source{}, fmt.Errorf("%q is neither a folder here nor owner/repo nor an address", text)
}

// folder is a source on this machine. With a version behind it, it is a repository there.
func folder(text, cwd, home string) (Source, bool) {
	place := func(text string) string {
		if rest, ok := strings.CutPrefix(filepath.ToSlash(text), "~/"); ok && home != "" {
			return filepath.Join(home, filepath.FromSlash(rest))
		}
		if !filepath.IsAbs(text) {
			return filepath.Join(cwd, text)
		}
		return filepath.Clean(text)
	}
	is := func(path string) bool { st, err := os.Stat(path); return err == nil && st.IsDir() }
	if dir := place(text); is(dir) {
		return Source{Kind: Folder, Where: dir}, true
	}
	if i := strings.LastIndex(text, "@"); i > 0 && refName.MatchString(text[i+1:]) {
		if dir := place(text[:i]); is(dir) {
			return Source{Kind: Git, Where: dir, Ref: text[i+1:]}, true
		}
	}
	return Source{}, false
}

func address(text, ref string) (Source, error) {
	u, err := url.Parse(text)
	if err != nil || u.Host == "" {
		return Source{}, fmt.Errorf("%q is not an address", text)
	}
	if u.User != nil && u.Scheme != "ssh" {
		return Source{}, errors.New("an address with a name or a password in it would be written down with them: leave them out, git knows how to sign in")
	}
	if u.Scheme != "https" && u.Scheme != "ssh" && !(u.Scheme == "http" && loopback(u.Hostname())) {
		return Source{}, fmt.Errorf("%s is not used: what comes over it may have been changed on the way. Use https or ssh", u.Scheme)
	}
	for _, ending := range archives {
		if strings.HasSuffix(strings.ToLower(u.Path), ending) {
			if ref != "" {
				return Source{}, errors.New("an archive is one version: leave out what follows the @")
			}
			return Source{Kind: Archive, Where: text}, nil
		}
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if u.Hostname() == "github.com" && u.Scheme == "https" && len(parts) >= 2 {
		s := Source{Kind: Git, Where: gitHub + parts[0] + "/" + strings.TrimSuffix(parts[1], ".git"), Ref: ref}
		// The address of a page in the browser. A branch with a slash in its name cannot be told from a
		// folder there; such a one is given with @.
		if len(parts) > 3 && (parts[2] == "tree" || parts[2] == "blob") {
			if s.Ref == "" {
				s.Ref = parts[3]
			}
			s.Path = strings.TrimSuffix(strings.Join(parts[4:], "/"), "SKILL.md")
			if s.Path, err = Inside(s.Path); err != nil {
				return Source{}, err
			}
		}
		return s, nil
	}
	return Source{Kind: Git, Where: text, Ref: ref}, nil
}

func loopback(host string) bool { return host == "127.0.0.1" || host == "localhost" || host == "::1" }

// Inside is a path within a folder in its plain form, empty for the folder itself.
func Inside(text string) (string, error) {
	clean := path.Clean(strings.ReplaceAll(text, `\`, "/"))
	if clean == "." {
		return "", nil
	}
	if !filepath.IsLocal(filepath.FromSlash(clean)) || strings.Contains(clean, ":") {
		return "", fmt.Errorf("the path %q leaves the folder", text)
	}
	return clean, nil
}
