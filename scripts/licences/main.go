// licences prints what stands in the archives of a release as THIRD_PARTY_LICENSES: every crate and
// module that is linked into one of the two programs on any released system, where its source is, and
// the licence texts its authors ship with it. Run it at the repository's root.
//
// A crate that brings no licence text has that of another one of the same release: of the same
// repository, version and licence, or the one kept here. Without either it fails: somebody then has to
// look.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// toolchains is what no package list names: what the compilers themselves link in, and the data of others.
//
//go:embed toolchains.txt
var toolchains string

// kept are the texts that stand in a repository and in none of the crates it publishes, by release.
var kept = map[string]string{"https://github.com/Nugine/simd 0.8.0 MIT": nugineSimd}

//go:embed nugine-simd.txt
var nugineSimd string

var rustTargets = []string{"x86_64-unknown-linux-musl", "aarch64-unknown-linux-musl", "x86_64-apple-darwin", "aarch64-apple-darwin", "x86_64-pc-windows-msvc", "aarch64-pc-windows-msvc"}

type part struct {
	name, version, licence, source string
	dir                            string
	// release is the same for the crates that one repository publishes together.
	release string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "licences:", err)
		os.Exit(1)
	}
}

func run() error {
	crates, err := crates()
	if err != nil {
		return err
	}
	modules, err := modules()
	if err != nil {
		return err
	}
	var out, sources bytes.Buffer
	texts := map[string][]string{}
	var order []string
	list := func(title string, parts []part) error {
		released := map[string][]string{}
		for _, p := range parts {
			if found, err := licenceTexts(p.dir); err != nil {
				return err
			} else if p.release != "" && len(released[p.release]) == 0 {
				released[p.release] = found
			}
		}
		fmt.Fprintf(&out, "%s\n\n", title)
		slices.SortFunc(parts, func(a, b part) int { return strings.Compare(a.name+" "+a.version, b.name+" "+b.version) })
		for _, p := range parts {
			fmt.Fprintf(&out, "  %s %s  %s\n", p.name, p.version, strings.TrimSpace(p.licence+"  "+p.source))
			if strings.Contains(p.licence, "MPL") {
				fmt.Fprintf(&sources, "  %s %s\n    %s\n", p.name, p.version, p.source)
			}
			found, err := licenceTexts(p.dir)
			if err != nil {
				return err
			}
			if len(found) == 0 {
				found = released[p.release]
			}
			if text := kept[p.release]; len(found) == 0 && text != "" {
				found = []string{strings.TrimSpace(text)}
			}
			if len(found) == 0 {
				return fmt.Errorf("%s %s brings no licence text", p.name, p.version)
			}
			for _, text := range found {
				if texts[text] == nil {
					order = append(order, text)
				}
				texts[text] = append(texts[text], p.name+" "+p.version)
			}
		}
		fmt.Fprintln(&out)
		return nil
	}
	if err := list("In dae-engine:", crates); err != nil {
		return err
	}
	if err := list("In daedalus-cli:", modules); err != nil {
		return err
	}
	set, err := skills()
	if err != nil {
		return err
	}
	if err := list("Skills that come with it, changed:", set); err != nil {
		return err
	}
	fmt.Print("dae contains the software of others, listed here with its licences.\n\n")
	if sources.Len() > 0 {
		fmt.Printf("These parts are under the Mozilla Public License 2.0 and unmodified. Their source code is at\n\n%s\n", sources.String())
	}
	fmt.Print(out.String())
	line := strings.Repeat("=", 100)
	fmt.Printf("%s\n%s", line, toolchains)
	for _, text := range order {
		fmt.Printf("%s\n%s\n\n%s\n", line, strings.Join(texts[text], ", "), text)
	}
	return nil
}

func output(dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env, cmd.Stderr = dir, append(os.Environ(), env...), os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return out, nil
}

// crates are the engine's, without those that only build it.
func crates() ([]part, error) {
	raw, err := output("engine", nil, "cargo", "metadata", "--format-version", "1", "--locked")
	if err != nil {
		return nil, err
	}
	var metadata struct {
		Packages []struct {
			Name, Version, License, Source, Repository string
			ManifestPath                               string `json:"manifest_path"`
		}
	}
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return nil, err
	}
	args := []string{"tree", "--locked", "-p", "dae-engine", "-e", "normal", "--prefix", "none", "--no-dedupe", "-f", "{p}"}
	for _, t := range rustTargets {
		args = append(args, "--target", t)
	}
	tree, err := output("engine", nil, "cargo", args...)
	if err != nil {
		return nil, err
	}
	linked := map[string]bool{}
	for l := range strings.Lines(string(tree)) {
		if f := strings.Fields(l); len(f) > 1 {
			linked[f[0]+" "+strings.TrimPrefix(f[1], "v")] = true
		}
	}
	var parts []part
	for _, p := range metadata.Packages {
		if p.Source == "" || !linked[p.Name+" "+p.Version] {
			continue
		}
		source := "https://crates.io/crates/" + p.Name + "/" + p.Version
		if git, ok := strings.CutPrefix(p.Source, "git+"); ok {
			url, commit, _ := strings.Cut(git, "#")
			url, _, _ = strings.Cut(url, "?")
			source = url + "/tree/" + commit
		}
		release := ""
		if p.Repository != "" && p.License != "" {
			release = p.Repository + " " + p.Version + " " + p.License
		}
		parts = append(parts, part{name: p.Name, version: p.Version, licence: p.License, source: source, dir: filepath.Dir(p.ManifestPath), release: release})
	}
	return parts, nil
}

func modules() ([]part, error) {
	seen := map[string]bool{}
	var parts []part
	for _, system := range []string{"linux", "darwin", "windows"} {
		out, err := output(".", []string{"GOOS=" + system, "CGO_ENABLED=0"}, "go", "list", "-deps", "-f",
			`{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}`, "./cmd/daedalus-cli")
		if err != nil {
			return nil, err
		}
		for l := range strings.Lines(string(out)) {
			f := strings.SplitN(strings.TrimSpace(l), " ", 3)
			if len(f) < 3 || seen[f[0]] {
				continue
			}
			seen[f[0]] = true
			parts = append(parts, part{name: f[0], version: f[1], source: "https://pkg.go.dev/" + f[0] + "@" + f[1], dir: f[2]})
		}
	}
	root, err := output(".", nil, "go", "env", "GOROOT", "GOVERSION")
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSpace(string(root)), "\n")
	return append(parts, part{name: "go", version: strings.TrimPrefix(f[1], "go"), source: "https://go.dev", dir: f[0]}), nil
}

var licenceFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|copyright|notice|unlicense)`)

// licenceTexts are the licence files of a package. A member of a workspace taken from git keeps them
// at the repository's root, which cargo marks with .cargo-ok.
func licenceTexts(dir string) ([]string, error) {
	for {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		var texts []string
		root := false
		for _, e := range entries {
			root = root || e.Name() == ".cargo-ok" || e.Name() == "go.mod"
			if e.Type().IsRegular() && licenceFile.MatchString(e.Name()) && !strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), ".rs") {
				raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					return nil, err
				}
				if text := strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n")); text != "" {
					texts = append(texts, text)
				}
			}
		}
		if len(texts) > 0 || root || dir == filepath.Dir(dir) {
			return texts, nil
		}
		dir = filepath.Dir(dir)
	}
}
