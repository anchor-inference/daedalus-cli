package glob

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Rule is one line of a .gitignore.
type Rule struct {
	re      *regexp.Regexp
	negate  bool
	folders bool
	// anchored rules see the path from the file's folder, the others any one name below it.
	anchored bool
}

// ParseRule reads one line; ok is false for a blank line, a comment and a pattern that is none.
func ParseRule(line string) (Rule, bool) {
	line = strings.TrimSuffix(line, "\r")
	if trimmed := strings.TrimRight(line, " "); !strings.HasSuffix(trimmed, `\`) {
		line = trimmed
	}
	if line == "" || strings.HasPrefix(line, "#") {
		return Rule{}, false
	}
	var r Rule
	if strings.HasPrefix(line, "!") {
		r.negate, line = true, line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.folders, line = true, strings.TrimSuffix(line, "/")
	}
	r.anchored = strings.Contains(line, "/")
	line = strings.TrimPrefix(line, "/")
	if line == "" {
		return Rule{}, false
	}
	re, err := Compile(line)
	if err != nil {
		return Rule{}, false
	}
	r.re = re
	return r, true
}

// Match reports whether the rule names rel, a path from the rule's folder.
func (r Rule) Match(rel string, folder bool) bool {
	if r.folders && !folder {
		return false
	}
	if !r.anchored {
		rel = path.Base(rel)
	}
	return r.re.MatchString(rel)
}

// layer is the rules of one folder's ignore file.
type layer struct {
	dir   string
	rules []Rule
}

// Ignore is the ignore files in force at one folder, the outermost first.
type Ignore struct{ layers []layer }

// IgnoreAt is what is in force inside dir: the .gitignore of every folder from the repository's root
// down to it, and the repository's own info/exclude. Outside a repository it is dir's alone.
func IgnoreAt(dir string) Ignore {
	root := RepositoryRoot(dir)
	if root == "" {
		return Ignore{}.Enter(dir)
	}
	ig := Ignore{}
	if rules := readRules(filepath.Join(root, ".git", "info", "exclude")); len(rules) > 0 {
		ig.layers = append(ig.layers, layer{root, rules})
	}
	var chain []string
	for d := dir; ; d = filepath.Dir(d) {
		chain = append(chain, d)
		if d == root || d == filepath.Dir(d) {
			break
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		ig = ig.Enter(chain[i])
	}
	return ig
}

// RepositoryRoot is the nearest folder at or above dir that holds a .git, or empty.
func RepositoryRoot(dir string) string {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// Enter is the ignore with dir's own .gitignore on top.
func (ig Ignore) Enter(dir string) Ignore {
	rules := readRules(filepath.Join(dir, ".gitignore"))
	if len(rules) == 0 {
		return ig
	}
	layers := make([]layer, len(ig.layers), len(ig.layers)+1)
	copy(layers, ig.layers)
	return Ignore{append(layers, layer{dir, rules})}
}

// Ignored reports whether p, an entry of a folder already entered, is left out. The last rule that
// names it decides, the nearest file's before the ones above it.
func (ig Ignore) Ignored(p string, folder bool) bool {
	for i := len(ig.layers) - 1; i >= 0; i-- {
		l := ig.layers[i]
		rel, err := filepath.Rel(l.dir, p)
		if err != nil {
			continue
		}
		rel = Slash(rel)
		for j := len(l.rules) - 1; j >= 0; j-- {
			if l.rules[j].Match(rel, folder) {
				return !l.rules[j].negate
			}
		}
	}
	return false
}

func readRules(file string) []Rule {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	// A .gitignore that is a pipe would hang the walk.
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil
	}
	var rules []Rule
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		if r, ok := ParseRule(scan.Text()); ok {
			rules = append(rules, r)
		}
	}
	return rules
}
