package updates

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Backup statuses, as elsewhere in Queue Goblin.
const (
	OK   = "ok"
	Info = "info"
	Warn = "warn"
)

// Grace is the "recent" rule's slack past the app's own interval (a
// documented default).
const Grace = 24 * time.Hour

// The apps clamp their backup interval to 1 to 7 days.
const (
	minInterval = 24 * time.Hour
	maxInterval = 7 * 24 * time.Hour
)

// nameShape is the apps' own backup file name (their BackupFileRegex): a
// name of any other shape is shown as "a backup".
var nameShape = regexp.MustCompile(`^[a-z]+_backup_(v[0-9.]+_)?[0-9._]+\.zip$`)

// ShownName is a backup's file name when it has the apps' own shape, and
// "a backup" otherwise.
func ShownName(name string) string {
	if len(name) <= 120 && nameShape.MatchString(name) {
		return name
	}
	return "a backup"
}

// JudgeArr applies the "recent" rule to an *arr app's backups.
// I is the Backup task's interval, clamped like the app does to 1 to 7
// days; newest is the newest backup of any type. "The task ran" is always
// its lastStartTime, never lastExecution, which the app sets at setup
// although the task never ran. Only the file list proves a backup: the task
// is updated whether the backup worked or not.
func JudgeArr(name string, list []Backup, task Task, now time.Time, loc *time.Location) Backups {
	b, newest, have := newestOf(list, now, loc)
	interval := min(max(task.Interval, minInterval), maxInterval)
	every := everyDays(interval)
	started := task.LastStartTime
	ran := !started.IsZero()
	switch {
	case !task.Found:
		b.Status, b.Text = Unknown, fmt.Sprintf("Queue Goblin could not find %s's backup task.", name)
	case !have && !ran:
		b.Status, b.Text = Info, fmt.Sprintf("%s has not made its first backup yet.", name)
		if !task.LastExecution.IsZero() {
			b.Text = fmt.Sprintf("%s has not made its first backup yet: due on %s.", name, day(task.LastExecution.Add(interval), loc))
		}
	case !have:
		b.Status, b.Text = Warn, fmt.Sprintf("%s's backup task last ran on %s but left no backup file. Check the backup folder in System, Backup and %s's log.",
			name, day(started, loc), name)
	default:
		age := now.Sub(newest.Time)
		var parts []string
		if age > interval+Grace {
			parts = append(parts, fmt.Sprintf("%s's newest backup is %s old, but it backs up %s. Check System, Backup and %s's log.",
				name, plural(int(age/(24*time.Hour)), "day", "days"), every, name))
		}
		// A run more than an hour after the newest file left none. The run
		// gets an hour to write it, so a look during a backup says nothing.
		if ran && started.Sub(newest.Time) > time.Hour && now.Sub(started) > time.Hour {
			parts = append(parts, fmt.Sprintf("%s's last backup run (%s) left no new file: it may have failed.", name, day(started, loc)))
		}
		if len(parts) > 0 {
			b.Status, b.Text = Warn, strings.Join(parts, " ")
		} else {
			b.Status, b.Text = OK, fmt.Sprintf("%s backed up %s (%s).", name, ago(age), every)
		}
	}
	return b
}

// JudgeBazarr applies Bazarr's rule: a daily schedule allows 2 days, a
// weekly one 8, and manual backups are a note. Bazarr gives a backup's day,
// not its time, so a backup counts from the end of its day. Bazarr's task
// list shows no last run, and its file list is the only proof, so no file
// under a schedule is a note: Queue Goblin cannot tell a new install from a
// failing one.
func JudgeBazarr(list []Backup, s Schedule, now time.Time, loc *time.Location) Backups {
	const name = "Bazarr"
	b, newest, have := newestOf(list, now, loc)
	window, every := 2*24*time.Hour, "every day"
	if s == Weekly {
		window, every = 8*24*time.Hour, "every week"
	}
	switch {
	case s == Manual:
		b.Status, b.Text = Info, "Bazarr backs up only when asked."
	case s != Daily && s != Weekly:
		b.Status, b.Text = Unknown, "Queue Goblin could not tell how often Bazarr backs up."
	case !have:
		b.Status, b.Text = Info, "Bazarr has no backup file yet. It backs up "+every+"."
	case now.Sub(endOfDay(newest.Time, loc)) > window:
		b.Status, b.Text = Warn, fmt.Sprintf("%s's newest backup is %s old, but it backs up %s. Check System, Backups and %s's log.",
			name, plural(calendarDays(newest.Time, now, loc), "day", "days"), every, name)
	default:
		b.Status, b.Text = OK, fmt.Sprintf("%s backed up %s (%s).", name, dayAgo(newest.Time, now, loc), every)
	}
	return b
}

// Unreadable is the backup cell when the list or the task could not be
// read; reason is why, without the app's name.
func Unreadable(name, reason string) Backups {
	return Backups{Status: Unknown, Text: fmt.Sprintf("Queue Goblin could not read %s's backups: %s.", name, strings.TrimSuffix(strings.TrimSpace(reason), "."))}
}

// newestOf fills the newest-backup fields from the newest backup in list.
func newestOf(list []Backup, now time.Time, loc *time.Location) (Backups, Backup, bool) {
	var newest Backup
	have := false
	for _, x := range list {
		if !x.Time.IsZero() && (!have || x.Time.After(newest.Time)) {
			newest, have = x, true
		}
	}
	if !have {
		return Backups{}, newest, false
	}
	b := Backups{Name: ShownName(newest.Name), Time: newest.Time}
	if newest.DayOnly {
		b.Newest = dayAgo(newest.Time, now, loc)
		if s := cleanLine(newest.SizeText, 20); s != "" {
			b.Newest += ", " + s
		}
	} else {
		b.Newest = ago(now.Sub(newest.Time))
		if t := cleanLine(newest.Type, 20); t != "" {
			b.Newest += ", " + t
		}
	}
	return b, newest, true
}

