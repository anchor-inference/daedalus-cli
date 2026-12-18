package schedules

import (
	"strings"
	"testing"
	"time"
)

func berlin(t *testing.T) *time.Location {
	t.Helper()
	z, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return z
}

// What a person writes, the next time it means, and how it is said back. Now is a Wednesday.
func TestParse(t *testing.T) {
	z := berlin(t)
	now := time.Date(2026, 7, 15, 10, 30, 20, 0, z)
	for _, c := range []struct{ text, next, words string }{
		{"every 30m", "2026-07-15 11:00:20", "every 30 minutes"},
		{"every 2 hours", "2026-07-15 12:30:20", "every 2 hours"},
		{"every hour", "2026-07-15 11:30:20", "every hour"},
		{"hourly", "2026-07-15 11:30:20", "every hour"},
		{"every day at 9", "2026-07-16 09:00:00", "every day at 09:00"},
		{"daily 18:15", "2026-07-15 18:15:00", "every day at 18:15"},
		{"weekdays at 9", "2026-07-16 09:00:00", "every weekday at 09:00"},
		{"every weekday 9am", "2026-07-16 09:00:00", "every weekday at 09:00"},
		{"weekends 12pm", "2026-07-18 12:00:00", "every Saturday, Sunday at 12:00"},
		{"mon,thu 14:30", "2026-07-16 14:30:00", "every Monday, Thursday at 14:30"},
		{"every friday at 12am", "2026-07-17 00:00:00", "every Friday at 00:00"},
		{"mon-wed 10:00", "2026-07-20 10:00:00", "every Monday, Tuesday, Wednesday at 10:00"},
		{"18:00", "2026-07-15 18:00:00", "once"},
		{"at 9", "2026-07-16 09:00:00", "once"},
		{"tomorrow 9am", "2026-07-16 09:00:00", "once"},
		{"today at 23:59", "2026-07-15 23:59:00", "once"},
		{"in 20m", "2026-07-15 10:50:20", "once"},
		{"in 3 days", "2026-07-18 10:30:20", "once"},
		{"2026-12-24 18:00", "2026-12-24 18:00:00", "once"},
		{"2026-12-24T18:00", "2026-12-24 18:00:00", "once"},
		{"0 9 * * 1-5", "2026-07-16 09:00:00", "every weekday at 09:00"},
		{"*/20 8-18 * * *", "2026-07-15 10:40:00", "*/20 8-18 * * *"},
		{"0 0 29 2 *", "2028-02-29 00:00:00", "0 0 29 2 *"},
		{"0 12 1 * mon", "2026-07-20 12:00:00", "0 12 1 * mon"},
		{"0 12 * * 7", "2026-07-19 12:00:00", "every Sunday at 12:00"},
	} {
		w, err := Parse(c.text, now, z)
		if err != nil {
			t.Errorf("%q: %v", c.text, err)
			continue
		}
		if got := w.Next(now, now, z).In(z).Format(time.DateTime); got != c.next {
			t.Errorf("%q is next %s, want %s", c.text, got, c.next)
		}
		if w.Words() != c.words {
			t.Errorf("%q is said as %q, want %q", c.text, w.Words(), c.words)
		}
		// What is kept means the same as what was typed.
		s := Schedule{When: w.String(), Zone: "Europe/Berlin"}
		again, _, err := s.time()
		if err != nil || again.Words() != c.words {
			t.Errorf("%q is kept as %q and read back as %q, %v", c.text, s.When, again.Words(), err)
		}
	}
	for text, says := range map[string]string{
		"": "not a time", "soon": "not a time", "every 10s": "once a minute", "daily": "time of the day",
		"today 9:00": "is past", "2020-01-01 10:00": "is past", "25:00": "not a time", "0 0 31 2 *": "never comes",
		"61 * * * *": "between 0 and 59", "every 30m please": "left over", "13pm": "not a time", "fri-mon 9": "not a time",
	} {
		if _, err := Parse(text, now, z); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%q gives %v, want something with %q", text, err, says)
		}
	}
}

// A distance is counted from the creation, so the runs do not wander with the time each begins late.
func TestDistancesDoNotWander(t *testing.T) {
	from := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w := When{Every: 30 * time.Minute}
	if got := w.Next(from.Add(61*time.Minute), from, time.UTC); !got.Equal(from.Add(90 * time.Minute)) {
		t.Error(got)
	}
}

func TestTheClockThatJumps(t *testing.T) {
	z := berlin(t)
	w, err := Parse("daily 02:30", time.Now(), z)
	if err != nil {
		t.Fatal(err)
	}
	// On 29 March 2026 there is no 02:30 in Berlin, and on 25 October there are two.
	for from, want := range map[string]string{
		"2026-03-28T12:00:00+01:00": "2026-03-29T03:30:00+02:00",
		"2026-03-29T12:00:00+02:00": "2026-03-30T02:30:00+02:00",
		"2026-10-24T12:00:00+02:00": "2026-10-25T02:30:00+01:00",
		"2026-10-25T02:30:00+01:00": "2026-10-26T02:30:00+01:00",
	} {
		at, _ := time.Parse(time.RFC3339, from)
		if got := w.Next(at, at, z).Format(time.RFC3339); got != want {
			t.Errorf("after %s comes %s, want %s", from, got, want)
		}
	}
}

func TestLeading(t *testing.T) {
	for text, took := range map[string]int{
		"every 30m look at the build": 2, "weekdays at 9 run the tests": 3, "0 9 * * 1-5 run 3 tests": 5,
		"in 2 hours call it a day": 3, "18:00 stop": 1, "tomorrow 9am 5 ideas": 2,
	} {
		if _, n, err := Leading(strings.Fields(text), time.Now(), time.Local); err != nil || n != took {
			t.Errorf("%q: %d words, %v; want %d", text, n, err, took)
		}
	}
	for _, text := range []string{"look at the build every 30m", "each test should pass", "in the morning run the tests", "5 ideas for a name", "every time I push"} {
		if _, _, err := Leading(strings.Fields(text), time.Now(), time.Local); err == nil {
			t.Errorf("%q was taken for a time", text)
		}
	}
}
