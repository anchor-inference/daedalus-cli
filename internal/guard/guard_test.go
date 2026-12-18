package guard

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReadOnlyCommands(t *testing.T) {
	readOnly := []string{
		"ls -la",
		"cat README.md | head -n 20",
		"rg -n TODO src",
		"git status",
		"git -C sub log --oneline -5",
		"git diff HEAD~1 -- a.go",
		"find . -name '*.go' -type f",
		"grep -rn foo . 2>/dev/null | wc -l",
		"cd src && ls",
		"sed -n 1,20p file.txt",
		"echo $(git rev-parse HEAD)",
		"exec 2>&1\nls",
		// What the server's file tools send through the shell.
		`f='/w/a.txt'; if [ ! -e "$f" ]; then echo MISSING; exit 4; fi; size=$(wc -c < "$f" | tr -d ' '); tail -n +1 "$f" 2>/dev/null | head -n 201 2>/dev/null | cut -b 1-4000 2>/dev/null | head -c 100000`,
		`for f in /w/*.go; do [ -f "$f" ] && printf '%s\n' "$f"; done; true`,
		`if command -v rg >/dev/null 2>&1; then rg -n --no-heading -e x /w; else grep -rnE -e x /w | head -n 50; fi`,
		"tail -c +1 '/w/a.bin' 2>/dev/null | head -c 1000 | base64",
		"FOO=1 env",
		"timeout 5 ls",
		"bash -c 'ls -1'",
		"cat <<EOF\nx\nEOF",
		"cat <<'EOF'\n$(rm x) `rm y` it's\nEOF",
		"/usr/bin/grep -n x a.go",
		"sed -n '10,20p;30p' a.go",
		"sed -E 's/(a|b)/x/g' a.go",
		"sed -n '/^func /p' a.go",
		"command -v go",
		"git -c color.ui=never --no-pager diff --stat",
		"wc -l < a.txt",
		"date +%s",
		"date -d 20260101 +%s",
		"sed -n '$p' a.go",
		`echo "$((3 * 4))" $'a\tb' "it\'s ${f%.go} ${#f} ${f:-x} ${f:0:3} ${a[@]}"`,
		`while read -r -p "> " line; do echo "$line"; done < a.txt`,
		`[ "$a" = "$b" ] && [ -n "$c" ] || [[ $d == x* ]]`,
		"set -euo pipefail; ls",
		"nice -n 5 timeout -k 1 5s env -u FOO LANG=C ls",
		"bash -o pipefail -c 'ls | head'",
		"x=$(cat <<'EOF'\nit's ) done\nEOF\n); echo \"$x\"",
		"rg '$foo' src # it's a comment",
		"go list -deps ./...",
		"git log -p --since=yesterday | rg -- '-O'",
		"unset x; export FOO=1; printf '%s' x",
	}
	for _, c := range readOnly {
		if !ReadOnlyCommand(c) {
			t.Errorf("read-only, but refused: %q", c)
		}
	}
	writes := []string{
		"rm -rf build",
		"touch x",
		"echo hi > out.txt",
		"echo hi >> out.txt",
		"ls > files.txt",
		"sed -i s/a/b/ file",
		"find . -delete",
		`find . -exec rm {} \;`,
		"git commit -m x",
		"git branch new-branch",
		"git checkout main",
		"npm install",
		"cat a | tee b",
		"sort -o out in",
		"uniq in out",
		"echo `rm x`",
		"echo $(rm x)",
		"ls & rm x",
		". ./script.sh",
		"python3 -c 'print(1)'",
		"awk '{print > \"x\"}' f",
		"env rm x",
		"timeout 5 rm x",
		"bash -c 'rm x'",
		"exec rm x",
		"xargs rm < list",
		"go env -w GOFLAGS=x",
		"'unterminated",
		"command rm -rf x",
		"env -S'rm x'",
		"git diff --output=f",
		"git -c core.fsmonitor=./x status",
		"git grep -O./x y",
		"sed '1e rm x' f",
		"sed 'w out' f",
		"sed 's/a/b/w out' f",
		"sed -f script f",
		"rg --pre ./x foo",
		"tree -o out",
		"PATH=. ls",
		"export GIT_EXTERNAL_DIFF=x; git diff",
		"./ls",
		"xxd -r a b",
		"date -s now",
		"sort --compress-program=./x f",
		"sort -uo f f",
		"sort -{o,u} f",
		"x=-delete; find . $x",
		"nohup ls",
		"cat <<EOF\n$(rm x)\nEOF",
		"ls <> x",
	}
	for _, c := range writes {
		if ReadOnlyCommand(c) {
			t.Errorf("writes, but passed as read-only: %q", c)
		}
	}
}

type fakePrompter struct {
	decision Decision
	asked    []Action
}

func (f *fakePrompter) Confirm(ctx context.Context, a Action) (Decision, error) {
	f.asked = append(f.asked, a)
	return f.decision, nil
}

