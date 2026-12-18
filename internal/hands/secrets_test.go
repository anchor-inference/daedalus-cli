package hands

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/secrets"
)

func TestACommandHasTheSecretAndItsOutputHasNot(t *testing.T) {
	posix(t)
	const value = "tok/0123 456+789"
	r := newRig(t)
	t.Setenv(auth.EnvStore, "file")
	store, err := auth.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	keeper := secrets.New(t.TempDir(), store, nil)
	if _, err := keeper.Set(secrets.Secret{Name: "router"}, value); err != nil {
		t.Fatal(err)
	}
	var shown strings.Builder
	r.opt.Secrets, r.opt.OnOutput = keeper, func(_, text string) { shown.WriteString(text) }

	got := r.call("Bash", map[string]any{"command": `test "$DAE_SECRET_ROUTER" = "tok/0123 456+789" && echo it has it
printf 'tok/01'; sleep 0.2; printf '23 456+789\n'
printf %s "you:$DAE_SECRET_ROUTER" | base64
echo "$DAE_SECRET_ROUTER" >&2
echo "$DAE_SECRET_ROUTER" > kept.txt
seq 1 3000`})
	has(t, got, false, "it has it", "«secret:router»\n")
	coded := base64.StdEncoding.EncodeToString([]byte("you:" + value))
	logs, _ := filepath.Glob(filepath.Join(r.opt.Outputs, "*.log"))
	if len(logs) != 1 {
		t.Fatalf("%v", logs)
	}
	log, _ := os.ReadFile(logs[0])
	for name, text := range map[string]string{"the result": got.Text, "the screen": shown.String(), "the log": string(log)} {
		if strings.Contains(text, "tok/01") || strings.Contains(text, coded[8:20]) || strings.Count(text, "«secret:router»") != 3 {
			t.Errorf("%s: %.400q", name, text)
		}
	}
	// A command that does not name it does not have it.
	has(t, r.call("Bash", map[string]any{"command": `env | grep -c ^DAE_SECRET || true`}), false, "0")
	has(t, r.call("Bash", map[string]any{"command": `echo $DAE_SECRET_ROUTERS`}), true, "no secret routers", "$DAE_SECRET_ROUTER")

	// The file has the value, and what is shown of it has not.
	has(t, r.call("Read", map[string]any{"file_path": "kept.txt"}), false, "1\t«secret:router»")
	has(t, r.call("Grep", map[string]any{"pattern": "tok/0"}), false, "No ")
	has(t, r.call("Grep", map[string]any{"pattern": "router", "output_mode": "content"}), false, "«secret:router»")
	has(t, r.call("Edit", map[string]any{"file_path": "kept.txt", "old_string": "«secret:router»", "new_string": "x"}), true, "$DAE_SECRET_ROUTER")
	has(t, r.call("Bash", map[string]any{"command": "login --password «secret:router»"}), true, "$DAE_SECRET_ROUTER")

	// In the background, and typed by the person.
	has(t, r.call("Bash", map[string]any{"command": `echo "$DAE_SECRET_ROUTER"`, "run_in_background": true}), false, "bash_")
	select {
	case e := <-r.jobs:
		if e.State == JobRunning {
			e = <-r.jobs
		}
		if strings.TrimSpace(e.Tail) != "«secret:router»" {
			t.Errorf("the tail is %q", e.Tail)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it did not end")
	}
	out, code, _, err := r.Shell(context.Background(), "c2", `printf %s "$DAE_SECRET_ROUTER"`)
	if out != "«secret:router»" || code != 0 || err != nil {
		t.Errorf("%q %d %v", out, code, err)
	}
}
