package server

import (
	"context"
	"fmt"
	"github.com/UnixDaemon12/queue-goblin/internal/apps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/forecast"
	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/indexers"
	"github.com/UnixDaemon12/queue-goblin/internal/inflight"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/setup"
	"github.com/UnixDaemon12/queue-goblin/internal/snooze"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
	"github.com/UnixDaemon12/queue-goblin/internal/updates"
)

// ServiceSummary is what the overview and metrics show per application.
type ServiceSummary struct {
	Name         string    `json:"name"`
	Up           bool      `json:"up"`
	Version      string    `json:"version,omitempty"`
	CertNotAfter time.Time `json:"certNotAfter,omitzero"`
}

// Snapshot is one complete look at the stack. Pages and /metrics read the
// latest snapshot, so they are instant and never hit the applications.
type Snapshot struct {
	snoozeProblems map[string]snooze.Problem
	// ActionGeneration binds private action evidence to its services build.
	// It is never returned by the snapshot API. Zero cannot authorize actions.
	ActionGeneration uint64 `json:"-"`
	// priorScanDuration is the preceding completed look in the same services build.
	priorScanDuration time.Duration
	// comparableScan was proved against the clock at this look's publication.
	// A future-dated look must not become comparable just by aging.
	comparableScan bool
	// ServarrReadAttempts contains app-type totals only, never a public API field.
	ServarrReadAttempts arr.ReadAttempts `json:"-"`
	// AppCalls are the calls made since the start and the slow-look
	// verdicts, by app kind only, as of this look (F12, internal/calllog).
	// The Apps page and /metrics show them; never a public API field.
	AppCalls []calllog.AppCalls `json:"-"`
	// SearchSafety is unknown until exact current-look evidence is collected.
	SearchSafety map[string]library.SearchSafety `json:"-"`

	Taken    time.Time        `json:"taken"`
	Duration time.Duration    `json:"durationNs"`
	Services []ServiceSummary `json:"services"`
	Links    []links.Link     `json:"links"`
	Worst    links.Status     `json:"worst"`
	Stuck    stuck.Report     `json:"stuck"`
	// Indexers is Prowlarr's scoreboard; nil when Prowlarr is not
	// configured or could not be read.
	Indexers *indexers.Report `json:"indexers,omitempty"`
	// Library is storage, wanted counts and what airs soon; nil when no
	// Sonarr or Radarr could be read.
	Library *library.Report `json:"library,omitempty"`
	// Downloads is the download clients' health and the folder hand-off
	// to Sonarr and Radarr; nil before the first read.
	Downloads *paths.Report `json:"downloads,omitempty"`
	// Setup is how Sonarr, Radarr and Prowlarr are configured, against what
	// works and what the TRaSH Guides recommend; nil before the first read.
	Setup *setup.Report `json:"setup,omitempty"`
	// Apps are the supporting apps (Bazarr, Lidarr, FlareSolverr, ...).
	Apps []apps.Status `json:"apps,omitempty"`
	// Requests follows Seerr's requests and checks Jellyfin; nil when
	// neither is configured.
	Requests *journey.Report `json:"requests,omitempty"`
	// Forecast is each storage volume's fill forecast, by StorageKey.
	Forecast map[string]forecast.Result `json:"forecast,omitempty"`
	// Hosts is where each app runs, from Proxmox and Docker; nil when
	// neither is configured.
	Hosts *hosts.Report `json:"hosts,omitempty"`
	// R1 updates-backups: begin
	// Updates is each app's update check and backups, for the Apps page's
	// Updates and backups panel; nil before the first read.
	Updates *updates.Report `json:"updates,omitempty"`
	// R1 updates-backups: end
	// feat/in-flight: begin
	// InFlight is every download in the Sonarr and Radarr queues, one per
	// download, trimmed to what the Downloads page shows (display fields
	// only, at most inflight.MaxDownloads); nil when no queue was asked.
	// Its titles stay on the signed-in pages: it is never in the JSON, so
	// never in /api/v1/snapshot.
	InFlight *inflight.Report `json:"-"`
	// feat/in-flight: end

	// trustFor is how long the snapshot can be trusted: the Refresher that
	// kept it sets its freshness limit here (Refresher.FreshFor). Older
	// than that, the snapshot is stale (Stale). Zero, as in a snapshot
	// built by hand, never goes stale. It is not in the JSON.
	trustFor time.Duration
}

