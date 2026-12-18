package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/config"
)

func TestSecretsCommands(t *testing.T) {
	alone(t, says("", tool("Bash", m{"command": `test "$DAE_SECRET_ROUTER_ADMIN" = "a long password" && echo "has $DAE_SECRET_ROUTER_ADMIN"`})), says("Done."))
	ok := func(stdin string, args ...string) string {
		t.Helper()
		code, out, errOut := dae(t, stdin, append([]string{"secrets"}, args...)...)
		if code != 0 || strings.Contains(out+errOut, "a long password") {
			t.Fatalf("%v: %d %s %s", args, code, out, errOut)
		}
		return out
	}
	if out := ok("", "list"); !strings.Contains(out, "No secrets") {
		t.Error(out)
	}
	if out := ok("a long password\n", "add", "Router-Admin", "-d", "the router"); !strings.Contains(out, "$DAE_SECRET_ROUTER_ADMIN") {
		t.Error(out)
	}
	ok("another one\n", "add", "--here", "db")
	if out := ok("", "list"); !strings.Contains(out, "router_admin  everywhere") || !strings.Contains(out, "the router") || !strings.Contains(out, "this project") {
		t.Error(out)
	}
	for _, args := range [][]string{{"add", "x", "value"}, {"add"}, {"remove", "db"}, {"change"}} {
		if code, _, _ := dae(t, "", append([]string{"secrets"}, args...)...); code == 0 {
			t.Errorf("%v was taken", args)
		}
	}
	code, out, errOut := dae(t, "", "-p", "--output-format", "stream-json", "--verbose", "use it")
	if code != 0 || !strings.Contains(out, "has «secret:router_admin»") || strings.Contains(out+errOut, "a long password") {
		t.Errorf("%d %s %s", code, out, errOut)
	}
	ok("", "remove", "router_admin")
	ok("", "remove", "--here", "db")
	dir, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "secrets.json")); strings.Contains(string(raw), "router") {
		t.Errorf("%s", raw)
	}
}
