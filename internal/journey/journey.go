// Package journey follows each request from Seerr to the screen: approved,
// handed to Radarr or Sonarr, searched for, downloading, imported, and
// available in the media server (Jellyfin, Plex or Emby). For each one it names the stage it has reached and,
// when it has stopped, why. It also checks the media server itself: the
// library scan, whether every root folder is in a library, and whether the
// media server shows about as much as the apps have files for.
package journey

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/media"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Status values, shared with the rest of Queue Goblin.
const (
	OK      = "ok"
	Info    = "info"
	Unknown = "unknown"
	Warn    = "warn"
	Fail    = "fail"
)

var rank = map[string]int{OK: 0, Info: 1, Unknown: 2, Warn: 3, Fail: 4}

func worse(a, b string) string {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// Stages, in the order a request moves through them.
const (
	StageWaiting     = "Waiting for approval"
	StageDeclined    = "Declined"
	StageNotSent     = "Not sent"
	StageMissing     = "Not in the app"
	StageUnmonitored = "Not monitored"
	StageNotOut      = "Not out yet" // the app waits for a release date or an airing
	StageSearching   = "Searching"
	StageDownloading = "Downloading"
	StageStuck       = "Stuck"
	StagePartly      = "Partly in the library"
	StageImported    = "In the library"
	StageAvailable   = "Available"
	// Settled without reaching the screen.
	StageRemoved     = "Removed"     // Seerr marks the media deleted
	StageBlocklisted = "Blocklisted" // on Seerr's blocklist
	// StageUnknown is a request Queue Goblin cannot follow in this look.
	StageUnknown = "Unknown"
)

// Thresholds.
const (
	searchWarn  = 48 * time.Hour   // no release found for this long needs a look
	handOffWait = 10 * time.Minute // Seerr may take this long to add an approved item
)

// Journey is one request and where it stands.
type Journey struct {
	// Action identity and routing metadata are fresh-look only, never JSON.
	AppID               int                       `json:"-"`
	TmdbID              int                       `json:"-"`
	TvdbID              int                       `json:"-"`
	Is4K                bool                      `json:"-"`
	OtherServer         bool                      `json:"-"`
	ServersKnown        bool                      `json:"-"`
	RetryListed         bool                      `json:"-"` // matched this look's validated failed page
	SearchServerMatched bool                      `json:"-"`
	SearchSeasons       map[int]arr.SeasonSummary `json:"-"`

	ID        int       `json:"id"`
	Kind      string    `json:"kind"` // "movie" or "tv"
	Service   string    `json:"service"`
	Title     string    `json:"title"`
	Seasons   []int     `json:"seasons,omitempty"`
	Requested time.Time `json:"requested"`
	Stage     string    `json:"stage"`
	Status    string    `json:"status"`
	Detail    string    `json:"detail"`
	Href      string    `json:"href,omitempty"`
	// Note says why the stage is from an earlier look: the request could
	// not be followed in this one (its app was down, say).
	Note string `json:"note,omitempty"`
	// The search clock, passed on to the next look through Previous: since
	// is when what is missing now went missing (zero when nothing is), and
	// aired is how many episodes (or 1 for a movie that is out) counted
	// then. inApp says the request was followed in its app.
	since time.Time
	aired int
	inApp bool
}

// RetryCandidate reports whether the request can use proof of its default
// server. An offer also needs proven routing and the action backend's checks.
func (j Journey) RetryCandidate() bool {
	return j.RetryListed && (j.Kind == "movie" || j.Kind == "tv") && j.Stage == StageNotSent &&
		j.Note == "" && !j.Is4K && !j.OtherServer && j.ServersKnown && j.TmdbID > 0
}

// Server is the media server's own health.
type Server struct {
	Name      string          `json:"name"`
	Up        bool            `json:"up"`
	Error     string          `json:"error,omitempty"`
	Version   string          `json:"version,omitempty"`
	Libraries []media.Library `json:"libraries,omitempty"`
	Movies    int             `json:"movies"`
	Series    int             `json:"series"`
	Episodes  int             `json:"episodes"`
	Scan      media.Scan      `json:"scan"`
	// Compare holds the apps' file counts next to the server's, when read.
	Compare []Compare `json:"compare,omitempty"`
	// Connects says, per app, whether it tells the server about new files.
	Connects []Connect `json:"connects,omitempty"`
	Status   string    `json:"status"`
	Summary  string    `json:"summary"`
}

// Connect is whether one app tells the media server about new files
// (Settings > Connect, "Update library").
type Connect struct {
	App    string `json:"app"`
	Status string `json:"status"`
	Text   string `json:"text"`
}

// Compare is one count on both sides.
type Compare struct {
	What   string `json:"what"` // "movies", "episodes"
	App    string `json:"app"`
	InApp  int    `json:"inApp"`
	Server int    `json:"server"`
}

// Report is requests and the media server together.
type Report struct {
	// ServerProof is ephemeral evidence binding Seerr defaults to the apps read.
	ServerProof map[string]ServerProof `json:"-"`

	Seerr    bool              `json:"seerr"` // Seerr is configured
	Version  string            `json:"version,omitempty"`
	Up       bool              `json:"up"`
	Counts   media.Counts      `json:"counts"`
	Journeys []Journey         `json:"journeys"`
	Server   *Server           `json:"server,omitempty"`
	Findings []library.Finding `json:"findings"`
	Errors   []string          `json:"errors"`

	UnlistedFailed int `json:"-"`

	// UpdateAvailable is Seerr's own update check, nil while it is off;
	// RestartRequired says a saved setting waits for a restart. Both are
	// for the Apps page's Updates and backups panel.
	UpdateAvailable *bool `json:"updateAvailable,omitempty"`
	RestartRequired bool  `json:"restartRequired,omitempty"`
	// held are the request keys this look could not see; oldest is the
	// lowest request id Seerr listed when it listed a full page.
	held   map[string]bool
	oldest int
}

// Holds reports whether this look could not see the request a journal key
// names, so its last state should stand: a request that could not be
// followed for a reason that passes (its app was down, say), or one older
// than every request Seerr listed, which has dropped out of the list.
func (r Report) Holds(key string) bool {
	if r.held[key] {
		return true
	}
	id, err := strconv.Atoi(strings.TrimPrefix(key, "request:"))
	return strings.HasPrefix(key, "request:") && err == nil && id < r.oldest
}

// Worst is the worst status in the report (journeys, server, findings).
func (r Report) Worst() string {
	w := OK
	for _, f := range r.Findings {
		w = worse(w, f.Status)
	}
	if r.Server != nil {
		w = worse(w, r.Server.Status)
	}
	return w
}

// Stages counts the journeys per stage, in stage order, without empty ones.
func (r Report) Stages() []StageCount {
	n := map[string]int{}
	for _, j := range r.Journeys {
		n[j.Stage]++
	}
	var out []StageCount
	for _, s := range []string{StageWaiting, StageNotSent, StageMissing, StageUnmonitored, StageNotOut, StageSearching, StageStuck,
		StageDownloading, StagePartly, StageImported, StageAvailable, StageRemoved, StageBlocklisted, StageDeclined, StageUnknown} {
		if n[s] > 0 {
			out = append(out, StageCount{Stage: s, N: n[s]})
		}
	}
	return out
}

// StageCount is how many requests are at one stage.
type StageCount struct {
	Stage string
	N     int
}

// Apps is what the journey needs from Sonarr and Radarr.
type Apps interface {
	Flavor() arr.Flavor
	Item(ctx context.Context, id int) (arr.ItemSummary, error)
	Totals(ctx context.Context) (arr.Totals, error)
	Connections(ctx context.Context) ([]arr.Connection, error)
}

// Titler names an item that is not in the apps yet.
type Titler interface {
	Title(ctx context.Context, kind string, tmdbID int) (string, error)
}

// Input is one look at everything the journeys need.
type Input struct {
	// RequestProofTopUp permits bounded extra reads only while the requests verb
	// is enabled and not under lockdown. The caller must enforce that gate.
	RequestProofTopUp bool

	Seerr    *media.SeerrStatus // nil when Seerr is not configured
	SeerrErr error
	// ServersUnknown is true when Seerr's Radarr or Sonarr servers could
	// not be read: a kind with no servers listed is then unknown, not none.
	ServersUnknown bool
	Titles         Titler
	// Server is the media server (Jellyfin, Plex or Emby); nil when none is
	// configured. ServerErr is why it could not be read, and ServerName
	// names it then ("Plex").
	Server     *media.ServerStatus
	ServerErr  error
	ServerName string
	Apps       []Apps
	// Queued and Stuck name the items in each app's queue ("radarr" ->
	// movie id), and the stuck group's title for stuck ones.
	Queued map[string]map[int]bool
	Stuck  map[string]map[int]string
	// Roots are each app's root folders, for the Seerr and media server checks.
	Roots map[string][]string
	// Down names the apps Queue Goblin is set up to read but could not reach in
	// this look ("radarr"); Apps holds only the ones it reached.
	Down map[string]bool
	// Previous is the last look's journeys. A request that cannot be
	// followed in this look (its app is down, the read failed, or the
	// lookup limit was reached) keeps the stage it had then, with a note,
	// so its warning neither resolves nor fires again for nothing.
	Previous []Journey
	Now      time.Time
}

// maxLookups bounds the item reads for one look.
const (
	maxLookups  = 40
	maxTitles   = media.MaxRecent // Seerr caches them, so each is asked for once
	parallelism = 4
)

// Build follows every recent request and checks the media server.
func Build(ctx context.Context, in Input) Report {
	r := Report{Journeys: []Journey{}, Findings: []library.Finding{}, Errors: []string{}}
	apps := map[string]Apps{}
	for _, a := range in.Apps {
		apps[string(a.Flavor())] = a
	}
	if in.Seerr != nil || in.SeerrErr != nil {
		r.Seerr = true
		if in.SeerrErr != nil {
			r.Errors = append(r.Errors, redact.Error(in.SeerrErr))
			r.Findings = append(r.Findings, library.Finding{Status: Fail, Key: "service:seerr",
				Summary: "Queue Goblin cannot read Seerr: " + strings.TrimPrefix(redact.Error(in.SeerrErr), "Seerr: ") + "."})
		} else {
			r.Up, r.Version, r.Counts = true, in.Seerr.Version, in.Seerr.Counts
			r.UpdateAvailable, r.RestartRequired = in.Seerr.UpdateAvailable, in.Seerr.RestartRequired
			if len(in.Seerr.Recent) >= media.MaxRecent {
				// A full page: a request older than all of these has only
				// dropped out of the list.
				r.oldest = in.Seerr.Recent[0].ID
				for _, q := range in.Seerr.Recent {
					r.oldest = min(r.oldest, q.ID)
				}
			}
			if in.Seerr.Failed != nil {
				s := *in.Seerr
				s.Recent, r.UnlistedFailed = includeFailed(s.Recent, *s.Failed)
				in.Seerr = &s
			}
			r.Journeys, r.held, r.ServerProof = follow(ctx, in, apps)
			r.Findings = append(r.Findings, seerrSettings(in)...)
		}
	}
	for _, j := range r.Journeys {
		if j.Status == Warn || j.Status == Fail {
			r.Findings = append(r.Findings, library.Finding{Service: j.Service, Status: j.Status, Key: fmt.Sprintf("request:%d", j.ID),
				Summary: fmt.Sprintf("Request for %s: %s", j.Title, j.Detail)})
		}
	}
	if in.Server != nil || in.ServerErr != nil {
		r.Server = server(ctx, in, apps)
		if r.Server.Status != OK {
			key := "media:" + strings.ToLower(r.Server.Name)
			if !r.Server.Up {
				key = "service:" + strings.ToLower(r.Server.Name)
			}
			r.Findings = append(r.Findings, library.Finding{Status: r.Server.Status, Key: key, Summary: r.Server.Summary})
		}
	}
	sort.SliceStable(r.Findings, func(i, j int) bool { return rank[r.Findings[i].Status] > rank[r.Findings[j].Status] })
	return r
}

// includeFailed keeps the recent page's row when the lists overlap. Both reads
// run concurrently, so an overlap can carry different status.
func includeFailed(recent []media.Request, failed media.FailedList) ([]media.Request, int) {
	if failed.Total == 0 {
		return recent, 0
	}
	seen := make(map[int]bool, len(recent)+len(failed.Requests))
	for _, q := range recent {
		seen[q.ID] = true
	}
	rows := recent
	for _, q := range failed.Requests {
		if seen[q.ID] {
			continue
		}
		if len(rows) == len(recent) {
			rows = make([]media.Request, len(recent), len(recent)+len(failed.Requests))
			copy(rows, recent)
		}
		rows = append(rows, q)
	}
	return rows, max(0, failed.Total-len(failed.Requests))
}

func sameOptionalID(a, b *int) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func appFor(kind string) string {
	if kind == "tv" {
		return "sonarr"
	}
	return "radarr"
}

func appTitle(s string) string {
	return map[string]string{"sonarr": "Sonarr", "radarr": "Radarr"}[s]
}

func age(d time.Duration) string {
	switch {
	case d < time.Hour:
		return "less than an hour"
	case d < 48*time.Hour:
		return library.Plural(int(d.Hours()), "hour", "hours")
	}
	return library.Plural(int(d.Hours()/24), "day", "days")
}

// follow works out each request's stage. It also returns the journal keys
// of the requests it could not follow for a reason that may pass.
func follow(ctx context.Context, in Input, apps map[string]Apps) ([]Journey, map[string]bool, map[string]ServerProof) {
	reqs := in.Seerr.Recent
	var failed map[int]*media.Request
	if page := in.Seerr.Failed; page != nil {
		failed = make(map[int]*media.Request, len(page.Requests))
		for i := range page.Requests {
			q := &page.Requests[i]
			failed[q.ID] = q
		}
	}
	out := make([]Journey, len(reqs))
	held := map[string]bool{}
	type lookup struct {
		i   int
		app Apps
		id  int
	}
	var looks []lookup
	// skipped says why an approved request in an app was not read: elsewhere
	// is a Seerr server other than the app Queue Goblin reads (for good), and
	// unread is a reason that may pass by the next look.
	type skipped struct{ elsewhere, unread string }
	skips := make([]skipped, len(reqs))
	for i, q := range reqs {
		svc := appFor(q.Type)
		app := appTitle(svc)
		j := Journey{ID: q.ID, Kind: q.Type, Service: svc, Seasons: q.Seasons, Requested: q.Created, Href: "/requests"}
		j.TmdbID, j.TvdbID, j.Is4K = q.Media.TmdbID, q.Media.TvdbID, q.Is4K
		if f := failed[q.ID]; f != nil {
			j.RetryListed = q.Status == media.RequestFailed && q.Status == f.Status &&
				q.Type == f.Type && q.Is4K == f.Is4K && q.Media.TmdbID == f.Media.TmdbID &&
				q.Media.TvdbID == f.Media.TvdbID && sameOptionalID(q.Media.ServiceID, f.Media.ServiceID) &&
				sameOptionalID(q.Media.ExternalID, f.Media.ExternalID)
		}
		if q.Media.ExternalID != nil && *q.Media.ExternalID > 0 {
			j.AppID = *q.Media.ExternalID
		}
		_, j.ServersKnown = in.Seerr.Servers[svc]
		j.ServersKnown = j.ServersKnown && in.Seerr.ServersFailed[svc] == ""
		if def, ok := proofDefault(in, svc); ok && q.Media.ServiceID != nil {
			j.OtherServer = *q.Media.ServiceID != def
			j.SearchServerMatched = !q.Is4K && j.ServersKnown && *q.Media.ServiceID == def
		}
		out[i] = j
		done := q.Status == media.RequestCompleted || q.Media.Status == media.MediaAvailable || gone(q)
		if q.Media.ExternalID == nil || done || q.Status != media.RequestApproved {
			continue
		}
		switch elsewhere := otherServer(q, in.Seerr.Servers[svc], app); {
		case elsewhere != "":
			skips[i].elsewhere = elsewhere
		case in.ServersUnknown && len(in.Seerr.Servers[svc]) == 0 && !q.Is4K && several(q, reqs):
			skips[i].unread = fmt.Sprintf("Queue Goblin could not read Seerr's %s servers, and Seerr has more than one", app)
		case in.Down[svc]:
			skips[i].unread = fmt.Sprintf("%s is not reachable from Queue Goblin in this check (see Links)", app)
		case apps[svc] == nil:
			skips[i].unread = fmt.Sprintf("Queue Goblin does not read %s", app)
		case len(looks) >= maxLookups:
			skips[i].unread = fmt.Sprintf("Queue Goblin reads at most %d requests from the apps in one check, and this one is past that", maxLookups)
		default:
			looks = append(looks, lookup{i, apps[svc], *q.Media.ExternalID})
		}
	}
	items := make([]*arr.ItemSummary, len(reqs))
	errs := make([]error, len(reqs))
	sem := make(chan struct{}, parallelism)
	var wg sync.WaitGroup
	for _, l := range looks {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			it, err := l.app.Item(ctx, l.id)
			if err == nil {
				items[l.i] = &it
			}
			errs[l.i] = err
		}()
	}
	wg.Wait()

	prev := map[int]Journey{}
	for _, p := range in.Previous {
		prev[p.ID] = p
	}
	for i, q := range reqs {
		j := &out[i]
		app := appTitle(j.Service)
		wait := in.Now.Sub(q.Created)
		it := items[i]
		var last *Journey
		if p, ok := prev[q.ID]; ok && p.Service == j.Service {
			last = &p
		}
		if it != nil {
			j.Title = label(it.Title, it.Year)
			if q.Type == "tv" {
				j.SearchSeasons = make(map[int]arr.SeasonSummary, len(it.Seasons))
				for n, season := range it.Seasons {
					j.SearchSeasons[n] = season
				}
			}
		}
		unread := ""
		switch {
		case gone(q) && q.Media.Status == media.MediaBlocklisted:
			j.Stage, j.Status, j.Detail = StageBlocklisted, Info, fmt.Sprintf("It is on Seerr's blocklist, so Seerr does not send it to %s.", app)
		case gone(q):
			j.Stage, j.Status, j.Detail = StageRemoved, Info, "Seerr marks it as deleted: it was removed after it was requested. Request it again in Seerr if it should come back."
		case q.Status == media.RequestCompleted || q.Media.Status == media.MediaAvailable:
			j.Stage, j.Status, j.Detail = StageAvailable, OK, "Available to watch."
		case q.Status == media.RequestDeclined:
			j.Stage, j.Status, j.Detail = StageDeclined, OK, "Declined in Seerr."
		case q.Status == media.RequestPending:
			j.Stage, j.Status, j.Detail = StageWaiting, Info, fmt.Sprintf("Waiting for someone to approve it in Seerr, for %s.", age(wait))
		case q.Status == media.RequestFailed:
			j.Stage, j.Status, j.Detail = StageNotSent, Fail, fmt.Sprintf("Seerr could not hand it to %s. Retry it in Seerr, and check Seerr's %s settings.", app, app)
		case q.Media.ExternalID == nil && q.Status == media.RequestApproved:
			j.Stage, j.Status = StageMissing, Info
			j.Detail = fmt.Sprintf("Approved %s ago; Seerr has not added it to %s yet.", age(in.Now.Sub(q.Updated)), app)
			if in.Now.Sub(q.Updated) > handOffWait {
				j.Status = Fail
				j.Detail = fmt.Sprintf("Approved %s ago, but Seerr never added it to %s. Check Seerr's %s settings and its log.", age(in.Now.Sub(q.Updated)), app, app)
			}
		case skips[i].elsewhere != "":
			j.Stage, j.Status, j.Detail = StageUnknown, Unknown, skips[i].elsewhere
		case errs[i] == arr.ErrNotFound:
			j.Stage, j.Status = StageMissing, Warn
			j.Detail = fmt.Sprintf("Seerr says it is in %s, but %s has no such item now; it may have been removed there.", app, app)
		case it == nil && errs[i] != nil:
			unread = fmt.Sprintf("Queue Goblin could not read it from %s", app)
			j.Stage, j.Status, j.Detail = StageUnknown, Unknown, unread+"."
		case it == nil && skips[i].unread != "":
			unread = skips[i].unread
			j.Stage, j.Status, j.Detail = StageUnknown, Unknown, unread+", so this request cannot be followed."
		case it == nil:
			j.Stage, j.Status, j.Detail = StageUnknown, Unknown, fmt.Sprintf("Seerr gives it a status Queue Goblin does not know (%d), so this request cannot be followed.", q.Status)
		default:
			stageInApp(j, q, *it, in, app, last)
		}
		if unread != "" {
			held[fmt.Sprintf("request:%d", q.ID)] = true
		}
		if p := last; p != nil && unread != "" {
			j.since, j.aired, j.inApp = p.since, p.aired, p.inApp
			if p.Stage != StageUnknown {
				j.Stage, j.Status, j.Detail, j.Href = p.Stage, p.Status, p.Detail, p.Href
				j.Note = unread + "; this is where it stood at an earlier check."
				if j.Title == "" {
					j.Title = p.Title
				}
			}
		}
	}
	proof := serverProof(ctx, in, apps, items, len(looks), out)
	// Name the requests the apps could not, a few at a time.
	var unnamed []int
	for i := range out {
		if out[i].Title == "" {
			unnamed = append(unnamed, i)
		}
	}
	if in.Titles != nil {
		todo := unnamed[:min(len(unnamed), maxTitles)]
		var wg sync.WaitGroup
		sem := make(chan struct{}, parallelism)
		for _, i := range todo {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				q := reqs[i]
				if t, err := in.Titles.Title(ctx, q.Type, q.Media.TmdbID); err == nil && t != "" {
					out[i].Title = t // each goroutine writes its own slot
				}
			}()
		}
		wg.Wait()
	}
	for _, i := range unnamed {
		if out[i].Title != "" {
			continue
		}
		kind := "Movie"
		if reqs[i].Type == "tv" {
			kind = "Series"
		}
		out[i].Title = fmt.Sprintf("%s request %d", kind, reqs[i].ID)
	}
	return out, held, proof
}

