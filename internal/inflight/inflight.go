// Package inflight is every download in the Sonarr and Radarr queues, one
// per download (a season pack's episodes are one download), each with a
// state word, for the Downloads page. It is pure: the queues and the time
// come in, nothing is read here, and the stalled tracker keeps only what a
// later look compares with. Titles stay on the signed-in pages: the
// snapshot keeps the report out of its JSON, so it never reaches /api/v1,
// the metrics, the journal, the alerts or the logs.
package inflight

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// StalledAfter is how long a download's size left must stay the same
// before it is Stalled (a documented default). The tracker
// lives in memory, so the count starts again when Queue Goblin starts.
const StalledAfter = 6 * time.Hour

// MaxDownloads is how many downloads a report keeps, worst first; the rest
// are only counted (Report.Total, Report.Counts).
const MaxDownloads = 500

// State is a download's state word, from a closed list.
type State string

// The states, worst first.
const (
	Failed      State = "failed"      // the download failed
	Stuck       State = "stuck"       // the app reports a problem it will not get past alone
	Stalled     State = "stalled"     // no progress for StalledAfter, or the app says so
	Downloading State = "downloading" // moving
	Importing   State = "importing"   // finished, the app is importing it
	Queued      State = "queued"      // in the client's queue, not started
	Waiting     State = "waiting"     // held by the app: a delay profile, its client
	Paused      State = "paused"      // paused in the client
	Done        State = "done"        // imported; the client still holds it
)

var order = []State{Failed, Stuck, Stalled, Downloading, Importing, Queued, Waiting, Paused, Done}

func (s State) rank() int {
	for i, o := range order {
		if o == s {
			return i
		}
	}
	return len(order)
}

// Download is one download as the page shows it: display fields only, so
// no download id, output path, URL or app message (a test pins the fields).
type Download struct {
	Service  string // "sonarr" or "radarr": the app whose queue holds it
	Title    string // the series or film; the release name when the app could not match it
	Year     int    // a film's year; 0 for a series
	Episodes string // "S01E03", "S01E01–E02", "S01 · 10 episodes", "S01–S02 · 20 episodes"; "" for a film
	Release  string // the release name, when the title is not it and it is not a hash
	Client   string // the download client, as the app names it
	Indexer  string
	Protocol string // "torrent" or "usenet"
	State    State
	Cause    string    // a stuck download's cause, or why one waits, in a few fixed words
	Size     int64     // bytes
	Left     int64     // bytes left
	ETA      time.Time // when the app expects it done; zero when unknown
	Since    time.Time // since when the size left has not changed (downloading or stalled)
	Added    time.Time
	Entries  int  // queue entries in it: a season pack's episodes
	Upgrade  bool // the library already has a file it replaces
	// Flagged: the Stuck page lists it (trace.QueueVerdict says warn or
	// fail for one of its entries), so "How to fix" there explains it.
	Flagged bool
	// Failing: the Stuck page lists one of its entries as Failing (the
	// verdict says fail), so the Stuck badge counts it as Failing.
	Failing bool
	// Matched: the app matched it to a series or film, so Title names it
	// and Trace can find it.
	Matched bool
}

// Percent is how much is done, 0 to 100, or -1 when the size is not known.
func (d Download) Percent() int {
	if d.Size <= 0 || d.Left < 0 || d.Left > d.Size {
		return -1
	}
	return int((d.Size - d.Left) * 100 / d.Size)
}

// Report is every download in the queues that could be read.
type Report struct {
	Downloads []Download    // worst first, at most MaxDownloads
	Total     int           // every download, kept or not
	Counts    map[State]int // every download, by state
	Unread    []string      // apps whose queue could not be read
}

// causes are a stuck download's cause in a few words, by the diagnosis's
// code: fixed text, never the app's own message.
var causes = map[string]string{
	"import_sample":               "Blocked as a sample",
	"import_manual_required":      "Needs a manual import",
	"import_no_files":             "No importable files",
	"import_permissions":          "Blocked by permissions",
	"import_disk_space":           "Not enough disk space",
	"import_not_upgrade":          "Not an upgrade",
	"import_unmatched":            "Not matched to the item",
	"import_blocked":              "Import blocked",
	"download_warning":            "The client reports a problem",
	"download_client_unavailable": "Client unreachable",
}

