package links

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
)

// Prowlarr serves each of its indexers at a path of its own, /N/, so an
// app's indexer "Name (Prowlarr)" has a base URL such as
// http://prowlarr:9696/5/. A failure seen on that path belongs to indexer N,
// not to Prowlarr, when
//   - it was reported at N's own site (a grab Prowlarr redirected there):
//     an HTTP answer from the site or another host of it (www. where
//     Prowlarr has api.), or a network error at the site's own host (and
//     port, for an IP address or a URL with a port), since a proxy in
//     between gives those too; or
//   - Prowlarr answered with N's failure (5xx, 429, a broken response), or
//     the app's failure check names N, and something beyond that app shows
//     N failing now: N's newest RSS or search query in Prowlarr's history
//     failed (the history lasts past Prowlarr's back-off), Prowlarr's
//     back-off record or failure check names N, or Prowlarr's log or an
//     app's request shows a failure at N's site that N has not answered
//     since. A failure N has recovered from proves nothing about now.
//     What one app saw alone cannot tell N failing from Prowlarr failing (a
//     rejected key, or a login page in front of Prowlarr, fails every
//     indexer the app happens to query); or
//   - the app's failure check names N after Prowlarr's history shows N
//     answering again: the app's own pause from N's failed run, or from
//     its own request that failed at N's site, has not run out yet (see
//     lingering). It is a note on N's link.
//
// Prowlarr stays at fault for network errors, a rejected key, 403 and 404;
// when every enabled indexer from Prowlarr fails, in one app or in all of
// them together, unless N's failure was seen at its site or Prowlarr's
// history shows another indexer answering in or after N's first failing
// round; when Prowlarr's records say all its indexers fail and none fails
// on its own; when they show Prowlarr's own connection failing (its VPN,
// DNS or proxy; see detectOutage) for the indexers that outage covers (an
// indexer already failing on its own before it keeps its own link); when
// Queue Goblin does not watch or cannot reach Prowlarr; and, for an app that
// logged Prowlarr itself failing, unless Prowlarr recorded N failing after
// that. Each log entry is evidence for one link only, and an indexer's
// failures, seen by any app or by Prowlarr, make one link: prowlarr → its
// site.

// where says which link a log entry is evidence for.
type where int

const (
	elsewhere  where = iota // none of the links below
	toProwlarr              // the app's link to Prowlarr
	toIndexer               // one of Prowlarr's indexers
	toOutside               // the service's link to an outside host
	toOutage                // Prowlarr's own outage, on the apps' links to Prowlarr
)

// urlRE finds URLs with their paths (an IPv6 host in brackets); it stops
// at "(" so "(removed)" in a redacted query is left out.
var urlRE = regexp.MustCompile(`(?i)https?://(?:\[[0-9a-f:.%]+\]|[^\s\[\]()<>"',/]+)[^\s\[\]()<>"',]*`)

// fanout holds what Queue Goblin knows about Prowlarr's indexers for one
// evaluation.
type fanout struct {
	on      bool // Queue Goblin watches Prowlarr and reaches it
	wide    bool // Prowlarr's own records say every indexer fails
	outage  *outage
	p       *Service
	hist    history
	pIx     map[int]arr.Indexer
	pList   []arr.Indexer // Prowlarr's indexers in its order
	inside  hostSet
	apps    map[*Service]*appFan
	fans    []*appFan        // the apps' views in service order
	proof   map[int]*proof   // indexers seen failing beyond what one app saw
	located map[int]bool     // indexers an app's request failed at the site of
	alone   map[int]bool     // indexers seen failing on their own: at their site, or while others answered
	groups  map[int]*ixGroup // by Prowlarr ID
	order   []int
	// unanswered are indexers failing now while Prowlarr's history shows
	// no other indexer answering since they began.
	unanswered map[int]bool
}

// sameRound is how far apart queries can be and still be one round: an
// app sends its RSS round to every indexer at once, Prowlarr records a
// failure when the request ends (a timeout takes up to 100 s, and Prowlarr
// retries), and one app's rounds are at least 10 minutes apart.
const sameRound = 3 * time.Minute

// pausedTogether is how close together the back-off records of indexers
// must begin to count as one outage when Prowlarr's history is not read.
const pausedTogether = 15 * time.Minute

// lingerFor bounds how long after an indexer's last failure in Prowlarr's
// history an app that still names it is taken to be waiting out its own
// pause (see lingering). Sonarr and Radarr pause a failing indexer for 1,
// 5, 15 and 30 minutes, then 1, 3, 6, 12 and 24 hours, one step per failed
// retry, so a pause longer than 6 hours follows nearly 11 hours of
// failures. Failures older than this say nothing about now: the reviewer's
// probes C and KEY-warn (failures 18 to 20 hours old) stay Prowlarr's.
const lingerFor = 6 * time.Hour

// run is a run of one indexer's failed queries.
type run struct {
	since, last time.Time
	n           int
}

func (r run) add(at time.Time) run {
	if r.n == 0 || at.Before(r.since) {
		r.since = at
	}
	if at.After(r.last) {
		r.last = at
	}
	r.n++
	return r
}

// recovery is a run of an indexer's failures that ended, and back, its
// first answer after them.
type recovery struct {
	run
	back time.Time
	// by names the app whose request failed at the indexer's site, for a
	// run Prowlarr's history does not hold (see lingering).
	by string
}

// history is what Prowlarr's history says about its indexers' RSS and
// search queries inside the window; grabs and other events are left out.
// Only the indexer, the kind of request, whether it worked and when are
// read (see arr.IndexerQuery).
type history struct {
	read   bool                // Prowlarr's history was read
	from   time.Time           // when, if this look's read failed and the look before's stands in
	lastOK time.Time           // the newest query any indexer answered
	okBy   map[int]time.Time   // each indexer's newest answer
	oks    map[int][]time.Time // each indexer's answers, oldest first
	// cur holds the indexers whose newest query failed: their failures
	// since their newest answer. Older failures, recovered from, are not
	// kept: they say nothing about now.
	cur map[int]run
	// back holds each indexer's newest run of failures that ended.
	back map[int]recovery
	// quiet holds each indexer's failures after lastOK's round: nothing
	// has answered since.
	quiet map[int]run
	// answered is, for a current run, the newest answer by another
	// indexer after its first failure, or just before it in the same round
	// by one that has not begun failing in that round too: Prowlarr's own
	// connection worked meanwhile.
	answered map[int]time.Time
}

// outage is Prowlarr's own connection failing (its VPN, DNS or proxy), as
// its own records show: two or more of its indexers failing with none
// answering since, or every one of them failing.
type outage struct {
	ids    []int     // the indexers it covers, in Prowlarr's order
	also   []int     // indexers failing on their own from before, failing again since: evidence only
	since  time.Time // when the failures began; zero when unknown
	last   time.Time // the newest failure; zero when unknown
	hard   bool      // Prowlarr's own check says all indexers are unavailable
	health []string  // Prowlarr's failure checks, as evidence
}

