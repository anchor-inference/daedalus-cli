package local

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/foreign/foreigntest"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

const codexID = "019e0000-0000-7000-8000-000000000001"

// sums are the files of a folder with what is in them.
func sums(t *testing.T, root string) string {
	t.Helper()
	var out strings.Builder
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		fmt.Fprintf(&out, "%s %x\n", path, sha256.Sum256(raw))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestAConversationOfEveryAgentIsImportedAndGoneOnWith(t *testing.T) {
	for _, c := range []struct {
		agent, id, title string
		// seen is what the first request must have from the conversation.
		seen []string
	}{
		{"claude", "claude-1", "Wrong totals on the invoice page", []string{"I will look at how they are added up.", "sum += i.Price", "Only page.go calls it.", "[ ] Write a test", "go test ./..."}},
		{"claude", "claude-2", "What does this project do?", []string{"page.go was reviewed", "Good. Anything else?"}},
		{"codex", codexID, "Make the date on the page the reader's own", []string{"fatal: no repository", "*** Update File: page.go", "The date is now the reader's."}},
		{"grok", "grok-1", "Rename the helper", []string{"package help", "ls -la", "go vet ./..."}},
		{"pi", "pi-1", "Two small changes please", []string{"Both at once.", "Done."}},
	} {
		t.Run(c.agent+" "+c.id, func(t *testing.T) {
			o := home(t)
			foreigntest.Fill(t, o.Home, o.Cwd)
			before := sums(t, o.Home)
			p := launch(t, o, m{"replies": m{"main": []m{says("Going on.")}}})
			made, err := p.ImportSession(p.ctx(), c.agent, c.id, false)
			if err != nil {
				t.Fatal(err)
			}
			if made.State != tui.ImportNew || made.Elsewhere || made.Title != c.title || !strings.HasPrefix(made.Note, "Brought over from ") {
				t.Fatalf("%+v", made)
			}
			s, err := p.Start(p.ctx(), tui.StartRequest{Resume: made.ID})
			if err != nil {
				t.Fatal(err)
			}
			if s.Info.Title != c.title || len(s.History) < 3 {
				t.Fatalf("%+v %d", s.Info, len(s.History))
			}
			p.send("Go on, please")
			if end := p.ended(); end.Outcome != tui.TurnCompleted {
				t.Fatalf("%+v", end)
			}
			request := p.requests()[0]
			for _, text := range append(c.seen, "Go on, please") {
				if !strings.Contains(request, jsonText(text)) {
					t.Errorf("the model did not see %q in\n%s", text, request)
				}
			}
			if sums(t, o.Home) != before {
				t.Error("the files of the other agent were changed")
			}
			rows, err := p.Sessions(p.ctx(), 10)
			if err != nil || len(rows) != 1 || rows[0].From == "" {
				t.Errorf("%+v %v", rows, err)
			}
		})
	}
}

func jsonText(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

// grow lets the original of the pi conversation go on.
func grow(t *testing.T, o Options, id, after, text string) {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(o.Home, ".pi", "agent", "sessions", "*", "*.jsonl"))
	f, err := os.OpenFile(found[0], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintf(f, `{"type":"message","id":%q,"parentId":%q,"timestamp":"2026-03-04T11:00:00.000Z","message":{"role":"user","content":[{"type":"text","text":%q}]}}`+"\n", id, after, text)
}

func TestASecondImportFindsTheFirst(t *testing.T) {
	o := home(t)
	foreigntest.Fill(t, o.Home, o.Cwd)
	p := launch(t, o, m{"replies": m{"main": []m{says("Going on.")}}})
	bring := func(again bool, state tui.ImportState) tui.ImportedSession {
		t.Helper()
		made, err := p.ImportSession(p.ctx(), "pi", "pi-1", again)
		if err != nil {
			t.Fatal(err)
		}
		if made.State != state {
			t.Fatalf("%+v", made)
		}
		return made
	}
	first := bring(false, tui.ImportNew)
	if second := bring(false, tui.ImportThere); second.ID != first.ID {
		t.Fatalf("%s and %s", first.ID, second.ID)
	}

	grow(t, o, "more", "e", "One thing more")
	if third := bring(false, tui.ImportUpdated); third.ID != first.ID {
		t.Fatalf("%s and %s", first.ID, third.ID)
	}
	s, err := p.Start(p.ctx(), tui.StartRequest{Resume: first.ID})
	if err != nil {
		t.Fatal(err)
	}
	if said := fmt.Sprintf("%+v", s.History); !strings.Contains(said, "One thing more") {
		t.Fatal(said)
	}

	// Open somewhere, it is left alone; gone on with, it is the person's.
	grow(t, o, "evenmore", "more", "And another")
	bring(false, tui.ImportThere)
	p.send("Go on")
	p.ended()
	if ahead := bring(false, tui.ImportAhead); ahead.ID != first.ID {
		t.Fatalf("%s and %s", first.ID, ahead.ID)
	}
	if fresh := bring(true, tui.ImportNew); fresh.ID == first.ID {
		t.Fatal("the session was written anew")
	}

	list, err := p.ForeignSessions(p.ctx())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range list {
		if (f.Copy != "") != (f.Agent == "pi") {
			t.Errorf("%+v", f)
		}
	}
}

func TestAnImportWhoseFolderIsGoneGoesOnHere(t *testing.T) {
	o := home(t)
	foreigntest.Fill(t, o.Home, filepath.Join(o.Cwd, "gone"))
	p := launch(t, o, m{})
	made, err := p.ImportSession(p.ctx(), "pi", "pi-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if made.Cwd != o.Cwd || made.Elsewhere || !strings.Contains(made.Note, "is not there any more") {
		t.Fatalf("%+v", made)
	}
}

func TestAnImportOfAnotherFolderSaysWhereItGoesOn(t *testing.T) {
	o := home(t)
	there := filepath.Join(filepath.Dir(o.Cwd), "other project")
	if err := os.Mkdir(there, 0o755); err != nil {
		t.Fatal(err)
	}
	foreigntest.Fill(t, o.Home, there)
	p := launch(t, o, m{})
	made, err := p.ImportSession(p.ctx(), "pi", "pi-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if !made.Elsewhere || made.Command != "cd '"+there+"' && dae --resume "+made.ID {
		t.Fatalf("%+v", made)
	}
}
