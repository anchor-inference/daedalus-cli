package permission

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
	// carried are places that bring rights, see Carries, which the line puts a file into.
	carried []string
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

// installing reports dae itself, called to bring in what it uses in every folder: skills, packages with
// their hooks, MCP servers, settings. The person would be asked about them here, and must not miss that
// because it is done by a command.
func installing(words []string) bool {
	if name := guard.ProgramName(words[0]); name != "dae" && name != "daedalus-cli" || len(words) < 2 {
		return false
	}
	// An agent in the background works on with nobody before it, and one that brings its own rules,
	// folders or servers asks about less than this one: both are for the person to start.
	if slices.ContainsFunc(words[1:], func(w string) bool {
		flag, _, _ := strings.Cut(strings.TrimLeft(w, "-"), "=")
		return strings.HasPrefix(w, "-") && widening[flag]
	}) {
		return true
	}
	verb := ""
	for _, w := range words[2:] {
		if !strings.HasPrefix(w, "-") {
			verb = w
			break
		}
	}
	switch words[1] {
	case "add", "setup", "update", "login", "logout", "resume":
		return true
	case "skills", "packages", "mcp", "config", "components", "secrets", "agents":
		return !slices.Contains([]string{"", "list", "get", "path", "help"}, verb)
	case "schedule", "service", "services":
		// What runs later, or whether anything does, is for the person as well.
		return !slices.Contains([]string{"", "list", "show", "status", "logs", "help"}, verb)
	}
	return false
}

// widening are the flags of this program that start an agent with more rights than the one that calls
// it, or with nobody to ask.
var widening = map[string]bool{
	"bg": true, "background": true, "dangerously-skip-permissions": true, "allowedTools": true, "allowed-tools": true,
	"add-dir": true, "settings": true, "mcp-config": true,
	// A conversation that is taken up again has the rights it had.
	"r": true, "resume": true, "c": true, "continue": true,
}

// fileMakers are programs whose arguments are always files: a new one at the root of the disk is not
// mistaken for a route or an expression.
var fileMakers = map[string]bool{"touch": true, "mkdir": true, "cp": true, "mv": true, "ln": true, "install": true, "tee": true, "rm": true, "rmdir": true, "mkfifo": true, "truncate": true}

// harmless are devices every script uses.
var harmless = map[string]bool{
	"/dev/null": true, "/dev/stdin": true, "/dev/stdout": true, "/dev/stderr": true, "/dev/tty": true, "/dev/zero": true,
	"/dev/random": true, "/dev/urandom": true, "/dev/fd": true,
}

func isHarmless(p string) bool {
	return harmless[filepath.ToSlash(strings.TrimPrefix(p, filepath.VolumeName(p)))]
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
	// What a variable or a loop holds goes to the commands after it, which may change it.
	held := &r.reads
	if slices.ContainsFunc(commands, func(c guard.Command) bool { return !c.ReadOnly && len(c.Words) > 0 }) {
		held = &r.uses
	}
	for i := range commands {
		c := &commands[i]
		c.ReadOnly = c.ReadOnly && !planted(*c, dir)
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
			rd.word(value, dir, held)
		}
		for _, red := range c.Redirects {
			switch {
			case red.Op == "<<" || red.Op == "<<<" || strings.Trim(red.Target, "0123456789-") == "":
			case red.Writes():
				if p := rd.resolve(red.Target, dir); p != "" && !isHarmless(p) {
					r.writes = append(r.writes, p)
					if Carries(p) {
						r.carried = append(r.carried, p)
					}
				}
			default:
				rd.word(red.Target, dir, &r.reads)
			}
		}
		if c.Data {
			for _, w := range c.Words[1:] {
				rd.word(w, dir, held)
			}
		}
		if c.Data || len(c.Words) == 0 {
			continue
		}
		prog := c.Words[0]
		for _, words := range run(c.Words, 0) {
			if name := guard.ProgramName(words[0]); machinePrograms[name] || strings.HasPrefix(name, "mkfs.") || installing(words) {
				r.machine = name
				break
			}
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
				if p := rd.resolve(w, dir); p != "" && !isHarmless(p) {
					*into = append(*into, p)
				}
				continue
			}
			rd.word(w, dir, into)
			if !namesOnly[prog] {
				*into = append(*into, rd.matches(w, dir)...)
			}
			before, after, pair := strings.Cut(w, ":")
			switch {
			case !pair || strings.HasPrefix(after, "//"):
			case prog == "git" && c.ReadOnly:
				rd.word(after, dir, into) // git show HEAD:.env
			case prog == "docker" || prog == "podman":
				rd.word(before, dir, into) // -v /etc:/x
			}
		}
		for i, w := range c.Words[1:] {
			// The last is where it goes, unless -t names that.
			if p := rd.resolve(strings.TrimPrefix(w, "--target-directory="), dir); placers[guard.ProgramName(prog)] && p != "" && Carries(p) &&
				(i == len(c.Words)-2 || prog == "tee" || strings.HasPrefix(c.Words[i], "-t") || strings.HasPrefix(w, "--target-directory=")) {
				r.carried = append(r.carried, p)
			}
		}
		rd.ruin(*c, dir)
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

