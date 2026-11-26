package homelab

import (
	"sort"
	"time"
)

// The kept item states.
const (
	StateLive       = "live"
	StateStale      = "stale"
	StateMissing    = "missing"
	StateTombstoned = "tombstoned"
)

// The fetch outcomes a keeper takes: a walk's outcome, or what a subject
// walk's failure means (stale rule 5).
const (
	OutcomeNotFound  = "not-found"
	OutcomeNotLinked = "not-linked"
	OutcomeGone      = "gone"
	OutcomeRevoked   = "revoked"
)

// TombstoneKeep is how long a tombstoned item is kept before its purge.
const TombstoneKeep = 7 * 24 * time.Hour

// KeptCopy is one item of a fetch: its ID, its status as read and its
// edges ("<rel> <to>").
type KeptCopy struct {
	ID        string
	Status    Status
	StatusSet bool
	Edges     []string
}

// Fetch is one fetch a keeper applies, under its walk key.
type Fetch struct {
	Bucket  string // the walk key: a source, or a subject answer's key
	Start   time.Time
	Outcome string // complete, incomplete, failed, not-found, not-linked, gone, revoked
	Items   []KeptCopy
	Dropped [][]string // readable identities of dropped objects: an ID, or [from, rel, to]
	Unread  int
}

type keptItem struct {
	state  string
	status Status
	misses int
	tombAt time.Time
	edges  map[string]bool // "<rel> <to>" to marked stale
}

// Keeper holds the items a reader keeps from one pair's view, per walk
// key, under the suite-wide stale rules 1 to 5. It keeps every item: it
// documents no kept-item bound. A Keeper is not safe for concurrent use.
//
// Why no bound (the P4 review's low): profiles.json lists this tool
// (by its wire name) for the stale profile, not for stale-bound: in 1.0
// Queue Goblin reads no sibling's view: it is provider-only, and nothing
// outside this package's tests makes a Keeper. The placement reader that
// would keep Map Goblin's items moved to 1.1. Before that reader ships it
// must take a kept-item bound and run the stale-bound profile's cases,
// since an unbounded Keeper fed by a peer is a memory risk.
type Keeper struct {
	byWalk map[string]map[string]*keptItem
}

// NewKeeper starts an empty keeper.
func NewKeeper() *Keeper { return &Keeper{byWalk: map[string]map[string]*keptItem{}} }

// KeptState is one kept item as a reader reads it.
type KeptState struct {
	State  string
	Status Status // the last copy's status, at least unknown while not live
	Edges  map[string]string
}

// Items gives what the keeper holds under a walk key.
func (k *Keeper) Items(key string) map[string]KeptState {
	out := map[string]KeptState{}
	for id, it := range k.byWalk[key] {
		st := KeptState{State: it.state, Status: Effective(it.status, it.state != StateLive), Edges: map[string]string{}}
		for e, stale := range it.edges {
			if it.state == StateLive && !stale {
				st.Edges[e] = "fresh"
			} else {
				st.Edges[e] = "stale"
			}
		}
		out[id] = st
	}
	return out
}

func (k *Keeper) tombstone(it *keptItem, at time.Time) {
	if it.state != StateTombstoned {
		it.state, it.tombAt = StateTombstoned, at
	}
	it.edges = map[string]bool{}
	it.misses = 0
}

// Apply takes one fetch. The purge of items tombstoned 7 days ago runs
// first, whatever the outcome; a failed fetch's drops change nothing.
func (k *Keeper) Apply(f Fetch) {
	for _, items := range k.byWalk {
		for id, it := range items {
			if it.state == StateTombstoned && !f.Start.Before(it.tombAt.Add(TombstoneKeep)) {
				delete(items, id)
			}
		}
	}
	items := k.byWalk[f.Bucket]
	if items == nil {
		items = map[string]*keptItem{}
		k.byWalk[f.Bucket] = items
	}
	switch f.Outcome {
	case OutcomeFailed:
		for _, it := range items {
			if it.state == StateLive {
				it.state = StateStale
			}
		}
		return
	case OutcomeRevoked:
		for _, all := range k.byWalk {
			for _, it := range all {
				k.tombstone(it, f.Start)
			}
		}
		return
	case OutcomeGone:
		for _, it := range items {
			k.tombstone(it, f.Start)
		}
		return
	case OutcomeNotFound, OutcomeNotLinked:
		f.Items, f.Dropped, f.Unread = nil, nil, 0
		f.Outcome = string(FetchComplete)
	}
	complete := f.Outcome == string(FetchComplete) && f.Unread == 0
	present := map[string]KeptCopy{}
	for _, c := range f.Items {
		present[c.ID] = c
	}
	sighted := map[string]bool{}
	edgeDrops := map[string]map[string]bool{}
	for _, d := range f.Dropped {
		switch len(d) {
		case 1:
			sighted[d[0]] = true
		case 3:
			if edgeDrops[d[0]] == nil {
				edgeDrops[d[0]] = map[string]bool{}
			}
			edgeDrops[d[0]][d[1]+" "+d[2]] = true
		}
	}
	for id, c := range present {
		it := items[id]
		if it == nil {
			it = &keptItem{edges: map[string]bool{}}
			items[id] = it
		}
		if it.state == StateTombstoned {
			it.edges = map[string]bool{}
		}
		listed := map[string]bool{}
		for _, e := range c.Edges {
			listed[e] = true
		}
		next := map[string]bool{}
		for e := range listed {
			next[e] = false
		}
		for e := range it.edges {
			if listed[e] {
				continue
			}
			if !complete || edgeDrops[id][e] {
				next[e] = true // kept, marked stale
			}
		}
		it.state, it.edges, it.misses = StateLive, next, 0
		it.status = StatusUnknown
		if c.StatusSet {
			it.status = c.Status
		}
	}
	for id, it := range items {
		if _, ok := present[id]; ok {
			continue
		}
		// A readable edge drop keeps the edge's last copy, marked stale.
		for e := range edgeDrops[id] {
			if _, ok := it.edges[e]; ok {
				it.edges[e] = true
			}
		}
		if sighted[id] {
			if it.state == StateTombstoned {
				it.edges = map[string]bool{}
			}
			it.state, it.misses = StateStale, 0
			continue
		}
		switch {
		case complete:
			if it.state == StateTombstoned {
				continue
			}
			it.misses++
			if it.misses >= 2 {
				k.tombstone(it, f.Start)
			} else {
				it.state = StateMissing
			}
		case it.state == StateLive:
			it.state = StateStale
		}
	}
}

// KeptIDs gives the IDs kept under a key, sorted.
func (k *Keeper) KeptIDs(key string) []string {
	var out []string
	for id := range k.byWalk[key] {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
