package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// FakeBackground is a background service for tests and the demo.
type FakeBackground struct {
	Programs, Schedules []BackgroundRow
	// Asked are the things done to rows, as "stop dev-server".
	Asked []string
	Loops string
}

// NewFakeBackground has one of each kind of row.
func NewFakeBackground() *FakeBackground {
	return &FakeBackground{
		Programs: []BackgroundRow{
			{Name: "dev-server", State: "running for 3h 12m", About: "http://localhost:5173", Under: "$ npm run dev -- --port 5173", On: true},
			{Name: "tests-watch", State: "failed: exit code 1; it was started again 5 times in a row", Under: "$ npx vitest --watch", Bad: true},
		},
		Schedules: []BackgroundRow{
			{Name: "nightly-tests", About: "every weekday at 02:30", State: "next 16 July 02:30, last done", Under: "Run the whole test suite and write down what fails", On: true},
			{Name: "dependency-check", About: "every Monday at 09:00", State: "switched off", Under: "Look for updates of the dependencies and say which are worth it"},
		},
	}
}

func (f *FakeBackground) rows(page BackgroundPage) *[]BackgroundRow {
	if page == ProgramPage {
		return &f.Programs
	}
	return &f.Schedules
}

func (f *FakeBackground) Rows(_ context.Context, page BackgroundPage) ([]BackgroundRow, error) {
	return slices.Clone(*f.rows(page)), nil
}

func (f *FakeBackground) Detail(_ context.Context, page BackgroundPage, _ string) (string, error) {
	if page == ProgramPage {
		return "=== start: npm run dev\nVITE ready in 312 ms\n\x1b[2JLocal: http://localhost:5173/", nil
	}
	return "every weekday at 02:30, next 16 July 02:30\n\n15 July 02:30  done, 4m12s, $0.31\n  All 812 tests passed.", nil
}

func (f *FakeBackground) Act(_ context.Context, page BackgroundPage, action BackgroundAction, row BackgroundRow) error {
	f.Asked = append(f.Asked, string(action)+" "+row.Name)
	rows := f.rows(page)
	i := slices.IndexFunc(*rows, func(r BackgroundRow) bool { return r.Name == row.Name })
	if i < 0 {
		return errors.New("there is no " + row.Name)
	}
	switch action {
	case BackgroundStop:
		(*rows)[i].On, (*rows)[i].State = false, "stopped"
	case BackgroundSwitch:
		(*rows)[i].On = !row.On
	case BackgroundRemove:
		*rows = slices.Delete(*rows, i, i+1)
	}
	return nil
}

func (f *FakeBackground) Log(context.Context) (string, error) {
	return "the service has started\n\nBackground service  running since 09:12 (process 4711), 1 program, 1 schedule", nil
}

func (f *FakeBackground) Schedule(_ context.Context, text string) (answer, prompt string, err error) {
	if when, what, ok := strings.Cut(text, " 9:00 "); ok {
		return "Scheduled " + what + ": every " + when, "", nil
	}
	return "", "The person typed: /schedule " + text, nil
}

func (f *FakeBackground) Loop(text string) (string, error) {
	f.Loops = text
	return "Repeating it.", nil
}