// several says whether Seerr seems to have more than one non-4K server of
// the request's kind when its server list could not be read: its requests
// name two servers, or this one is past the first (Seerr counts from 0).
func several(q media.Request, reqs []media.Request) bool {
	if q.Media.ServiceID == nil {
		return false // Seerr did not say where it sent it
	}
	if *q.Media.ServiceID > 0 {
		return true
	}
	for _, o := range reqs {
		if o.Type == q.Type && !o.Is4K && o.Media.ServiceID != nil && *o.Media.ServiceID != *q.Media.ServiceID {
			return true
		}
	}
	return false
}

// gone reports an approved or completed request whose media Seerr marks
// deleted or blocklisted.
func gone(q media.Request) bool {
	return (q.Status == media.RequestApproved || q.Status == media.RequestCompleted) &&
		(q.Media.Status == media.MediaDeleted || q.Media.Status == media.MediaBlocklisted)
}

// otherServer says, as a sentence, when Seerr sent the request to one of
// its Radarr or Sonarr servers that is not the one Queue Goblin reads; empty
// when it is, or when Seerr does not say. Queue Goblin reads one Radarr and one
// Sonarr, taken to be Seerr's default non-4K server, or its only non-4K
// server. Seerr's server ids start at 0.
func otherServer(q media.Request, servers []media.Server, app string) string {
	if q.Media.ServiceID == nil || len(servers) == 0 {
		if q.Is4K {
			return fmt.Sprintf("Seerr sent it to its 4K %s server, not the %s Queue Goblin reads, so Queue Goblin cannot follow it.", app, app)
		}
		return "" // Seerr did not say, or its servers could not be read
	}
	id := *q.Media.ServiceID
	var sv *media.Server
	plain := 0
	for i := range servers {
		if servers[i].ID == id {
			sv = &servers[i]
		}
		if !servers[i].Is4K {
			plain++
		}
	}
	name := func() string {
		if sv.Name != "" {
			return fmt.Sprintf("%s server %q", app, sv.Name)
		}
		return fmt.Sprintf("%s server %d", app, sv.ID)
	}
	switch {
	case sv == nil:
		return fmt.Sprintf("Seerr sent it to a %s server it no longer lists (id %d), so Queue Goblin cannot follow it.", app, id)
	case sv.Is4K:
		return fmt.Sprintf("Seerr sent it to its 4K %s, not the %s Queue Goblin reads, so Queue Goblin cannot follow it.", name(), app)
	case sv.Default || plain == 1:
		return ""
	}
	return fmt.Sprintf("Seerr sent it to its %s, which is not its default %s server, so Queue Goblin cannot follow it.", name(), app)
}

