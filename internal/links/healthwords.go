package links

import (
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/healthtext"
)

// plainHealth is what a link whose only evidence is the app's health says
// (F03): the worst check in internal/healthtext's plain words, keyed on its
// source and never on its message, so no word of the app's (a client's
// name, a path) reaches the summary the journal and the Overview show; the
// app's own words stay in the evidence. With more than one check it adds
// how many more. ok is false when Queue Goblin has no words for the worst check,
// so the caller keeps its general line.
func plainHealth(app string, hs []arr.HealthIssue) (string, bool) {
	if len(hs) == 0 {
		return "", false
	}
	worst := hs[0]
	for _, h := range hs[1:] {
		if rank(healthStatus(h)) > rank(healthStatus(worst)) {
			worst = h
		}
	}
	// The message is not passed: only the source decides the words. Both
	// looks are this one, since the link's verdict already rests on the
	// check now; the two-look rule is for the Apps page's lines and alerts.
	c := []healthtext.Check{{App: app, Source: worst.Source, Type: worst.Type}}
	_, seen := healthtext.Build(c, healthtext.Looks{})
	r, _ := healthtext.Build(c, seen)
	if len(r.Lines) != 1 || !r.Lines[0].Known {
		return "", false
	}
	s := r.Lines[0].Brief
	if n := len(hs) - 1; n > 0 {
		s += ", and " + plural(n, "more health check", "more health checks")
	}
	return s, true
}
