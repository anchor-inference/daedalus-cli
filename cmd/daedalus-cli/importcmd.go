package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/charmbracelet/x/ansi"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/local"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

const importUsage = `Go on here with a conversation of Claude Code, Codex, Grok or pi. It is copied: theirs stays as it is.

  %[1]s import                        choose the agent, the folder and the conversation
  %[1]s import <folder>               choose among those of a folder
  %[1]s import <id or words>          the conversation with this id, or these words in its title
  %[1]s import --last                 the latest of this folder
  %[1]s import --all [folder]         every one of a folder

  --agent NAME                        only those of claude, codex, grok or pi
  --again                             copy anew what was brought over before
  --json                              say what was done as JSON; with nothing named, list what there is

A conversation that was brought over before is found again, with what it has gained since. In a
conversation, /resume has them on the page "From other agents".
`

// importer is one run of `dae import`.
type importer struct {
	ctx    context.Context
	b      *local.Backend
	again  bool
	json   bool
	stdout io.Writer
	stderr io.Writer
}

func cmdImport(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	agent := fs.String("agent", "", "")
	last, all, again, asJSON := fs.Bool("last", false, ""), fs.Bool("all", false, ""), fs.Bool("again", false, ""), fs.Bool("json", false, "")
	help := false
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(permute(fs, args)); err != nil {
		return fail(stderr, usageError{fmt.Errorf("import: %w", err)})
	}
	if help {
		fmt.Fprintf(stdout, importUsage, name())
		return 0
	}
	if *last && *all {
		return fail(stderr, usageError{errors.New("import: --last is one conversation and --all is every one")})
	}
	ctx, cancel := signalContext()
	defer cancel()
	b, err := openBackend()
	if err != nil {
		return fail(stderr, err)
	}
	defer b.Close()
	cwd, err := os.Getwd()
	if err != nil {
		return fail(stderr, err)
	}
	cwd = permission.Real(cwd)
	rows, err := b.ForeignSessions(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	if *agent != "" {
		rows = slices.DeleteFunc(rows, func(s tui.ForeignSession) bool { return !strings.EqualFold(s.Agent, *agent) })
		if len(rows) == 0 {
			return fail(stderr, fmt.Errorf("there are no conversations of %q here; the agents are claude, codex, grok and pi", *agent))
		}
	}
	if len(rows) == 0 {
		return fail(stderr, errors.New("no conversations of Claude Code, Codex, Grok or pi were found on this machine"))
	}

	i := &importer{ctx: ctx, b: b, again: *again, json: *asJSON, stdout: stdout, stderr: stderr}
	t := &terminal{in: stdin, out: stdout, ctx: ctx}
	named := strings.Join(fs.Args(), " ")
	folder := ""
	if st, err := os.Stat(named); named != "" && err == nil && st.IsDir() {
		folder, named = permission.Real(named), ""
	}
	if named != "" {
		rows = matching(rows, named)
		if len(rows) == 0 {
			return fail(stderr, fmt.Errorf("no conversation of another agent has the id or the title %q", named))
		}
	}
	if folder != "" || (*last || *all) && named == "" {
		if folder == "" {
			folder = cwd
		}
		rows = slices.DeleteFunc(rows, func(s tui.ForeignSession) bool { return s.Cwd != folder })
		if len(rows) == 0 {
			return fail(stderr, fmt.Errorf("no conversations of other agents took place in %s", folder))
		}
	}
	switch {
	case *all:
	case *last || len(rows) == 1 && named != "":
		rows = rows[:1]
	case !t.interactive() || *asJSON:
		if named != "" {
			return fail(stderr, usageError{fmt.Errorf("%d conversations have %q in their title; name one by its id (`%s import`)", len(rows), named, name())})
		}
		return i.list(rows)
	default:
		one, err := chooseForeign(t, rows, cwd, folder != "" || named != "")
		if err != nil {
			fmt.Fprintln(stderr, "nothing was brought over")
			return app.ExitFailed
		}
		rows = []tui.ForeignSession{one}
	}
	return i.run(rows)
}

// matching are the conversations with this id, or else those with all of the words in their title.
func matching(rows []tui.ForeignSession, named string) []tui.ForeignSession {
	var byID, byTitle []tui.ForeignSession
	for _, s := range rows {
		if s.ID == named || len(named) >= 6 && strings.HasPrefix(s.ID, named) {
			byID = append(byID, s)
		} else if (tui.Choice{Label: s.Title}).Matches(named) {
			byTitle = append(byTitle, s)
		}
	}
	if len(byID) > 0 {
		return byID
	}
	return byTitle
}

// chooseForeign asks for the agent, then the folder, then the conversation. A question with one answer
// is not asked, and Esc goes back to the one before.
func chooseForeign(t *terminal, rows []tui.ForeignSession, cwd string, narrowed bool) (tui.ForeignSession, error) {
	type group struct {
		name string
		rows []tui.ForeignSession
	}
	groups := func(rows []tui.ForeignSession, key func(tui.ForeignSession) string) []group {
		var out []group
		at := map[string]int{}
		for _, s := range rows {
			k := key(s)
			if _, known := at[k]; !known {
				at[k] = len(out)
				out = append(out, group{name: k})
			}
			out[at[k]].rows = append(out[at[k]].rows, s)
		}
		return out
	}
	ask := func(title string, groups []group, back bool) (int, error) {
		q := tui.StartQuestion{Title: title, Back: back}
		for _, g := range groups {
			note := "1 conversation, " + since(g.rows[0].Updated)
			if len(g.rows) > 1 {
				note = fmt.Sprintf("%d conversations, the latest %s", len(g.rows), since(g.rows[0].Updated))
			}
			q.Choices = append(q.Choices, tui.Choice{Label: g.name, Note: note})
		}
		n, err := t.pick(q)
		return n - 1, err
	}

	agents := groups(rows, func(s tui.ForeignSession) string { return s.AgentName })
	ofAgent, ofFolder := rows, rows
	step := 0
	asked := []int{} // the questions that were put, to go back to
	for {
		var err error
		back := len(asked) > 0
		put := true
		switch step {
		case 0:
			ofAgent, put = rows, len(agents) > 1 && !narrowed
			if put {
				var n int
				if n, err = ask("Whose conversation?", agents, back); err == nil {
					ofAgent = agents[n].rows
				}
			}
		case 1:
			folders := groups(ofAgent, func(s tui.ForeignSession) string { return s.Cwd })
			ofFolder, put = ofAgent, len(folders) > 1 && !narrowed
			if put {
				// This folder is most often the one that is meant.
				if i := slices.IndexFunc(folders, func(g group) bool { return g.name == cwd }); i > 0 {
					here := folders[i]
					folders = slices.Insert(slices.Delete(folders, i, i+1), 0, here)
				}
				var n int
				if n, err = ask("Of which folder?", folders, back); err == nil {
					ofFolder = folders[n].rows
				}
			}
		case 2:
			q := tui.StartQuestion{Title: "Which conversation?", Back: back}
			for _, s := range ofFolder {
				note := s.AgentName + " · " + since(s.Updated)
				if s.Copy != "" {
					note += " · brought over"
				}
				q.Choices = append(q.Choices, tui.Choice{Label: ansi.Truncate(foreignTitle(s), 52, "…"), Note: note})
			}
			var n int
			if n, err = t.pick(q); err == nil {
				return ofFolder[n-1], nil
			}
		}
		if errors.Is(err, tui.ErrBack) {
			step, asked = asked[len(asked)-1], asked[:len(asked)-1]
			continue
		}
		if err != nil {
			return tui.ForeignSession{}, err
		}
		if put {
			asked = append(asked, step)
		}
		step++
	}
}

func foreignTitle(s tui.ForeignSession) string {
	return titleOf(tui.SessionSummary{Title: s.Title})
}

// foreignRow is a conversation of another agent in the JSON list.
type foreignRow struct {
	Agent   string `json:"agent"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Cwd     string `json:"cwd"`
	Branch  string `json:"branch,omitempty"`
	Updated string `json:"updated,omitempty"`
	// Session is the one it was made into.
	Session string `json:"session_id,omitempty"`
}

func (i *importer) list(rows []tui.ForeignSession) int {
	if i.json {
		out := make([]foreignRow, 0, len(rows))
		for _, s := range rows {
			r := foreignRow{Agent: s.Agent, ID: s.ID, Title: s.Title, Cwd: s.Cwd, Branch: s.Branch, Session: s.Copy}
			if !s.Updated.IsZero() {
				r.Updated = s.Updated.UTC().Format("2006-01-02T15:04:05Z")
			}
			out = append(out, r)
		}
		return i.print(out)
	}
	w := tabwriter.NewWriter(i.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tAGENT\tWHEN\tTITLE\tFOLDER")
	for _, s := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.ID, s.AgentName, since(s.Updated), ansi.Truncate(foreignTitle(s), 52, "…"), s.Cwd)
	}
	w.Flush()
	fmt.Fprintf(i.stderr, "\nBring one over with `%s import <id>`.\n", name())
	return 0
}

func (i *importer) print(v any) int {
	enc := json.NewEncoder(i.stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fail(i.stderr, err)
	}
	return 0
}

// importResult is what became of one conversation, as JSON.
type importResult struct {
	Agent    string `json:"agent"`
	SourceID string `json:"source_id"`
	// State is imported, updated, existing, or went_on when both have gone on since the first import.
	State     string `json:"state,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Title     string `json:"title,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	Note      string `json:"note,omitempty"`
	Command   string `json:"command,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (i *importer) run(rows []tui.ForeignSession) int {
	states := map[tui.ImportState][2]string{
		tui.ImportNew:     {"imported", "Brought over"},
		tui.ImportUpdated: {"updated", "Brought up to date"},
		tui.ImportThere:   {"existing", "Here already"},
		tui.ImportAhead:   {"went_on", "Here already, and gone on in both places since (--again copies it anew)"},
	}
	var out []importResult
	failed := 0
	for _, s := range rows {
		made, err := i.b.ImportSession(i.ctx, s.Agent, s.ID, i.again)
		r := importResult{Agent: s.Agent, SourceID: s.ID}
		if err != nil {
			failed++
			r.Title, r.Error = s.Title, err.Error()
			if !i.json {
				fmt.Fprintf(i.stderr, "Not brought over: %s\n  %v\n", foreignTitle(s), err)
			}
		} else {
			r.State, r.SessionID, r.Title, r.Cwd, r.Note, r.Command = states[made.State][0], made.ID, made.Title, made.Cwd, made.Note, made.Command
			if !i.json {
				title := titleOf(tui.SessionSummary{Title: made.Title})
				if made.State != tui.ImportNew || len(rows) > 1 {
					title = states[made.State][1] + ": " + title
				}
				fmt.Fprintln(i.stdout, title)
				if made.Note != "" && len(rows) == 1 {
					fmt.Fprintf(i.stdout, "  %s\n", made.Note)
				}
				fmt.Fprintf(i.stdout, "  %s\n", made.Command)
			}
		}
		out = append(out, r)
		if i.ctx.Err() != nil {
			break
		}
	}
	if i.json {
		if code := i.print(out); code != 0 {
			return code
		}
	}
	// One that has nothing to go on from is no failure of the others.
	if failed == len(out) {
		return app.ExitFailed
	}
	return 0
}