// appFan is one app's view of Prowlarr.
type appFan struct {
	name    string            // as shown
	site    map[int]time.Time // its newest request that failed at each indexer's site
	hosts   hostSet           // Prowlarr's address and every "(Prowlarr)" base URL
	count   int               // "(Prowlarr)" indexers, wherever they point
	managed []managedIx       // those with an ID on the watched Prowlarr
	wide    bool              // its indexer failures are Prowlarr's as a whole
	allOwn  bool              // every enabled indexer it has from Prowlarr fails, each on its own
	blamed  time.Time         // its newest entry saying Prowlarr itself failed
	moved   map[int]bool      // health issues (by index) placed on an indexer's link
	targets []int             // indexers something of its was placed on
	outside []string          // outside links its requests to Prowlarr failed at
}

// managedIx is an app's "(Prowlarr)" indexer with Prowlarr's ID for it.
type managedIx struct {
	ix         arr.Indexer
	id         int
	host, port string
	path       string // ends in "/"
}

// proof is what shows an indexer failing beyond one app's word.
type proof struct {
	why []string
	at  time.Time // the newest dated one; zero when none is dated
}

// ixGroup collects one indexer's evidence.
type ixGroup struct {
	id      int
	name    string
	to      string
	seenAt  string // an outside host a failure was seen at, for an unknown site
	hits    []sourced
	health  []string
	sev     Status
	relayed map[string]bool // apps whose requests Prowlarr answered with the failure
	paused  arr.IndexerStatus
	apps    []string // apps (and Prowlarr) whose failure check names it
	why     []string
	// unanswered: Prowlarr's history shows no other indexer answering since
	// it began failing.
	unanswered bool
	also       []string // other Prowlarr indexers on the same site
	covers     []int    // their IDs
	// still holds the apps' failure checks still naming it after Prowlarr's
	// history shows it answering again (see lingering): stillApps name
	// them, and back is the run that ended.
	still     []string
	stillApps []string
	back      recovery
	kept      time.Time // when the history used was read, if this look's read failed
}

type sourced struct {
	svc     string
	e       arr.LogEntry
	relayed bool // Prowlarr answered with it, rather than the site
}

func newFanout(in Input, p *Service, known hostSet) *fanout {
	f := &fanout{on: p != nil && p.StatusErr == nil, p: p, pIx: map[int]arr.Indexer{}, inside: hostSet{},
		apps: map[*Service]*appFan{}, proof: map[int]*proof{}, located: map[int]bool{}, alone: map[int]bool{},
		unanswered: map[int]bool{}, groups: map[int]*ixGroup{}}
	for h, ports := range known {
		for port := range ports {
			f.inside.add(h, port)
		}
	}
	pHosts := map[string]bool{}
	if p != nil {
		pHosts[p.Host] = true
		for _, app := range p.Apps {
			f.inside.addURL(app.BaseURL)
			f.inside.addURL(app.ProwlarrURL)
			if h := hostOf(app.ProwlarrURL); h != "" {
				pHosts[h] = true
			}
		}
		f.pList = p.Indexers
		for _, ix := range p.Indexers {
			f.pIx[ix.ID] = ix
		}
	}
	for i := range in.Services {
		for _, ix := range in.Services[i].Indexers {
			if ix.FromProwlarr() {
				f.inside.addURL(ix.BaseURL)
			}
		}
	}
	for i := range in.Services {
		s := &in.Services[i]
		if s.Flavor != arr.Sonarr && s.Flavor != arr.Radarr {
			continue
		}
		a := &appFan{name: Display(s.Name), site: map[int]time.Time{}, hosts: hostSet{}, moved: map[int]bool{}}
		if p != nil {
			a.hosts.add(p.Host, portOf(p.URL))
		}
		for _, ix := range s.Indexers {
			if !ix.FromProwlarr() {
				continue
			}
			a.hosts.addURL(ix.BaseURL)
			a.count++
			id, ok := prowlarrID(ix.BaseURL)
			u, err := url.Parse(strings.TrimSpace(ix.BaseURL))
			if !ok || err != nil || u.Hostname() == "" || (p != nil && !pHosts[ix.Host()]) {
				continue // some other Prowlarr's numbering, or no ID
			}
			a.managed = append(a.managed, managedIx{ix: ix, id: id, host: strings.ToLower(u.Hostname()),
				port: portOf(ix.BaseURL), path: strings.TrimSuffix(u.Path, "/") + "/"})
		}
		f.apps[s] = a
		f.fans = append(f.fans, a)
	}
	if f.on {
		f.hist = readHistory(in, p)
	}
	f.prove(in, p)
	f.recordsWide(in, p)
	f.detectOutage(in, p)
	f.judge(in)
	return f
}

// readHistory reads Prowlarr's history of RSS and search queries inside
// the window. Any indexer's answer shows Prowlarr's own connection worked
// then, even one removed since; only Prowlarr's current, enabled indexers
// are proven or counted failing (see prove and detectOutage).
func readHistory(in Input, p *Service) history {
	h := history{read: p.QueriesErr == nil, from: p.QueriesFrom, okBy: map[int]time.Time{}, oks: map[int][]time.Time{}, cur: map[int]run{},
		back: map[int]recovery{}, quiet: map[int]run{}, answered: map[int]time.Time{}}
	if !h.read {
		return h
	}
	var qs []arr.IndexerQuery
	for _, r := range p.Queries {
		kind := strings.ToLower(r.EventType)
		if r.IndexerID <= 0 || (kind != "indexerrss" && kind != "indexerquery") || r.Date.IsZero() || in.Now.Sub(r.Date) > in.Window {
			continue
		}
		qs = append(qs, r)
	}
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].Date.Before(qs[j].Date) }) // oldest first
	for _, r := range qs {
		id := r.IndexerID
		if !r.Successful {
			h.cur[id] = h.cur[id].add(r.Date)
			continue
		}
		if r.Date.After(h.okBy[id]) {
			h.okBy[id] = r.Date
		}
		if r.Date.After(h.lastOK) {
			h.lastOK = r.Date
		}
		h.oks[id] = append(h.oks[id], r.Date)
		if c, ok := h.cur[id]; ok {
			h.back[id] = recovery{run: c, back: r.Date}
		}
		delete(h.cur, id)
	}
	from := h.lastOK.Add(sameRound)
	for _, r := range qs {
		if !r.Successful && r.Date.After(from) {
			h.quiet[r.IndexerID] = h.quiet[r.IndexerID].add(r.Date)
		}
	}
	for id, c := range h.cur {
		for other, at := range h.okBy {
			if other == id || at.Before(c.since.Add(-sameRound)) || !at.After(h.answered[id]) {
				continue
			}
			// An answer just before its first failure is from the same
			// round, unless the other indexer began failing in that round
			// too: then it was that indexer's round before.
			if o, failing := h.cur[other]; !at.After(c.since) && failing && (o.since.Sub(c.since)).Abs() <= sameRound {
				continue
			}
			h.answered[id] = at
		}
	}
	return h
}

