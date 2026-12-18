package foreign

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/foreign/foreigntest"
)

const cwd = "/work/project"

func read(t *testing.T, agent, id string) Reading {
	t.Helper()
	r, err := New(foreigntest.Home(t, cwd)).Read(context.Background(), agent, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// told is a conversation in short: who, what, and each call with its arguments and its result.
func told(messages []engine.ImportMessage) string {
	var b strings.Builder
	for _, m := range messages {
		b.WriteString(strings.TrimSpace(m.Role + ": " + strings.ReplaceAll(m.Text, "\n", "/")))
		for range m.Images {
			b.WriteString(" +picture")
		}
		b.WriteString("\n")
		for _, c := range m.Calls {
			input, _ := json.Marshal(c.Input)
			output := "(none)"
			if c.Output != nil {
				output = *c.Output
			}
			if c.IsError {
				output = "failed: " + output
			}
			fmt.Fprintf(&b, "  %s %s = %s", c.Name, input, strings.ReplaceAll(output, "\n", "/"))
			for range c.Images {
				b.WriteString(" +picture")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func equal(t *testing.T, got, want string) {
	t.Helper()
	if strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestEveryAgentsConversationsAreListed(t *testing.T) {
	list, err := New(foreigntest.Home(t, cwd)).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range list {
		if filepath.ToSlash(c.Cwd) != cwd || c.Bytes == 0 || c.Updated.IsZero() {
			t.Errorf("%+v", c)
		}
		got = append(got, c.AgentName+": "+c.Title)
	}
	equal(t, strings.Join(got, "\n"), `
pi: Two small changes please
Grok CLI: Rename the helper
Codex: Make the date on the page the reader's own
Claude Code: Wrong totals on the invoice page
Claude Code: What does this project do?`)
}

func TestAConversationOfClaudeCode(t *testing.T) {
	r := read(t, "claude", "claude-1")
	equal(t, told(r.Messages), `
user: The totals on the invoice page are wrong.//[image: unavailable] +picture
assistant: I will look at how they are added up.
  Read {"file_path":"/work/project/invoice.go"} = 1	package invoice/2	/3	func Total(items []Item) int {
  Grep {"output_mode":"content","path":"/work/project","pattern":"Total"} = invoice.go:3:func Total(items []Item) int {
assistant: [Claude Code · sub-agent Find the callers] Which files call Total? → Only page.go calls it.
assistant: [Claude Code · mcp__tracker__issue] {"id":7} → failed: Not found
assistant:
  Edit {"file_path":"/work/project/invoice.go","new_string":"sum += i.Price","old_string":"sum = i.Price"} = The file has been updated.
assistant: My plan:/[x] Find the mistake/[>] Run the tests/[ ] Write a test
assistant:
  Bash {"command":"go test ./...","description":"Run the tests"} = (none)`)
	if r.Title != "Wrong totals on the invoice page" || r.Branch != "main" || r.Model != "claude-sonnet-4-5-20250929" || r.Created.IsZero() || r.Mark == "" {
		t.Errorf("%+v", r.Conversation)
	}
	want := "Brought over from Claude Code, last used on 1 March 2026. Without its thinking and a picture. 2 calls of tools that do not exist here became text."
	if r.Note() != want {
		t.Errorf("the note is %q", r.Note())
	}
}

func TestASummaryAndACommandOfClaudeCode(t *testing.T) {
	equal(t, told(read(t, "claude", "claude-2").Messages), `
user: What does this project do?
assistant: It prints invoices.
user: /review page.go
assistant: page.go is fine.
summary: This project prints invoices and page.go was reviewed.
user: Good. Anything else?`)
}

func TestAConversationOfCodex(t *testing.T) {
	r := read(t, "codex", "019e0000-0000-7000-8000-000000000001")
	equal(t, told(r.Messages), `
user: Make the date on the page the reader's own//[image: gone.png, unavailable]
assistant:
  Bash {"command":"ls"} = page.go/web/
  Bash {"command":"cd /work/project/web \u0026\u0026 git log -1 '--format=%s by %an'"} = failed: fatal: no repository
assistant: My plan:/[x] Read page.go/[>] Use the browser's zone
assistant:
  ApplyPatch {"input":"*** Begin Patch\n*** Update File: page.go\n@@\n-old\n+new\n*** End Patch"} = Success
assistant: [Codex · write_stdin] {"raw":"{\"session_id\": 3, \"chars"} → no result//The date is now the reader's.`)
	if r.Model != "gpt-5.2-codex" || !r.Left.Thinking || r.Left.Pictures != 1 {
		t.Errorf("%+v %s", r.Left, r.Model)
	}
}

func TestAConversationOfGrok(t *testing.T) {
	r := read(t, "grok", "grok-1")
	equal(t, told(r.Messages), `
user: Rename the helper
assistant: On it.
  Read {"file_path":"/work/project/help.go","limit":40,"offset":1} = package help +picture
  Bash {"command":"ls -la '/work/project/my files'"} = a.go
assistant:
  Edit {"file_path":"/work/project/help.go","new_string":"","old_string":"// old"} = Replaced
assistant:
  Bash {"command":"go vet ./...","description":"Vet"} = (none)`)
}

func TestAConversationOfPi(t *testing.T) {
	equal(t, told(read(t, "pi", "pi-1").Messages), `
user: Two small changes please
assistant: Both at once.
  Edit {"edits":[{"new_string":"1","old_string":"one"},{"new_string":"","old_string":"two"}],"file_path":"a.txt"} = ok
assistant: Done.`)
}

// claudeFile writes a conversation of Claude Code with these contents, one after the other.
func claudeFile(t *testing.T, contents ...[2]any) (home, path string) {
	t.Helper()
	home = foreigntest.Home(t, cwd)
	path = filepath.Join(home, ".claude", "projects", "-work-project", "made.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var parent any
	for i, c := range contents {
		id := fmt.Sprint("r", i)
		_ = json.NewEncoder(f).Encode(map[string]any{"type": c[0], "uuid": id, "parentUuid": parent, "timestamp": "2026-03-05T10:00:00Z", "cwd": cwd, "sessionId": "made",
			"message": map[string]any{"role": c[0], "id": id, "model": "m", "content": c[1]}})
		parent = id
	}
	return home, path
}

func TestALongResultComesWholeAndOnlyTheLatestPicturesDo(t *testing.T) {
	long := strings.Repeat("a line of output\n", 200_000)
	picture := map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png",
		"data": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="}}
	contents := [][2]any{
		{"user", "Run it"},
		{"assistant", []any{map[string]any{"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{"command": "run"}}}},
		{"user", []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": long}}},
	}
	for range keptPictures + 5 {
		contents = append(contents, [2]any{"user", []any{picture}})
	}
	home, _ := claudeFile(t, contents...)
	r, err := New(home).Read(context.Background(), "claude", "made")
	if err != nil {
		t.Fatal(err)
	}
	if got := *r.Messages[1].Calls[0].Output; got != long {
		t.Errorf("%d of %d characters came", len(got), len(long))
	}
	shown := 0
	for _, m := range r.Messages {
		shown += len(m.Images)
	}
	if shown != keptPictures || r.Left.Pictures != 5 || len(r.Messages[len(r.Messages)-1].Images) != 1 {
		t.Errorf("%d pictures came and %d did not", shown, r.Left.Pictures)
	}
}

func TestTheMarkFollowsTheOriginal(t *testing.T) {
	home, path := claudeFile(t, [2]any{"user", "Hello"})
	l := New(home)
	before, err := l.Read(context.Background(), "claude", "made")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	again, _ := l.Read(context.Background(), "claude", "made")
	if again.Mark != before.Mark {
		t.Error("the mark changed by itself")
	}
	if now, _ := os.ReadFile(path); string(now) != string(raw) {
		t.Error("the original was changed")
	}
	more := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(string(raw), "Hello", "More"), `"parentUuid":null`, `"parentUuid":"r0"`), `"uuid":"r0"`, `"uuid":"r1"`)
	if err := os.WriteFile(path, append(raw, more...), 0o600); err != nil {
		t.Fatal(err)
	}
	grown, _ := l.Read(context.Background(), "claude", "made")
	if grown.Mark == before.Mark || len(grown.Messages) != 2 {
		t.Errorf("%s, %s", grown.Mark, told(grown.Messages))
	}
}

func TestOtherWaysToNameACall(t *testing.T) {
	for _, c := range []struct{ name, input, want string }{
		{"shell", `{"command":["/bin/zsh","-lc","a | b"]}`, `Bash {"command":"a | b"}`},
		{"exec_command", `{"cmd":"make"}`, `Bash {"command":"make"}`},
		{"shell", `{"command":[]}`, ""},
		{"write", `{"file_path":"a","content":""}`, `Write {"content":"","file_path":"a"}`},
		{"write", `{"file_path":"a"}`, ""},
		{"MultiEdit", `{"file_path":"a","edits":[{"old_string":"x","new_string":"y","replace_all":true}]}`, `Edit {"edits":[{"new_string":"y","old_string":"x","replace_all":true}],"file_path":"a"}`},
		{"edit", `{"file_path":"a","old_string":"x"}`, ""},
		{"grep", `{"pattern":"x","include":"*.go"}`, `Grep {"glob":"*.go","pattern":"x"}`},
		{"web_search", `{"action":{"query":"go"}}`, `WebSearch {"query":"go"}`},
		{"apply_patch", `{"changes":{}}`, ""},
		{"Skill", `{"skill":"x"}`, ""},
		{"read", `"a string"`, ""},
	} {
		name, input, ok := native(&call{name: c.name, input: object(json.RawMessage(c.input))}, cwd)
		got := ""
		if ok {
			raw, _ := json.Marshal(input)
			got = name + " " + string(raw)
		}
		if got != c.want {
			t.Errorf("%s %s is %q", c.name, c.input, got)
		}
	}
}