// stageInApp works out the stage of a request its app has. last is the
// request at the previous look, or nil.
func stageInApp(j *Journey, q media.Request, it arr.ItemSummary, in Input, app string, last *Journey) {
	stuck, isStuck := in.Stuck[j.Service][it.ID]
	queued := in.Queued[j.Service][it.ID]
	files, episodes := it.Files, it.Episodes
	complete := it.HasFile
	if q.Type == "tv" && len(q.Seasons) > 0 && it.Seasons != nil {
		files, episodes = 0, 0
		for _, n := range q.Seasons {
			s, ok := it.Seasons[n]
			if !ok {
				j.Stage, j.Status = StageUnknown, Unknown
				j.Detail = fmt.Sprintf("%s has no season %d for it, so Queue Goblin cannot follow that season. %s may not know about it yet.", app, n, app)
				keepClock(j, last)
				return
			}
			files += s.Files
			episodes += s.Episodes
			if !s.Monitored {
				j.Stage, j.Status = StageUnmonitored, Warn
				j.Detail = fmt.Sprintf("Season %d is not monitored in %s, so it is never searched for.", n, app)
				keepClock(j, last)
				return
			}
		}
		complete = episodes > 0 && files >= episodes
	}
	notOut := (it.Available != nil && !*it.Available) || (q.Type == "tv" && episodes == 0)
	wait := in.Now.Sub(searchClock(j, q, it, in.Now, last, files, episodes, notOut || complete))
	switch {
	case !it.Monitored:
		j.Stage, j.Status, j.Detail = StageUnmonitored, Warn, fmt.Sprintf("It is not monitored in %s, so it is never searched for.", app)
	case isStuck:
		j.Stage, j.Status, j.Detail = StageStuck, Warn, fmt.Sprintf("A download for it is stuck in %s: %s.", app, stuck)
		j.Href = "/stuck"
	case complete:
		j.Stage, j.Status = StageImported, OK
		j.Detail = fmt.Sprintf("Imported by %s; Seerr marks it available after its next scan.", app)
	case queued:
		j.Stage, j.Status, j.Detail = StageDownloading, OK, "Downloading."
		if files > 0 {
			j.Detail = fmt.Sprintf("Downloading; %d of %d episodes are in already.", files, episodes)
		}
	case files > 0:
		j.Stage, j.Status, j.Detail = StagePartly, Info, fmt.Sprintf("%d of %d episodes are in; %s is looking for the rest.", files, episodes, app)
		if wait > searchWarn {
			j.Status = Warn
		}
	case it.Available != nil && !*it.Available:
		// Radarr does not search before the film reaches its minimum
		// availability: not finding a release yet is expected.
		j.Stage, j.Status = StageNotOut, Info
		j.Detail = fmt.Sprintf("It is not out yet, so %s waits before it searches.", app) + expected(it.Expected, in.Now, "It is due")
	case q.Type == "tv" && episodes == 0:
		// Sonarr counts only aired episodes: nothing has aired yet.
		j.Stage, j.Status = StageNotOut, Info
		j.Detail = fmt.Sprintf("No monitored episode has aired yet; %s searches as they air.", app) + expected(it.Expected, in.Now, "The next one airs")
	default:
		j.Stage, j.Status = StageSearching, Info
		j.Detail = fmt.Sprintf("%s has been looking for a release for %s.", app, age(wait))
		if wait > searchWarn {
			j.Status = Warn
			j.Detail = fmt.Sprintf("No release found in %s. Try the Trace page, or check the indexers and the quality profile's limits.", age(wait))
		}
	}
}

