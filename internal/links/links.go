// Package links is Queue Goblin's link doctor. It reports every connection in the
// stack, in both directions, and names the lowest layer that fails.
//
// Two kinds of evidence are used:
//   - from Queue Goblin's own machine: a layer-by-layer probe of each configured
//     service (package probe), then the API key;
//   - from each application's own point of view: its health checks, its
//     recent error log, its indexers and, for Prowlarr, its apps. A test from
//     Queue Goblin's machine says nothing about Sonarr's path to Prowlarr, so that
//     direction is judged only by what Sonarr itself recorded.
//
// Rules are pure functions of Input, so they are tested with fixtures.
package links

import (
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/probe"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// Status of a link.
type Status string

const (
	OK      Status = "ok"
	Info    Status = "info"
	Warn    Status = "warn"
	Fail    Status = "fail"
	Unknown Status = "unknown"
)

func rank(s Status) int {
	switch s {
	case Fail:
		return 4
	case Warn:
		return 3
	case Unknown:
		return 2
	case Info:
		return 1
	}
	return 0
}

// Self is the From of the links Queue Goblin's own probes report: a stored
// and wire identifier (link keys, snoozes, metrics), so it keeps the old
// name after the rename.
const Self = "gluarr"

// Link is one directed connection and its verdict.
type Link struct {
	From     string       `json:"from"`
	To       string       `json:"to"`
	Status   Status       `json:"status"`
	Layer    string       `json:"layer,omitempty"`
	Kind     string       `json:"kind,omitempty"`
	Summary  string       `json:"summary"`
	Evidence []string     `json:"evidence,omitempty"`
	Hint     string       `json:"hint,omitempty"`
	Steps    []probe.Step `json:"steps,omitempty"`
	// IndexerID is the Prowlarr indexer a link to an indexer's site is
	// about (the N in Prowlarr's /N/ paths); 0 for every other link.
	IndexerID int `json:"indexerId,omitempty"`
	// Covers lists Prowlarr indexers whose failure this link already
	// explains (Prowlarr's own connection failing, on an app's link to
	// Prowlarr), so their rows on the Indexers page need not be listed again.
	Covers []int `json:"covers,omitempty"`
	// LastError is when the newest logged error behind the verdict was
	// written; zero when the verdict rests on no logged error. Quiet is
	// set when the verdict rests only on logged errors that have stopped:
	// nothing newer, and no health check, probe, outage or sync problem
	// still saying it. Pages read them through Recovered and GroupByCause;
	// neither is in the JSON, so /api/v1 keeps its fields.
	LastError time.Time `json:"-"`
	Quiet     bool      `json:"-"`
}

// Service is everything gathered about one configured application. Each
// field has its own error so one failed call never hides the others.
type Service struct {
	Name   string
	Flavor arr.Flavor
	Host   string
	URL    string // the configured base URL; its port tells apps on one host apart

	Probe     probe.Result
	Status    arr.SystemStatus
	StatusErr error

	Health    []arr.HealthIssue
	HealthErr error
	Logs      []arr.LogEntry
	LogsErr   error
	Indexers  []arr.Indexer
	IndexErr  error
	// Grabs are the newest grab events (Sonarr/Radarr): positive evidence
	// that an indexer was reachable at that time.
	Grabs    []arr.HistoryEvent
	GrabsErr error

	// Prowlarr only.
	Apps          []arr.Application
	AppsErr       error
	IndexerStatus []arr.IndexerStatus
	// Queries is Prowlarr's newest history, newest first: which indexer it
	// queried, whether that worked, and when. Unlike IndexerStatus, which
	// lists only indexers paused right now, it lasts past a back-off.
	Queries    []arr.IndexerQuery
	QueriesErr error
	// QueriesFrom is when Queries was read, when this look's read failed
	// and the look before's stands in (see HistoryKeeper); zero otherwise.
	QueriesFrom time.Time
}

// Input for Evaluate.
type Input struct {
	Services []Service
	Now      time.Time
	Window   time.Duration // how far back log errors count (default 24h)
	Recent   time.Duration // errors newer than this make a link fail (default 1h)
}

// Evaluate returns every link, worst first within each group, groups in a
// stable order: Queue Goblin to each service, then between services, then to
// download clients, then Prowlarr's indexers, then to outside sites.
func Evaluate(in Input) []Link {
	if in.Window <= 0 {
		in.Window = 24 * time.Hour
	}
	if in.Recent <= 0 {
		in.Recent = time.Hour
	}
	var out []Link
	var prowlarr *Service
	known := hostSet{} // every watched service's host and port
	for i := range in.Services {
		s := &in.Services[i]
		known.add(s.Host, portOf(s.URL))
		if s.Flavor == arr.Prowlarr {
			prowlarr = s
		}
	}
	for i := range in.Services {
		out = append(out, queueGoblinLink(&in.Services[i]))
	}
	var apps []appLink
	if prowlarr != nil {
		apps = matchApps(in, prowlarr)
	}
	// Placed first: it decides which failures are one indexer's rather
	// than Prowlarr's.
	f := newFanout(in, prowlarr, known)
	indexerLinks := f.indexerLinks(in, prowlarr)
	for i := range in.Services {
		s := &in.Services[i]
		if s.Flavor == arr.Sonarr || s.Flavor == arr.Radarr {
			if l, ok := arrToProwlarr(in, s, prowlarr, apps, f); ok {
				out = append(out, l)
			}
		}
	}
	if prowlarr != nil {
		out = append(out, prowlarrToApps(in, prowlarr, apps)...)
	}
	for i := range in.Services {
		s := &in.Services[i]
		if s.Flavor == arr.Sonarr || s.Flavor == arr.Radarr {
			out = append(out, arrToDownloadClients(in, s))
		}
	}
	out = append(out, indexerLinks...)
	out = append(out, external(in, f)...)
	return out
}

// Worst returns the most severe status in links.
func Worst(ls []Link) Status {
	w := OK
	for _, l := range ls {
		if rank(l.Status) > rank(w) {
			w = l.Status
		}
	}
	return w
}

func queueGoblinLink(s *Service) Link {
	l := Link{From: Self, To: s.Name, Steps: s.Probe.Steps}
	// A failed layer decides the verdict even above a warning (one of two
	// addresses timing out, say); warnings stay as evidence.
	var warns []probe.Step
	for _, st := range s.Probe.Steps {
		if st.Status == probe.Warn {
			warns = append(warns, st)
		}
	}
	for _, st := range s.Probe.Steps {
		if st.Status == probe.Fail {
			l.Status, l.Layer, l.Kind, l.Summary = Fail, st.Layer, st.Kind, st.Detail
			l.Hint = probeHint(st, s.Name)
			l.Evidence = stepEvidence(warns)
			return l // the key is never sent past a failed layer
		}
	}
	if !s.Probe.Passed() {
		return l
	}
	if s.StatusErr != nil {
		l.Status, l.Layer = Fail, "api"
		if strings.Contains(redact.Error(s.StatusErr), "HTTP 401") {
			l.Kind = KindBadKey
			l.Summary = "the API key was rejected (HTTP 401)"
			l.Hint = fmt.Sprintf("Queue Goblin's key for %s is wrong or was regenerated. Copy it from %s → Settings → General into the key file.", Display(s.Name), Display(s.Name))
		} else {
			// Plain words, never Go's "dial tcp …" text.
			l.Summary = "the API call failed: " + words.Reason(s.StatusErr)
		}
		l.Evidence = stepEvidence(warns)
		return l
	}
	if len(warns) == 0 {
		l.Status = OK
		l.Summary = fmt.Sprintf("reachable, key accepted: %s %s", orName(s.Status.AppName, s.Name), s.Status.Version)
		return l
	}
	w := warns[0]
	l.Status, l.Layer, l.Kind = Warn, w.Layer, w.Kind
	l.Summary = w.Detail + fmt.Sprintf(" (otherwise reachable, key accepted: %s %s)", orName(s.Status.AppName, s.Name), s.Status.Version)
	l.Hint = probeHint(w, s.Name)
	l.Evidence = stepEvidence(warns[1:])
	return l
}

// stepEvidence lists probe warnings as "layer: detail".
func stepEvidence(steps []probe.Step) []string {
	var out []string
	for _, st := range steps {
		out = append(out, st.Layer+": "+st.Detail)
	}
	return out
}

func orName(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// windowed returns s's log entries inside the window, newest first.
func windowed(in Input, s *Service) []arr.LogEntry {
	var out []arr.LogEntry
	for _, e := range s.Logs {
		if !e.Time.IsZero() && in.Now.Sub(e.Time) <= in.Window {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out
}

// text is what Queue Goblin reads of a log entry: its message (made one line) and
// its exception (the first line) as two lines, so the end of the message is
// the end of a line, as the classifier's rules expect.
func text(e arr.LogEntry) string { return e.Message + "\n" + e.Exception }

// mentions reports whether e names one of the hosts on one of its ports.
func mentions(e arr.LogEntry, hosts hostSet) bool {
	for _, ep := range endpoints(text(e)) {
		if hosts.has(ep) {
			return true
		}
	}
	return false
}

func arrToProwlarr(in Input, s *Service, p *Service, apps []appLink, f *fanout) (Link, bool) {
	l := Link{From: s.Name, To: "prowlarr"}
	a := f.apps[s]
	managed, enabled := 0, 0
	for _, ix := range s.Indexers {
		if ix.FromProwlarr() {
			managed++
			if ix.Enabled {
				enabled++
			}
		}
	}
	if p == nil && managed == 0 {
		return l, false // no Prowlarr in this stack as far as we can tell
	}
	// Entries naming Prowlarr's address, and hostless network errors about
	// an indexer; a download client's own errors, failures at an indexer's
	// site and one indexer's failures passed on by Prowlarr belong to other
	// links (see place).
	var hits []arr.LogEntry
	for _, e := range windowed(in, s) {
		if w, _ := f.place(s, e); w == toProwlarr {
			hits = append(hits, e)
		}
	}
	// An indexer health problem is Prowlarr's when it names a "(Prowlarr)"
	// indexer, or when every indexer comes from Prowlarr; a failing
	// hand-added indexer says nothing about this link, and one indexer's
	// own failure is on that indexer's link.
	allManaged := s.IndexErr == nil && managed > 0 && managed == len(s.Indexers)
	var health []string
	var healthSev Status
	var checks []arr.HealthIssue
	for j, h := range s.Health {
		if a.moved[j] {
			continue
		}
		if strings.Contains(strings.ToLower(h.Source), "indexer") && (allManaged || strings.Contains(h.Message, "(Prowlarr)")) {
			health = append(health, healthLine("", h))
			healthSev = worse(healthSev, healthStatus(h))
			checks = append(checks, h)
		}
	}
	countNote := fmt.Sprintf("%s from Prowlarr, %d enabled", plural(managed, "indexer", "indexers"), enabled)
	var lastGrab arr.HistoryEvent
	for _, g := range s.Grabs {
		if strings.HasSuffix(g.Indexer, "(Prowlarr)") && g.Date.After(lastGrab.Date) {
			lastGrab = g
		}
	}
	switch {
	case s.LogsErr != nil && s.HealthErr != nil:
		l.Status, l.Summary = Unknown, "could not read "+Display(s.Name)+"'s log or health, so this direction cannot be judged"
	case len(hits) > 0 && lastGrab.Date.After(hits[0].Time) && len(health) == 0:
		// Proof beats absence: a grab through Prowlarr after the newest
		// error shows this direction worked again.
		c := Classify(text(hits[0]))
		l.Status, l.Layer, l.Kind = OK, "", ""
		l.Summary = fmt.Sprintf("works now: %s grabbed a release through %s at %s, after the last error at %s",
			Display(s.Name), lastGrab.Indexer, words.When(lastGrab.Date, in.Now), words.When(hits[0].Time, in.Now))
		l.Evidence = append(l.Evidence, "the last error: "+c.Summary)
		for _, e := range evidence(hits, 3) {
			l.Evidence = append(l.Evidence, "earlier: "+e)
		}
		l.Evidence = append(l.Evidence, countNote)
		lastGrab = arr.HistoryEvent{} // already in the summary
	case len(hits) > 0:
		l = fromLogs(in, l, hits, s.Name, "prowlarr", toApp, healthSev)
		l.Evidence = append(l.Evidence, health...)
		l.Evidence = append(l.Evidence, countNote)
	case len(health) > 0:
		l.Status, l.Layer, l.Summary = healthSev, "app", Display(s.Name)+" reports indexer health problems"
		if plain, ok := plainHealth(s.Name, checks); ok {
			l.Summary = plain
		}
		l.Evidence = append(health, countNote)
	case p != nil && managed == 0 && s.IndexErr == nil:
		l.Status, l.Layer, l.Summary = Warn, "app", "no indexers from Prowlarr are configured in "+Display(s.Name)
		l.Hint = fmt.Sprintf("Check that %s is added under Prowlarr → Settings → Apps with sync enabled, then run Sync App Indexers.", Display(s.Name))
	case len(a.outside) > 0:
		// Its requests to Prowlarr failed at another host (a proxy): that
		// link holds the errors, and this one says so.
		l.Status = Info
		l.Summary = fmt.Sprintf("requests to Prowlarr failed at another host in the last %s; %s", human(in.Window), countNote)
	default:
		l.Status = OK
		l.Summary = fmt.Sprintf("no errors in the last %s; %s", human(in.Window), countNote)
		if s.LogsErr != nil {
			l.Status, l.Summary = Unknown, "could not read "+Display(s.Name)+"'s log; health shows no indexer problems; "+countNote
		}
	}
	if f.outage != nil && len(a.managed) > 0 {
		f.prowlarrSide(in, &l, a)
	}
	if a.allOwn && l.Status == OK {
		l.Status = Info
		l.Summary = fmt.Sprintf("every indexer %s has from Prowlarr fails on its own link; whether %s reaches Prowlarr is unknown until one works",
			Display(s.Name), Display(s.Name))
	}
	if len(a.outside) > 0 {
		l.Evidence = append(l.Evidence, "requests to Prowlarr that failed at another host are on that host's link: "+strings.Join(a.outside, ", "))
	}
	if names := f.targetNames(a); len(names) > 0 {
		l.Evidence = append(l.Evidence, "failures of single indexers are shown on their own links: Prowlarr → "+strings.Join(names, ", Prowlarr → "))
	}
	// Do the indexers point where Prowlarr says they should (scheme, host
	// and port)? Only the app Prowlarr keeps for this service counts.
	for _, a := range apps {
		if a.target != s {
			continue
		}
		want, wantShown := origin(a.app.ProwlarrURL)
		for _, ix := range s.Indexers {
			have, haveShown := origin(ix.BaseURL)
			if ix.FromProwlarr() && want != "" && have != "" && have != want {
				l.Evidence = append(l.Evidence, fmt.Sprintf("indexer %q points at %s, but Prowlarr now advertises %s; a full sync from Prowlarr updates it", ix.Name, haveShown, wantShown))
				if l.Status == OK {
					l.Status = Info
				}
			}
		}
	}
	// A link that works says when it last grabbed through Prowlarr.
	if !lastGrab.Date.IsZero() && l.Status == OK {
		l.Summary += "; last grab through Prowlarr " + words.When(lastGrab.Date, in.Now)
	}
	return l, true
}

// origin returns a URL's scheme, host and port with the default port filled
// in, for comparing, and as written, for showing; "" when it has no host.
func origin(raw string) (key, shown string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return "", ""
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), portOf(raw)), scheme + "://" + strings.ToLower(u.Host)
}

// appLink is one of Prowlarr's apps, the watched service it is (nil when
// Queue Goblin does not watch it) and the name its link uses.
type appLink struct {
	app    arr.Application
	kind   string // lower-case implementation: sonarr, radarr, ...
	to     string
	target *Service
	only   bool // the only app of its kind in Prowlarr
}

// matchApps pairs Prowlarr's apps with the watched services. An app of a
// kind Prowlarr has only once is that service; with several (a second
// Sonarr for 4K, say), the one at the service's host (and port, when that
// is needed to choose) is. Every other app gets a link of its own, named
// after it, so links and metric labels stay unique.
func matchApps(in Input, p *Service) []appLink {
	count := map[string]int{}
	for _, a := range p.Apps {
		count[strings.ToLower(a.Implementation)]++
	}
	out := make([]appLink, len(p.Apps))
	for i, a := range p.Apps {
		k := strings.ToLower(a.Implementation)
		out[i] = appLink{app: a, kind: k, only: count[k] == 1}
	}
	for i := range in.Services {
		s := &in.Services[i]
		if s.Flavor == arr.Prowlarr {
			continue
		}
		var byHost, byPort []int
		for j, a := range out {
			if a.kind != string(s.Flavor) {
				continue
			}
			if a.only {
				byHost = []int{j}
				break
			}
			if h := hostOf(a.app.BaseURL); h != "" && h == s.Host {
				byHost = append(byHost, j)
				if port := portOf(a.app.BaseURL); port != "" && port == portOf(s.URL) {
					byPort = append(byPort, j)
				}
			}
		}
		switch {
		case len(byHost) == 1:
			out[byHost[0]].target = s
		case len(byPort) == 1:
			out[byPort[0]].target = s
		}
	}
	// Watched services keep their own names; the rest take what is free.
	used := map[string]bool{}
	for i := range in.Services {
		used[strings.ToLower(in.Services[i].Name)] = true
	}
	for i := range out {
		a := &out[i]
		switch {
		case a.target != nil:
			a.to = a.target.Name
			continue
		case a.only:
			a.to = a.kind
		case strings.TrimSpace(a.app.Name) != "":
			a.to = strings.TrimSpace(a.app.Name)
		default:
			a.to = a.app.Implementation + " app"
		}
		if used[strings.ToLower(a.to)] {
			a.to = fmt.Sprintf("%s (app %d)", a.to, a.app.ID)
		}
		used[strings.ToLower(a.to)] = true
	}
	return out
}

// portOf is a URL's port, the default one for its scheme when none is
// written, or "".
func portOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	return map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
}

// fromLogs turns matching log entries (newest first) into a verdict. health
// is the worst current health issue on this link ("" for none): while one
// is reported, the link is never better than it, and never "fixed".
//
// The summary is the cause, then the counts in one bracket: "the connection
// was refused (2 refusals and 1 timeout in 24 h, last 5 h ago, nothing
// since)". The cause comes first and alone, so a page that shows only the
// first clause (the Overview, with its own "since 14:05") reads "the
// connection was refused since 14:05", never "… and not since since …"
// (B1); the counts never hold a second bracket (B7).
func fromLogs(in Input, l Link, hits []arr.LogEntry, from, to string, t target, health Status) Link {
	newest := hits[0]
	c := Classify(text(newest))
	l.Layer, l.Kind = c.Layer, c.Kind
	age := in.Now.Sub(newest.Time)
	counts := fmt.Sprintf("%s in %s, last %s ago", breakdown(hits), human(in.Window), human(age))
	l.LastError, l.Quiet = newest.Time, false
	switch {
	case age <= in.Recent:
		l.Status = Fail
		l.Summary = counted(c.Summary, counts)
	case health != "":
		l.Status = worse(Warn, health)
		l.Summary = counted(c.Summary, counts) + "; its health check still reports a problem"
	default:
		// Nothing newer was logged, so it may already be fixed: quiet, until
		// a caller finds the problem still there another way.
		l.Status, l.Quiet = Warn, true
		l.Summary = counted(c.Summary, counts+", nothing since")
	}
	l.Evidence = evidence(hits, 5)
	l.Hint = hint(c.Kind, from, to)
	if c.Kind == KindBadKey {
		l.Hint = badKeyHint(from, to, t)
	}
	return l
}

// overviewHead is how much of a summary the Overview always shows: it
// cuts at the first break (". ", "; ", ": ", ", ", " (") after this many
// characters, then adds its own "since 14:05" (internal/server's brief).
const overviewHead = 24

// counted adds counts to a cause, in one bracket: the cause's own closing
// bracket when it ends with one ("the remote server returned an error
// (HTTP 503; 3 errors …)"), so two brackets never stand side by side or
// inside each other (B7). The Overview can cut before a bracket only at
// its " (" break, whose space must lie past its head; when that space
// would lie within the head ("an error was logged", "rate limited (HTTP
// 429)", or a cause whose own bracket opens at the head's last place), the
// Overview's cut could fall inside the bracket, so the counts follow a
// semicolon instead.
func counted(cause, counts string) string {
	brk, inside := len(cause), strings.HasSuffix(cause, ")")
	if inside {
		brk = strings.LastIndex(cause, "(") - 1 // the space before the cause's own bracket
	}
	switch {
	case brk < overviewHead:
		return cause + "; " + counts
	case inside:
		return strings.TrimSuffix(cause, ")") + "; " + counts + ")"
	}
	return cause + " (" + counts + ")"
}

// healthStatus is a health issue's weight: an error fails, anything else
// warns.
func healthStatus(h arr.HealthIssue) Status {
	if strings.EqualFold(h.Type, "error") {
		return Fail
	}
	return Warn
}

// worse returns the more severe of a and b.
func worse(a, b Status) Status {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// kindNouns name each kind of error in a count.
var kindNouns = map[string][2]string{
	KindDNS: {"name lookup failure", "name lookup failures"}, KindRefused: {"refusal", "refusals"},
	KindTimeout: {"timeout", "timeouts"}, KindUnreachable: {"no-route error", "no-route errors"},
	KindTLS: {"TLS error", "TLS errors"}, KindBadKey: {"rejected key", "rejected keys"},
	KindForbidden: {"forbidden request", "forbidden requests"}, KindNotFound: {"not-found error", "not-found errors"},
	KindConflict: {"conflict", "conflicts"}, KindRateLimit: {"rate limit", "rate limits"},
	KindCDNOrigin: {"site-down error", "site-down errors"}, KindServerError: {"server error", "server errors"},
	KindBadResponse: {"broken response", "broken responses"}, KindDuplicate: {"duplicate name", "duplicate names"},
	KindOther: {"other error", "other errors"},
}

// breakdown counts errors, by kind when there is more than one: "7 errors",
// or "6 refusals and 1 timeout". It never holds a bracket, as it is put in
// one (B7).
func breakdown(es []arr.LogEntry) string {
	counts := map[string]int{}
	var kinds []string
	for _, e := range es {
		k := Classify(text(e)).Kind
		if counts[k] == 0 {
			kinds = append(kinds, k)
		}
		counts[k]++
	}
	if len(kinds) < 2 {
		return plural(len(es), "error", "errors")
	}
	sort.SliceStable(kinds, func(i, j int) bool { return counts[kinds[i]] > counts[kinds[j]] })
	var parts []string
	for _, k := range kinds {
		n, ok := kindNouns[k]
		if !ok {
			n = kindNouns[KindOther]
		}
		parts = append(parts, plural(counts[k], n[0], n[1]))
	}
	last := len(parts) - 1
	return strings.Join(parts[:last], ", ") + " and " + parts[last]
}

// plural is "1 indexer" or "3 indexers".
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// healthLine is one of an app's health checks as evidence: the check in
// words, not its source ("Indexer status", not "IndexerStatusCheck"), then
// the app's own message; app, when given, goes first.
func healthLine(app string, h arr.HealthIssue) string {
	line := words.Check(h.Source) + ": " + h.Message
	if app != "" {
		line = Display(app) + " · " + line
	}
	return line
}

// tidy drops boilerplate the *arr web server puts before the real error.
func tidy(msg string) string {
	const marker = "An unhandled exception was thrown by the application.:"
	if i := strings.Index(msg, marker); i >= 0 {
		return strings.TrimSpace(msg[i+len(marker):])
	}
	return msg
}

func evidence(es []arr.LogEntry, max int) []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range es {
		msg := tidy(e.Message)
		if e.Exception != "" {
			// "Type: text" adds nothing when the message already says text.
			body := e.Exception
			if i := strings.Index(body, ": "); i >= 0 {
				body = body[i+2:]
			}
			if !strings.Contains(msg, strings.TrimSpace(body)) {
				msg += " [" + e.Exception + "]"
			}
		}
		key := Classify(text(e)).Kind + strings.Join(Hosts(text(e)), ",") + e.Logger
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, fmt.Sprintf("%s %s: %s", clock(e.Time), e.Logger, msg))
		if len(out) == max {
			break
		}
	}
	return out
}

