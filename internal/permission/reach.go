package permission

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/guard"
)

// Real is path without `.`, `..` and links. What does not exist yet is taken from its nearest
// folder that does: a new file under a link that leads out of the folder is outside it.
func Real(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for p := path; ; {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, rest)
		}
		// A link to something that is not there yet is created where it points.
		if target, err := os.Readlink(p); err == nil && rest == "" {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
			if target != p {
				return filepath.Clean(target)
			}
		}
		parent := filepath.Dir(p)
		if parent == p {
			return path
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// reach is what a shell line touches, as far as its text tells.
type reach struct {
	// parsed is false for a line that was only searched for paths.
	parsed   bool
	readOnly bool
	commands []guard.Command
	// reads are the paths named to commands that only read, uses those named to any other, writes the
	// targets of redirections.
	reads, uses, writes []string
	// machine is a program whose business is the machine and not the folder.
	machine string
	// ruin is a command that would delete what no task can ask for.
	ruin string
}

// machinePrograms act on the machine as a whole, wherever they are started.
var machinePrograms = map[string]bool{
	"sudo": true, "su": true, "doas": true, "pkexec": true, "runas": true, "shutdown": true, "reboot": true, "halt": true,
	"poweroff": true, "mkfs": true, "fdisk": true, "parted": true, "diskutil": true, "crontab": true, "systemctl": true,
	"launchctl": true, "iptables": true, "nft": true, "useradd": true, "userdel": true, "usermod": true, "passwd": true,
	"visudo": true, "mount": true, "umount": true, "reg": true, "sc": true, "schtasks": true, "bcdedit": true, "format": true,
}

// fileMakers are programs whose arguments are always files: a new one at the root of the disk is not
// mistaken for a route or an expression.
var fileMakers = map[string]bool{"touch": true, "mkdir": true, "cp": true, "mv": true, "ln": true, "install": true, "tee": true, "rm": true, "rmdir": true, "mkfifo": true, "truncate": true}

// harmless are devices every script uses.
var harmless = map[string]bool{
	"/dev/null": true, "/dev/stdin": true, "/dev/stdout": true, "/dev/stderr": true, "/dev/tty": true, "/dev/zero": true,
	"/dev/random": true, "/dev/urandom": true, "/dev/fd": true,
}

type reader struct {
	home   string
	env    func(string) string
	result *reach
}

// reachOf reads a shell line started in cwd.
func reachOf(command, cwd, home string, posix bool, env func(string) string) reach {
	r := reach{}
	rd := reader{home: home, env: env, result: &r}
	if posix {
		r.commands, r.parsed = guard.Split(command)
	}
	if !r.parsed {
		rd.rough(command, cwd)
		return r
	}
	r.readOnly = true
	rd.follow(r.commands, cwd)
	return r
}

func (rd reader) follow(commands []guard.Command, dir string) {
	r := rd.result
	start := dir
	for _, c := range commands {
		into := &r.reads
		if !c.ReadOnly {
			r.readOnly = false
			into = &r.uses
			if dir != start {
				// It runs where the `cd` before it went, whether or not it names a path.
				r.uses = append(r.uses, dir)
			}
		}
		for _, a := range c.Assignments {
			_, value, _ := strings.Cut(a, "=")
			rd.word(value, dir, into)
		}
		for _, red := range c.Redirects {
			switch {
			case red.Op == "<<" || red.Op == "<<<" || strings.Trim(red.Target, "0123456789-") == "":
			case red.Writes():
				if p := rd.resolve(red.Target, dir); p != "" && !harmless[p] {
					r.writes = append(r.writes, p)
				}
			default:
				rd.word(red.Target, dir, &r.reads)
			}
		}
		if c.Data || len(c.Words) == 0 {
			continue
		}
		prog := c.Words[0]
		if name := guard.ProgramName(prog); machinePrograms[name] || strings.HasPrefix(name, "mkfs.") {
			r.machine = name
		}
		if (prog == "cd" || prog == "pushd") && len(c.Words) == 1 {
			dir = rd.home
			continue
		}
		for i, w := range c.Words[1:] {
			if len(c.Inner) > 0 && i > 0 {
				break // `sh -c` is judged by what it runs
			}
			if name := guard.ProgramName(prog); fileMakers[name] && filepath.IsAbs(Native(w)) {
				// Their arguments are files, there already or not.
				if p := rd.resolve(w, dir); p != "" && !harmless[p] {
					*into = append(*into, p)
				}
				continue
			}
			rd.word(w, dir, into)
		}
		rd.ruin(c, dir)
		if prog == "cd" || prog == "pushd" {
			if p := rd.resolve(c.Words[len(c.Words)-1], dir); p != "" {
				dir = p
				r.reads = append(r.reads, p)
			}
			continue
		}
		rd.follow(c.Inner, dir)
	}
}

var gluedOption = regexp.MustCompile(`^-[A-Za-z]([/~].*)$`)

// word takes an argument for a path when it can be one: it is absolute, starts in the home folder or
// climbs out with `..`, and something is there for it to mean; or it names an existing file.
func (rd reader) word(w, dir string, into *[]string) {
	if strings.Contains(w, "://") {
		return
	}
	if strings.HasPrefix(w, "-") {
		if m := gluedOption.FindStringSubmatch(w); m != nil {
			w = m[1]
		} else if _, value, ok := strings.Cut(w, "="); ok {
			w = value
		} else {
			return
		}
	} else if name, value, ok := strings.Cut(w, "="); ok && !strings.ContainsAny(name, "/. ") {
		w = value // dd if=…, make PREFIX=…
	}
	p := rd.resolve(w, dir)
	if p == "" || harmless[p] {
		return
	}
	if strings.HasPrefix(w, "/") && !exists(firstFolder(p)) {
		return // a route, a regular expression: `grep "/api/users"`
	}
	if !filepath.IsAbs(Native(w)) && !strings.HasPrefix(w, "~") && !strings.HasPrefix(w, "$") && !climbs(w) && !exists(p) && !special(w) {
		return
	}
	*into = append(*into, p)
}

// resolve is a word as the shell would read it, up to its first wildcard, as an absolute path; empty
// when it is made of something only running it would tell.
func (rd reader) resolve(w, dir string) string {
	if w == "~" || strings.HasPrefix(w, "~/") {
		w = rd.home + w[1:]
	}
	if strings.Contains(w, "$") {
		unknown := false
		w = os.Expand(w, func(name string) string {
			v := rd.env(name)
			if v == "" {
				unknown = true
			}
			return v
		})
		if unknown {
			return ""
		}
	}
	if w == "" || strings.ContainsAny(w, "\n\x00") || len(w) > 4096 {
		return ""
	}
	if at := strings.IndexAny(w, "*?[{"); at >= 0 {
		w = w[:at]
		if cut := strings.LastIndexByte(w, '/'); cut >= 0 {
			w = w[:cut+1]
		} else {
			w = "."
		}
	}
	w = Native(w)
	if !filepath.IsAbs(w) {
		w = filepath.Join(dir, w)
	}
	return filepath.Clean(w)
}

// Native turns the drive paths of Git Bash (/c/Users) into Windows' own.
func Native(w string) string {
	if runtime.GOOS == "windows" && len(w) >= 2 && w[0] == '/' && (len(w) == 2 || w[2] == '/') {
		return w[1:2] + `:\` + strings.TrimPrefix(w[2:], "/")
	}
	return filepath.FromSlash(w)
}

func climbs(w string) bool {
	return w == ".." || strings.HasPrefix(w, "../") || strings.Contains(w, "/../") || strings.HasSuffix(w, "/..")
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// firstFolder is the first element of an absolute path with its root.
func firstFolder(p string) string {
	vol := filepath.VolumeName(p)
	rest := strings.TrimLeft(p[len(vol):], `/\`)
	if cut := strings.IndexAny(rest, `/\`); cut >= 0 {
		rest = rest[:cut]
	}
	return vol + string(filepath.Separator) + rest
}

var roughCut = regexp.MustCompile("[\\s'\"`();|&<>,=]+")

// rough searches a line that could not be taken apart, or is PowerShell, for paths.
func (rd reader) rough(command, dir string) {
	for _, w := range roughCut.Split(command, -1) {
		if w == "" {
			continue
		}
		if name := guard.ProgramName(w); machinePrograms[name] && w == name {
			rd.result.machine = name
		}
		rd.word(w, dir, &rd.result.uses)
	}
}

// ruin finds an rm of everything: the root, the home folder, or a folder either lies in.
func (rd reader) ruin(c guard.Command, dir string) {
	words := c.Words
	for len(words) > 1 && (words[0] == "sudo" || words[0] == "doas" || words[0] == "nohup" || words[0] == "time" || words[0] == "command") {
		words = words[1:]
	}
	if name := guard.ProgramName(words[0]); name != "rm" && name != "rmdir" {
		return
	}
	deep := false
	for _, w := range words[1:] {
		if strings.HasPrefix(w, "-") && (strings.ContainsAny(w, "rR") && !strings.HasPrefix(w, "--") || w == "--recursive") {
			deep = true
		}
	}
	if !deep {
		return
	}
	for _, w := range words[1:] {
		if strings.HasPrefix(w, "-") {
			continue
		}
		target := strings.TrimSuffix(w, "*")
		if target == "" {
			target = "."
		}
		p := rd.resolve(target, dir)
		if p == "" {
			continue
		}
		if _, holds := below(rd.home, p); holds && rd.home != "" || p == filepath.Dir(p) {
			rd.result.ruin = w
		}
	}
}
