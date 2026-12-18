package schedules

import (
	"errors"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	// Windows has no zones of its own that Go could read, and a small container may have none.
	_ "time/tzdata"
)

// When says at what times something is due. Exactly one of its fields is set.
type When struct {
	// Every is a distance, counted from the creation of the schedule.
	Every time.Duration
	// At is one moment.
	At time.Time
	// cron are the five fields of a cron expression.
	cron *cron
	text string
}

// kept is how a moment is written down.
const kept = "2006-01-02 15:04:05"

// String is the form a schedule is kept in.
func (w When) String() string {
	switch {
	case w.Every > 0:
		return "every " + span(w.Every)
	case !w.At.IsZero():
		return w.At.Format(kept)
	}
	return w.text
}

// span writes a distance in its largest whole unit.
func span(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return fmt.Sprintf("%ds", d/time.Second)
}

// Next is the first time after t, or the zero time when there is none. from is what distances are
// counted from; zone is where the clock of a cron expression hangs.
func (w When) Next(t, from time.Time, zone *time.Location) time.Time {
	switch {
	case w.Every > 0:
		if t.Before(from) {
			return from.Add(w.Every)
		}
		return from.Add((t.Sub(from)/w.Every + 1) * w.Every)
	case !w.At.IsZero():
		if w.At.After(t) {
			return w.At
		}
		return time.Time{}
	case w.cron != nil:
		return w.cron.next(t.In(zone))
	}
	return time.Time{}
}

// Words is the time as a person says it. The moment of one that comes once is said as its next.
func (w When) Words() string {
	switch {
	case w.Every > 0:
		for _, u := range []struct {
			d    time.Duration
			name string
		}{{24 * time.Hour, "day"}, {time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
			if w.Every%u.d == 0 {
				if n := w.Every / u.d; n > 1 {
					return fmt.Sprintf("every %d %ss", n, u.name)
				}
				return "every " + u.name
			}
		}
	case !w.At.IsZero():
		return "once"
	case w.cron != nil:
		return w.cron.words(w.text)
	}
	return w.text
}

var (
	distance  = regexp.MustCompile(`^(\d+)(s|sec|secs|seconds?|m|min|mins|minutes?|h|hr|hrs|hours?|d|days?|w|weeks?)$`)
	digits    = regexp.MustCompile(`^\d{1,4}$`)
	clock     = regexp.MustCompile(`^(\d{1,2})(?::(\d{2}))?(am|pm)?$`)
	cronField = regexp.MustCompile(`^[0-9a-z*/,-]+$`)
	cronFirst = regexp.MustCompile(`^[0-9*/,-]+$`)
)

var units = map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}

// Forms names the ways to write a time, for an error and a help text.
const Forms = `"every 30m", "daily 09:00", "weekdays at 9", "mon,thu 14:30", "18:00", "tomorrow 9am", "in 20m", "2026-12-24 18:00" or a cron expression such as "0 9 * * 1-5"`

var errForm = errors.New("that is not a time: write it as " + Forms)

// Parse reads a time. Moments and clock times are those of zone.
func Parse(text string, now time.Time, zone *time.Location) (When, error) {
	words := strings.Fields(text)
	w, n, err := Leading(words, now, zone)
	if err == nil && n < len(words) {
		return When{}, fmt.Errorf("%q is left over after the time: write it as %s", strings.Join(words[n:], " "), Forms)
	}
	return w, err
}