func prowlarrToApps(in Input, p *Service, apps []appLink) []Link {
	var out []Link
	if p.AppsErr != nil {
		return []Link{{From: "prowlarr", To: "apps", Status: Unknown,
			Summary: "could not read Prowlarr's apps: " + words.Reason(p.AppsErr)}}
	}
	// The hosts and ports of every app of a kind, to tell their errors
	// apart (two Sonarrs on one host differ only by port).
	kindHosts := map[string]hostSet{}
	for _, a := range apps {
		if kindHosts[a.kind] == nil {
			kindHosts[a.kind] = hostSet{}
		}
		kindHosts[a.kind].addURL(a.app.BaseURL)
	}
	for _, a := range apps {
		app, to, target := a.app, a.to, a.target
		l := Link{From: "prowlarr", To: to}
		appHost := hostOf(app.BaseURL)
		hosts := hostSet{}
		hosts.addURL(app.BaseURL)
		// An error naming this app's host is about it. One from the kind's
		// proxy (SonarrV3Proxy) that names no app's host is about it only
		// when Prowlarr has no other app of that kind.
		var hits, unplaced []arr.LogEntry
		for _, e := range windowed(in, p) {
			byLogger := strings.HasPrefix(strings.ToLower(e.Logger), a.kind)
			switch {
			case mentions(e, hosts):
				hits = append(hits, e)
			case byLogger && a.only:
				hits = append(hits, e)
			case byLogger && !mentions(e, kindHosts[a.kind]):
				unplaced = append(unplaced, e)
			}
		}
		disabled := strings.EqualFold(app.SyncLevel, "disabled")
		switch {
		case disabled:
			l.Status, l.Layer, l.Summary = Info, "app", "sync to "+Display(app.Name)+" is disabled in Prowlarr"
		case len(hits) > 0:
			l = fromLogs(in, l, hits, "prowlarr", to, toApp, "")
			if target != nil {
				l = corroborate(in, l, hits[0], target)
			}
		case len(unplaced) > 0:
			l.Status, l.Layer = Unknown, "app"
			l.Summary = fmt.Sprintf("Prowlarr logged %s in the last %s about a %s app without naming its address, and it has more than one, so Queue Goblin cannot tell which %s app they are about",
				breakdown(unplaced), human(in.Window), app.Implementation, app.Implementation)
			l.Evidence = evidence(unplaced, 3)
		default:
			l.Status = OK
			l.Summary = fmt.Sprintf("no errors in the last %s; sync level %s", human(in.Window), words.SyncLevel(app.SyncLevel))
			if p.LogsErr != nil {
				l.Status, l.Summary = Unknown, "could not read Prowlarr's log; sync level "+words.SyncLevel(app.SyncLevel)
			}
		}
		if len(hits) > 0 && len(unplaced) > 0 && !disabled {
			l.Evidence = append(l.Evidence, fmt.Sprintf("%s more name no address and may be about this or another %s app", breakdown(unplaced), app.Implementation))
		}
		// With sync switched off on purpose, the indexer lists are not
		// expected to match.
		if !disabled && target != nil && p.IndexErr == nil && target.IndexErr == nil {
			phosts := map[string]bool{p.Host: true}
			if h := hostOf(app.ProwlarrURL); h != "" {
				phosts[h] = true
			}
			notes, blocking, matched, total := syncDiff(p.Indexers, target.Indexers, Display(target.Name), phosts)
			caughtUp := len(blocking) == 0 && len(notes) == 0 && total > 0 && matched == total
			if !caughtUp && (len(notes) > 0 || matched < total) {
				l.Quiet = false // the lists still differ: the sync has not got through since
			}
			if caughtUp && l.Status == Warn {
				// Old errors, but the lists match now: the sync got through since.
				l.Status = Info
				l.Summary += fmt.Sprintf(". Prowlarr's %d enabled indexers are all in %s now with matching IDs, so the sync has caught up", total, Display(target.Name))
			}
			if len(blocking) > 0 {
				if l.Kind != KindDuplicate {
					if rank(l.Status) < rank(Warn) {
						l.Status = Warn
					}
					l.Layer, l.Kind = "app", KindDuplicate
					l.Summary = "an old entry in " + Display(target.Name) + " holds the name Prowlarr needs for one of its indexers, so that indexer cannot sync"
				}
				l.Hint = hint(KindDuplicate, "prowlarr", target.Name)
				l.Evidence = append(blocking, l.Evidence...)
				l.Quiet = false // the stale entry blocks the sync now
			}
			l.Evidence = append(l.Evidence, notes...)
			if len(notes) > 0 && l.Status == OK {
				l.Status = Info
			}
		}
		if target != nil && appHost != "" && target.Host != "" && appHost != target.Host {
			l.Evidence = append(l.Evidence, fmt.Sprintf("Prowlarr reaches %s at %s; Queue Goblin uses %s", Display(app.Name), appHost, target.Host))
		} else if appHost != "" {
			l.Evidence = append(l.Evidence, fmt.Sprintf("Prowlarr reaches %s at %s", Display(app.Name), appHost))
		}
		out = append(out, l)
	}
	return out
}

