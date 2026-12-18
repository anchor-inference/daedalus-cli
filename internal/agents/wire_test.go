package agents

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// An event the list leaves out would be lost on its way to another terminal, and nobody would see why.
func TestEveryEventHasAName(t *testing.T) {
	found, err := parser.ParseDir(token.NewFileSet(), "../tui", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range found["tui"].Files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "isEvent" {
				n++
				if name := fn.Recv.List[0].Type.(*ast.Ident).Name; kinds[name] == nil {
					t.Errorf("%s is not among the kinds", name)
				}
			}
		}
	}
	if n != len(kinds) {
		t.Errorf("%d events, %d kinds", n, len(kinds))
	}
}

func TestASessionTravels(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := tui.Session{
		Info: tui.SessionInfo{ID: "s", Title: "a title"}, Running: true, Usage: tui.Usage{CostUSD: 1.5, Duration: time.Minute},
		History: []tui.Event{tui.UserMessage{ID: "u", Text: "hello", At: at}, tui.ToolStarted{ID: "t", Name: "Bash", Input: map[string]any{"command": "ls"}}, tui.HistoryReset{History: []tui.Event{tui.TextDelta{Text: "x"}}}},
		Pending: []tui.Event{tui.PermissionRequested{Request: tui.PermissionRequest{ID: "p", Change: &tui.FileChange{Path: "a"}}}},
		Goal:    &tui.Goal{Text: "all green", State: tui.GoalRunning},
	}
	raw, err := json.Marshal(outgoing(s))
	if err != nil {
		t.Fatal(err)
	}
	var back wireSession
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.in(); !reflect.DeepEqual(got, s) {
		t.Errorf("%+v\n%+v", got, s)
	}
}
