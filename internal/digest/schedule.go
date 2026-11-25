package digest

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Schedule is when the weekly digest goes out: one day a week, at one time
// of day, in one zone (local time from TZ).
type Schedule struct {
	Day          time.Weekday
	Hour, Minute int
	Loc          *time.Location
	// Refresh is how often Queue Goblin looks (QUEUE_GOBLIN_REFRESH): a slot is never
	// sent more than MissedAfter plus Refresh plus LateMargin after it.
	Refresh time.Duration
}

// ErrSetting is a QUEUE_GOBLIN_DIGEST that is neither off nor a day and a time.
// It never quotes the value.
var ErrSetting = errors.New("QUEUE_GOBLIN_DIGEST must be off, or a day and a 24-hour time such as sun 18:00 or sun-18:00")

var days = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// Parse reads QUEUE_GOBLIN_DIGEST: unset, empty or "off" is off (on false);
// otherwise a day, mon to sun in any case, then one space or one hyphen,
// then a 24-hour time HH:MM, such as "sun 18:00" or "sun-18:00" (which needs
// no quoting in docker run -e). Space around the whole value is ignored.
// Anything else is ErrSetting: a typo never quietly means off.
func Parse(v string, loc *time.Location) (s Schedule, on bool, err error) {
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "off") {
		return Schedule{}, false, nil
	}
	if loc == nil {
		loc = time.UTC
	}
	// "ddd HH:MM" or "ddd-HH:MM": nine bytes exactly.
	if len(v) != 9 || (v[3] != ' ' && v[3] != '-') || v[6] != ':' {
		return Schedule{}, false, ErrSetting
	}
	day, ok := days[strings.ToLower(v[:3])]
	if !ok {
		return Schedule{}, false, ErrSetting
	}
	hh, mm := twoDigits(v[4:6]), twoDigits(v[7:9])
	if hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return Schedule{}, false, ErrSetting
	}
	return Schedule{Day: day, Hour: hh, Minute: mm, Loc: loc}, true, nil
}

// twoDigits reads exactly two ASCII digits, or gives -1.
func twoDigits(s string) int {
	if len(s) != 2 || s[0] < '0' || s[0] > '9' || s[1] < '0' || s[1] > '9' {
		return -1
	}
	return int(s[0]-'0')*10 + int(s[1]-'0')
}

func (s Schedule) loc() *time.Location {
	if s.Loc == nil {
		return time.UTC
	}
	return s.Loc
}

// Last is the latest slot at or before t. Slots are wall-clock times in
// the schedule's zone, so they follow clock changes.
func (s Schedule) Last(t time.Time) time.Time {
	l := t.In(s.loc())
	back := (int(l.Weekday()) - int(s.Day) + 7) % 7
	slot := time.Date(l.Year(), l.Month(), l.Day()-back, s.Hour, s.Minute, 0, 0, s.loc())
	if slot.After(t) {
		slot = time.Date(l.Year(), l.Month(), l.Day()-back-7, s.Hour, s.Minute, 0, 0, s.loc())
	}
	return slot
}

// Next is the first slot after t.
func (s Schedule) Next(t time.Time) time.Time {
	last := s.Last(t)
	return time.Date(last.Year(), last.Month(), last.Day()+7, s.Hour, s.Minute, 0, 0, s.loc())
}

// Describe says the schedule with its zone, as at the next slot after now:
// "Sundays 18:00 UTC".
func (s Schedule) Describe(now time.Time) string {
	return fmt.Sprintf("%ss %02d:%02d %s", s.Day, s.Hour, s.Minute, s.Next(now).Format("MST"))
}

// Note is the Settings page's line about the digest.
func (s Schedule) Note(now time.Time, haveDest bool) string {
	if !haveDest {
		return "Weekly digest: " + s.Describe(now) + ", but no alert destination is set, so nothing will be sent."
	}
	return "Weekly digest: " + s.Describe(now) + "."
}