// corroborate explains a Prowlarr → app failure with what the app itself
// logged at the same time.
func corroborate(in Input, l Link, newest arr.LogEntry, target *Service) Link {
	near := func(match func(arr.LogEntry) bool, within time.Duration) (arr.LogEntry, bool) {
		for _, e := range target.Logs {
			d := e.Time.Sub(newest.Time)
			if d < 0 {
				d = -d
			}
			if d <= within && match(e) {
				return e, true
			}
		}
		return arr.LogEntry{}, false
	}
	if l.Kind == KindConflict || l.Kind == KindDuplicate {
		if e, ok := near(func(e arr.LogEntry) bool { return Classify(text(e)).Kind == KindDuplicate }, 5*time.Minute); ok {
			l.Layer, l.Kind = "app", KindDuplicate
			l.Summary = fmt.Sprintf("%s refused an indexer from Prowlarr because one with the same name already exists (%s)", Display(target.Name), words.When(e.Time, in.Now))
			l.Evidence = append(l.Evidence, fmt.Sprintf("%s %s %s: %s", Display(target.Name), clock(e.Time), e.Logger, tidy(e.Message)))
			l.Hint = hint(KindDuplicate, "prowlarr", target.Name)
		}
		return l
	}
	if l.Kind == KindTimeout && strings.Contains(strings.ToLower(text(newest)), "indexer") {
		if e, ok := near(func(e arr.LogEntry) bool {
			c := Classify(text(e))
			return c.IsNetwork() && strings.Contains(strings.ToLower(text(e)), "indexer")
		}, 15*time.Minute); ok {
			l.Summary += fmt.Sprintf(". %s logged an indexer connection failure at %s: it tests each new indexer by calling Prowlarr before saving it, so this timeout most likely comes from the %s → Prowlarr direction (inferred from the matching times)",
				Display(target.Name), words.When(e.Time, in.Now), Display(target.Name))
			l.Hint = "Fix " + Display(target.Name) + " → Prowlarr first; this direction usually recovers with it."
			l.Evidence = append(l.Evidence, fmt.Sprintf("%s %s %s: %s", Display(target.Name), clock(e.Time), e.Logger, tidy(e.Message)))
		}
	}
	return l
}