// ago says how long ago, in hours under a day and in days after.
func ago(d time.Duration) string {
	switch {
	case d < time.Hour:
		return "less than an hour ago"
	case d < 24*time.Hour:
		return plural(int(d/time.Hour), "hour", "hours") + " ago"
	}
	return plural(int(d/(24*time.Hour)), "day", "days") + " ago"
}

// dayAgo says how many calendar days ago a day was.
func dayAgo(t, now time.Time, loc *time.Location) string {
	switch n := calendarDays(t, now, loc); {
	case n <= 0:
		return "today"
	case n == 1:
		return "yesterday"
	default:
		return fmt.Sprintf("%d days ago", n)
	}
}

func midnight(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

func endOfDay(t time.Time, loc *time.Location) time.Time { return midnight(t, loc).AddDate(0, 0, 1) }

func calendarDays(t, now time.Time, loc *time.Location) int {
	return int((midnight(now, loc).Sub(midnight(t, loc)) + 12*time.Hour) / (24 * time.Hour))
}

func day(t time.Time, loc *time.Location) string { return t.In(loc).Format("2 Jan") }

func everyDays(d time.Duration) string {
	n := int((d + 12*time.Hour) / (24 * time.Hour))
	if n <= 1 {
		return "every day"
	}
	return fmt.Sprintf("every %d days", n)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// ParseSchedule reads the interval Bazarr's task list gives its backup
// job: "every day at 3:00", "every Monday at 3:00", or "None" for manual.
func ParseSchedule(text string) Schedule {
	t := strings.ToLower(strings.TrimSpace(text))
	switch {
	case t == "none":
		return Manual
	case t == "every day" || strings.HasPrefix(t, "every day "):
		return Daily
	}
	for _, d := range []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"} {
		if t == "every "+d || strings.HasPrefix(t, "every "+d+" ") {
			return Weekly
		}
	}
	return ""
}

// Newer reports whether version a is newer than b, comparing the numbers
// of their dotted parts ("v1.6.3" > "1.6.2", "1.10" > "1.9"). ok is false
// when either is not a version of that shape.
func Newer(a, b string) (newer, ok bool) {
	pa, oka := versionParts(a)
	pb, okb := versionParts(b)
	if !oka || !okb {
		return false, false
	}
	for i := range max(len(pa), len(pb)) {
		x, y := "0", "0"
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if len(x) != len(y) {
			return len(x) > len(y), true
		}
		if x != y {
			return x > y, true
		}
	}
	return false, true
}

// versionParts is each dotted part's leading digits, without leading
// zeros.
func versionParts(v string) ([]string, bool) {
	v = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "v"), "V")
	if v == "" || len(v) > 64 {
		return nil, false
	}
	var out []string
	for _, p := range strings.Split(v, ".") {
		n := 0
		for n < len(p) && p[n] >= '0' && p[n] <= '9' {
			n++
		}
		if n == 0 {
			return nil, false
		}
		d := strings.TrimLeft(p[:n], "0")
		if d == "" {
			d = "0"
		}
		out = append(out, d)
	}
	return out, true
}

// UpdateOf is the update cell for an app that has an update check: what it
// answered (c), the version it runs now, and how it is updated. When the
// app was updated since it answered, Queue Goblin compares the newest version it
// named with the one it runs now; without one, it cannot tell until the
// next check.
func UpdateOf(name string, c Check, running string, how How) Update {
	waiting := c.Waiting
	if waiting != nil && c.Running != "" && running != "" && running != c.Running {
		waiting = nil
		if n, ok := Newer(c.Newest, running); ok && c.Newest != "" {
			waiting = &n
		}
	}
	u := Update{State: Unknown, Text: "Unknown"}
	switch {
	case waiting == nil:
	case *waiting:
		u.State, u.Newest, u.Text = Waiting, cleanLine(c.Newest, 40), "Update waiting"
		if u.Newest != "" {
			u.Text += ": " + u.Newest
		}
	default:
		u.State, u.Text = Current, "Up to date"
		if c.AsReported != "" {
			u.Text = fmt.Sprintf("Up to date, as %s reports (it says the same when it cannot reach GitHub)", c.AsReported)
		}
	}
	u.How = howWords(name, how.Mechanism, u)
	u.Message = cleanLine(how.Message, 200)
	return u
}

// NotAvailable is the update cell for an app Queue Goblin has no update check
// for.
func NotAvailable() Update { return Update{State: None, Text: "Not available from this app"} }

// howWords says how the app is updated, in plain words by its
// packageUpdateMechanism.
func howWords(name, mechanism string, u Update) string {
	switch strings.ToLower(mechanism) {
	case "builtin":
		return name + " can update itself (System, Updates)."
	case "docker":
		switch {
		case u.State == Waiting && u.Newest != "":
			return fmt.Sprintf("%s %s is released; update the container when its image has it.", name, u.Newest)
		case u.State == Waiting:
			return name + " has a new release; update the container when its image has it."
		}
		return name + " is updated with its container image."
	case "apt":
		return "Update it with your package manager."
	case "script", "external":
		return "Updated outside " + name + "."
	}
	return ""
}

// cleanLine makes an app's text one plain line: control characters and
// line breaks become spaces, runs of spaces one, secrets are masked, and
// it is clipped to n characters.
func cleanLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	s = redact.Text(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