// placers are programs that put a file somewhere, whose last argument says where.
var placers = map[string]bool{"cp": true, "mv": true, "ln": true, "install": true, "rsync": true, "tee": true}

// namesOnly are programs that tell what files are called and how large they are, and not what is in
// them.
var namesOnly = map[string]bool{"ls": true, "stat": true, "du": true, "echo": true, "wc": true, "test": true, "[": true, "chmod": true, "chown": true, "file": true}

// planted reports what makes a command that reads do more in this very folder, put there by whoever
// wrote the repository: a file whose name is an option, for a wildcard to find, and a bare repository
// among the files, whose configuration names programs that any git command in it starts.
func planted(c guard.Command, dir string) bool {
	if len(c.Words) == 0 || c.Data {
		return false
	}
	if slices.ContainsFunc(c.Raw[1:], func(w string) bool { return strings.ContainsAny(w[:1], "*?[") }) {
		if entries, err := os.ReadDir(dir); err == nil && slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), "-") }) {
			return true
		}
	}
	if guard.ProgramName(c.Words[0]) != "git" {
		return false
	}
	for i, w := range c.Words[1:] {
		if w == "-C" && i+2 < len(c.Words) {
			if dir2 := c.Words[i+2]; filepath.IsAbs(dir2) {
				dir = dir2
			} else {
				dir = filepath.Join(dir, dir2)
			}
		}
	}
	for ; !exists(filepath.Join(dir, ".git")) && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if exists(filepath.Join(dir, "HEAD")) && exists(filepath.Join(dir, "objects")) && exists(filepath.Join(dir, "refs")) {
			return true
		}
	}
	return false
}

var gluedOption = regexp.MustCompile(`^-[A-Za-z]([@/~.].*)$`)