// syncDiff compares Prowlarr's indexers with the "(Prowlarr)" entries in an
// app. Each entry's base URL carries the Prowlarr indexer ID it was made for
// ("https://prowlarr/8/"), so stale entries can be named exactly. blocking
// lists names Prowlarr needs that a stale entry already holds: the cause of
// "UNIQUE constraint failed: Indexers.Name". IDs are compared, never fetched.
func syncDiff(prowlarrIx, appIx []arr.Indexer, app string, prowlarrHosts map[string]bool) (notes, blocking []string, matched, total int) {
	byID := map[int]arr.Indexer{}
	for _, ix := range prowlarrIx {
		byID[ix.ID] = ix
	}
	taken := map[string]arr.Indexer{}
	for _, ix := range appIx {
		if ix.FromProwlarr() {
			taken[strings.ToLower(ix.Name)] = ix
		}
	}
	idOf := func(ix arr.Indexer) (int, bool) {
		if !prowlarrHosts[ix.Host()] {
			return 0, false // points at some other Prowlarr; reported elsewhere
		}
		return prowlarrID(ix.BaseURL)
	}
	for _, ix := range appIx {
		if !ix.FromProwlarr() {
			continue
		}
		id, ok := idOf(ix)
		if !ok {
			continue
		}
		want := strings.TrimSpace(strings.TrimSuffix(ix.Name, "(Prowlarr)"))
		switch pi, exists := byID[id]; {
		case !exists:
			notes = append(notes, fmt.Sprintf("%s's %q points at Prowlarr indexer %d, which no longer exists", app, ix.Name, id))
		case !strings.EqualFold(pi.Name, want):
			notes = append(notes, fmt.Sprintf("%s's %q points at Prowlarr indexer %d, which is now named %q", app, ix.Name, id, pi.Name))
		}
	}
	var missing []string
	for _, pi := range prowlarrIx {
		if !pi.Enabled {
			continue
		}
		total++
		name := pi.Name + " (Prowlarr)"
		e, ok := taken[strings.ToLower(name)]
		if !ok {
			missing = append(missing, pi.Name)
			continue
		}
		if id, ok := idOf(e); ok && id != pi.ID {
			blocking = append(blocking, fmt.Sprintf("%q in %s was made for Prowlarr indexer %d, but Prowlarr's %q is indexer %d, so Prowlarr cannot create its entry under that name",
				name, app, id, pi.Name, pi.ID))
			continue
		}
		matched++
	}
	if len(missing) > 0 {
		notes = append(notes, fmt.Sprintf("enabled in Prowlarr but absent from %s: %s (expected for an indexer with no categories %s uses)",
			app, strings.Join(missing, ", "), app))
	}
	return notes, blocking, matched, total
}

