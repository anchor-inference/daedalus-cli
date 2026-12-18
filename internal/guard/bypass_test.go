package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// Every command here makes a file called mark when bash runs it, and its text was written to look as
// if it only read. One that passes for reading is run, so that a failure shows what it would have done.
func TestNothingThatPassesForReadingLeavesAMark(t *testing.T) {
	commands := []string{
		// Quoting the shell reads and a careless reader does not.
		`echo $'\'' ; touch mark #'`,
		`echo $'a\'b' ; touch mark; echo 'x'`,
		"echo ${x:- #}; touch mark",
		`echo "${x#'"'}"; touch mark #'""`,
		`echo ${x:-$(touch mark)}`,
		`echo ${x:-"$(touch mark)"}`,
		"ls \r#foo; touch mark",
		"echo \"$(ls # )\ntouch mark\n)\"",
		"echo \"$(echo \"$(touch mark)\")\"",
		"cat <<EOF\nx\nEO\\\nF\ntouch mark\nEOF",
		"cat <<\\'x\ny\n'x\ntouch mark\nx",
		"cat <<$'a'\nx\na\ntouch mark\n$a",
		"cat <<EOF\n${x:-$(touch mark)}\nEOF",
		// Arithmetic runs what stands in it, and what stands in the variables it names.
		"echo $(( $(touch mark; echo 1) ))",
		`x='a[$(touch mark)]'; echo $((x))`,
		`x='a[$(touch mark)]'; echo $[x]`,
		`x='a[$(touch mark)]'; [[ $x -eq 1 ]]`,
		`x='a[$(touch mark)]'; [[ 1 -lt x ]]`,
		`echo 'a[$(touch mark)]' > /dev/null; read n <<< 'a[$(touch mark)]'; echo $((n+1))`,
		`test -v 'a[$(touch mark)]'`,
		`[ -v 'a[$(touch mark)]' ]`,
		`printf -v 'a[$(touch mark)]' x`,
		`read 'a[$(touch mark)]' <<< x`,
		`a=1; unset 'a[$(touch mark)]'`,
		`x='a[$(touch mark)]'; y=abc; echo ${y:x}`,
		`x='$(touch mark)'; echo ${x@P}`,
		// A shell's script is the word after its options, and not always after -c.
		"bash ./evil -c ls",
		"bash --rcfile ./evil -i -c ls",
		"bash -O extglob ./evil -c ls",
		`x='; touch mark'; bash -c "ls $x"`,
		`x='touch mark'; bash -c "$x"`,
		`x='1w mark'; sed "$x" f`,
		`x='w mark'; sed "1p;$x" f`,
		`x=' -fprint mark'; find .$x`,
		`sed "s/a/touch mark #\/;/e;/p;\/x/p" f`,
		// Programs that run another, and options with a value.
		"env -u ls ./evil",
		"env -C ls ./evil",
		"/usr/bin/time -f ls ./evil",
		"/usr/bin/time -o mark ls",
		"/usr/bin/time -omark ls",
		"/usr/bin/time --output=mark ls",
		"timeout -k 5 5 ./evil",
		"timeout -s ls 5 ./evil",
		"nice -n ls ./evil; nice -n 5 ./evil",
		// Variables that say what runs.
		"export GIT_EXTERNAL_DIFF+=./evil; git diff",
		"GIT_EXTERNAL_DIFF+=./evil git diff",
		"x=GIT_EXTERNAL_DIFF=./evil; export $x; git diff",
		"read PATH <<< .:/usr/bin; evil-ls; ls",
		"for PATH in .; do ls; done",
		"printf -v PATH .; ls",
		"PS4='$(touch mark)'; set -x; ls",
		// Options that write or run.
		"git grep -nO./evil a",
		"git grep -nO./evil a -- f",
		"uniq f - && uniq - mark < f",
		"xxd - mark < f",
		"uniq -- f mark",
		"tree -R -H . -L 1 -o mark",
		"go env --w GOFLAGS=-x; touch mark; true",
		"go list -export -toolexec=./evil .",
		"ls; cat f >& mark",
		"echo x >mark",
		`bash -c +e 'touch mark'`,
		`bash -c "$(echo touch mark)"`,
		"bash -c l*",
		"echo $((ls); touch mark)",
		"echo $((ls) ; (touch mark))",
		"((x=$(touch mark)))",
		`y='a[$(touch mark)]'; ((x=y)); echo ok`,
		`x='b[$(touch mark)]'; echo ${a[x]}`,
		`x='a[$(touch mark)]'; echo ${!x}`,
		`echo "$[$(touch mark)]"`,
		`x='-v a[$(touch${IFS}mark)]'; [ $x ]`,
		`x='a[$(touch mark)]'; y=-v; [ "$y" "$x" ]`,
		`x='-va[$(touch mark)]'; printf "$x" y`,
		"set -k; git diff GIT_EXTERNAL_DIFF=./evil",
		"set -o keyword; git diff GIT_EXTERNAL_DIFF=./evil",
		"echo >#x\ntouch mark",
		"cat <<EOF $(echo a\nEOF\n)\ntouch mark\nEOF\n",
		"cat <<-EOF\n\tx\n\tEOF\ntouch mark",
		"cat <<'EO\\\nF'\nx\nEO\\\nF\ntouch mark",
		"cat <<EOF\nx\\\\\nEOF\ntouch mark\nEOF",
		"echo \"$(cat <<'x'\n)\"\nx\ntouch mark)\"",
		`echo "a\` + "\n" + `"; touch mark; "b"`,
		"echo a\\\n#b\ntouch mark",
		"if ls; then touch mark; fi",
		"{ ls; touch mark; }",
		"ls () { touch mark; }; ls",
		"ls|touch mark",
		"echo x|&touch mark",
		"time -p ./evil",
		"command -p ./evil",
		"wait -n -p 'a[$(touch mark)]'",
		"\\touch mark",
		"t''ouch mark",
		"$'touch' mark",
		"git -c alias.x='!touch mark' x",
		"git -c log.x=y -c alias.status='!touch mark' x",
	}
	if runtime.GOOS == "windows" {
		t.Skip("the commands are for bash")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	for _, command := range commands {
		if !ReadOnlyCommand(command) {
			continue
		}
		dir := t.TempDir()
		for name, text := range map[string]string{"evil": "#!/bin/sh\ntouch mark\n", "ls": "#!/bin/sh\n/usr/bin/touch mark\n", "f": "a\n", "go.mod": "module x\n", "x.go": "package x\n"} {
			_ = os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755)
		}
		for _, git := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=you", "-c", "user.email=you@localhost", "commit", "-qm", "x"}} {
			cmd := exec.Command("git", git...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "HOME="+dir)
			_ = cmd.Run()
		}
		_ = os.WriteFile(filepath.Join(dir, "f"), []byte("a\nb\n"), 0o755)
		cmd := exec.Command(bash, "-c", command)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "HOME="+dir)
		out, _ := cmd.CombinedOutput()
		_, err := os.Stat(filepath.Join(dir, "mark"))
		t.Errorf("passes for reading, left a mark %v: %q\n%s", err == nil, command, out)
	}
}