// searchClock says since when the app could have found what is missing,
// and keeps it on j for the next look. It starts at the later of:
//   - the approval: the request's last update, or the app's own "added"
//     time when that is later (a request may wait days for approval);
//   - the release, for a film that is out (one requested months before its
//     release is not searched for until then);
//   - the first look that saw it missing, when the previous look saw
//     nothing missing (a new episode aired, or the season started) or
//     everything then missing has come in since.
//
// Without a previous look (Queue Goblin just started) only the first two count.
func searchClock(j *Journey, q media.Request, it arr.ItemSummary, now time.Time, last *Journey, files, episodes int, settled bool) time.Time {
	j.inApp, j.aired, j.since = true, episodes, time.Time{}
	if q.Type != "tv" {
		j.aired = 0
		if !settled || files > 0 {
			j.aired = 1 // out
		}
	}
	since := q.Created
	for _, t := range []time.Time{q.Updated, it.Added} {
		if t.After(since) {
			since = t
		}
	}
	if q.Type != "tv" && it.Available != nil && *it.Available && !it.Expected.After(now) && it.Expected.After(since) {
		since = it.Expected
	}
	if settled {
		return since // nothing missing, or not out yet: no clock
	}
	if last != nil && last.inApp {
		switch {
		case last.since.IsZero() || files >= last.aired:
			since = now
		case last.since.After(since):
			since = last.since
		}
	}
	j.since = since
	return since
}