// prowlarrID is the Prowlarr indexer ID in an app's base URL for it: the
// last number in the path, so a numeric URL base before it does not count.
func prowlarrID(raw string) (int, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return 0, false
	}
	segs := strings.Split(strings.TrimSuffix(u.Path, "/"), "/")
	if n, err := strconv.Atoi(segs[len(segs)-1]); err == nil && n > 0 {
		return n, true
	}
	return 0, false
}

// downloadLoggers are parts of the class names the apps log download-client
// work under: the client itself (QBittorrent, TorrentDownloadStation,
// TorrentFreeboxDownload) and its proxy (QBittorrentProxyV2).
var downloadLoggers = []string{"nzbget", "sabnzbd", "qbittorrent", "transmission", "deluge", "rtorrent",
	"utorrent", "aria2", "flood", "vuze", "hadouken", "downloadstation", "nzbvortex", "freebox", "torrentblackhole", "usenetblackhole"}

// Display is an application's name as its makers write it: "sonarr" is
// "Sonarr", a download client's host "qbittorrent" is "qBittorrent" (B6).
// Names Queue Goblin does not know are left alone. It is for showing only: link
// ends, keys and labels keep the name as configured.
func Display(name string) string { return words.App(name) }

// clientEntry reports whether a log entry is an app talking to its download
// client itself, not fetching a release from an indexer.
func clientEntry(e arr.LogEntry) bool {
	lg, msg := strings.ToLower(e.Logger), strings.ToLower(e.Message)
	for _, d := range downloadLoggers {
		if strings.Contains(lg, d) {
			return !strings.Contains(msg, "downloading nzb") && !strings.Contains(msg, "downloading torrent")
		}
	}
	return false
}

