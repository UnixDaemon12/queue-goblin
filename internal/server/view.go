package server

import (
	"fmt"
	"time"
)

// pillClass maps a link status or a trace severity (both use the words
// ok, info, warn, fail; links add unknown) to a CSS class.
func pillClass(v any) string {
	switch s := fmt.Sprint(v); s {
	case "fail", "warn", "info", "unknown":
		return s
	}
	return "ok"
}

func statusLabel(v any) string {
	switch pillClass(v) {
	case "fail":
		return "Failing"
	case "warn":
		return "Needs attention"
	case "info":
		return "Note"
	case "unknown":
		return "Unknown"
	}
	return "OK"
}

func decisionPill(v any) string {
	switch fmt.Sprint(v) {
	case "grab", "upgrade":
		return "ok"
	case "reject":
		return "warn"
	}
	return "unknown"
}

func decisionLabel(v any) string {
	switch fmt.Sprint(v) {
	case "grab":
		return "Would grab"
	case "upgrade":
		return "Would upgrade"
	case "reject":
		return "Would not grab"
	}
	return "Cannot tell"
}

func checkLabel(v any) string {
	switch pillClass(v) {
	case "fail":
		return "No"
	case "info", "warn":
		return "Note"
	case "unknown":
		return "Not checked"
	}
	return "Yes"
}

func ago(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// certLeft is a certificate's remaining life in whole days, rounded down,
// and whether it has already expired (then days is how long ago, also
// rounded down). The Services table, "Needs you" and the journal all use
// this one rule.
func certLeft(notAfter, now time.Time) (days int, expired bool) {
	left := notAfter.Sub(now)
	if left <= 0 {
		return int(-left.Hours() / 24), true
	}
	return int(left.Hours() / 24), false
}

// certText says how long a certificate has left, for the Services table;
// empty when the service has no certificate.
func certText(notAfter, now time.Time) string {
	if notAfter.IsZero() {
		return ""
	}
	switch d, expired := certLeft(notAfter, now); {
	case expired:
		return "expired"
	case d == 0:
		return "less than a day left"
	default:
		return plural(d, "day", "days") + " left"
	}
}

// certSentence says it for "Needs you": "expires in 3 days", "expired 2
// days ago".
func certSentence(name string, notAfter, now time.Time) string {
	d, expired := certLeft(notAfter, now)
	switch {
	case expired && d == 0:
		return fmt.Sprintf("%s's certificate expired less than a day ago.", name)
	case expired:
		return fmt.Sprintf("%s's certificate expired %s ago.", name, plural(d, "day", "days"))
	case d == 0:
		return fmt.Sprintf("%s's certificate expires in less than a day.", name)
	}
	return fmt.Sprintf("%s's certificate expires in %s.", name, plural(d, "day", "days"))
}
