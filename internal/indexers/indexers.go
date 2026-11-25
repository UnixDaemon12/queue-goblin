// Package indexers turns Prowlarr's statistics into a scoreboard: which
// indexers actually deliver, which fail, which are slow, and which are only
// polled without ever producing a grab. It also provides each indexer's
// share of grabs, so other views can tell a real pattern from a busy
// indexer simply appearing often.
package indexers

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
)

// Status of one indexer row.
type Status string

const (
	OK   Status = "ok"
	Info Status = "info"
	Warn Status = "warn"
	Fail Status = "fail"
)

// Row is one indexer's line on the scoreboard.
type Row struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Enabled  bool   `json:"enabled"`
	Requests int    `json:"requests"` // searches + RSS + auth
	// Grabs counts grabs that worked. Prowlarr's own grab count also holds
	// the failed ones, which FailedGrabs counts.
	Grabs        int       `json:"grabs"`
	FailedGrabs  int       `json:"failedGrabs,omitempty"`
	Failures     int       `json:"failures"`
	FailRate     float64   `json:"failRate"` // of requests and grab attempts
	Share        float64   `json:"share"`    // of all grabs that worked in the period
	AvgMs        float64   `json:"avgMs"`
	BackoffUntil time.Time `json:"backoffUntil,omitzero"`
	Status       Status    `json:"status"`
	Notes        []string  `json:"notes,omitempty"`
}

// Report is the whole scoreboard.
type Report struct {
	Days       int   `json:"days"`
	TotalGrabs int   `json:"totalGrabs"` // grabs that worked
	Rows       []Row `json:"rows"`
	// Notes say what could not be read, so what the rows cannot show.
	Notes []string `json:"notes,omitempty"`
}

// Thresholds are documented defaults.
const (
	warnFailRate = 0.10
	failFailRate = 0.50
	slowMs       = 3000
	// minAttempts is how many requests and grab attempts a failure rate
	// needs before it can make an indexer Warn or Fail.
	minAttempts = 20
)

// Build scores each indexer. enabled and status come from Prowlarr's
// indexer list and back-off records; either may be nil. An enabled indexer
// in the list without statistics gets a row too.
func Build(stats []arr.IndexerStat, list []arr.Indexer, status []arr.IndexerStatus, days int, now time.Time) Report {
	rep := Report{Days: days}
	on := map[int]bool{}
	known := map[int]bool{}
	for _, ix := range list {
		known[ix.ID] = true
		on[ix.ID] = ix.Enabled
	}
	backoff := map[int]time.Time{}
	for _, s := range status {
		if s.DisabledTill.After(now) {
			backoff[s.IndexerID] = s.DisabledTill
		}
	}
	counted := map[int]bool{}
	for _, s := range stats {
		counted[s.IndexerID] = true
	}
	stats = append([]arr.IndexerStat(nil), stats...)
	for _, ix := range list {
		if ix.Enabled && !counted[ix.ID] {
			stats = append(stats, arr.IndexerStat{IndexerID: ix.ID, Name: ix.Name})
		}
	}
	for _, s := range stats {
		rep.TotalGrabs += max(s.Grabs-s.FailedGrabs, 0)
	}
	for _, s := range stats {
		r := Row{ID: s.IndexerID, Name: s.Name, Grabs: max(s.Grabs-s.FailedGrabs, 0), FailedGrabs: s.FailedGrabs, AvgMs: s.AvgResponseMs,
			Requests: s.Queries + s.RSSQueries + s.AuthQueries,
			Failures: s.FailedQueries + s.FailedRSSQueries + s.FailedAuthQueries + s.FailedGrabs,
			Enabled:  !known[s.IndexerID] || on[s.IndexerID], BackoffUntil: backoff[s.IndexerID], Status: OK}
		// Prowlarr counts failed requests and grabs within its totals.
		attempts := r.Requests + s.Grabs
		if attempts > 0 {
			r.FailRate = float64(r.Failures) / float64(attempts)
		}
		if rep.TotalGrabs > 0 {
			r.Share = float64(r.Grabs) / float64(rep.TotalGrabs)
		}
		raise := func(s Status) {
			if rank(s) > rank(r.Status) {
				r.Status = s
			}
		}
		switch {
		case !r.Enabled:
			raise(Info)
			r.Notes = append(r.Notes, "disabled in Prowlarr")
		case !r.BackoffUntil.IsZero():
			raise(Warn)
			r.Notes = append(r.Notes, "Prowlarr has paused it after failures until "+r.BackoffUntil.Local().Format("2006-01-02 15:04 MST"))
		}
		switch {
		case r.FailRate >= warnFailRate && attempts < minAttempts:
			raise(Info)
			r.Notes = append(r.Notes, fmt.Sprintf("%d of %d requests failed, too few to judge", r.Failures, attempts))
		case r.FailRate >= failFailRate:
			raise(Fail)
			r.Notes = append(r.Notes, fmt.Sprintf("%.0f%% of requests failed", r.FailRate*100))
		case r.FailRate >= warnFailRate:
			raise(Warn)
			r.Notes = append(r.Notes, fmt.Sprintf("%.0f%% of requests failed", r.FailRate*100))
		}
		if r.FailedGrabs > 0 {
			r.Notes = append(r.Notes, fmt.Sprintf("%d of %d grabs failed", r.FailedGrabs, s.Grabs))
		}
		switch {
		case r.Enabled && attempts == 0:
			raise(Info)
			r.Notes = append(r.Notes, fmt.Sprintf("no requests in %d days: check that an app uses it, or whether it is worth keeping", days))
		case r.Enabled && r.Grabs == 0 && r.Requests > 0:
			raise(Info)
			r.Notes = append(r.Notes, fmt.Sprintf("polled %d times without a single grab in %d days: check its categories, or whether it is worth keeping", r.Requests, days))
		}
		if r.AvgMs >= slowMs {
			raise(Info)
			r.Notes = append(r.Notes, fmt.Sprintf("slow: %.1f s average response", r.AvgMs/1000))
		}
		if !r.Enabled && rank(r.Status) > rank(Info) {
			r.Status = Info // switched off, so its failures harm nothing now
		}
		rep.Rows = append(rep.Rows, r)
	}
	sort.SliceStable(rep.Rows, func(i, j int) bool {
		if rep.Rows[i].Grabs != rep.Rows[j].Grabs {
			return rep.Rows[i].Grabs > rep.Rows[j].Grabs
		}
		return rep.Rows[i].Name < rep.Rows[j].Name
	})
	return rep
}

// Shares maps an indexer name to its share of grabs. Keys are lower-case
// and without the " (Prowlarr)" suffix the *arr apps add, so they match
// queue entries from Sonarr and Radarr.
func (r Report) Shares() map[string]float64 {
	out := map[string]float64{}
	for _, row := range r.Rows {
		out[Key(row.Name)] = row.Share
	}
	return out
}

// Key normalises an indexer name as seen in Prowlarr or in an *arr app.
func Key(name string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(name), "(Prowlarr)")))
}

// Worst is the most severe row status.
func (r Report) Worst() Status {
	w := OK
	for _, row := range r.Rows {
		if rank(row.Status) > rank(w) {
			w = row.Status
		}
	}
	return w
}

func rank(s Status) int {
	switch s {
	case Fail:
		return 3
	case Warn:
		return 2
	case Info:
		return 1
	}
	return 0
}