func arrToDownloadClients(in Input, s *Service) Link {
	l := Link{From: s.Name, To: "download clients"}
	var health []string
	var worst Status
	var checks []arr.HealthIssue
	for _, h := range s.Health {
		src := strings.ToLower(h.Source)
		if strings.Contains(src, "downloadclient") || strings.Contains(src, "remotepath") || strings.Contains(src, "importmechanism") {
			health = append(health, healthLine("", h))
			worst = worse(worst, healthStatus(h))
			checks = append(checks, h)
		}
	}
	var hits []arr.LogEntry
	for _, e := range windowed(in, s) {
		if clientEntry(e) {
			hits = append(hits, e)
		}
	}
	switch {
	case len(hits) > 0:
		l = fromLogs(in, l, hits, s.Name, "the download client", toClient, worst)
		l.Evidence = append(l.Evidence, health...)
	case len(health) > 0:
		l.Status, l.Layer, l.Summary, l.Evidence = worst, "app", "its health check reports problems", health
		if plain, ok := plainHealth(s.Name, checks); ok {
			l.Summary = plain
		}
	case s.HealthErr != nil && s.LogsErr != nil:
		l.Status, l.Summary = Unknown, "could not read "+Display(s.Name)+"'s health or log"
	default:
		l.Status, l.Summary = OK, fmt.Sprintf("no download-client problems in health or the last %s of logs", human(in.Window))
	}
	return l
}