// keepClock carries the search clock over a look that could not use it.
func keepClock(j *Journey, last *Journey) {
	if last != nil {
		j.since, j.aired, j.inApp = last.since, last.aired, last.inApp
	}
}

// label is "Title (year)", without doubling a year the title already has
// (Sonarr names some series "Name (2026)").
func label(title string, year int) string {
	y := fmt.Sprintf("(%d)", year)
	if year > 0 && !strings.HasSuffix(strings.TrimSpace(title), y) {
		return title + " " + y
	}
	return title
}

// expected says when something is due, as a sentence to append; empty when
// the date is unknown or past.
func expected(t, now time.Time, what string) string {
	if t.IsZero() || !t.After(now) {
		return ""
	}
	return fmt.Sprintf(" %s on %s.", what, t.Local().Format("2 January 2006"))
}

// seerrSettings checks that Seerr's default servers add items to a root
// folder the app actually has.
func seerrSettings(in Input) []library.Finding {
	var out []library.Finding
	for _, svc := range []string{"radarr", "sonarr"} {
		roots, known := in.Roots[svc]
		if !known {
			continue
		}
		for _, sv := range in.Seerr.Servers[svc] {
			if !sv.Default || sv.Is4K || sv.Directory == "" {
				continue
			}
			found := false
			for _, r := range roots {
				if strings.TrimRight(r, "/\\") == strings.TrimRight(sv.Directory, "/\\") {
					found = true
				}
			}
			if !found {
				out = append(out, library.Finding{Service: svc, Status: Fail, Key: "seerr:folder:" + svc,
					Summary: fmt.Sprintf("Seerr adds new requests to %s in %s, which is not one of %s's root folders, so they fail. Pick one of %s in Seerr's %s settings.",
						appTitle(svc), sv.Directory, appTitle(svc), strings.Join(roots, ", "), appTitle(svc))})
			}
		}
	}
	return out
}