// answerAfter returns indexer id's first answer after at.
func (h history) answerAfter(id int, at time.Time) (time.Time, bool) {
	for _, t := range h.oks[id] {
		if t.After(at) {
			return t, true
		}
	}
	return time.Time{}, false
}

// superseded reports whether Prowlarr's history shows indexer id answering
// after a failure at at: that failure is over.
func (f *fanout) superseded(id int, at time.Time) bool {
	return f.hist.read && f.hist.okBy[id].After(at)
}

// lingering reports whether app a's failure check naming indexer id is
// the app's own pause from a failed run that is over: a run of failures in
// Prowlarr's history, or the app's own request that failed at the
// indexer's site (the pause follows from that failure, which cannot be
// Prowlarr's). The newest such failure is within lingerFor, Prowlarr's
// history shows the indexer answering after it and nothing shows it
// failing since (no proof), Prowlarr's own outage does not cover it, and
// the app has logged nothing blaming Prowlarr itself since that answer.
// It returns the run.
func (f *fanout) lingering(in Input, a *appFan, id int) (recovery, bool) {
	r, ok := f.hist.back[id]
	if at := a.site[id]; !at.IsZero() && (!ok || at.After(r.last)) {
		if back, answered := f.hist.answerAfter(id, at); answered {
			r, ok = recovery{run: run{since: at, last: at, n: 1}, back: back, by: a.name}, true
		}
	}
	_, failing := f.hist.cur[id]
	if !ok || failing || f.proof[id] != nil || !f.pIx[id].Enabled || f.inOutage(id) || in.Now.Sub(r.last) > lingerFor ||
		(!a.blamed.IsZero() && !a.blamed.Before(r.back)) {
		return recovery{}, false
	}
	return r, true
}

// outageShown reports whether an app's link to Prowlarr carries Prowlarr's
// own outage (see prowlarrSide): one with indexers from Prowlarr.
func (f *fanout) outageShown() bool {
	for _, a := range f.fans {
		if len(a.managed) > 0 {
			return true
		}
	}
	return false
}

// inOutage reports whether Prowlarr's own outage covers indexer id.
func (f *fanout) inOutage(id int) bool {
	if f.outage == nil {
		return false
	}
	for _, x := range f.outage.ids {
		if x == id {
			return true
		}
	}
	return false
}

// recordsWide decides whether Prowlarr's own records say its indexers'
// failures are Prowlarr's as a whole: it has paused every enabled indexer,
// or its check says all are unavailable. With its history read, not when
// the history shows one of them failing on its own (another indexer
// answered in or after its first failing round): one indexer's own failure
// is then part of why all are paused, and each keeps its own link.
func (f *fanout) recordsWide(in Input, p *Service) {
	if !f.on {
		return
	}
	enabled, paused := 0, 0
	for _, ix := range p.Indexers {
		if ix.Enabled {
			enabled++
			if pausedNow(in, p, ix.ID) {
				paused++
			}
		}
	}
	f.wide = enabled > 0 && paused == enabled
	for _, h := range p.Health {
		if failureCheck(h.Source) && strings.EqualFold(h.Type, "error") {
			f.wide = true // "All indexers are unavailable due to failures"
		}
	}
	if f.wide && f.hist.read {
		for _, ix := range p.Indexers {
			if ix.Enabled && f.alone[ix.ID] {
				f.wide = false
			}
		}
	}
}

// detectOutage decides whether Prowlarr's own records show its own
// connection failing (its VPN, DNS or proxy). With its history read: two
// or more enabled indexers are failing now with no other indexer answering
// since they began (none in their first failing round either); or one
// such indexer has failed twice while another, failing on its own from
// before, has failed again since the newest answer by any indexer (so one
// indexer's own long failure plus another's single failure is not enough,
// nor is an indexer no one queries any more). An indexer that began
// failing while another answered fails on its own: the outage does not
// explain a failure that began before it, so such an indexer keeps its own
// link and is not covered, though failing again supports it. With the history
// unread: two or more enabled indexers paused now whose failures began
// within pausedTogether of each other. One failing indexer alone cannot be
// told apart from that indexer failing, and stays on its own link; so do
// indexers seen failing at their own site.
func (f *fanout) detectOutage(in Input, p *Service) {
	if !f.on {
		return
	}
	o := &outage{}
	if f.hist.read {
		var own []int             // failing on their own, and again since the newest answer
		silent, twice := 0, false // failing with nothing answering since they began
		for _, ix := range f.pList {
			if !ix.Enabled || f.located[ix.ID] {
				continue
			}
			r, ok := f.hist.cur[ix.ID]
			switch {
			case ok && f.alone[ix.ID]:
				if _, again := f.hist.quiet[ix.ID]; again {
					own = append(own, ix.ID)
				}
				continue
			case !ok:
				if r, ok = f.pausedRun(in, p, ix.ID); !ok || !r.since.After(f.hist.lastOK) {
					continue
				}
			}
			o.add(ix.ID, r)
			silent++
			twice = twice || r.n >= 2
		}
		switch {
		case silent >= 2:
		case silent == 1 && twice && len(own) > 0:
			o.also = own
		default:
			return
		}
	} else {
		type paused struct {
			id int
			r  run
		}
		var runs []paused
		var newest time.Time
		for _, ix := range f.pList {
			if r, ok := f.pausedRun(in, p, ix.ID); ok && ix.Enabled && !f.located[ix.ID] {
				runs = append(runs, paused{ix.ID, r})
				if r.since.After(newest) {
					newest = r.since
				}
			}
		}
		for _, x := range runs {
			if !x.r.since.Before(newest.Add(-pausedTogether)) {
				o.add(x.id, x.r)
			}
		}
		if len(o.ids) < 2 {
			return
		}
	}
	for _, h := range p.Health {
		if failureCheck(h.Source) {
			o.health = append(o.health, healthLine("prowlarr", h))
			o.hard = o.hard || strings.EqualFold(h.Type, "error")
		}
	}
	f.outage = o
}

func (o *outage) add(id int, r run) {
	o.ids = append(o.ids, id)
	if o.since.IsZero() || r.since.Before(o.since) {
		o.since = r.since
	}
	if r.last.After(o.last) {
		o.last = r.last
	}
}

