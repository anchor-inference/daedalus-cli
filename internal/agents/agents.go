// Package agents is the conversations of this machine that live now, in one place: those open in
// terminals, those that go on in the background, and the runs of schedules.
//
// Every process with a conversation open is a station. It tells the service in a row how it stands, and
// listens on a socket of its own, where another terminal follows the conversation and takes part in it as
// if it ran there (Hub and Far). The process keeps the conversation all the while: nobody takes it over,
// so coming and going costs nothing, also in the middle of a turn.
//
// A background agent is such a process without a terminal. The service starts it, keeps its row when it
// has gone, and starts it again with the same conversation when the person wants that (Keeper).
package agents

import (
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// ID is the agents among the features and the parts of the service.
const ID = "agents"

// The rows are what the screen shows, so their form is the screen's.
type (
	Row   = tui.AgentRow
	State = tui.AgentState
)

const (
	Works       = tui.AgentWorks
	Permission  = tui.AgentPermission
	Question    = tui.AgentQuestion
	Plan        = tui.AgentPlan
	Queued      = tui.AgentQueued
	Idle        = tui.AgentIdle
	Done        = tui.AgentDone
	Failed      = tui.AgentFailed
	Interrupted = tui.AgentInterrupted

	Terminal   = tui.AgentInTerminal
	Background = tui.AgentInBackground
	Scheduled  = tui.AgentScheduled
)

// cut is a text on one line, not longer than n characters.
func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}

// clip keeps the beginning of a text and its lines.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n])) + "…"
	}
	return s
}