// stateOf is one queue entry's state, and whether the Stuck page lists
// it. The diagnosis is the Stuck page's (trace.QueueVerdict), so a
// download that needs a person here is the one Stuck lists.
func stateOf(e arr.QueueEntry) (st State, cause string, flagged bool) {
	status, ts := strings.ToLower(e.Status), strings.ToLower(e.TrackedState)
	v := trace.QueueVerdict(e)
	flagged = v.Severity == trace.SevWarn || v.Severity == trace.SevFail // what stuck.Build keeps
	if ts == "failedpending" || ts == "failed" {
		return Failed, "", flagged
	}
	switch v.Code {
	case "download_failed":
		return Failed, "", flagged
	case "download_paused":
		return Paused, "", flagged
	case "download_stalled":
		return Stalled, "", flagged
	}
	if flagged {
		if c, ok := causes[v.Code]; ok {
			return Stuck, c, true
		}
		return Stuck, "Needs a look", true
	}
	switch {
	case ts == "imported":
		return Done, "", false
	case ts == "importpending" || ts == "importing" || status == "completed":
		return Importing, "", false
	case status == "queued":
		return Queued, "", false
	case status == "downloading" || ts == "downloading":
		return Downloading, "", false
	case status == "delay":
		return Waiting, "Delay profile", false
	case status == "fallback":
		return Waiting, "Waiting for its client", false
	}
	return Waiting, "", false
}

// Build is the report for one look's queues at now. t may be nil: then
// nothing is Stalled unless the app itself says so.
func Build(queues []stuck.Queue, t *Tracker, now time.Time) Report {
	r := Report{Counts: map[State]int{}}
	var all []Download
	var eps [][]string // each download's episodes
	at := map[string]int{}
	t.lock()
	defer t.unlock()
	for _, q := range queues {
		if q.Err != nil {
			if !contains(r.Unread, q.Service) {
				r.Unread = append(r.Unread, q.Service)
			}
			continue
		}
		for _, e := range q.Entries {
			st, cause, flagged := stateOf(e)
			failing := flagged && trace.QueueVerdict(e).Severity == trace.SevFail
			var since time.Time
			if st == Downloading || st == Stalled {
				since = t.observe(q.Service, e, now)
				if st == Downloading && e.SizeLeft > 0 && !since.IsZero() && now.Sub(since) >= StalledAfter {
					st = Stalled
				}
			} else {
				t.forget(q.Service, e)
			}
			k := groupKey(q.Service, e)
			if i, ok := at[k]; ok {
				d := &all[i]
				if st.rank() < d.State.rank() {
					d.State, d.Cause = st, cause
				}
				if !since.IsZero() && (d.Since.IsZero() || since.Before(d.Since)) {
					d.Since = since
				}
				d.Entries++
				d.Upgrade = d.Upgrade || (e.HasFile != nil && *e.HasFile)
				d.Flagged = d.Flagged || flagged
				d.Failing = d.Failing || failing
				eps[i] = append(eps[i], e.Episode)
				continue
			}
			at[k] = len(all)
			d := newDownload(q.Service, e, st, cause, since, now)
			d.Flagged, d.Failing = flagged, failing
			all = append(all, d)
			eps = append(eps, []string{e.Episode})
		}
	}
	t.prune(now)
	for i := range all {
		all[i].Episodes = episodes(eps[i])
		r.Counts[all[i].State]++
	}
	sort.SliceStable(all, func(i, j int) bool { return less(all[i], all[j]) })
	r.Total = len(all)
	if len(all) > MaxDownloads {
		all = all[:MaxDownloads:MaxDownloads]
	}
	r.Downloads = all
	return r
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// groupKey is one download: the app, the client, the release and its size.
// A season pack's episodes share all four; an entry without a release name
// stays on its own.
func groupKey(service string, e arr.QueueEntry) string {
	if strings.TrimSpace(e.Title) == "" {
		return "\x00" + service + "\x00" + strconv.Itoa(e.ID) + "\x00" + e.Episode
	}
	return service + "\x00" + e.Client + "\x00" + e.Title + "\x00" + strconv.FormatFloat(e.Size, 'f', 0, 64)
}

func newDownload(service string, e arr.QueueEntry, st State, cause string, since, now time.Time) Download {
	d := Download{Service: service, Title: trace.Clean(strings.TrimSpace(e.ItemTitle)), Client: trace.Clean(e.Client),
		Indexer: trace.Clean(e.Indexer), Protocol: e.Protocol, State: st, Cause: cause, Size: int64(e.Size), Left: int64(e.SizeLeft),
		Since: since, Added: e.Added, Entries: 1, Upgrade: e.HasFile != nil && *e.HasFile}
	release := trace.Clean(strings.TrimSpace(e.Title))
	if words.Hash(release) {
		release = ""
	}
	switch {
	case d.Title == "" && release != "":
		d.Title = release
	case d.Title == "":
		d.Title = "Unmatched download"
	default:
		d.Release, d.Matched = release, true
		if service == "radarr" {
			d.Year = e.ItemYear
		}
	}
	switch {
	case e.TimeLeft > 0:
		d.ETA = now.Add(e.TimeLeft) // Queue Goblin's clock, not the app's
	case !e.EstimatedCompletion.IsZero():
		d.ETA = e.EstimatedCompletion
	}
	return d
}

// less orders downloads worst first; within a state, what a person looks
// for first: the soonest done, the longest stalled, the oldest waiting,
// the newest problem.
func less(a, b Download) bool {
	if a.State != b.State {
		return a.State.rank() < b.State.rank()
	}
	switch a.State {
	case Downloading:
		if !a.ETA.Equal(b.ETA) {
			return !a.ETA.IsZero() && (b.ETA.IsZero() || a.ETA.Before(b.ETA))
		}
	case Stalled:
		if !a.Since.Equal(b.Since) {
			return a.Since.Before(b.Since)
		}
	case Importing, Queued, Waiting, Paused:
		if !a.Added.Equal(b.Added) {
			return a.Added.Before(b.Added)
		}
	default:
		if !a.Added.Equal(b.Added) {
			return a.Added.After(b.Added)
		}
	}
	if a.Title != b.Title {
		return a.Title < b.Title
	}
	return a.Episodes < b.Episodes
}

// episodes names a download's episodes: "S01E03", "S01E01–E02" (up to
// three in a row), "S01 · 10 episodes", "S01–S02 · 20 episodes".
func episodes(list []string) string {
	type ep struct{ s, e int }
	var got []ep
	seen := map[ep]bool{}
	for _, l := range list {
		var x ep
		if _, err := fmt.Sscanf(l, "S%dE%d", &x.s, &x.e); err != nil || seen[x] {
			continue
		}
		seen[x] = true
		got = append(got, x)
	}
	switch len(got) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("S%02dE%02d", got[0].s, got[0].e)
	}
	sort.Slice(got, func(i, j int) bool { return got[i].s < got[j].s || (got[i].s == got[j].s && got[i].e < got[j].e) })
	first, last := got[0], got[len(got)-1]
	if first.s == last.s {
		if len(got) <= 3 && last.e-first.e == len(got)-1 {
			return fmt.Sprintf("S%02dE%02d–E%02d", first.s, first.e, last.e)
		}
		return fmt.Sprintf("S%02d · %d episodes", first.s, len(got))
	}
	return fmt.Sprintf("S%02d–S%02d · %d episodes", first.s, last.s, len(got))
}

