package homelab

import (
	"errors"
	"time"
)

// MinUnix and MaxUnix bound the one time form: 1970-01-01T00:00:00Z to
// 9999-12-31T23:59:59Z.
const (
	MinUnix = 0
	MaxUnix = 253402300799
)

// ErrNoTimeForm is a time before 1970 or after year 9999: it has no form,
// and a writer never clamps one.
var ErrNoTimeForm = errors.New("homelab: the time has no form")

// ParseTime reads exactly YYYY-MM-DDTHH:MM:SSZ, a real calendar date with
// no leap second, by grammar and calendar, never by a lenient library
// parser. ok is false for anything else.
func ParseTime(s string) (unix int64, ok bool) {
	if len(s) != 20 || s[4] != '-' || s[7] != '-' || s[10] != 'T' || s[13] != ':' || s[16] != ':' || s[19] != 'Z' {
		return 0, false
	}
	num := func(a, b int) (int, bool) {
		n := 0
		for i := a; i < b; i++ {
			c := s[i]
			if c < '0' || c > '9' {
				return 0, false
			}
			n = n*10 + int(c-'0')
		}
		return n, true
	}
	y, ok1 := num(0, 4)
	mo, ok2 := num(5, 7)
	d, ok3 := num(8, 10)
	h, ok4 := num(11, 13)
	mi, ok5 := num(14, 16)
	se, ok6 := num(17, 19)
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6) {
		return 0, false
	}
	if y < 1970 || mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) || h > 23 || mi > 59 || se > 59 {
		return 0, false
	}
	return time.Date(y, time.Month(mo), d, h, mi, se, 0, time.UTC).Unix(), true
}

func daysIn(y, m int) int {
	switch m {
	case 2:
		if y%4 == 0 && (y%100 != 0 || y%400 == 0) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

// FormatTime writes t in the one form: UTC, floored to the whole second
// (never rounded). A time outside 1970 to 9999 has no form.
func FormatTime(t time.Time) (string, error) {
	u := t.UTC()
	sec := u.Unix() // Unix floors: the fraction is dropped toward the past
	if sec < MinUnix || sec > MaxUnix {
		return "", ErrNoTimeForm
	}
	return time.Unix(sec, 0).UTC().Format("2006-01-02T15:04:05Z"), nil
}

// FormatUnix writes a Unix second in the one form.
func FormatUnix(sec int64) (string, error) {
	return FormatTime(time.Unix(sec, 0))
}
