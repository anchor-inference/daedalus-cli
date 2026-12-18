package local

import (
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

func TestAQuestionForLaterOutlivesTheProgramAndItsAnswerBeginsATurn(t *testing.T) {
	o := home(t)
	ask := call("CallTool", m{"name": "SideQuestion", "arguments": m{"question": "Which name?", "why": "I take the first.", "options": []string{"--here", "--cwd"}}})
	p, s := start(t, o, m{"replies": m{"main": []m{says("", ask), says("Done.")}}}, tui.StartRequest{})
	p.send("Add a flag")
	left := until(p, func(e tui.SideQuestionsChanged) bool { return len(e.Items) == 1 })
	p.ended()
	if q := left.Items[0]; q.Question != "Which name?" || q.Why == "" || len(q.Options) != 2 || q.At.IsZero() {
		t.Fatalf("%+v", q)
	}
	p.Close()

	p, again := start(t, o, m{"replies": m{"main": []m{says("Renamed.")}}}, tui.StartRequest{Resume: s.Info.ID})
	if len(again.Questions) != 1 {
		t.Fatalf("%+v", again.Questions)
	}
	if err := p.AnswerSideQuestions(p.ctx(), []tui.SideAnswer{{ID: again.Questions[0].ID, Selected: []string{"--cwd"}}}); err != nil {
		t.Fatal(err)
	}
	if e := until[tui.SideQuestionsAnswered](p, nil); e.Answers[0] != (tui.AnsweredQuestion{Question: "Which name?", Answer: "--cwd"}) {
		t.Fatalf("%+v", e)
	}
	p.ended()
	if r := p.requests(); !strings.Contains(r[len(r)-1], `Answer: --cwd`) {
		t.Fatal(r[len(r)-1])
	}
}

func TestConversationsAreFoundByWhatWasSaid(t *testing.T) {
	o := home(t)
	p, s := start(t, o, m{"replies": m{"main": []m{says("The retry waits for the header.")}}}, tui.StartRequest{})
	p.send("What did we decide?")
	p.ended()
	rows, err := p.SearchSessions(p.ctx(), "HEADER retry", false, 10)
	if err != nil || len(rows) != 1 || rows[0].ID != s.Info.ID || !strings.Contains(rows[0].Said, "waits for the header") {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows, err = p.SearchSessions(p.ctx(), "nothing of the kind", true, 10); err != nil || len(rows) != 0 {
		t.Fatalf("%+v %v", rows, err)
	}
}