// Watches reports whether the look was given one of these apps (Sonarr,
// Radarr, Prowlarr), up or not: a page with nothing to show says "Add"
// only when none is set up.
func (s *Snapshot) Watches(names ...string) bool {
	if s == nil {
		return false
	}
	for _, x := range s.Services {
		if slices.Contains(names, x.Name) {
			return true
		}
	}
	return false
}

// Stale reports whether the snapshot is older than the freshness limit of
// the Refresher that kept it, at now: the same rule as Refresher.Fresh.
// Stale data counts as unknown (design 4.4, "stale, not deleted"), so
// Attention lists it and Overall, the overview and queue_goblin_overall_status
// are at least unknown while it lasts.
func (s *Snapshot) Stale(now time.Time) bool {
	return s.trustFor > 0 && tooOld(s.Taken, now, s.trustFor)
}

// tooOld is the freshness rule: a look taken at taken is too old at now
// once more than limit has passed.
func tooOld(taken, now time.Time, limit time.Duration) bool {
	return now.Sub(taken) > limit
}

// Placements lists where one app runs (a VM and a container, say).
func (s *Snapshot) Placements(service string) []hosts.Placement {
	if s == nil || s.Hosts == nil {
		return nil
	}
	var out []hosts.Placement
	for _, p := range s.Hosts.Placements {
		if strings.EqualFold(p.Service, service) {
			out = append(out, p)
		}
	}
	return out
}

// StorageKey names a volume for the forecast. It is the library's own key
// for the volume ("storage:sonarr:/data" for one app's local disk,
// "storage:<label>" for a shared one), which does not change when one of
// the apps sharing a volume is down, so an outage neither resets the
// forecast nor sends a "resolved" alert. Without one it falls back to the
// mount and the apps that use it.
func StorageKey(st library.Storage) string {
	if st.Key != "" {
		return st.Key
	}
	seen := map[string]bool{}
	var svcs []string
	for _, f := range st.Folders {
		if !seen[f.Service] {
			seen[f.Service] = true
			svcs = append(svcs, f.Service)
		}
	}
	sort.Strings(svcs)
	return st.Mount + "|" + strings.Join(svcs, ",")
}

// ForecastFor is the forecast for one volume (zero when there is none).
func (s *Snapshot) ForecastFor(st library.Storage) forecast.Result {
	return s.Forecast[StorageKey(st)]
}

// Filling lists the volumes that fill up soon, with the forecast's level.
func (s *Snapshot) Filling() []FillWarning {
	var out []FillWarning
	if s.Library == nil {
		return out
	}
	for _, st := range s.Library.Storage {
		f := s.ForecastFor(st)
		// Level carries the forecast's margins (warn from under 14 days
		// until over 16, fail from under 3 until over 4), so a volume near
		// a line does not flap.
		if !f.Known || !f.Filling || f.Level == "" {
			continue
		}
		w := FillWarning{Key: "forecast:" + st.Mount, Mount: st.Mount, Status: f.Level, Days: f.DaysLeft, PerDay: f.PerDay}
		if st.Key != "" {
			w.Key = "forecast:" + strings.TrimPrefix(st.Key, "storage:")
		}
		out = append(out, w)
	}
	return out
}

// FillWarning is a volume that is filling up soon.
type FillWarning struct {
	Key    string // the journal's key: one per volume, like StorageKey
	Mount  string
	Status string
	Days   float64
	PerDay int64
}

// Text says it in a sentence.
func (w FillWarning) Text() string {
	return fmt.Sprintf("%s fills up in about %s at the current rate (%s a day).", w.Mount, DaysText(w.Days), library.Size(w.PerDay))
}

// DaysText rounds a number of days for people.
func DaysText(d float64) string {
	switch {
	case d < 1:
		return "less than a day"
	case d < 1.5:
		return "1 day"
	}
	return fmt.Sprintf("%.0f days", d)
}

// downloadsWorst is the downloads report's worst status, or ok without one.
func (s *Snapshot) downloadsWorst() string {
	if s.Downloads == nil {
		return paths.OK
	}
	return s.Downloads.Worst()
}

// requestsWorst is the worst status of Seerr and the requests, without the
// media server, which mediaServerWorst weighs on its own (unknown counts as
// ok here: a request Queue Goblin cannot follow is not a problem in itself).
func (s *Snapshot) requestsWorst() string {
	w := paths.OK
	if s.Requests == nil {
		return w
	}
	for _, f := range s.Requests.Findings {
		if !journey.ServerKey(f.Key) && f.Status != "unknown" {
			w = worse(w, f.Status)
		}
	}
	return w
}