func TestGuardLevels(t *testing.T) {
	ctx := context.Background()
	write := Action{Kind: Write, Method: "fs.write", Path: "/w/a"}
	touch := Action{Kind: Exec, Method: "exec.run", Command: "touch a"}
	list := Action{Kind: Exec, Method: "exec.run", Command: "ls"}
	read := Action{Kind: Read, Method: "fs.read", Path: "/w/a"}

	auto := New(Auto, nil)
	for _, a := range []Action{write, touch, list, read} {
		if err := auto.Check(ctx, a); err != nil {
			t.Errorf("auto refused %v: %v", a, err)
		}
	}

	plan := New(Plan, nil)
	for _, a := range []Action{write, touch} {
		err := plan.Check(ctx, a)
		var r *Refusal
		if !errors.As(err, &r) || r.Level != Plan || !errors.Is(err, ErrRefused) {
			t.Errorf("plan let %v through: %v", a, err)
		}
	}
	for _, a := range []Action{list, read} {
		if err := plan.Check(ctx, a); err != nil {
			t.Errorf("plan refused a read %v: %v", a, err)
		}
	}

	// Ask with nobody at the terminal refuses what it would ask about, and runs reads.
	alone := New(Ask, nil)
	if err := alone.Check(ctx, touch); err == nil {
		t.Error("ask without a prompter ran a command")
	}
	if err := alone.Check(ctx, list); err != nil {
		t.Errorf("ask refused a read-only command: %v", err)
	}

	p := &fakePrompter{decision: Decision{Allow: false, Reason: "use make"}}
	ask := New(Ask, p)
	err := ask.Check(ctx, touch)
	var r *Refusal
	if !errors.As(err, &r) || r.Reason != "the operator said no: use make" {
		t.Errorf("a refusal lost its reason: %v", err)
	}
	p.decision = Decision{Allow: true, Remember: true}
	if err := ask.Check(ctx, Action{Kind: Exec, Command: "npm test -- --watch"}); err != nil {
		t.Fatal(err)
	}
	asked := len(p.asked)
	if err := ask.Check(ctx, Action{Kind: Exec, Command: "npm test"}); err != nil || len(p.asked) != asked {
		t.Errorf("a remembered yes asked again (%d → %d): %v", asked, len(p.asked), err)
	}
	if err := ask.Check(ctx, Action{Kind: Exec, Command: "npm publish"}); err != nil || len(p.asked) != asked+1 {
		t.Errorf("a yes for npm test covered npm publish")
	}
}

func TestLevelCycleAndNames(t *testing.T) {
	if Ask.Next() != Auto || Auto.Next() != Plan || Plan.Next() != Ask {
		t.Error("Shift+Tab does not cycle ask → auto → plan → ask")
	}
	for _, s := range []string{"ask", "auto", "plan", "read-only"} {
		if _, err := ParseLevel(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	if _, err := ParseLevel("yolo"); err == nil {
		t.Error("an unknown level parsed")
	}
	if got := Similar(Action{Kind: Exec, Command: "npm test --watch"}); got != "npm test *" {
		t.Errorf("similar: %q", got)
	}
}

func TestSplit(t *testing.T) {
	texts := func(command string) string {
		commands, ok := Split(command)
		if !ok {
			return "?"
		}
		var out []string
		for _, c := range commands {
			text := c.Text
			if c.Data {
				text = "[" + text + "]"
			}
			for _, r := range c.Redirects {
				text += " {" + r.Op + " " + r.Target + "}"
			}
			out = append(out, text)
		}
		return strings.Join(out, " | ")
	}
	cases := map[string]string{
		`cd a && npm  test -- "x y" 2>&1 | tail -5`:                 `cd a | npm test -- "x y" {>& 1} | tail -5`,
		`FOO=1 make build > out.txt`:                                `make build {> out.txt}`,
		`for f in a b; do rm "$f"; done`:                            `[for f in a b] | rm "$f"`,
		`if ! test -f x; then touch x; fi`:                          `test -f x | touch x`,
		`echo $(git rev-parse HEAD)`:                                `echo $(git rev-parse HEAD) | git rev-parse HEAD`,
		"git commit -m \"$(cat <<'EOF'\nIt's (done\nEOF\n)\" && ls": "git commit -m \"$(cat <<'EOF'\nIt's (done\nEOF\n)\" | ls | cat {<< EOF}",
		"python3 - <<PY\nprint('a && b')\nPY\nls":                   "python3 - {<< PY} | ls",
		"sleep 5 & ls":           "sleep 5 | ls",
		"a `b`":                  "?",
		"case x in a) rm;; esac": "?",
	}
	for command, want := range cases {
		if got := texts(command); got != want {
			t.Errorf("%q:\n got %s\nwant %s", command, got, want)
		}
	}
	inner, _ := Split(`sudo -n true; bash -lc 'rm x && ls'`)
	if len(inner) != 2 || len(inner[1].Inner) != 2 || inner[1].Inner[0].Text != "rm x" {
		t.Errorf("sh -c: %+v", inner)
	}
}
