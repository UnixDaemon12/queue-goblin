package main

import (
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/library"
)

// searchIndexerEvidence is one app indexer's current, typed S13 evidence.
// These booleans mean an actual successful read, not absence of a warning.
// In particular, an unsupported /indexerstatus endpoint is NOT BackoffKnown.
// LinksKnown also requires journal confirmation of any failed link. A
// missing Prowlarr match or status-read result must remain unknown.
type searchIndexerEvidence struct {
	automatic            bool
	appBackoffKnown      bool
	appDisabledTill      time.Time
	viaProwlarr          bool
	prowlarrBackoffKnown bool
	prowlarrDisabledTill time.Time
	linksKnown           bool
	linkBlocked          bool
}

// searchAppEvidence is ephemeral and must be assembled from the same look.
// No display string is accepted as proof. It is deliberately not populated
// by comingUp yet: current gathering discards Prowlarr status read errors
// and has no exact Sonarr/Radarr per-indexer backoff-known evidence.
type searchAppEvidence struct {
	healthRead   bool
	health       []library.Health
	indexersRead bool
	indexers     []searchIndexerEvidence
}

// searchSafetyRuns applies QUEUE_GOBLIN_JOURNAL_CONFIRM to S13 conditions with no
// direct journal key. It owns only two apps, so memory does not grow with
// remote input. Call exactly once per completed look, after journal ingest;
// reset the tracker when settings rebuild services. Missing/failed evidence
// never reuses a previously allowed decision.
type searchSafetyRuns struct {
	mu   sync.Mutex
	need int
	held map[string]map[string]int
	last time.Time
}

func newSearchSafetyRuns(confirm int) *searchSafetyRuns {
	return &searchSafetyRuns{need: max(confirm, 1), held: make(map[string]map[string]int)}
}

// assess produces a fresh map suitable for a private Snapshot field. A
// repeated/out-of-order time cannot count as another confirming look and
// returns unknown instead of reusing an earlier permission.
func (r *searchSafetyRuns) assess(in map[string]searchAppEvidence, now time.Time) map[string]library.SearchSafety {
	out := map[string]library.SearchSafety{"sonarr": {}, "radarr": {}}
	if r == nil || now.IsZero() {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.last.IsZero() && !now.After(r.last) {
		return out
	}
	r.last = now
	if r.held == nil {
		r.held = make(map[string]map[string]int)
	}
	need := max(r.need, 1)
	for _, app := range []string{"sonarr", "radarr"} {
		evidence, exists := in[app]
		conditions, ready, warning := searchConditions(evidence, now)
		if !exists {
			ready = false
		}
		prior := r.held[app]
		next := make(map[string]int)
		for name := range conditions {
			next[name] = min(prior[name]+1, need)
		}
		r.held[app] = next
		decision := library.SearchSafety{}
		decision.Warning = warning && next["warning"] >= need
		blocked, pending := false, false
		for name, count := range next {
			if name == "warning" {
				continue
			}
			if count >= need {
				blocked = true
			} else {
				pending = true
			}
		}
		switch {
		case blocked:
			decision.Known, decision.Blocked = true, true
		case ready && !pending:
			decision.Known = true
		}
		out[app] = decision
	}
	return out
}

// searchConditions records only source/level-based health rules. Reachable
// means at least one automatic indexer with complete non-blocked evidence;
// interactive-only and RSS-only indexers never qualify. Unknown candidates
// prevent concluding all indexers are blocked, but cannot override one
// positively known reachable automatic indexer.
func searchConditions(e searchAppEvidence, now time.Time) (map[string]bool, bool, bool) {
	conditions := make(map[string]bool)
	healthKnown := e.healthRead
	shortWarn, longWarn, warning := false, false, false
	if e.healthRead {
		for _, h := range e.health {
			switch h.Source {
			case "IndexerStatusCheck", "IndexerLongTermStatusCheck":
				switch strings.ToLower(h.Level) {
				case "error":
					conditions["health|"+h.Source+"|error"] = true
				case "warning":
					if h.Source == "IndexerStatusCheck" {
						shortWarn = true
					} else {
						longWarn = true
					}
				default:
					healthKnown = false
				}
			case "IndexerSearchCheck":
				if strings.EqualFold(h.Level, "warning") {
					warning = true
					conditions["warning"] = true
				}
			}
		}
		if shortWarn && longWarn {
			conditions["health|both-warning"] = true
		}
	}
	reachable, unknown := false, !e.indexersRead
	if e.indexersRead {
		for _, ix := range e.indexers {
			if !ix.automatic {
				continue
			}
			if !ix.appBackoffKnown || !ix.linksKnown || (ix.viaProwlarr && !ix.prowlarrBackoffKnown) {
				unknown = true
				continue
			}
			blocked := ix.appDisabledTill.After(now) || ix.linkBlocked || (ix.viaProwlarr && ix.prowlarrDisabledTill.After(now))
			if !blocked {
				reachable = true
			}
		}
		if !reachable && !unknown {
			conditions["no-indexer"] = true
		}
	}
	return conditions, healthKnown && reachable, warning
}
