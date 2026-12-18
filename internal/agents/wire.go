package agents

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// The events and the snapshot of a conversation, as they travel between two processes of dae. Both ends
// are one program, so the types of the screen travel as they are; only what stands behind an interface
// needs its name said.

// kinds are the events by their names.
var kinds = map[string]reflect.Type{}

func init() {
	for _, e := range []tui.Event{
		tui.ConnectionChanged{}, tui.DeviceWaiting{}, tui.SessionUpdated{}, tui.HistoryReset{}, tui.UserMessage{}, tui.TurnStarted{},
		tui.TextDelta{}, tui.ThinkingDelta{}, tui.MessageDone{}, tui.ToolStarted{}, tui.ToolProgress{}, tui.ToolFinished{}, tui.FileChanged{},
		tui.PermissionRequested{}, tui.PermissionResolved{}, tui.QuestionAsked{}, tui.QuestionResolved{}, tui.TodosChanged{}, tui.QueueChanged{},
		tui.UsageChanged{}, tui.TurnEnded{}, tui.Notice{}, tui.CompactionChanged{}, tui.SubagentChanged{}, tui.ModelChanged{}, tui.LoginChanged{},
		tui.PlanProposed{}, tui.PlanResolved{}, tui.MessageDiscarded{}, tui.RetryScheduled{}, tui.HookRan{}, tui.JobsChanged{}, tui.MCPChanged{},
		tui.InstallsChanged{}, tui.GoalChanged{}, tui.GoalNote{}, tui.RemoteChanged{}, tui.SideQuestionsChanged{}, tui.SideQuestionsAnswered{},
	} {
		t := reflect.TypeOf(e)
		kinds[t.Name()] = t
	}
}

// wireEvent is one event.
type wireEvent struct{ tui.Event }

type named struct {
	Kind  string          `json:"kind"`
	Event json.RawMessage `json:"event"`
}

func (w wireEvent) MarshalJSON() ([]byte, error) {
	var of any = w.Event
	if e, ok := w.Event.(tui.HistoryReset); ok {
		of = wired(e.History)
	}
	raw, err := json.Marshal(of)
	if err != nil {
		return nil, err
	}
	return json.Marshal(named{reflect.TypeOf(w.Event).Name(), raw})
}

func (w *wireEvent) UnmarshalJSON(raw []byte) error {
	var n named
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	if n.Kind == "HistoryReset" {
		var history []wireEvent
		err := json.Unmarshal(n.Event, &history)
		w.Event = tui.HistoryReset{History: unwired(history)}
		return err
	}
	t, ok := kinds[n.Kind]
	if !ok {
		return fmt.Errorf("there is no event %s", n.Kind)
	}
	v := reflect.New(t)
	if err := json.Unmarshal(n.Event, v.Interface()); err != nil {
		return err
	}
	w.Event = v.Elem().Interface().(tui.Event)
	return nil
}

func wired(events []tui.Event) []wireEvent {
	out := make([]wireEvent, len(events))
	for i, e := range events {
		out[i] = wireEvent{e}
	}
	return out
}

func unwired(events []wireEvent) []tui.Event {
	out := make([]tui.Event, len(events))
	for i, e := range events {
		out[i] = e.Event
	}
	return out
}

// wireSession is a snapshot. Its own History and Pending stand in for those of the session.
type wireSession struct {
	tui.Session
	History, Pending []wireEvent
}

func sessionOut(s tui.Session) wireSession {
	return wireSession{s, wired(s.History), wired(s.Pending)}
}

func (w wireSession) in() tui.Session {
	w.Session.History, w.Session.Pending = unwired(w.History), unwired(w.Pending)
	return w.Session
}

// outgoing is a result as it travels.
func outgoing(v any) any {
	switch v := v.(type) {
	case tui.Session:
		return sessionOut(v)
	case []tui.Event:
		return wired(v)
	}
	return v
}
