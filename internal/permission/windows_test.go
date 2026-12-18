package permission

import (
	"path/filepath"
	"runtime"
	"testing"
)

// What lies outside the folder, as it is written on Windows: for Git Bash, for PowerShell and for both.
func TestWindowsPathsOutsideTheFolder(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the paths are those of Windows")
	}
	w := newWorld(t)
	slashes := filepath.ToSlash(w.other)
	drive := "/" + slashes[:1] + slashes[2:]
	for command, want := range map[string]Action{
		"touch /outside-the-folder":       MustAsk,
		"mkdir /c/outside-the-folder":     MustAsk,
		"echo x > /outside-the-folder":    MustAsk,
		"cat " + slashes + "/notes.txt":   MustAsk,
		"cat " + drive + "/notes.txt":     MustAsk,
		"cat '" + w.other + `\notes.txt'`: MustAsk,
		`cat '..\..\srv\other\notes.txt'`: MustAsk,
		`cat '~\.ssh\id_rsa'`:             MustAsk,
		"cat $OTHER/notes.txt":            MustAsk,
		"go test ./... > /dev/null 2>&1":  Allowed,
		"grep -rn '/api/users' src":       Allowed,
		`grep -rn '\d+\s' src`:            Allowed,
		`grep -rn '\d' src`:               Allowed,
		`type 'src\a.go'`:                 Allowed,
		"touch src/b.go":                  Allowed,
	} {
		if v := w.policy(Auto).Judge(Call{Tool: "Bash", Command: command}); v.Action != want {
			t.Errorf("%q: %s %s", command, answers[v.Action], v.Reason)
		}
	}
	shell := New(Config{Cwd: w.cwd, Home: w.home, Mode: Auto, Env: func(string) string { return "" }})
	for command, want := range map[string]Action{
		"Get-Content " + w.other + `\notes.txt`: MustAsk,
		`Set-Content ..\new.txt x`:              MustAsk,
		`Get-Content .\a.go`:                    Allowed,
		`$x -match '\d+'`:                       Allowed,
	} {
		if v := shell.Judge(Call{Tool: "PowerShell", Command: command}); v.Action != want {
			t.Errorf("%q in PowerShell: %s %s", command, answers[v.Action], v.Reason)
		}
	}
}