// mediaServerWorst is the media server's own status, or ok without one.
func (s *Snapshot) mediaServerWorst() string {
	if s.Requests == nil || s.Requests.Server == nil || s.Requests.Server.Status == "unknown" {
		return paths.OK
	}
	return s.Requests.Server.Status
}

// mediaServerName names the media server for the headline.
func (s *Snapshot) mediaServerName() string {
	if s.Requests != nil && s.Requests.Server != nil && s.Requests.Server.Name != "" {
		return s.Requests.Server.Name
	}
	return "The media server"
}

// Headline is the overview's one-line verdict when nothing needs a person
// (Overview.Verdict counts the rest). It weighs stuck downloads as well as
// links: connected but stuck is not "everything works". Its tiers follow
// Overall's order: a failure anywhere comes before any warning, and a
// warning before a check that could not run.
func (s *Snapshot) Headline() string {
	switch {
	case s.Worst == links.Fail:
		return "Something is broken"
	case s.downloadsWorst() == paths.Fail:
		return "Downloads are not reaching the library"
	case s.requestsWorst() == paths.Fail:
		return "Requests are not getting through"
	case s.mediaServerWorst() == paths.Fail:
		return "Queue Goblin cannot read " + s.mediaServerName()
	case s.Library != nil && s.Library.Worst() == library.Fail:
		return "The library is in trouble"
	case s.Worst == links.Warn:
		return "Some links need attention"
	case s.Stuck.Total == 1:
		return "Everything is connected, but 1 download is stuck"
	case s.Stuck.Total > 1:
		return fmt.Sprintf("Everything is connected, but %d downloads are stuck", s.Stuck.Total)
	case s.downloadsWorst() == paths.Warn:
		return "Everything is moving, but the downloads need a look"
	case s.requestsWorst() == paths.Warn:
		return "Everything is moving, but some requests need a look"
	case s.mediaServerWorst() == paths.Warn:
		return "Everything is moving, but " + s.mediaServerName() + " needs a look"
	case s.Library != nil && s.Library.Worst() == library.Warn:
		return "Everything is moving, but the library needs a look"
	case s.Worst == links.Unknown:
		return "Some checks could not run"
	}
	return "Everything is connected and moving"
}

// Overall is the stack's status: the worst of everything the snapshot
// found (links, certificates, requests and the media server, indexers,
// download clients and folders, stuck downloads, the library and storage,
// setup checks, supporting apps and hosts), and unknown while the snapshot
// is stale, in the order fail > warn > unknown > info > ok. now decides
// certificate expiry and staleness, as on the overview.
//
// queue_goblin_overall_status and Mood are Overall, always. The overview's
// headline (Overview.Status) counts the same items plus Queue Goblin's own access
// warnings, which are not about the stack (a widened read token, full
// metric labels, full alerts outside the LAN). So the headline is never
// better than Overall, and is worse only while one of those is on and the
// stack itself is better than warn. Orbit alerts on the metric, so a setting
// the admin chose never pages anyone; the overview still shows it.
func (s *Snapshot) Overall(now time.Time) string {
	needs, notes := s.Attention(now)
	return overallOf(needs, notes)
}

// Mood is the stack's status class: Overall. The overview's headline uses
// Overview.Status, which also counts the access warnings.
func (s *Snapshot) Mood(now time.Time) string { return s.Overall(now) }

// Count is a number of links in one status.
type Count struct {
	Status links.Status
	N      int
}

// LinkCounts lists the non-zero counts, worst first.
func (s *Snapshot) LinkCounts() []Count {
	n := map[links.Status]int{}
	for _, l := range s.Links {
		n[l.Status]++
	}
	var out []Count
	for _, st := range []links.Status{links.Fail, links.Warn, links.Unknown, links.Info, links.OK} {
		if n[st] > 0 {
			out = append(out, Count{st, n[st]})
		}
	}
	return out
}

// Refresher keeps the latest snapshot and refreshes it on a timer or on
// request, never two at once.
type Refresher struct {
	preparePublish func(*Snapshot) func()
	take           func(ctx context.Context) Snapshot
	interval       time.Duration
	minGap         time.Duration
	now            func() time.Time

	mu      sync.Mutex // guards latest and last
	latest  *Snapshot
	last    time.Time
	running sync.Mutex // held while a refresh runs
	// evidence is held for writing only while a new snapshot is put in
	// place, and for reading by a fix-it run from its final in-memory
	// check of the evidence until its one write call returns
	// (HoldEvidence). Latest never takes it, so a reader that holds it can
	// still read the latest snapshot.
	evidence sync.RWMutex
}