// external groups errors about hosts that are not part of the configured
// stack (indexer sites, update services), per application and host. Another
// port on a watched host (one Docker host for everything) is not part of the
// stack either; its link is named host:port. A message that also names an
// inside host is about that link, unless the failure itself is reported at
// the outside host; failures at a Prowlarr indexer's site are on that
// indexer's link instead (see place).
func external(in Input, f *fanout) []Link {
	type key struct{ from, to string }
	groups := map[key][]arr.LogEntry{}
	var order []key
	for i := range in.Services {
		s := &in.Services[i]
		for _, e := range windowed(in, s) {
			if w, _ := f.place(s, e); w != toOutside {
				continue
			}
			outside, _ := f.outside(e)
			k := key{s.Name, f.outsideName(outside)}
			if _, ok := groups[k]; !ok {
				order = append(order, k)
			}
			groups[k] = append(groups[k], e)
		}
	}
	var out []Link
	for _, k := range order {
		l := fromLogs(in, Link{From: k.from, To: k.to}, groups[k], k.from, k.to, toSite, "")
		if strings.HasSuffix(k.to, ".servarr.com") {
			l.Status = Info
			l.Summary += ". This is the Servarr project's update and notice service; only update checks are affected"
			l.Hint = "Nothing to fix locally; it recovers when the service is back."
		}
		out = append(out, l)
	}
	return out
}

func hostOf(raw string) string {
	return arr.Indexer{BaseURL: raw}.Host()
}

// human is a duration in words: "5 min", "17 h", "3 days".
func human(d time.Duration) string { return words.Span(d) }

// pathCheck is the source of the apps' health check for download folders.
const pathCheck = "RemotePathMappingCheck"

// FolderWarning reports whether a line of a "download clients" link's
// evidence is the apps' download-folder warning, as healthLine writes it
// ("Remote path mapping: …") or as Queue Goblin wrote it before
// ("RemotePathMappingCheck: …"). internal/paths finds the warnings it can
// check this way, so the words and the reading stay in one place.
func FolderWarning(e string) bool {
	return strings.HasPrefix(e, healthLine("", arr.HealthIssue{Source: pathCheck})) || strings.HasPrefix(e, pathCheck+": ")
}