// pausedRun is indexer id's run of failures as Prowlarr's back-off record
// shows it, while Prowlarr has it paused and has not answered since.
func (f *fanout) pausedRun(in Input, p *Service, id int) (run, bool) {
	for _, st := range p.IndexerStatus {
		if st.IndexerID != id || !st.DisabledTill.After(in.Now) || st.MostRecentFailure.IsZero() || f.superseded(id, st.MostRecentFailure) {
			continue
		}
		since := st.MostRecentFailure
		if !st.InitialFailure.IsZero() && st.InitialFailure.Before(since) {
			since = st.InitialFailure
		}
		return run{since: since, last: st.MostRecentFailure, n: 1}, true
	}
	return run{}, false
}

// failureCheck reports whether a health source is the apps' indexer
// failure check, which lists the indexers it has paused.
func failureCheck(source string) bool {
	return strings.EqualFold(source, "IndexerStatusCheck") || strings.EqualFold(source, "IndexerLongTermStatusCheck")
}

func pausedNow(in Input, p *Service, id int) bool {
	for _, st := range p.IndexerStatus {
		if st.IndexerID == id && st.DisabledTill.After(in.Now) {
			return true
		}
	}
	return false
}

// relayable kinds are answers about the indexer, not about reaching
// Prowlarr or being let in.
func relayable(c Class) bool {
	switch c.Kind {
	case KindServerError, KindCDNOrigin, KindRateLimit, KindBadResponse:
		return true
	}
	return false
}

// clock is a time in evidence: "13 Nov 05:00", day first, never a
// month-day pair that reads two ways.
func clock(t time.Time) string { return t.Local().Format("2 Jan 15:04") }

// prove collects what shows an indexer failing now beyond one app's word:
// a request that failed at its site, Prowlarr's log at its site (either one
// unless Prowlarr's history shows it answering since), and, when Queue Goblin
// reaches Prowlarr, its history (its newest query failed), back-off records
// and failure check. It also notes which indexers were seen failing on
// their own: at their site, or while Prowlarr's history shows another
// indexer answering after their first failure, or in their first failing
// round until they have failed twice more with nothing answering.
func (f *fanout) prove(in Input, p *Service) {
	add := func(id int, at time.Time, why string) {
		pr := f.proof[id]
		if pr == nil {
			pr = &proof{}
			f.proof[id] = pr
		}
		pr.why = appendNew(pr.why, why)
		if at.After(pr.at) {
			pr.at = at
		}
	}
	for i := range in.Services {
		s := &in.Services[i]
		a := f.apps[s]
		for _, e := range windowed(in, s) {
			out, at := f.outside(e)
			if clientEntry(e) || !at {
				continue
			}
			switch {
			case a != nil && mentions(e, a.hosts):
				id := f.atSite(a, e, out)
				if id > 0 && e.Time.After(a.site[id]) {
					a.site[id] = e.Time
				}
				if id > 0 && !f.superseded(id, e.Time) {
					f.located[id] = true
					f.alone[id] = true
					add(id, e.Time, fmt.Sprintf("%s's request failed at its site at %s", Display(s.Name), clock(e.Time)))
				}
			case s.Flavor == arr.Prowlarr:
				if id := f.siteOf(out, Classify(text(e)).IsNetwork()); id > 0 && !f.superseded(id, e.Time) {
					add(id, e.Time, "Prowlarr logged a failure at its site at "+clock(e.Time))
				}
			}
		}
	}
	if !f.on {
		return
	}
	enabled := 0
	for _, ix := range f.pList {
		if ix.Enabled {
			enabled++
		}
	}
	for _, ix := range f.pList {
		c, ok := f.hist.cur[ix.ID]
		if !ix.Enabled || !ok {
			continue
		}
		if c.n > 1 {
			add(ix.ID, c.last, "Prowlarr's history shows its queries failing since "+clock(c.since)+", last at "+clock(c.last))
		} else {
			add(ix.ID, c.last, "Prowlarr's history shows its newest query failing, at "+clock(c.last))
		}
		switch at := f.hist.answered[ix.ID]; {
		case at.After(c.since):
			f.alone[ix.ID] = true
			add(ix.ID, time.Time{}, "Prowlarr's history shows other indexers answered after it began failing, last at "+clock(at))
		case !at.IsZero() && f.hist.quiet[ix.ID].n < 2:
			// An answer in the round it began failing counts only until it
			// has failed twice more with nothing answering since.
			f.alone[ix.ID] = true
			add(ix.ID, time.Time{}, "Prowlarr's history shows another indexer answering in the round it began failing, at "+clock(at))
		case enabled > 1 && !f.located[ix.ID]:
			f.unanswered[ix.ID] = true
			add(ix.ID, time.Time{}, "Prowlarr's history shows no other indexer answering since it began failing")
		}
	}
	for _, st := range p.IndexerStatus {
		ix, ok := f.pIx[st.IndexerID]
		if ok && ix.Enabled && !st.MostRecentFailure.IsZero() && in.Now.Sub(st.MostRecentFailure) <= in.Window &&
			!f.superseded(st.IndexerID, st.MostRecentFailure) {
			add(st.IndexerID, st.MostRecentFailure, "Prowlarr's own records show a failure at "+clock(st.MostRecentFailure))
		}
	}
	for _, h := range p.Health {
		for _, id := range f.prowlarrNamed(h) {
			add(id, time.Time{}, "Prowlarr's failure check names it")
		}
	}
}

// judge decides, per app, whether its indexer failures are Prowlarr's as a
// whole: Queue Goblin cannot check Prowlarr, Prowlarr's records say all its
// indexers fail or its own connection does, or every enabled indexer from
// Prowlarr fails in this app or in all the apps together. An indexer seen
// failing on its own now (at its site, or while Prowlarr's history shows
// another indexer answering in or after its first failing round) does not
// count towards that, nor does one an app still names after it answered
// again (see lingering). It also notes when each app last logged
// Prowlarr itself failing.
func (f *fanout) judge(in Input) {
	union, all := map[int]bool{}, map[int]bool{}
	for i := range in.Services {
		s := &in.Services[i]
		a := f.apps[s]
		if a == nil {
			continue
		}
		failing := map[int]bool{}
		for _, e := range windowed(in, s) {
			if clientEntry(e) {
				continue
			}
			if f.blames(a, e) {
				if e.Time.After(a.blamed) {
					a.blamed = e.Time
				}
				continue
			}
			if _, at := f.outside(e); !at && mentions(e, a.hosts) && relayable(Classify(text(e))) {
				failing[a.indexerOf(e)] = true
			}
		}
		for _, h := range s.Health {
			if ids, ok := a.named(h.Message); ok && failureCheck(h.Source) {
				for _, id := range ids {
					if _, over := f.lingering(in, a, id); !over {
						failing[id] = true
					}
				}
			}
		}
		enabled, down, own := 0, 0, 0
		for _, m := range a.managed {
			if m.ix.Enabled {
				all[m.id] = true
				enabled++
				switch {
				case failing[m.id] && f.alone[m.id]:
					own++
				case failing[m.id]:
					down++
					union[m.id] = true
				}
			}
		}
		a.wide = !f.on || f.wide || s.IndexErr != nil || (enabled > 0 && down == enabled)
		a.allOwn = !a.wide && enabled > 0 && own == enabled
	}
	if len(all) > 0 && len(union) == len(all) {
		for _, a := range f.fans {
			a.wide, a.allOwn = true, false
		}
	}
}

