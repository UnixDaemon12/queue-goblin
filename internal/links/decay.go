package links

import (
	"sort"
	"time"
)

// RecoveredAfter is how long a link's logged errors must stay quiet before
// the Links page counts the link as recovered and folds it into "Recovered
// in the last 24 h" (roadmap 1.8, rule 9). It is a documented default: the
// link's status, and so its metric, alert and journal entry, do not change
// with it, and History still counts the error. QUEUE_GOBLIN_RECOVERED_AFTER will
// make it a setting (perf/look-once). Its effective minimum is Input.Recent
// (also one hour): until an error is older than that the link is Failing,
// and a failing link never decays, so the setting must refuse a shorter
// value rather than silently do nothing.
const RecoveredAfter = time.Hour

// Recovered reports whether l's problem has gone quiet at now: its verdict
// rests only on logged errors that stopped (Quiet), the newest of them at
// least RecoveredAfter ago, and it is no worse than Needs attention. A
// failing or unknown link never decays, nor does a working one: OK is
// working, not recovered.
func (l Link) Recovered(now time.Time) bool {
	return l.Quiet && (l.Status == Warn || l.Status == Info) && !l.LastError.IsZero() && now.Sub(l.LastError) >= RecoveredAfter
}

// causes name each kind of failure, the classifier's and the probe's, in a
// few plain words for a card's title or a cell's facts. Kinds that mean the
// same share the words, so a name Queue Goblin cannot look up and a name Sonarr
// cannot look up are one cause. An unclassified error has none.
var causes = map[string]string{
	KindDNS: "Name not found", "nxdomain": "Name not found", "dns_error": "Name not found", "dns_timeout": "Name lookup timed out",
	KindRefused: "Connection refused", "reset": "Connection reset", "tcp_error": "Cannot connect",
	KindTimeout: "Timed out", KindUnreachable: "No route to the host",
	KindTLS: "Certificate not trusted", "untrusted": "Certificate not trusted", "name_mismatch": "Wrong name on the certificate",
	"tls_error": "TLS failed", "expired": "Certificate expired", "expiring": "Certificate expires soon",
	KindBadKey: "Key or login refused", KindForbidden: "Refused by an access rule", KindNotFound: "Wrong address path",
	"redirect": "Redirected elsewhere", "proxy_error": "Down behind its proxy", "http_error": "HTTP error",
	KindConflict: "Change refused", KindRateLimit: "Rate limited", KindCDNOrigin: "Site down behind its CDN",
	KindServerError: "Server error", KindBadResponse: "Broken response", KindDuplicate: "Duplicate indexer name",
	"config":  "Address not valid",
	"folders": "Download folder warnings", // internal/paths' FoldersKind
}

// Cause is l's failure in a few plain words ("Name not found"), or "" when
// its kind has none.
func (l Link) Cause() string { return causes[l.Kind] }

// Group is the links that fail for one cause: one card on the Links page,
// so the same failure on six links is one card with six targets, not six
// cards (roadmap 1.8, rule 8).
type Group struct {
	// Cause is the failure in plain words, when the links' kind has them.
	Cause string
	// Says is what every link in the group says: the Cause, else the one
	// summary they share.
	Says   string
	Status Status // the worst of its links
	Links  []Link // worst first, then as given
	// Hints are the links' hints, each once, in the order of Links: a fix
	// that several links share is said once.
	Hints []string
	// Last is the newest LastError among the links; zero when none rests
	// on a logged error.
	Last time.Time
}

// GroupByCause groups ls by cause: links whose kinds name the same cause
// share a group, links with no such kind share one only when their
// summaries are the same, and any other link is a group of its own. Groups
// come worst first, then in the order their first link came.
func GroupByCause(ls []Link) []Group {
	var out []Group
	at := map[string]int{}
	for _, l := range ls {
		key, says := "s\x00"+l.Summary, l.Summary
		if c := l.Cause(); c != "" {
			key, says = "c\x00"+c, c
		}
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			out = append(out, Group{Cause: l.Cause(), Says: says})
		}
		g := &out[i]
		g.Links = append(g.Links, l)
		g.Status = worse(g.Status, l.Status)
		if l.LastError.After(g.Last) {
			g.Last = l.LastError
		}
	}
	for i := range out {
		g := &out[i]
		sort.SliceStable(g.Links, func(a, b int) bool { return rank(g.Links[a].Status) > rank(g.Links[b].Status) })
		for _, l := range g.Links {
			if l.Hint != "" {
				g.Hints = appendNew(g.Hints, l.Hint)
			}
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return rank(out[a].Status) > rank(out[b].Status) })
	return out
}
