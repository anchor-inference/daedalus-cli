package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// The browser's calls are told one by one, in a line each, with the page's title and address: what the
// agent did on which site is what a person wants to follow. The outlines and the pictures are for the
// agent.

// browserTitle is the call line: what is asked of the browser.
func browserTitle(name string, input map[string]any) string {
	switch name {
	case "BrowserOpen":
		if show, ok := input["window"].(bool); ok && stringArg(input, "url") == "" {
			if show {
				return "show the window"
			}
			return "hide the window"
		}
		return firstOf(stringArg(input, "url"), stringArg(input, "go"), stringArg(input, "tab"))
	case "BrowserRead":
		return strings.TrimSpace(stringArg(input, "what") + " " + firstOf(stringArg(input, "find"), stringArg(input, "ref"), stringArg(input, "id")))
	case "BrowserEval":
		return oneLine(stringArg(input, "code"))
	}
	var done []string
	steps, _ := input["steps"].([]any)
	for _, s := range steps {
		step, _ := s.(map[string]any)
		done = append(done, strings.ReplaceAll(stringArg(step, "action"), "_", " "))
	}
	return strings.Join(done, ", ")
}

// browsing is what a running call is doing.
func browsing(name string, input map[string]any) string {
	switch name {
	case "BrowserOpen":
		if url := stringArg(input, "url"); url != "" {
			return "Opening " + url
		}
		return "Opening a page"
	case "BrowserRead":
		return "Looking at the page"
	case "BrowserEval":
		return "Running JavaScript in the page"
	}
	return "Using the page"
}

// browsed is what a call did, from the answer it gave: the page stands in its first line, and the steps
// in those after it. The page is between backticks, for countsOf.
func browsed(c *toolCall, width int) string {
	page, rest, _ := strings.Cut(c.output, "\n")
	did := ""
	switch c.name {
	case "BrowserOpen":
		switch did = "Opened"; stringArg(c.input, "go") {
		case "back", "forward":
			did = "Went " + stringArg(c.input, "go") + " to"
		case "reload":
			did = "Loaded again"
		}
		if show, ok := c.input["window"].(bool); ok && show {
			did = "Showed the window with"
		} else if ok && stringArg(c.input, "url") == "" {
			did = "Hid the window with"
		}
	case "BrowserRead":
		switch stringArg(c.input, "what") {
		case "picture":
			did = "Took a picture of"
		case "console":
			did = "Read the console of"
		case "network":
			did = "Read the requests of"
		case "tabs":
			return "Looked at the browser's tabs"
		default:
			did = "Read"
		}
	case "BrowserEval":
		did = "Ran JavaScript in"
	default:
		steps, _ := c.input["steps"].([]any)
		did, _, _ = strings.Cut(rest, "\n")
		did = strings.TrimSuffix(did, ".")
		if n := len(steps) - 1; n > 0 {
			did += fmt.Sprintf(" and %d more", n)
		}
		did = ansi.Truncate(did, max(width/2, 12), "…") + " on"
	}
	did, page = strings.ReplaceAll(did, "`", "'"), strings.ReplaceAll(page, "`", "'")
	return did + " `" + ansi.Truncate(page, max(width-ansi.StringWidth(did)-1, 12), "…") + "`"
}