// blames reports whether an app's entry says it could not use Prowlarr
// itself: an error at Prowlarr's address that is not one indexer's answer
// passed on, or a hostless network error about an indexer.
func (f *fanout) blames(a *appFan, e arr.LogEntry) bool {
	c := Classify(text(e))
	if mentions(e, a.hosts) {
		if _, at := f.outside(e); at {
			return false
		}
		return !relayable(c) || a.indexerOf(e) == 0
	}
	return hostless(a, e, c)
}

// hostless reports a network error about an indexer that names no host:
// the app's check of an indexer from Prowlarr, which cannot be placed
// closer than Prowlarr.
func hostless(a *appFan, e arr.LogEntry, c Class) bool {
	return a.count > 0 && len(Hosts(text(e))) == 0 && strings.Contains(strings.ToLower(text(e)), "indexer") && c.IsNetwork()
}

// movable reports whether app a's own word about indexer id (a failure
// Prowlarr passed on, a failure check naming it) goes on the indexer's
// link: the app's failures are not Prowlarr's as a whole, Prowlarr's own
// outage does not cover the indexer, something beyond the app shows the
// indexer failing, and, when the app logged Prowlarr itself failing,
// Prowlarr recorded the indexer failing after that.
func (f *fanout) movable(a *appFan, id int) bool {
	pr := f.proof[id]
	return a != nil && !a.wide && !f.inOutage(id) && pr != nil && (a.blamed.IsZero() || pr.at.After(a.blamed))
}

// outside returns the outside host a failure was reported at: the last
// host the entry names that is not part of the stack, when it is the only
// host named or the exception names it.
func (f *fanout) outside(e arr.LogEntry) (endpoint, bool) {
	eps := endpoints(text(e))
	var out endpoint
	for _, ep := range eps {
		if !f.inside.has(ep) {
			out = ep
		}
	}
	if out.host == "" || (len(eps) > 1 && !strings.Contains(strings.ToLower(e.Exception), out.host)) {
		return out, false
	}
	return out, true
}

// outsideName is an outside host's link name: the host, or host:port on a
// watched host (another port on one Docker host, say).
func (f *fanout) outsideName(out endpoint) string {
	if f.inside[out.host] != nil {
		return out.String()
	}
	return out.host
}

// atSite returns indexer N when e, a request on N's path, failed at N's own
// site (out): a grab Prowlarr redirected there (see siteMatch). Without the
// site, a failed release download that the outside host answered (not a
// network error, which a proxy gives too) stands in for it. Any other
// outside host is not the indexer's.
func (f *fanout) atSite(a *appFan, e arr.LogEntry, out endpoint) int {
	id := a.indexerOf(e)
	if id == 0 {
		return 0
	}
	network := Classify(text(e)).IsNetwork()
	if raw := f.pIx[id].BaseURL; hostOf(raw) != "" {
		if siteMatch(raw, out, network) {
			return id
		}
		return 0
	}
	msg := strings.ToLower(e.Message)
	if (strings.Contains(msg, "downloading nzb") || strings.Contains(msg, "downloading torrent")) && !network {
		return id
	}
	return 0
}

// siteMatch reports whether a failure reported at out happened at the site
// whose URL is raw. An HTTP answer counts from the site's host or another
// host of the same site (www. where Prowlarr has api.). A network error,
// which a proxy or firewall in between gives too, counts only at the
// site's own host, and on its port when the URL names one or the host is
// an IP address.
func siteMatch(raw string, out endpoint, network bool) bool {
	host := hostOf(raw)
	if !network {
		return sameSite(host, out.host)
	}
	if host == "" || host != out.host {
		return false
	}
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && (u.Port() != "" || net.ParseIP(host) != nil) {
		return out.port == portOf(raw)
	}
	return true
}

// siteOf returns the Prowlarr indexer whose site out is (see siteMatch),
// preferring the site's own host; 0 for none or several.
func (f *fanout) siteOf(out endpoint, network bool) int {
	for _, ix := range f.pList {
		if hostOf(ix.BaseURL) == out.host && siteMatch(ix.BaseURL, out, network) {
			return ix.ID
		}
	}
	found := 0
	for _, ix := range f.pList {
		if siteMatch(ix.BaseURL, out, network) {
			if found != 0 {
				return 0
			}
			found = ix.ID
		}
	}
	return found
}

// sameSite reports whether two hosts are one site: the same host, one a
// subdomain of the other, or two subdomains of one domain (api. and www.).
// IP addresses match only themselves, and a shared single label or a
// two-label public suffix such as co.zz does not count. It is a heuristic,
// not a full public-suffix list, and is used for HTTP answers only.
func sameSite(a, b string) bool {
	a, b = strings.TrimSuffix(strings.ToLower(a), "."), strings.TrimSuffix(strings.ToLower(b), ".")
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if net.ParseIP(a) != nil || net.ParseIP(b) != nil {
		return false
	}
	pa, pb := parentDomain(a), parentDomain(b)
	switch {
	case pa == b:
		return domainLike(b)
	case pb == a:
		return domainLike(a)
	case pa != "" && pa == pb:
		return domainLike(pa)
	}
	return false
}

func parentDomain(h string) string {
	if i := strings.IndexByte(h, '.'); i >= 0 {
		return h[i+1:]
	}
	return ""
}

// domainLike reports whether d can be one site's own domain: two labels or
// more, and not a two-label public suffix such as co.uk or com.au.
func domainLike(d string) bool {
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return false
	}
	if len(labels) == 2 && len(labels[1]) == 2 {
		switch labels[0] {
		case "co", "com", "net", "org", "ac", "gov", "edu", "ne", "or", "go", "gob", "nic", "mil":
			return false
		}
	}
	return true
}

// indexerOf returns Prowlarr's ID for the indexer whose base URL a URL in e
// starts with, or 0.
func (a *appFan) indexerOf(e arr.LogEntry) int {
	for _, raw := range urlRE.FindAllString(text(e), -1) {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		host, port, p := strings.ToLower(u.Hostname()), portOf(raw), u.Path+"/"
		for _, m := range a.managed {
			if m.host == host && m.port == port && strings.HasPrefix(p, m.path) {
				return m.id
			}
		}
	}
	return 0
}