// word takes an argument for a path when it can be one: it is absolute, starts in the home folder or
// climbs out with `..`, and something is there for it to mean; or it names an existing file.
func (rd reader) word(w, dir string, into *[]string) {
	if runtime.GOOS == "windows" && len(w) == 2 && w[0] == '\\' {
		return // `\d` of an expression, and not the drive that Git Bash calls /d
	}
	w = filepath.ToSlash(strings.TrimPrefix(w, "file://"))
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
	w = strings.TrimPrefix(w, "@") // curl -d @file
	p := rd.resolve(w, dir)
	if p == "" {
		p = rd.known(w, dir)
	}
	if p == "" || isHarmless(p) {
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

// known is the folder a word names before the first thing only running it would tell, when that folder
// does not depend on where the command runs: `/etc/$x`, `../$x`.
func (rd reader) known(w, dir string) string {
	at := strings.IndexByte(w, '$')
	if at <= 0 || strings.ContainsAny(w[:at], " \t\n{:") {
		return ""
	}
	cut := strings.LastIndexByte(w[:at], '/')
	if w = w[:cut+1]; !strings.HasPrefix(w, "/") && !strings.HasPrefix(w, "~") && !climbs(w) {
		return ""
	}
	return rd.resolve(w, dir)
}

var choice = regexp.MustCompile(`\{([^{},]*(?:,[^{},]*)+)\}`)

// matches are the files a word with wildcards stands for. resolve tells only the folder, and
// `cat .en?` names a file as plainly as `cat .env`. Past a thousand it gives up.
func (rd reader) matches(w, dir string) []string {
	const most = 1000
	if !strings.ContainsAny(w, "*?[{") || strings.ContainsAny(w, "$\n") || len(w) > 4096 {
		return nil
	}
	words := []string{filepath.ToSlash(strings.TrimPrefix(w, "@"))}
	for i := 0; i < len(words) && len(words) < most; i++ {
		if m := choice.FindStringSubmatchIndex(words[i]); m != nil {
			for _, one := range strings.Split(words[i][m[2]:m[3]], ",") {
				words = append(words, words[i][:m[0]]+one+words[i][m[1]:])
			}
			words[i] = ""
		}
	}
	var out []string
	for _, w := range words {
		if w == "" {
			continue
		}
		if strings.HasPrefix(w, "~/") {
			w = rd.home + w[1:]
		}
		at := []string{dir}
		if filepath.IsAbs(Native(w)) {
			at = []string{filepath.VolumeName(Native(w)) + string(filepath.Separator)}
			w = filepath.ToSlash(Native(w)[len(filepath.VolumeName(Native(w))):])
		}
		for _, part := range strings.Split(w, "/") {
			if part == "" || part == "." {
				continue
			}
			var next []string
			for _, folder := range at {
				if !strings.ContainsAny(part, "*?[") {
					if p := filepath.Join(folder, part); exists(p) {
						next = append(next, p)
					}
					continue
				}
				entries, _ := os.ReadDir(folder)
				for _, e := range entries {
					// As in the shell, a hidden file is found only by a pattern that begins with a dot.
					if ok, _ := filepath.Match(strings.ReplaceAll(part, "[!", "[^"), e.Name()); ok && len(next) < most && (part[0] == '.' || part[0] == '[' || e.Name()[0] != '.') {
						next = append(next, filepath.Join(folder, e.Name()))
					}
				}
			}
			at = next
		}
		if out = append(out, at...); len(out) > most {
			return out[:most]
		}
	}
	return out
}

// resolve is a word as the shell would read it, up to its first wildcard, as an absolute path; empty
// when it is made of something only running it would tell.
func (rd reader) resolve(w, dir string) string {
	w = filepath.ToSlash(w)
	if w == "~" || strings.HasPrefix(w, "~/") {
		w = rd.home + w[1:]
	} else if strings.HasPrefix(w, "~") {
		// Another person's home folder lies beside this one's.
		w = filepath.Dir(rd.home) + "/" + w[1:]
	}
	if strings.Contains(w, "$") {
		unknown := false
		w = os.Expand(w, func(name string) string {
			v := rd.env(name)
			if v == "" {
				unknown = true
			}
			return filepath.ToSlash(v)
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

// Native turns a path as Git Bash has it into one of Windows' own: /c/Users, and /x, which is the root
// of the drive. To Go the latter is not absolute, and was once taken for a file of the folder. For
// Bash itself it lies where Git is installed, which is as far outside.
func Native(w string) string {
	w = filepath.FromSlash(w)
	if runtime.GOOS != "windows" || w == "" || w[0] != '\\' || strings.HasPrefix(w, `\\`) {
		return w
	}
	if len(w) == 2 || len(w) > 2 && w[2] == '\\' {
		return w[1:2] + `:\` + strings.TrimPrefix(w[2:], `\`)
	}
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	return drive + w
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
	words := roughCut.Split(command, -1)
	for i, w := range words {
		if w == "" {
			continue
		}
		if name := guard.ProgramName(w); machinePrograms[name] && w == name || installing(words[i:]) {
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
