package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/provider"
)

// Lane P7, pairing audit: Dismiss on pairing's Needs-you item, and the
// recent audit records on Paired tools. The records live in the journal
// (SuiteLog.UseJournal); dismissing is one more record there, never a
// deletion, and a later alert raises the item again. Dismiss is a pairing
// write like the others on the page: admin only, the CSRF token and the
// password. It only hides alerts, so it works under lockdown and over any
// connection a session works on.
func init() {
	registerRoutes("pairaudit", 101, (*Server).pairAuditRoutes)
	pairingFieldMax["upto"] = 20 // an int64's digits
	pairingErrors = append(pairingErrors,
		struct {
			err    error
			status int
			text   string
		}{errDismissStale, http.StatusConflict, pairingDismissStale},
		struct {
			err    error
			status int
			text   string
		}{errDismissNotSaved, http.StatusServiceUnavailable, pairingDismissFailed})
}

func (s *Server) pairAuditRoutes() []routeEntry {
	return []routeEntry{
		routeAdmin("POST /paired/dismiss", s.pairedDismissPost),
	}
}

// Fixed texts of Dismiss.
const (
	pairingDismissed     = "Dismissed. A new pairing alert shows again."
	pairingDismissStale  = "That alert list changed. Reload the page."
	pairingDismissFailed = "Queue Goblin could not save the dismissal, so nothing changed. See the log."
)

// pairingActivityShown is how many audit records Paired tools lists.
const pairingActivityShown = 20

// pairedDismissPost dismisses pairing's Needs-you item up to the newest
// alert the page showed (the form's "upto", nanoseconds since 1970). It
// only writes the journal, so it works with pairing off too (H14): an
// alert restored from the journal then can still be dismissed. Without a
// pairing log at all it is an unknown path, as the other writes are.
func (s *Server) pairedDismissPost(w http.ResponseWriter, r *http.Request, v viewer) {
	if s.deps.Suite == nil && s.deps.SuiteLog == nil {
		http.NotFound(w, r)
		return
	}
	upto := r.PostFormValue("upto")
	s.pairedConfirm(w, r, v, "dismiss", func(*provider.Provider) (string, error) {
		l := s.deps.SuiteLog
		n, err := strconv.ParseInt(upto, 10, 64)
		if l == nil || err != nil || n <= 0 {
			return "", errDismissStale
		}
		if err := l.Dismiss(time.Unix(0, n).UTC()); err != nil {
			if errors.Is(err, ErrDismissLater) {
				return "", errDismissStale
			}
			s.deps.Logf("warn", "pairing: the dismissal was not kept")
			return "", errDismissNotSaved
		}
		return pairingDismissed, nil
	})
}

var (
	errDismissStale    = errors.New("pairing: the dismissal names no alert shown")
	errDismissNotSaved = errors.New("pairing: the dismissal was not kept")
)

// pairActivity is one audit record on Paired tools: what happened, then
// its pair, reason and counts.
type pairActivity struct {
	At          time.Time
	What, Facts string
}

// pairActivityOf is the newest records as Paired tools shows them.
func pairActivityOf(recs []journal.PairingRecord) []pairActivity {
	var out []pairActivity
	for _, p := range recs {
		what := strings.ReplaceAll(p.Kind, "-", " ")
		if r, size := utf8.DecodeRuneInString(what); size > 0 {
			what = string(unicode.ToUpper(r)) + what[size:]
		}
		var facts []string
		if p.Pair != "" {
			facts = append(facts, "pair "+p.Pair)
		}
		if p.Reason != "" {
			facts = append(facts, p.Reason)
		}
		for _, c := range []struct {
			word string
			n    int
		}{{"accepted", p.Accepted}, {"refused", p.Refused}, {"lost", p.Lost}} {
			if c.n > 0 {
				facts = append(facts, c.word+" "+strconv.Itoa(c.n))
			}
		}
		if p.NeedsYou {
			facts = append(facts, "alert")
		}
		out = append(out, pairActivity{At: p.At, What: what, Facts: strings.Join(facts, " · ")})
	}
	return out
}
