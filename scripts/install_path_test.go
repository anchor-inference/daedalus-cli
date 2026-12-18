//go:build unix

package scripts

// What install.sh does so that new terminals find dae, and takes back on --uninstall. The shells that
// are here are started anew, with a PATH that has nothing of ours; scripts/test-install.sh does the
// same in the distributions, as root too.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// person is somebody with a home folder of their own who installs programs already there.
type person struct {
	home, programs string
	env            []string
}

func newPerson(t *testing.T, home string) *person {
	t.Helper()
	assetName(t)
	dir := t.TempDir()
	p := &person{home: filepath.Join(dir, home), programs: filepath.Join(dir, "programs")}
	for _, d := range []string{p.home, p.programs} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, says := range map[string]string{"daedalus-cli": "dae", "dae-engine": "dae-engine"} {
		if err := os.WriteFile(filepath.Join(p.programs, name), []byte("#!/bin/sh\necho '"+says+" 0.26.0'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Named also where it is the default: run as root, the default is the real /usr/local/bin.
	p.env = []string{"HOME=" + p.home, "PATH=" + os.Getenv("PATH"), "PREFIX=" + p.at(".local/bin"), "SHELL=/bin/bash"}
	return p
}

func (p *person) at(name string) string { return filepath.Join(p.home, name) }

func (p *person) write(t *testing.T, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p.at(name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.at(name), []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
}

func (p *person) read(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(p.at(name))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// run pipes install.sh into sh, as people do.
func (p *person) run(t *testing.T, args ...string) string {
	t.Helper()
	script, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{"-s", "--"}, args...)...)
	cmd.Env, cmd.Stdin, cmd.Dir = p.env, bytes.NewReader(script), p.home
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return string(out)
}

// everything is every file below the home folder with what it holds.
func (p *person) everything(t *testing.T) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(p.home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		st, _ := os.Lstat(path)
		found[strings.TrimPrefix(path, p.home+"/")] = st.Mode().String() + "\n" + string(body)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func same(t *testing.T, want, got map[string]string) {
	t.Helper()
	for name := range want {
		if got[name] != want[name] {
			t.Errorf("%s was\n%s\nand is\n%s", name, want[name], got[name])
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s is new:\n%s", name, got[name])
		}
	}
}

// terminals starts every shell there is here as a login and as a terminal window does, and checks
// which dae each finds, and that the folder is on its PATH once.
func (p *person) terminals(t *testing.T, dae string, env ...string) {
	t.Helper()
	for _, c := range [][]string{
		{"sh", "-l", "-c"}, {"dash", "-l", "-c"},
		{"bash", "-l", "-c"}, {"bash", "-i", "-c"}, {"bash", "-l", "-i", "-c"},
		{"zsh", "-l", "-c"}, {"zsh", "-i", "-c"}, {"zsh", "-l", "-i", "-c"},
		{"fish", "-l", "-c"}, {"fish", "-i", "-c"}, {"fish", "-l", "-i", "-c"},
	} {
		shell, err := exec.LookPath(c[0])
		if err != nil {
			continue
		}
		cmd := exec.Command(shell, append(c[1:], "command -v dae; printf '%s\\n' \"$PATH\"")...)
		cmd.Env = append([]string{"HOME=" + p.home, "PATH=/usr/bin:/bin", "TERM=dumb"}, env...)
		// An interactive shell would otherwise take the terminal of who runs the tests.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		// A file and not a pipe, and the whole group ended after it: a system's own profile may start a
		// program that stays.
		said, err := os.Create(filepath.Join(t.TempDir(), "said"))
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdout = said
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = said.Close()
		out, _ := os.ReadFile(said.Name())
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) < 2 || lines[len(lines)-2] != dae {
			t.Errorf("%s does not find %s:\n%s", strings.Join(c, " "), dae, out)
			continue
		}
		path := strings.FieldsFunc(lines[len(lines)-1], func(r rune) bool { return r == ':' })
		if c[0] == "fish" && len(path) == 1 {
			path = strings.Split(path[0], " /")
		}
		count := 0
		for _, dir := range path {
			if "/"+strings.TrimPrefix(dir, "/") == filepath.Dir(dae) {
				count++
			}
		}
		if count != 1 {
			t.Errorf("%s has the folder %d times: %s", strings.Join(c, " "), count, lines[len(lines)-1])
		}
	}
}

const marker = "# added by the dae installer"

func TestNewTerminalsFindIt(t *testing.T) {
	for _, home := range []string{"home", "a home's $dir \"x\" `y` \\z"} {
		t.Run(home, func(t *testing.T) {
			p := newPerson(t, home)
			before := p.everything(t)
			if out := p.run(t, p.programs); !strings.Contains(out, "New terminals find it") || !strings.Contains(out, `export PATH="$HOME/.local/bin:$PATH"`) {
				t.Errorf("it does not say what it did:\n%s", out)
			}
			once := p.everything(t)
			if out := p.run(t, p.programs); strings.Contains(out, "New terminals find it") {
				t.Errorf("it says it did again what it had done:\n%s", out)
			}
			same(t, once, p.everything(t))

			p.run(t, "--uninstall")
			same(t, before, p.everything(t))

			// Last: a system's own profile may write to the home folder too.
			p.run(t, p.programs)
			p.terminals(t, p.at(".local/bin/dae"))
		})
	}
}

func TestAFolderOfOnesOwnChoice(t *testing.T) {
	p := newPerson(t, "home")
	folder := filepath.Join(t.TempDir(), `it's "my" $place`, "bin")
	p.env = append(p.env, "PREFIX="+folder+"/")
	p.run(t, p.programs)
	p.run(t, "--uninstall")
	same(t, map[string]string{}, p.everything(t))
	if left, _ := os.ReadDir(folder); len(left) != 0 {
		t.Error(left)
	}
	p.run(t, p.programs)
	p.terminals(t, filepath.Join(folder, "dae"))
}

func TestProfilesKeepWhatTheyAre(t *testing.T) {
	p := newPerson(t, "home")
	// A .bash_profile hides .profile from bash, and the last line of this one has no end.
	p.write(t, ".bash_profile", "export KEPT=1\n# no newline")
	p.write(t, ".bashrc", "alias ll='ls -l'\n")
	p.write(t, "dotfiles/profile", "# mine\n")
	if err := os.Symlink("dotfiles/profile", p.at(".profile")); err != nil {
		t.Fatal(err)
	}
	p.run(t, p.programs)
	if got := p.read(t, ".bash_profile"); !strings.HasPrefix(got, "export KEPT=1\n# no newline\ncase ") || strings.Count(got, marker) != 1 {
		t.Error(got)
	}
	if to, err := os.Readlink(p.at(".profile")); err != nil || to != "dotfiles/profile" {
		t.Errorf("the link is %q, %v", to, err)
	}
	if got := p.read(t, "dotfiles/profile"); !strings.HasPrefix(got, "# mine\ncase ") {
		t.Error(got)
	}
	for _, name := range []string{".bash_profile", ".bashrc", "dotfiles/profile"} {
		if st, err := os.Stat(p.at(name)); err != nil || st.Mode().Perm() != 0o640 {
			t.Errorf("%s: %v %v", name, st.Mode(), err)
		}
	}

	p.run(t, "--uninstall")
	if got := p.read(t, ".bash_profile"); got != "export KEPT=1\n# no newline\n" {
		t.Errorf("%q", got)
	}
	if got := p.read(t, ".bashrc"); got != "alias ll='ls -l'\n" {
		t.Errorf("%q", got)
	}
	if got := p.read(t, ".profile"); got != "# mine\n" {
		t.Errorf("%q", got)
	}
	if _, err := os.Lstat(p.at(".zshrc")); err == nil {
		t.Error("a file that was not there is left")
	}
	p.run(t, p.programs)
	p.terminals(t, p.at(".local/bin/dae"))
}

func TestNoBashProfileIsMade(t *testing.T) {
	p := newPerson(t, "home")
	p.write(t, ".profile", "export FROM_PROFILE=1\n")
	p.run(t, p.programs)
	for _, name := range []string{".bash_profile", ".bash_login"} {
		if _, err := os.Lstat(p.at(name)); err == nil {
			t.Errorf("%s hides .profile from bash", name)
		}
	}
}

func TestAProfileThatPutsItOnPathAlready(t *testing.T) {
	for name, c := range map[string]struct {
		body  string
		added bool
	}{
		"exported":                            {"export PATH=\"$HOME/.local/bin:$PATH\"\n", false},
		"behind the others":                   {"PATH=$PATH:~/.local/bin; export PATH\n", false},
		"in braces":                           {"export PATH=${HOME}/.local/bin:${PATH} # mine\n", false},
		"another folder":                      {"export PATH=\"$HOME/.local/bin2:$PATH\"\n", true},
		"taken back":                          {"PATH=$HOME/.local/bin:$PATH\nPATH=/usr/bin:/bin\n", true},
		"if it was there, as it is on Debian": {"if [ -d \"$HOME/.local/bin\" ] ; then\n    PATH=\"$HOME/.local/bin:$PATH\"\nfi\n", true},
		"a comment":                           {"# export PATH=\"$HOME/.local/bin:$PATH\"\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPerson(t, "home")
			// This process has the folder on its PATH, which says nothing of the next one.
			p.env = append(p.env, "PATH="+p.at(".local/bin")+":"+os.Getenv("PATH"))
			p.write(t, ".bashrc", c.body)
			p.run(t, p.programs)
			if got := p.read(t, ".bashrc") != c.body; got != c.added {
				t.Errorf("a line was added: %v", got)
			}
			p.terminals(t, p.at(".local/bin/dae"))
		})
	}
}

func TestProfilesLeftAlone(t *testing.T) {
	for name, set := range map[string]func(p *person) []string{
		"by the option":   func(*person) []string { return []string{"--no-modify-path"} },
		"by the variable": func(p *person) []string { p.env = append(p.env, "DAE_NO_MODIFY_PATH=1"); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			p := newPerson(t, "home")
			list := p.at("github-path")
			p.env = append(p.env, "GITHUB_PATH="+list)
			args := append(set(p), p.programs)
			before := p.everything(t)
			out := p.run(t, args...)
			after := p.everything(t)
			for _, program := range []string{"dae", "daedalus-cli", "dae-engine"} {
				delete(after, ".local/bin/"+program)
			}
			same(t, before, after)
			if !strings.Contains(out, "The profiles were left alone") || !strings.Contains(out, `export PATH="$HOME/.local/bin:$PATH"`) {
				t.Error(out)
			}
		})
	}
}

func TestAProfileThatCannotBeWritten(t *testing.T) {
	p := newPerson(t, "home")
	// A folder by that name cannot be written to by root either, who may write to a read-only file.
	if err := os.Mkdir(p.at(".bashrc"), 0o755); err != nil {
		t.Fatal(err)
	}
	p.write(t, ".profile", "# mine\n")
	if err := os.Chmod(p.at(".profile"), 0o444); err != nil {
		t.Fatal(err)
	}
	out := p.run(t, p.programs)
	if _, list, ok := strings.Cut(out, "These could not be written"); !ok || !strings.Contains(list, "/.bashrc\n") || !strings.Contains(list, "export PATH=") {
		t.Error(out)
	}
	if os.Geteuid() != 0 && (p.read(t, ".profile") != "# mine\n" || !strings.Contains(out, "/.profile\n")) {
		t.Error(out)
	}
	if _, err := os.Stat(p.at(".local/bin/dae")); err != nil {
		t.Error(err)
	}
}

func TestWhereZshAndFishKeepTheirs(t *testing.T) {
	p := newPerson(t, "home")
	for _, d := range []string{"z", "x"} {
		if err := os.Mkdir(p.at(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"ZDOTDIR=" + p.at("z"), "XDG_CONFIG_HOME=" + p.at("x")}
	p.env = append(p.env, env...)
	p.run(t, p.programs)
	for _, name := range []string{".zshrc", ".zprofile", ".config"} {
		if _, err := os.Lstat(p.at(name)); err == nil {
			t.Errorf("%s was made", name)
		}
	}
	p.run(t, "--uninstall")
	same(t, map[string]string{}, p.everything(t))
	p.run(t, p.programs)
	p.terminals(t, p.at(".local/bin/dae"), env...)
}

func TestZdotdirThatOnlyZshKnows(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip(err)
	}
	p := newPerson(t, "home")
	p.write(t, ".zshenv", "ZDOTDIR=$HOME/z\n")
	p.write(t, "z/.zshrc", "# mine\n")
	p.run(t, p.programs)
	if got := p.read(t, "z/.zshrc"); strings.Count(got, marker) != 1 {
		t.Error(got)
	}
	p.terminals(t, p.at(".local/bin/dae"))
}

// TestWithHardlyAnEnvironment: a container may set neither HOME nor SHELL.
func TestWithHardlyAnEnvironment(t *testing.T) {
	p := newPerson(t, "home")
	p.env = []string{"PATH=" + os.Getenv("PATH"), "PREFIX=" + p.at("bin")}
	p.run(t, p.programs)
	if _, err := os.Stat(p.at("bin/dae")); err != nil {
		t.Error(err)
	}
	p.run(t, "--uninstall")
	same(t, map[string]string{}, p.everything(t))
}

func TestGitHubActions(t *testing.T) {
	p := newPerson(t, "home")
	p.write(t, "list", "/opt/before\n")
	p.env = append(p.env, "GITHUB_PATH="+p.at("list"))
	p.run(t, p.programs)
	p.run(t, p.programs)
	if got := p.read(t, "list"); got != "/opt/before\n"+p.at(".local/bin")+"\n" {
		t.Error(got)
	}
}

func TestAnotherDae(t *testing.T) {
	another := "#!/bin/sh\necho another\n"
	t.Run("in the folder", func(t *testing.T) {
		p := newPerson(t, "home")
		p.write(t, ".local/bin/dae", another)
		if out := p.run(t, p.programs); !strings.Contains(out, "is another program and was left alone") || !strings.Contains(out, "in any folder: daedalus-cli") {
			t.Error(out)
		}
		p.run(t, "--uninstall")
		if got := p.read(t, ".local/bin/dae"); got != another {
			t.Error(got)
		}
	})
	t.Run("before it on PATH", func(t *testing.T) {
		p := newPerson(t, "home")
		p.write(t, "first/dae", another)
		if err := os.Chmod(p.at("first/dae"), 0o755); err != nil {
			t.Fatal(err)
		}
		p.env = append(p.env, "PATH="+p.at("first")+":"+p.at(".local/bin")+":"+os.Getenv("PATH"))
		if out := p.run(t, p.programs); !strings.Contains(out, "Another dae comes first on your PATH: "+p.at("first/dae")) {
			t.Error(out)
		}
	})
}

func TestUninstallWhereThereIsNothing(t *testing.T) {
	p := newPerson(t, "home")
	p.write(t, ".bashrc", "# mine\n")
	before := p.everything(t)
	if out := p.run(t, "--uninstall"); !strings.Contains(out, "There is no dae in ") {
		t.Error(out)
	}
	same(t, before, p.everything(t))
}