// listed reads the names a failure check lists after its ": " ("Indexers
// unavailable due to failures: A (Prowlarr), B"). Known names are matched
// whole first, so a name holding ", " or ": " is not split.
func listed(msg string, known []string) []string {
	i := strings.Index(msg, ": ")
	if i < 0 {
		return nil
	}
	rest := msg[i+2:]
	var out []string
	for rest != "" {
		n := ""
		for _, k := range known {
			if len(k) > len(n) && len(rest) >= len(k) && strings.EqualFold(rest[:len(k)], k) &&
				(len(rest) == len(k) || strings.HasPrefix(rest[len(k):], ", ")) {
				n = rest[:len(k)]
			}
		}
		if n == "" {
			n = rest
			if j := strings.Index(rest, ", "); j >= 0 {
				n = rest[:j]
			}
		}
		out = append(out, strings.TrimSpace(n))
		rest = strings.TrimPrefix(rest[len(n):], ", ")
	}
	return out
}

// named returns the Prowlarr IDs of the "(Prowlarr)" indexers a failure
// check lists. ok is false when it lists none, or one Queue Goblin cannot place.
func (a *appFan) named(msg string) (ids []int, ok bool) {
	known := make([]string, 0, len(a.managed))
	for _, m := range a.managed {
		known = append(known, m.ix.Name)
	}
	for _, n := range listed(msg, known) {
		if !strings.HasSuffix(n, "(Prowlarr)") {
			continue // hand-added: not Prowlarr's either way
		}
		id := 0
		for _, m := range a.managed {
			if strings.EqualFold(m.ix.Name, n) {
				id = m.id
			}
		}
		if id == 0 {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, len(ids) > 0
}

// prowlarrNamed returns the enabled indexers Prowlarr's own failure check
// names; none for its "all indexers" error.
func (f *fanout) prowlarrNamed(h arr.HealthIssue) []int {
	if !failureCheck(h.Source) || strings.EqualFold(h.Type, "error") {
		return nil
	}
	known := make([]string, 0, len(f.pList))
	for _, ix := range f.pList {
		known = append(known, ix.Name)
	}
	var ids []int
	for _, n := range listed(h.Message, known) {
		for _, ix := range f.pList {
			if ix.Enabled && strings.EqualFold(ix.Name, n) {
				ids = append(ids, ix.ID)
			}
		}
	}
	return ids
}

// place says which link an entry from service s is evidence for, and for
// an indexer's link, which indexer.
func (f *fanout) place(s *Service, e arr.LogEntry) (where, int) {
	if clientEntry(e) {
		return elsewhere, 0
	}
	a := f.apps[s]
	out, atOutside := f.outside(e)
	viaP := a != nil && mentions(e, a.hosts)
	switch {
	case atOutside && viaP:
		if id := f.atSite(a, e, out); id > 0 {
			return toIndexer, id
		}
		return toOutside, 0
	case atOutside && s.Flavor == arr.Prowlarr && f.siteOf(out, Classify(text(e)).IsNetwork()) > 0:
		id := f.siteOf(out, Classify(text(e)).IsNetwork())
		if f.inOutage(id) && f.outageShown() {
			return toOutage, id // Prowlarr's own connection, not the site
		}
		return toIndexer, id
	case atOutside:
		return toOutside, 0
	case viaP:
		if relayable(Classify(text(e))) {
			if id := a.indexerOf(e); id > 0 && f.movable(a, id) {
				return toIndexer, id
			}
		}
		return toProwlarr, 0
	case a != nil && hostless(a, e, Classify(text(e))):
		return toProwlarr, 0
	}
	return elsewhere, 0
}

// group returns the evidence group for Prowlarr indexer id.
func (f *fanout) group(id int) *ixGroup {
	g, ok := f.groups[id]
	if !ok {
		g = &ixGroup{id: id, name: f.ixName(id), relayed: map[string]bool{}}
		f.groups[id] = g
		f.order = append(f.order, id)
	}
	return g
}

// ixName is an indexer's name in Prowlarr, or in an app without
// " (Prowlarr)".
func (f *fanout) ixName(id int) string {
	if ix, ok := f.pIx[id]; ok && ix.Name != "" {
		return ix.Name
	}
	for _, a := range f.fans {
		for _, m := range a.managed {
			if m.id == id {
				return strings.TrimSpace(strings.TrimSuffix(m.ix.Name, "(Prowlarr)"))
			}
		}
	}
	return fmt.Sprintf("indexer %d", id)
}

// indexerLinks gathers every indexer's evidence into one link each: entries
// from the apps and Prowlarr, the apps' failure checks naming it, and
// Prowlarr's own pause and failure check.
func (f *fanout) indexerLinks(in Input, p *Service) []Link {
	for i := range in.Services {
		s := &in.Services[i]
		a := f.apps[s]
		for _, e := range windowed(in, s) {
			w, id := f.place(s, e)
			out, at := f.outside(e)
			switch {
			case w == toIndexer:
				g := f.group(id)
				g.hits = append(g.hits, sourced{s.Name, e, !at})
				if at && g.seenAt == "" {
					g.seenAt = out.host
				}
				if !at {
					g.relayed[s.Name] = true
				}
				if a != nil {
					a.targets = appendNewInt(a.targets, id)
				}
			case w == toOutside && a != nil && mentions(e, a.hosts):
				a.outside = appendNew(a.outside, Display(s.Name)+" → "+f.outsideName(out))
			}
		}
		if a == nil || a.wide {
			continue
		}
		// A failure check leaves the app's link to Prowlarr when every
		// indexer it names is movable, or named only while the app's own
		// pause runs out (a note on that indexer's link). Otherwise it
		// stays, and each movable one also gets it on its own link (one
		// failing on its own through Prowlarr's outage, say).
		var to []int
		over := map[int]bool{}
		for j, h := range s.Health {
			if !failureCheck(h.Source) || strings.EqualFold(h.Type, "error") {
				continue
			}
			ids, ok := a.named(h.Message)
			if !ok {
				continue
			}
			line, all := healthLine(s.Name, h), true
			ended := map[int]recovery{}
			for _, id := range ids {
				if f.movable(a, id) {
					continue
				}
				if r, ok := f.lingering(in, a, id); ok {
					ended[id] = r
				} else {
					all = false
				}
			}
			for _, id := range ids {
				r, lingers := ended[id]
				if (lingers && !all) || (!lingers && !f.movable(a, id)) {
					continue
				}
				g := f.group(id)
				if lingers {
					g.still = appendNew(g.still, line)
					g.stillApps = appendNew(g.stillApps, Display(s.Name))
					g.noteRun(r)
					over[id] = true
				} else {
					g.health = appendNew(g.health, line)
					g.sev = worse(g.sev, healthStatus(h))
					g.apps = appendNew(g.apps, Display(s.Name))
				}
				a.targets = appendNewInt(a.targets, id)
			}
			if all {
				a.moved[j] = true
				to = append(to, ids...)
			}
		}
		// "All RSS-capable indexers are temporarily unavailable" follows
		// from the indexers the failure check named. An error ("all
		// indexers are unavailable") stays Prowlarr's.
		for j, h := range s.Health {
			if a.moved[j] || len(to) == 0 || failureCheck(h.Source) || strings.EqualFold(h.Type, "error") ||
				!strings.Contains(strings.ToLower(h.Source), "indexer") || !strings.Contains(strings.ToLower(h.Message), "unavailable") {
				continue
			}
			a.moved[j] = true
			line := healthLine(s.Name, h)
			for _, id := range to {
				g := f.group(id)
				if over[id] {
					g.still = appendNew(g.still, line)
					continue
				}
				g.health = appendNew(g.health, line)
				g.sev = worse(g.sev, healthStatus(h))
			}
		}
	}
	if f.on && !f.wide {
		for _, st := range p.IndexerStatus {
			if ix, ok := f.pIx[st.IndexerID]; ok && ix.Enabled && st.DisabledTill.After(in.Now) && !f.inOutage(st.IndexerID) {
				g := f.group(st.IndexerID)
				g.paused = st
				g.sev = worse(g.sev, Warn)
			}
		}
		for _, h := range p.Health {
			for _, id := range f.prowlarrNamed(h) {
				if f.inOutage(id) {
					continue
				}
				g := f.group(id)
				g.health = appendNew(g.health, healthLine("prowlarr", h))
				g.sev = worse(g.sev, healthStatus(h))
				g.apps = appendNew(g.apps, "Prowlarr")
			}
		}
	}
	// Each link is named by the indexer's site, else by the host a failure
	// was seen at (so its name, and alert, stay while Prowlarr is down),
	// else by the indexer's name. Indexers on one site share one link,
	// keyed by the lowest Prowlarr ID among them whatever order the
	// evidence came in.
	sort.Ints(f.order)
	byTo := map[string]*ixGroup{}
	var order []string
	for _, id := range f.order {
		g := f.groups[id]
		if pr := f.proof[id]; pr != nil {
			g.why = pr.why
		}
		g.unanswered = f.unanswered[id]
		g.kept = f.hist.from
		g.to = orName(hostOf(f.pIx[id].BaseURL), orName(g.seenAt, g.name))
		if m, ok := byTo[g.to]; ok {
			m.merge(g)
			continue
		}
		byTo[g.to] = g
		order = append(order, g.to)
	}
	out := make([]Link, 0, len(order))
	for _, to := range order {
		out = append(out, byTo[to].link(in, hostOf(f.pIx[byTo[to].id].BaseURL) != ""))
	}
	return out
}

// prowlarrSide puts Prowlarr's own connection failing on app a's link to
// Prowlarr: every request the app sends to an indexer through Prowlarr
// depends on it. It is one item per app, as for any failure of Prowlarr,
// never one per indexer, and it covers those indexers' Indexers-page rows.
func (f *fanout) prowlarrSide(in Input, l *Link, a *appFan) {
	o := f.outage
	names := make([]string, 0, len(o.ids))
	for _, id := range o.ids {
		names = append(names, f.ixName(id))
	}
	who := joinNames(names)
	st := Warn
	if o.hard || (!o.last.IsZero() && in.Now.Sub(o.last) <= in.Recent) {
		st = Fail
	}
	if rank(l.Status) < rank(Warn) || l.Kind == "" { // nothing logged: the outage says more than "health problems"
		l.Layer, l.Kind = "app", ""
		l.Summary = "Prowlarr's own requests to its indexers fail: " + who
	}
	l.Status = worse(l.Status, st)
	l.Quiet = false // Prowlarr's own records show it now
	line := "Prowlarr's own records show " + who + " failing"
	if !o.since.IsZero() {
		line += " since " + clock(o.since)
	}
	switch {
	case !f.hist.read:
		line += "; its history could not be read"
	case !o.since.IsZero():
		line += ", and its history shows no indexer answering since"
	}
	l.Evidence = append(l.Evidence, line)
	if len(o.also) > 0 {
		names := make([]string, 0, len(o.also))
		for _, id := range o.also {
			names = append(names, f.ixName(id))
		}
		own := "its own link"
		if len(names) > 1 {
			own = "their own links"
		}
		l.Evidence = append(l.Evidence, fmt.Sprintf("%s, already failing on %s, failed again since too", joinNames(names), own))
	}
	if !f.hist.from.IsZero() {
		l.Evidence = append(l.Evidence, keptLine(f.hist.from))
	}
	l.Evidence = append(l.Evidence, o.health...)
	// Prowlarr's own log at the sites it covers is part of it.
	var es []arr.LogEntry
	for _, e := range windowed(in, f.p) {
		if w, _ := f.place(f.p, e); w == toOutage {
			es = append(es, e)
		}
	}
	for _, ev := range evidence(es, 2) {
		l.Evidence = append(l.Evidence, "Prowlarr "+ev)
	}
	if a.blamed.IsZero() {
		l.Hint = "Several of Prowlarr's indexers fail at once and none answers, so Prowlarr's own connection is the likely cause. " +
			"Check its VPN, DNS or proxy; in Prowlarr → Indexers, Test shows whether it reaches them now."
	}
	l.Covers = append(l.Covers, o.ids...)
}

// keptLine says the history used is an earlier look's read.
func keptLine(at time.Time) string {
	return "Prowlarr's history could not be read at this look; this uses its read from " + clock(at)
}

// joinNames lists names as "A", "A and B" or "A, B and C".
func joinNames(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// targetNames are the links of the indexers app a's evidence was placed on.
func (f *fanout) targetNames(a *appFan) []string {
	var out []string
	for _, id := range a.targets {
		if g := f.groups[id]; g != nil {
			out = appendNew(out, g.to)
		}
	}
	return out
}

// merge adds another indexer's evidence on the same site to g.
func (g *ixGroup) merge(o *ixGroup) {
	g.also = append(g.also, fmt.Sprintf("%s (ID %d)", o.name, o.id))
	g.covers = append(g.covers, o.id)
	g.unanswered = g.unanswered || o.unanswered
	g.hits = append(g.hits, o.hits...)
	for _, h := range o.health {
		g.health = appendNew(g.health, h)
	}
	g.sev = worse(g.sev, o.sev)
	for app := range o.relayed {
		g.relayed[app] = true
	}
	if o.paused.DisabledTill.After(g.paused.DisabledTill) {
		g.paused = o.paused
	}
	for _, a := range o.apps {
		g.apps = appendNew(g.apps, a)
	}
	for _, w := range o.why {
		g.why = appendNew(g.why, w)
	}
	for _, x := range o.still {
		g.still = appendNew(g.still, x)
	}
	for _, x := range o.stillApps {
		g.stillApps = appendNew(g.stillApps, x)
	}
	g.noteRun(o.back)
}

// noteRun keeps r as the ended run behind an app's pause that g's
// evidence names, if it is newer: each app's pause can follow from a
// different failure (see lingering).
func (g *ixGroup) noteRun(r recovery) {
	if r.last.After(g.back.last) {
		g.back = r
	}
}

func (g *ixGroup) link(in Input, siteKnown bool) Link {
	l := Link{From: "prowlarr", To: g.to, IndexerID: g.id, Covers: g.covers}
	sort.SliceStable(g.hits, func(i, j int) bool { return g.hits[i].e.Time.After(g.hits[j].e.Time) })
	if len(g.hits) > 0 {
		es := make([]arr.LogEntry, len(g.hits))
		for i, h := range g.hits {
			es[i] = h.e
		}
		// The hint speaks of whoever saw the newest failure: for a grab,
		// the app that fetched from the site itself.
		newest := g.hits[0]
		l = fromLogs(in, l, es, newest.svc, g.to, toSite, g.sev)
		switch c := Classify(text(newest.e)); {
		case newest.relayed && c.Kind == KindRateLimit:
			l.Hint = "Prowlarr answers 429 while it has paused this indexer after failures, or while the site's request limit is reached. Check the site; in Prowlarr → Indexers, Test shows whether it answers now."
		case newest.relayed:
			l.Hint = "Prowlarr answered with this indexer's failure. Check the indexer's site or status page; in Prowlarr → Indexers, Test shows whether it answers now."
		case !newest.relayed && newest.svc != "prowlarr" && c.IsNetwork():
			// The app's own request to the site: its network may be the cause.
			l.Summary = Display(newest.svc) + " could not reach the site: " + l.Summary
		}
		// The same evidence, per service, saying who saw what.
		var svcs []string
		per := map[string][]arr.LogEntry{}
		for _, h := range g.hits {
			if per[h.svc] == nil {
				svcs = append(svcs, h.svc)
			}
			per[h.svc] = append(per[h.svc], h.e)
		}
		l.Evidence = nil
		for _, svc := range svcs {
			for _, ev := range evidence(per[svc], 5) {
				if len(l.Evidence) < 5 {
					l.Evidence = append(l.Evidence, Display(svc)+" "+ev)
				}
			}
		}
	} else if g.sev == "" && len(g.still) > 0 {
		// Only apps still pausing it after it answered again: a note.
		l.Status, l.Layer = Info, "app"
		verb := "lists"
		if len(g.stillApps) > 1 {
			verb = "list"
		}
		l.Summary = fmt.Sprintf("%s still %s %s as unavailable; Prowlarr's history shows it answering again since %s",
			joinNames(g.stillApps), verb, g.name, clock(g.back.back))
		l.Hint = "Each app tries it again when its own pause ends; nothing to do unless it fails again."
	} else {
		l.Status, l.Layer = g.sev, "app"
		if !g.paused.DisabledTill.IsZero() {
			l.Summary = fmt.Sprintf("Prowlarr has paused %s after failures until %s", g.name, clock(g.paused.DisabledTill))
		} else {
			l.Summary = fmt.Sprintf("%s report %s unavailable after failures", joinNames(g.apps), g.name)
			if len(g.apps) == 1 {
				l.Summary = fmt.Sprintf("%s reports %s unavailable after failures", g.apps[0], g.name)
			}
		}
		l.Hint = "Check its site or status page; in Prowlarr → Indexers, Test shows whether it answers now."
		if !g.paused.DisabledTill.IsZero() || len(g.why) > 0 {
			l.Hint = "Prowlarr's own records show this indexer failing. " + l.Hint
		}
	}
	var relayed []string
	for app := range g.relayed {
		relayed = append(relayed, app)
	}
	sort.Strings(relayed)
	for _, app := range relayed {
		l.Evidence = append(l.Evidence, fmt.Sprintf("%s asked Prowlarr for this indexer (/%d/) and Prowlarr answered with its failure", Display(app), g.id))
	}
	l.Evidence = append(l.Evidence, g.why...)
	l.Evidence = append(l.Evidence, g.health...)
	if len(g.still) > 0 {
		l.Evidence = append(l.Evidence, g.still...)
		r, span := g.back, "at "+clock(g.back.last)
		if r.n > 1 {
			span = "from " + clock(r.since) + " to " + clock(r.last)
		}
		line := "Prowlarr's history shows it failing " + span + ", then answering again at " + clock(r.back)
		if r.by != "" {
			line = r.by + "'s request failed at its site at " + clock(r.last) + "; Prowlarr's history shows it answering again at " + clock(r.back)
		}
		l.Evidence = append(l.Evidence, line)
	}
	if !g.kept.IsZero() {
		l.Evidence = append(l.Evidence, keptLine(g.kept))
	}
	if !g.paused.DisabledTill.IsZero() && len(g.hits) > 0 {
		l.Evidence = append(l.Evidence, "Prowlarr has paused it after failures until "+clock(g.paused.DisabledTill))
	}
	switch {
	case siteKnown:
		l.Evidence = append(l.Evidence, fmt.Sprintf("Prowlarr's indexer %s (ID %d) at %s", g.name, g.id, g.to))
	case g.to != g.name:
		l.Evidence = append(l.Evidence, fmt.Sprintf("Prowlarr's indexer %s (ID %d); named by the host its failure was seen at, as Queue Goblin cannot read its site from Prowlarr", g.name, g.id))
	default:
		l.Evidence = append(l.Evidence, fmt.Sprintf("Prowlarr's indexer %s (ID %d); its site is not known", g.name, g.id))
	}
	for _, a := range g.also {
		l.Evidence = append(l.Evidence, "Prowlarr's indexer "+a+" is on the same site")
	}
	if g.unanswered && !answeredHTTP(g.hits) {
		l.Hint += " No other indexer has answered since it began failing, so Prowlarr's own connection (VPN, DNS, proxy) may be the cause."
	}
	return l
}

// answeredHTTP reports whether any of hits is an HTTP answer rather than a
// network error: then the request got through, and the hint about
// Prowlarr's own connection would contradict it.
func answeredHTTP(hits []sourced) bool {
	for _, h := range hits {
		if !Classify(text(h.e)).IsNetwork() {
			return true
		}
	}
	return false
}

func appendNew(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

func appendNewInt(list []int, n int) []int {
	for _, x := range list {
		if x == n {
			return list
		}
	}
	return append(list, n)
}