// Leading reads the time a text begins with, and says how many of its words it took.
func Leading(words []string, now time.Time, zone *time.Location) (When, int, error) {
	low := make([]string, len(words))
	for i, word := range words {
		low[i] = strings.ToLower(strings.Trim(word, `"'`))
	}
	at := func(i int) string {
		if i < len(low) {
			return low[i]
		}
		return ""
	}
	now = now.In(zone)
	// clockAt reads an optional "at" and a time of the day from word i on. bare lets a plain number be an hour.
	clockAt := func(i int, bare bool) (hour, minute, next int, ok bool) {
		if at(i) == "at" {
			i, bare = i+1, true
		}
		m := clock.FindStringSubmatch(at(i))
		if m == nil || m[2] == "" && m[3] == "" && !bare {
			return 0, 0, i, false
		}
		hour, _ = strconv.Atoi(m[1])
		minute, _ = strconv.Atoi(m[2])
		if m[3] != "" {
			if hour < 1 || hour > 12 {
				return 0, 0, i, false
			}
			hour %= 12
			if m[3] == "pm" {
				hour += 12
			}
		}
		return hour, minute, i + 1, hour < 24 && minute < 60
	}
	weekly := func(days string, i int) (When, int, error) {
		hour, minute, next, ok := clockAt(i, true)
		if !ok {
			return When{}, 0, fmt.Errorf("at what time of the day? Write it as %s", Forms)
		}
		w, err := parseCron([]string{strconv.Itoa(minute), strconv.Itoa(hour), "*", "*", days})
		return w, next, err
	}
	moment := func(day time.Time, i int) (When, int, error) {
		hour, minute, next, ok := clockAt(i, true)
		if !ok {
			return When{}, 0, fmt.Errorf("at what time of the day? Write it as %s", Forms)
		}
		y, m, d := day.Date()
		t := time.Date(y, m, d, hour, minute, 0, 0, zone)
		if !t.After(now) {
			return When{}, 0, fmt.Errorf("%s is past", t.Format("2 January 2006 15:04"))
		}
		return When{At: t}, next, nil
	}

	if len(low) == 0 {
		return When{}, 0, errForm
	}
	// Five fields that look like a cron expression: the first two are numbers there, which begins
	// nothing else.
	if len(low) >= 5 && cronFirst.MatchString(low[0]) && cronFirst.MatchString(low[1]) && cronField.MatchString(low[2]) && cronField.MatchString(low[3]) && cronField.MatchString(low[4]) {
		if w, err := parseCron(low[:5]); err == nil {
			return w, 5, nil
		} else if strings.Contains(low[0]+low[1]+low[2]+low[3]+low[4], "*") {
			return When{}, 0, err
		}
	}
	first, rest := low[0], 1
	if first == "every" || first == "each" {
		if d, n, ok := distanceAt(low[1:]); ok {
			if d < time.Minute {
				return When{}, 0, errors.New("a schedule runs once a minute at most")
			}
			return When{Every: d}, 1 + n, nil
		}
		first, rest = at(1), 2
	}
	switch strings.TrimSuffix(first, "s") {
	case "hourly", "hour":
		return When{Every: time.Hour}, rest, nil
	case "minute":
		return When{Every: time.Minute}, rest, nil
	case "daily", "day":
		return weekly("*", rest)
	case "weekday":
		return weekly("1-5", rest)
	case "weekend":
		return weekly("0,6", rest)
	case "in":
		if d, n, ok := distanceAt(low[1:]); ok {
			return When{At: now.Add(d).Truncate(time.Second)}, 1 + n, nil
		}
		return When{}, 0, errForm
	case "today":
		return moment(now, 1)
	case "tomorrow":
		return moment(now.AddDate(0, 0, 1), 1)
	}
	if days, ok := weekdays(first); ok {
		return weekly(days, rest)
	}
	if day, err := time.ParseInLocation(time.DateOnly, first, zone); err == nil {
		return moment(day, 1)
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(layout, strings.ToUpper(first), zone); err == nil {
			if !t.After(now) {
				return When{}, 0, fmt.Errorf("%s is past", t.Format("2 January 2006 15:04"))
			}
			return When{At: t.In(zone)}, 1, nil
		}
	}
	if hour, minute, next, ok := clockAt(0, false); ok {
		y, m, d := now.Date()
		t := time.Date(y, m, d, hour, minute, 0, 0, zone)
		if !t.After(now) {
			t = time.Date(y, m, d+1, hour, minute, 0, 0, zone)
		}
		return When{At: t}, next, nil
	}
	return When{}, 0, errForm
}

// distanceAt reads "30m", "2 hours".
func distanceAt(words []string) (time.Duration, int, bool) {
	if len(words) == 0 {
		return 0, 0, false
	}
	text, n := words[0], 1
	if digits.MatchString(text) && len(words) > 1 {
		text, n = text+words[1], 2
	}
	m := distance.FindStringSubmatch(text)
	if m == nil {
		return 0, 0, false
	}
	count, err := strconv.Atoi(m[1])
	if err != nil || count == 0 || count > 10000 {
		return 0, 0, false
	}
	return time.Duration(count) * units[m[2][0]], n, true
}

var dayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
var monthNames = []string{"", "jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

// weekdays reads "mon", "monday", "mon,thu" or "mon-fri" as the last field of a cron expression.
func weekdays(text string) (string, bool) {
	out := regexp.MustCompile(`[a-z]+`).ReplaceAllStringFunc(text, func(word string) string {
		full := strings.TrimSuffix(word, "s") // mondays; no day ends in s by itself
		for i, name := range dayNames {
			if full == name || full == strings.ToLower(time.Weekday(i).String()) {
				return strconv.Itoa(i)
			}
		}
		return "?"
	})
	ok := out != text && !strings.Contains(out, "?")
	if ok {
		_, err := field(out, 0, 7, nil)
		ok = err == nil
	}
	return out, ok
}

// cron is an expression of five fields, each a set of numbers. As cron has it, the day fits when the
// day of the month or that of the week does, if both are restricted.
type cron struct {
	minutes, hours, days, months, weekdays uint64
	anyDay, anyWeekday                     bool
}

func parseCron(fields []string) (When, error) {
	var c cron
	var err error
	read := func(i, low, high int, names []string) uint64 {
		set, e := field(fields[i], low, high, names)
		if err == nil && e != nil {
			err = fmt.Errorf("%q is not a field of a cron expression: %w", fields[i], e)
		}
		return set
	}
	c.minutes, c.hours, c.days, c.months = read(0, 0, 59, nil), read(1, 0, 23, nil), read(2, 1, 31, nil), read(3, 1, 12, monthNames)
	c.weekdays = read(4, 0, 7, dayNames)
	if err != nil {
		return When{}, err
	}
	if c.weekdays&(1<<7) != 0 {
		c.weekdays |= 1 // Sunday has two numbers
	}
	c.anyDay, c.anyWeekday = strings.HasPrefix(fields[2], "*"), strings.HasPrefix(fields[4], "*")
	w := When{cron: &c, text: strings.Join(fields, " ")}
	if c.next(time.Now()).IsZero() {
		return When{}, fmt.Errorf("%q never comes", w.text)
	}
	return w, nil
}

// field reads a list of numbers, ranges and steps as a set of bits.
func field(text string, low, high int, names []string) (uint64, error) {
	number := func(s string) (int, error) {
		for i, name := range names {
			if name != "" && s == name {
				return i, nil
			}
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < low || n > high {
			return 0, fmt.Errorf("%q is not between %d and %d", s, low, high)
		}
		return n, nil
	}
	var set uint64
	for _, part := range strings.Split(text, ",") {
		part, by, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			n, err := strconv.Atoi(by)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("%q is not a step", by)
			}
			step = n
		}
		from, to := low, high
		if part != "*" {
			a, b, ranged := strings.Cut(part, "-")
			var err error
			if from, err = number(a); err != nil {
				return 0, err
			}
			switch {
			case ranged:
				if to, err = number(b); err != nil {
					return 0, err
				}
				if to < from {
					return 0, fmt.Errorf("%q runs backwards", part)
				}
			case !stepped:
				to = from
			}
		}
		for n := from; n <= to; n += step {
			set |= 1 << n
		}
	}
	return set, nil
}

func (c *cron) fits(day time.Time) bool {
	if c.months&(1<<int(day.Month())) == 0 {
		return false
	}
	month, week := c.days&(1<<day.Day()) != 0, c.weekdays&(1<<int(day.Weekday())) != 0
	if c.anyDay || c.anyWeekday {
		return month && week
	}
	return month || week
}

// next is the first moment after t, on the clock of t's zone. A time the clock jumps over in spring
// comes as much later as it jumps; one that comes twice in autumn counts once.
func (c *cron) next(t time.Time) time.Time {
	y, m, d := t.Date()
	// Noon, because not every day has a midnight. A 29 February may be eight years away.
	for i := range 366 * 8 {
		day := time.Date(y, m, d+i, 12, 0, 0, 0, t.Location())
		if !c.fits(day) {
			continue
		}
		for hours := c.hours; hours != 0; hours &= hours - 1 {
			for minutes := c.minutes; minutes != 0; minutes &= minutes - 1 {
				at := time.Date(day.Year(), day.Month(), day.Day(), bits.TrailingZeros64(hours), bits.TrailingZeros64(minutes), 0, 0, t.Location())
				if at.After(t) {
					return at
				}
			}
		}
	}
	return time.Time{}
}

// words says the usual expressions as a person does, and gives the others back as they are.
func (c *cron) words(text string) string {
	if bits.OnesCount64(c.minutes) != 1 || bits.OnesCount64(c.hours) != 1 || c.days != 1<<32-2 || c.months != 1<<13-2 {
		return text
	}
	at := fmt.Sprintf(" at %02d:%02d", bits.TrailingZeros64(c.hours), bits.TrailingZeros64(c.minutes))
	switch week := c.weekdays & (1<<7 - 1); week {
	case 1<<7 - 1:
		return "every day" + at
	case 0b0111110:
		return "every weekday" + at
	default:
		var names []string
		for i := range 7 {
			if day := (i + 1) % 7; week&(1<<day) != 0 {
				names = append(names, time.Weekday(day).String())
			}
		}
		return "every " + strings.Join(names, ", ") + at
	}
}

// LocalZone is the name of this machine's zone, such as Europe/Berlin, or empty where the system does
// not say it. A schedule keeps it: a service that has run for weeks would not notice that the machine
// moved, and one at 9 in the morning means the morning where it was made.
func LocalZone() string {
	name := strings.TrimPrefix(os.Getenv("TZ"), ":")
	if name == "" && runtime.GOOS != "windows" {
		if target, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
			if _, after, ok := strings.Cut(target, "zoneinfo/"); ok {
				name = after
			}
		}
	}
	if _, err := time.LoadLocation(name); err != nil || name == "" {
		return ""
	}
	return name
}

// zone is a zone by its name, the machine's own without one.
func zone(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	l, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("%q is not a time zone, such as Europe/Berlin", name)
	}
	return l, nil
}
