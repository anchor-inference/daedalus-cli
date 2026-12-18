package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/app"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
	"github.com/anchor-inference/daedalus-cli/internal/websearch"
)

const websearchUsage = `%[1]s websearch: search the web with the services the agent uses, and see which one answered.

  %[1]s websearch                       the services and how they stand, in the order they are asked
  %[1]s websearch <query>               ask them as the agent would
      --service ID                    ask only this one
      --time day|week|month|year      only pages of the last day, week, month or year
      --json

Keys, the order and the reader of difficult pages: /websearch in a conversation, or
  %[1]s components set websearch key-brave      asks for the key, or reads it from the standard input
  %[1]s components set websearch reader jina
`

func cmdWebSearch(args []string, stdout, stderr io.Writer) int {
	fs, _ := newFlags("websearch")
	var ask websearch.Ask
	var asJSON, help bool
	fs.StringVar(&ask.Service, "service", "", "")
	fs.StringVar(&ask.TimeRange, "time", "", "")
	fs.BoolVar(&asJSON, "json", false, "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(permute(fs, args)); err != nil {
		return fail(stderr, usageError{fmt.Errorf("websearch: %w", err)})
	}
	if help {
		fmt.Fprintf(stdout, websearchUsage, name())
		return 0
	}
	if times := []string{"", "day", "week", "month", "year"}; !slices.Contains(times, ask.TimeRange) {
		return fail(stderr, usageError{fmt.Errorf("websearch: --time is day, week, month or year, not %q", ask.TimeRange)})
	}
	ask.Query = strings.Join(fs.Args(), " ")
	if ask.Query == "" && (ask.Service != "" || ask.TimeRange != "") {
		return fail(stderr, usageError{errors.New("websearch: what should be searched for?")})
	}
	ctx, cancel := signalContext()
	defer cancel()
	b, err := openBackend()
	if err != nil {
		return fail(stderr, err)
	}
	defer b.Close()
	keeper := b.WebSearch()
	if ask.Query == "" {
		return listServices(ctx, keeper, asJSON, stdout, stderr)
	}
	a, err := keeper.Search(ctx, ask)
	var refused *engine.Error
	switch {
	case ctx.Err() != nil:
		return app.ExitInterrupted
	case errors.As(err, &refused):
		fmt.Fprintf(stderr, "%s: %v\n", name(), err)
		return app.ExitFailed
	case err != nil:
		return fail(stderr, err)
	case asJSON:
		return writeJSON(stdout, stderr, a)
	}
	for _, p := range a.Passed {
		fmt.Fprintf(stderr, "%s %s\n", p.Label, p.Why)
	}
	found := fmt.Sprintf("%d results", len(a.Results))
	if a.Text != "" {
		found = "a report"
	}
	fmt.Fprintf(stdout, "%s answered in %s with %s.\n", a.Label, a.Took(), found)
	if a.Remark != "" {
		fmt.Fprintln(stdout, a.Remark)
	}
	if a.Text != "" {
		fmt.Fprintf(stdout, "\n%s\n", a.Text)
	}
	for i, r := range a.Results {
		date := ""
		if r.Date != "" {
			date = "  (" + r.Date + ")"
		}
		fmt.Fprintf(stdout, "\n%d. %s%s\n   %s\n", i+1, r.Title, date, r.URL)
		if r.Snippet != "" {
			fmt.Fprintf(stdout, "   %s\n", r.Snippet)
		}
	}
	return 0
}

func listServices(ctx context.Context, keeper tui.SearchKeeper, asJSON bool, stdout, stderr io.Writer) int {
	all, err := keeper.Services(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	if asJSON {
		return writeJSON(stdout, stderr, all)
	}
	for _, s := range all.Services {
		state := "not set up"
		switch {
		case s.Ready && !s.On:
			state = "off"
		case s.Ready && s.Fault != nil:
			state = s.Fault.Why
		case s.Ready:
			state = "asked"
			if s.From != "" {
				state += " (" + s.From + ")"
			}
		}
		fmt.Fprintf(stdout, "%-12s %-24s %s\n", s.ID, s.Label, state)
	}
	if all.Reader != "" {
		fmt.Fprintf(stdout, "\nPages that WebFetch cannot read by itself are read by %s.\n", all.Reader)
	}
	return 0
}

func writeJSON(stdout, stderr io.Writer, v any) int {
	e := json.NewEncoder(stdout)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		return fail(stderr, err)
	}
	return 0
}
