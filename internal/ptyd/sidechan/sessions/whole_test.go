package sessions

import (
	"context"
	"strings"
	"testing"
)

func TestAllLeavesSubAgentsToTheirParents(t *testing.T) {
	env := testEnv(t, nil)
	parent, child := cxID(1), cxID(2)
	cxWrite(t, env, parent, cxMeta(parent, "2026-03-01T10:00:00Z", "/home/someone/proj", nil), cxMsg("2026-03-01T10:00:01Z", "user", "ask a helper"))
	cxWrite(t, env, child, cxMeta(child, "2026-03-01T10:00:02Z", "/home/someone/proj", map[string]any{
		"source": map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": parent, "depth": 1}}}}),
		cxMsg("2026-03-01T10:00:03Z", "user", "help with it"))
	all, err := cxService(env).All(context.Background(), "codex")
	if err != nil || len(all) != 1 || all[0].ID != parent {
		t.Fatalf("%+v %v", all, err)
	}
}

func TestReadWholeIsUncutAndMasked(t *testing.T) {
	env := testEnv(t, nil)
	id := cxID(1)
	key := "sk-" + "ant-api03-" + strings.Repeat("aB3", 30)
	long := strings.Repeat("a line\n", 1<<20)
	cxWrite(t, env, id, cxMeta(id, "2026-03-01T10:00:00Z", "/home/someone/proj", nil),
		cxMsg("2026-03-01T10:00:01Z", "user", "the key is "+key),
		cxCall("2026-03-01T10:00:02Z", "exec_command", `{"cmd":"run"}`, "call_1"),
		cxOut("2026-03-01T10:00:03Z", "call_1", long))
	var texts []string
	whole, err := cxService(env).ReadWhole(context.Background(), "codex", id, func(turn Turn) {
		for _, p := range turn.Parts {
			texts = append(texts, p.Text+p.Output)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(texts, "\n")
	if whole.Masked != 1 || strings.Contains(all, key) || !strings.Contains(all, long) || whole.Mark == "" {
		t.Fatalf("%d masked, %d bytes, mark %q", whole.Masked, len(all), whole.Mark)
	}
}