// Tracker remembers each downloading queue entry's size left between
// looks, so a download that has not moved for StalledAfter is Stalled. It
// keeps an entry by its app, queue id, release and size, in memory only,
// and forgets one it has not seen for a day. Safe for concurrent use.
type Tracker struct {
	mu   sync.Mutex
	seen map[string]*mark
}

// mark is one entry's size left, since when it has been that, and when it
// was last seen.
type mark struct {
	left        float64
	since, last time.Time
}

const (
	// forgetAfter drops an entry the queues have not shown for a day.
	forgetAfter = 24 * time.Hour
	// maxTracked bounds the tracker; the oldest seen go first.
	maxTracked = 20000
)

// NewTracker is an empty tracker.
func NewTracker() *Tracker { return &Tracker{seen: map[string]*mark{}} }

func (t *Tracker) lock() {
	if t != nil {
		t.mu.Lock()
	}
}

func (t *Tracker) unlock() {
	if t != nil {
		t.mu.Unlock()
	}
}

func trackKey(service string, e arr.QueueEntry) string {
	return service + "\x00" + strconv.Itoa(e.ID) + "\x00" + e.Title + "\x00" + strconv.FormatFloat(e.Size, 'f', 0, 64)
}

// observe records a downloading entry's size left at now and returns since
// when it has been the same; zero without a tracker or a queue id.
func (t *Tracker) observe(service string, e arr.QueueEntry, now time.Time) time.Time {
	if t == nil || e.ID == 0 {
		return time.Time{}
	}
	k := trackKey(service, e)
	m := t.seen[k]
	if m == nil || m.left != e.SizeLeft || now.Before(m.since) {
		m = &mark{left: e.SizeLeft, since: now}
		t.seen[k] = m
	}
	m.last = now
	return m.since
}

// forget drops an entry that is not downloading (paused, queued, done):
// when it moves again, its count starts again.
func (t *Tracker) forget(service string, e arr.QueueEntry) {
	if t != nil {
		delete(t.seen, trackKey(service, e))
	}
}

func (t *Tracker) prune(now time.Time) {
	if t == nil {
		return
	}
	for k, m := range t.seen {
		if now.Sub(m.last) > forgetAfter {
			delete(t.seen, k)
		}
	}
	if len(t.seen) <= maxTracked {
		return
	}
	keys := make([]string, 0, len(t.seen))
	for k := range t.seen {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return t.seen[keys[i]].last.Before(t.seen[keys[j]].last) })
	for _, k := range keys[:len(keys)-maxTracked] {
		delete(t.seen, k)
	}
}

func (t *Tracker) size() int {
	t.lock()
	defer t.unlock()
	if t == nil {
		return 0
	}
	return len(t.seen)
}