// server checks the media server: reachable, its library scan, every root
// folder inside a library, and its counts beside the apps'.
func server(ctx context.Context, in Input, apps map[string]Apps) *Server {
	name := in.ServerName
	if in.Server != nil && in.Server.Name != "" {
		name = in.Server.Name
	}
	if name == "" {
		name = "the media server"
	}
	s := &Server{Name: name, Status: OK}
	if in.ServerErr != nil {
		s.Status, s.Error = Fail, redact.Error(in.ServerErr)
		s.Summary = "Queue Goblin cannot read " + name + ": " + strings.TrimPrefix(redact.Error(in.ServerErr), name+": ") + "."
		return s
	}
	j := in.Server
	s.Up, s.Version, s.Libraries, s.Movies, s.Series, s.Episodes, s.Scan = true, j.Version, j.Libraries, j.Movies, j.Series, j.Episodes, j.Scan
	var notes []string
	add := func(status, text string) {
		s.Status = worse(s.Status, status)
		notes = append(notes, text)
	}
	switch {
	case j.Scan.Running:
		add(Info, scanning(name, j.Scan.Progress))
	case j.Scan.Never:
		add(Info, name+"'s library scan has never run.")
	case j.Scan.Result == "Failed":
		msg := name + "'s last library scan failed"
		if e := strings.TrimSuffix(strings.TrimSpace(j.Scan.Error), "."); e != "" {
			msg += ": " + e
		}
		add(Warn, msg+".")
	case j.Scan.Result == "Cancelled" || j.Scan.Result == "Aborted":
		add(Info, fmt.Sprintf("%s's last library scan was %s.", name, strings.ToLower(j.Scan.Result)))
	}
	var locations []string
	for _, l := range j.Libraries {
		locations = append(locations, l.Locations...)
	}
	for _, svc := range []string{"sonarr", "radarr"} {
		for _, root := range in.Roots[svc] {
			if !covered(root, locations) {
				add(Info, fmt.Sprintf("%s's root folder %s is not in a %s library under the same path; if %s sees it at another path, all is well, otherwise new items never appear.", appTitle(svc), root, name, name))
			}
		}
	}
	type tot struct {
		svc   string
		t     arr.Totals
		err   error
		conns []arr.Connection
		cerr  error
	}
	var wg sync.WaitGroup
	results := make([]tot, 0, 2)
	var mu sync.Mutex
	for _, svc := range []string{"radarr", "sonarr"} {
		a, ok := apps[svc]
		if !ok {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			t, err := a.Totals(ctx)
			conns, cerr := a.Connections(ctx)
			mu.Lock()
			results = append(results, tot{svc, t, err, conns, cerr})
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Slice(results, func(a, b int) bool { return results[a].svc < results[b].svc })
	// H25: when more than one app does not tell the server, one sentence
	// names them all, ahead of each app's own: the Overview and a short
	// summary show the first sentence only.
	var silent []string
	firstSilent := -1
	for _, r := range results {
		if c := connectCheck(appTitle(r.svc), name, r.conns, r.cerr); c.Status != "" {
			s.Connects = append(s.Connects, Connect{App: r.svc, Status: c.Status, Text: c.Text})
			if c.Status == Warn || c.Status == Fail {
				if firstSilent < 0 {
					firstSilent = len(notes)
				}
				silent = append(silent, appTitle(r.svc))
			}
			if c.Status != OK {
				add(c.Status, c.Text)
			}
		}
		if r.err != nil {
			continue
		}
		c := Compare{What: "movies", App: r.svc, InApp: r.t.WithFiles, Server: j.Movies}
		if r.svc == "sonarr" {
			c = Compare{What: "episodes", App: r.svc, InApp: r.t.Files, Server: j.Episodes}
		}
		s.Compare = append(s.Compare, c)
		if gap := c.InApp - c.Server; gap > 5 && float64(gap) > 0.05*float64(c.InApp) {
			add(Info, fmt.Sprintf("%s has files for %s; %s shows %s. A library scan may be behind, or %s cannot read some folders.",
				appTitle(r.svc), library.Plural(c.InApp, singular(c.What), c.What), name, library.Plural(c.Server, singular(c.What), c.What), name))
		}
	}
	if len(silent) > 1 {
		lead := fmt.Sprintf("%s do not tell %s when they import.", strings.Join(silent, " and "), name)
		notes = slices.Insert(notes, firstSilent, lead)
	}
	if len(notes) == 0 {
		s.Summary = fmt.Sprintf("%s %s is up, with %s and %s.", name, j.Version, library.Plural(j.Movies, "movie", "movies"), library.Plural(j.Episodes, "episode", "episodes"))
	} else {
		s.Summary = strings.Join(notes, " ")
	}
	return s
}

// connectCheck says whether an app tells the media server about new files
// through Settings > Connect. Without it the server only finds them at its
// next scheduled scan, so a request can sit "in the library" for hours.
func connectCheck(app, server string, conns []arr.Connection, err error) Connect {
	kind := strings.ToLower(server)
	switch kind {
	case "plex", "jellyfin":
	case "emby":
		kind = "jellyfin" // Sonarr's and Radarr's "Emby / Jellyfin" connection serves both
	default:
		return Connect{}
	}
	if err != nil {
		return Connect{Status: Unknown, Text: fmt.Sprintf("Queue Goblin could not read %s's connections, so it cannot tell whether %s tells %s about new files.", app, app, server)}
	}
	var mine, triggers []arr.Connection
	for _, c := range conns {
		switch c.Server {
		case kind:
			mine = append(mine, c)
		case arr.Trigger:
			triggers = append(triggers, c)
		}
	}
	if len(mine) == 0 && len(triggers) > 0 {
		return triggerCheck(app, server, triggers)
	}
	if len(mine) == 0 {
		return Connect{Status: Warn, Text: fmt.Sprintf("%s does not tell %s when it imports (no %s connection under Settings > Connect), so new files appear only after %s's next scheduled scan.", app, server, server, server)}
	}
	var best *arr.Connection
	for i := range mine {
		if mine[i].UpdateLibrary && mine[i].OnImport {
			best = &mine[i]
			break
		}
	}
	if best == nil {
		return Connect{Status: Warn, Text: fmt.Sprintf("%s has a %s connection (%s), but it does not update %s's library on import, so new files appear only after %s's next scheduled scan. Turn on \"Update Library\" and \"On Import\".", app, server, mine[0].Name, server, server)}
	}
	var missing []string
	for _, m := range []struct {
		on   bool
		what string
	}{{best.OnUpgrade, "upgrade"}, {best.OnRename, "rename"}, {best.OnDelete, "delete"}} {
		if !m.on {
			missing = append(missing, m.what)
		}
	}
	switch {
	case best.Tagged:
		return Connect{Status: Info, Text: fmt.Sprintf("%s's %s connection (%s) runs only for items with its tags; the others appear only after %s's next scheduled scan.", app, server, best.Name, server)}
	case len(missing) > 0:
		return Connect{Status: Info, Text: fmt.Sprintf("%s tells %s about imports, but not on %s, so %s can show a file that has gone until it scans.", app, server, strings.Join(missing, ", "), server)}
	}
	return Connect{Status: OK, Text: fmt.Sprintf("%s tells %s about imports, upgrades, renames and deletions.", app, server)}
}

// triggerCheck is the check when the app tells the server through a scan
// trigger (Autoscan or Autopulse) instead of directly. Queue Goblin sees the
// webhook, not what the trigger does with it, and says so.
func triggerCheck(app, server string, triggers []arr.Connection) Connect {
	best := triggers[0]
	for _, t := range triggers {
		if t.OnImport && !best.OnImport {
			best = t
		}
	}
	via := "a scan trigger"
	if best.Host != "" {
		via = fmt.Sprintf("a scan trigger (%s)", best.Host)
	}
	if !best.OnImport {
		return Connect{Status: Warn, Text: fmt.Sprintf("%s's webhook to %s is off for imports, so new files appear only after %s's next scheduled scan. Turn on \"On Import\".", app, via, server)}
	}
	var missing []string
	for _, m := range []struct {
		on   bool
		what string
	}{{best.OnUpgrade, "upgrade"}, {best.OnRename, "rename"}, {best.OnDelete, "delete"}} {
		if !m.on {
			missing = append(missing, m.what)
		}
	}
	switch {
	case best.Tagged:
		return Connect{Status: Info, Text: fmt.Sprintf("%s's webhook to %s runs only for items with its tags; the others appear only after %s's next scheduled scan.", app, via, server)}
	case len(missing) > 0:
		return Connect{Status: Info, Text: fmt.Sprintf("%s tells %s through %s about imports, but not on %s.", app, server, via, strings.Join(missing, ", "))}
	}
	return Connect{Status: OK, Text: fmt.Sprintf("%s tells %s through %s. Queue Goblin cannot see past the trigger.", app, server, via)}
}

// scanning says a scan is running, with its progress when the server
// reports one (Jellyfin does, Plex does not).
func scanning(name string, progress float64) string {
	if progress > 0 {
		return fmt.Sprintf("%s is scanning its libraries (%.0f%%).", name, progress)
	}
	return name + " is scanning its libraries."
}

// ServerKey reports whether a finding key is about the media server
// (media:jellyfin, service:plex, ...).
func ServerKey(key string) bool {
	return strings.HasSuffix(key, ":jellyfin") || strings.HasSuffix(key, ":plex") || strings.HasSuffix(key, ":emby")
}

func singular(what string) string { return strings.TrimSuffix(what, "s") }

// covered reports whether a root folder is inside one of the library
// locations (or holds one). The media server often runs elsewhere and
// mounts the same share at another path (/movies in Radarr, /mnt/media/movies
// in Plex), so a location ending in the same folder name counts too.
func covered(root string, locations []string) bool {
	r := strings.TrimRight(root, "/\\")
	base := strings.ToLower(lastElem(r))
	for _, l := range locations {
		l = strings.TrimRight(l, "/\\")
		if r == l || strings.HasPrefix(r, l+"/") || strings.HasPrefix(l, r+"/") {
			return true
		}
		if base != "" && strings.ToLower(lastElem(l)) == base {
			return true
		}
	}
	return false
}

// lastElem is the last element of a POSIX or Windows path.
func lastElem(p string) string {
	if i := strings.LastIndexAny(p, "/\\"); i >= 0 {
		return p[i+1:]
	}
	return p
}
