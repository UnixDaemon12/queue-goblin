package server

import (
	"fmt"
	"io"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// The calls Queue Goblin makes to each kind of app (F12, internal/calllog):
// counters on /metrics and a few lines in the Apps page's Diagnostics. The
// only label is kind, one of calllog.AppKinds(): never a path, a host, an
// instance name or anything a user typed, so the series stay a small fixed
// set. They are new with Queue Goblin's name, so like the runtime gauges
// they have no twin under the old prefix (rename_compat.go), and they are
// served by GET /metrics alone, behind the read token.

// appCallFamilies are the counters, in the order they are written.
var appCallFamilies = []struct {
	name, help string
	value      func(calllog.AppCalls) uint64
}{
	{"queue_goblin_app_calls_total", "Calls Queue Goblin made to each kind of app since it started, as of the latest look.",
		func(a calllog.AppCalls) uint64 { return a.Requests }},
	{"queue_goblin_app_call_errors_total", "Calls that failed or got an HTTP error answer (400 or above), not counting timeouts; expected answers count too, such as a session handshake or a probe of a closed endpoint.",
		func(a calllog.AppCalls) uint64 { return a.Errors }},
	{"queue_goblin_app_call_timeouts_total", "Calls that got no answer in time.",
		func(a calllog.AppCalls) uint64 { return a.Timeouts }},
	{"queue_goblin_app_slow", "1 when an app's slowest call took 10 times its usual time in each of the last 3 looks; an app that stays slow becomes its new usual and drops to 0 after about 8 looks.",
		func(a calllog.AppCalls) uint64 {
			if a.Slow {
				return 1
			}
			return 0
		}},
}

// writeAppCallMetrics writes snap's call counts; nothing before the first
// look or before any call.
func writeAppCallMetrics(w io.Writer, snap *Snapshot) {
	if snap == nil || len(snap.AppCalls) == 0 {
		return
	}
	for _, f := range appCallFamilies {
		typ := "counter"
		if f.name == "queue_goblin_app_slow" {
			typ = "gauge"
		}
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", f.name, f.help, f.name, typ)
		for _, a := range snap.AppCalls {
			fmt.Fprintf(w, "%s{kind=\"%s\"} %d\n", f.name, labelValue(a.Kind), f.value(a))
		}
	}
}

// appCallsView is the Apps page's part: a line per app called, and a
// warning per slow app.
type appCallsView struct {
	Lines []string
	Slow  []string
}

// buildAppCalls words snap's call counts for the Apps page.
func buildAppCalls(snap *Snapshot) appCallsView {
	var v appCallsView
	if snap == nil {
		return v
	}
	for _, a := range snap.AppCalls {
		name := words.App(a.Kind)
		line := name + ": " + callCount(a.Requests, "call")
		if a.Errors > 0 {
			line += ", " + callCount(a.Errors, "error")
		}
		if a.Timeouts > 0 {
			line += ", " + callCount(a.Timeouts, "timeout")
		}
		if a.Usually > 0 {
			line += ", usually " + callDuration(a.Usually)
		}
		v.Lines = append(v.Lines, line)
		if a.Slow {
			v.Slow = append(v.Slow, fmt.Sprintf("%s is slow: its slowest call took %s, usually %s, %d looks in a row.",
				name, callDuration(a.Latest), callDuration(a.Usually), a.SlowRun))
		}
	}
	return v
}

// callCount is "1 call" or "12 calls".
func callCount(n uint64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// callDuration rounds d for reading: whole milliseconds under 10 s,
// tenths of a second above.
func callDuration(d time.Duration) string {
	if d < time.Millisecond {
		return "under 1 ms"
	}
	if d < 10*time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(100 * time.Millisecond).String()
}