// NewRefresher refreshes every interval; on-demand refreshes closer than
// minGap to the previous one are skipped.
func NewRefresher(take func(ctx context.Context) Snapshot, interval time.Duration) *Refresher {
	return &Refresher{take: take, interval: interval, minGap: 15 * time.Second, now: time.Now}
}

// OnPublish installs a preparation hook before the refresher starts. It
// runs only for an accepted look. Its returned function, if any, runs once
// the snapshot is visible and the evidence lock has been released.
func (r *Refresher) OnPublish(prepare func(*Snapshot) func()) { r.preparePublish = prepare }

// Latest returns the newest snapshot, or nil before the first completes.
func (r *Refresher) Latest() *Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.latest
}

// Refresh takes a snapshot now unless one is running or one finished less
// than minGap ago. It reports whether it ran and kept a new snapshot. A look
// cut short (ctx ended: shutting down, or out of time) is thrown away and the
// previous snapshot stays, because every call it had not made yet failed for
// a reason that has nothing to do with the stack.
func (r *Refresher) Refresh(ctx context.Context) bool {
	if !r.running.TryLock() {
		return false
	}
	defer r.running.Unlock()
	r.mu.Lock()
	recent := !r.last.IsZero() && r.now().Sub(r.last) < r.minGap
	r.mu.Unlock()
	if recent {
		return false
	}
	start := r.now()
	s := r.take(ctx)
	if ctx.Err() != nil {
		r.mu.Lock()
		r.last = r.now()
		r.mu.Unlock()
		return false
	}
	s.Duration = r.now().Sub(start)
	if s.Taken.IsZero() {
		s.Taken = start
	}
	s.trustFor = r.FreshFor()
	// Publishing waits for a fix-it run that is between its final check
	// and the end of its one write call (HoldEvidence), never longer.
	r.evidence.Lock()
	if ctx.Err() != nil {
		r.evidence.Unlock()
		r.mu.Lock()
		r.last = r.now()
		r.mu.Unlock()
		return false
	}
	var after func()
	if r.preparePublish != nil {
		after = r.preparePublish(&s)
	}
	r.mu.Lock()
	finished := r.now()
	s.priorScanDuration = 0
	s.comparableScan = s.ActionGeneration != 0 && s.Duration > 0 && !s.Taken.IsZero() && !s.Taken.After(finished)
	if prev := r.latest; prev != nil && prev.comparableScan && s.comparableScan &&
		s.ActionGeneration == prev.ActionGeneration && prev.Taken.Before(s.Taken) {
		s.priorScanDuration = prev.Duration
	}
	r.latest, r.last = &s, finished
	r.mu.Unlock()
	r.evidence.Unlock()
	if after != nil {
		after()
	}
	return true
}

// HoldEvidence keeps the latest snapshot in place until release is
// called: a refresh that finishes meanwhile waits to publish its snapshot.
// A fix-it run holds it from its final check of the snapshot's evidence
// until its one write call returns, and must never call it again while it
// holds it. Calling release more than once does nothing.
func (r *Refresher) HoldEvidence() (release func()) {
	r.evidence.RLock()
	var once sync.Once
	return func() { once.Do(r.evidence.RUnlock) }
}

// ForceRefresh takes a look now, however recent the last one, unless one is
// running: settings just saved must show at once.
func (r *Refresher) ForceRefresh(ctx context.Context) bool {
	r.mu.Lock()
	r.last = time.Time{}
	r.mu.Unlock()
	return r.Refresh(ctx)
}

// Run refreshes immediately and then every interval until ctx ends.
func (r *Refresher) Run(ctx context.Context) {
	r.Refresh(ctx)
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.Refresh(ctx)
		}
	}
}

// FreshFor is how long a snapshot can be trusted: three refresh intervals
// and a minute. Every snapshot Refresh keeps carries it (Snapshot.Stale).
func (r *Refresher) FreshFor() time.Duration { return 3*r.interval + time.Minute }

// Fresh reports whether the latest snapshot is recent enough to trust:
// within FreshFor, by the Refresher's clock.
func (r *Refresher) Fresh() bool {
	s := r.Latest()
	return s != nil && !tooOld(s.Taken, r.now(), r.FreshFor())
}
