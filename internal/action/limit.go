package action

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"
)

// The fixed limits (S12). They are safety guarantees, not settings; only
// the search budget can change (QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET).
const (
	// WriteCap is the most writes of every kind in any Window.
	WriteCap = 60
	// Window is the span the write cap and the search budget count over.
	Window = 60 * time.Minute
	// MaxPerClick is the most search weight one run may spend.
	MaxPerClick = 10
	// SameItemGap is how long an app item touched by an action is refused
	// to another, across every verb.
	SameItemGap = 15 * time.Minute
	// ImportGap is how long after an import retry the same app gets none.
	ImportGap = 2 * time.Minute
	// PreviewCap is the most previews per session in any PreviewWindow.
	PreviewCap = 30
	// PreviewWindow is the span previews count over.
	PreviewWindow = 10 * time.Minute
	// MaxPollers is the most follow-up pollers at once; each stops within
	// 5 minutes by its own deadline.
	MaxPollers = 4
)

const (
	// maxPreviewSessions bounds the per-session preview counts. Sessions
	// are fewer (auth keeps at most 64); past it, the session whose last
	// preview is oldest is forgotten.
	maxPreviewSessions = 256
	// maxSeeded bounds the entries Seed adds (newest first): a write per
	// action and the items of each record. The last hour holds far fewer
	// (at most 60 writes, a few records each).
	maxSeeded = 1024
	// maxSeedItems bounds the item ids one seeded record adds.
	maxSeedItems = 64
)

// ItemKind is the kind of app item the 15-minute memory keys on (S12).
type ItemKind string

// The item kinds.
const (
	Episode    ItemKind = "episode" // a Sonarr episode id
	Movie      ItemKind = "movie"   // a Radarr movie id
	Series     ItemKind = "series"  // a Sonarr series id
	QueueEntry ItemKind = "queue"   // a Sonarr or Radarr queue id
	Request    ItemKind = "request" // a Seerr request id
)

// ItemKey is one app item. The 15-minute memory keys on these, never on a
// form's target (S12): a season target, a download's re-search set and a
// Seerr retry all name the episode, movie, series, queue or request ids
// they act on.
type ItemKey struct {
	App  App
	Kind ItemKind
	ID   int
}

// Need is what one run asks of the limits: one write, its search weight,
// and the app items it acts on.
type Need struct {
	Verb Verb
	App  App
	// Weight is the search weight, 0 to MaxPerClick (S12).
	Weight int
	// Items are refused while any is in the 15-minute memory, and
	// remembered once reserved.
	Items []ItemKey
	// Also are remembered once reserved, never checked (action 1's queue
	// ids, and its re-search set in the no-search variant).
	Also []ItemKey
}

// entry is one reservation, seeded record or remembered set of ids.
type entry struct {
	at     time.Time
	verb   Verb
	app    App
	weight int
	write  bool      // counts against the write cap
	items  []ItemKey // in the 15-minute memory
	state  resState
}

type resState uint8

const (
	held resState = iota
	spent
	released
)

// Limiter holds every limit of S12 in memory: the write cap, the search
// budget, the 15-minute memory keyed on app item ids across verbs, the
// import retry gap, previews per session and follow-up pollers. A
// restart seeds it from the action log (Seed). It is safe for concurrent
// use; the clock is injected. It never prints the session digests it
// counts previews by: it prints "action limiter" for every fmt verb but %p
// and %T, and in log/slog. Its state sits two pointers deep, as Strikes'.
type Limiter struct{ *limiterRef }

// limiterRef is the first of the two pointers (see Strikes).
type limiterRef struct{ *limiterState }

// limiterState is what a Limiter holds.
type limiterState struct {
	mu       sync.Mutex
	now      func() time.Time
	budget   int
	entries  []*entry // oldest first
	previews map[string][]time.Time
	pollers  int
}

// NewLimiter makes a limiter with a search budget from MinSearchBudget to
// MaxSearchBudget (ParseSearchBudget) and a clock (time.Now outside tests).
func NewLimiter(budget int, now func() time.Time) (*Limiter, error) {
	if budget < MinSearchBudget || budget > MaxSearchBudget {
		return nil, fmt.Errorf("action: search budget %d is not from %d to %d", budget, MinSearchBudget, MaxSearchBudget)
	}
	if now == nil {
		return nil, errors.New("action: the limiter needs a clock")
	}
	return &Limiter{&limiterRef{&limiterState{now: now, budget: budget, previews: map[string][]time.Time{}}}}, nil
}

// String hides the session digests the limiter holds (previews).
func (l *Limiter) String() string { return "action limiter" }

// GoString hides them from %#v too.
func (l *Limiter) GoString() string { return l.String() }

// Format prints String for every verb and flag, so %d, %o and the like
// never print the digests.
func (l *Limiter) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, l.String()) }

// LogValue prints String in log/slog.
func (l *Limiter) LogValue() slog.Value { return slog.StringValue(l.String()) }

// Budget is the search budget per Window.
func (l *Limiter) Budget() int { return l.budget }

// SearchesLeft is the search weight left in the budget now, for "Searches
// left this hour: 17 of 20."
func (l *Limiter) SearchesLeft() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(now)
	return max(l.budget-l.weightLocked(now), 0)
}

// Check tells whether n would fit now, and reserves nothing: S8 step 8's
// early check, and a preview's look at the budget left. Only Reserve
// holds a slot.
func (l *Limiter) Check(n Need) *Refusal {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(now)
	return l.refuseLocked(n, now)
}

// Reserve re-checks every limit n needs and, when all fit, holds them in
// one step under the lock (S8 step 12): one write, the search weight, the
// items in the 15-minute memory and, for an import retry, the app's gap.
// Concurrent calls can never share the last slot. A refusal holds nothing.
func (l *Limiter) Reserve(n Need) (*Reservation, *Refusal) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(now)
	if ref := l.refuseLocked(n, now); ref != nil {
		return nil, ref
	}
	items := slices.Concat(n.Items, n.Also)
	e := &entry{at: now, verb: n.Verb, app: n.App, weight: n.Weight, write: true, items: items, state: held}
	l.entries = append(l.entries, e)
	return &Reservation{l: l, e: e}, nil
}

// Reservation is one run's hold on the limits.
type Reservation struct {
	l *Limiter
	e *entry
}

// Release frees the reservation's limits. Call it only when nothing was
// sent (a refusal at S8 step 12 or 13). It reports whether it freed
// anything: a spent or already released reservation stays as it is.
func (r *Reservation) Release() bool {
	if r == nil || r.l == nil {
		return false
	}
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	if r.e.state != held {
		return false
	}
	r.e.state = released
	if i := slices.Index(r.l.entries, r.e); i >= 0 {
		r.l.entries = slices.Delete(r.l.entries, i, i+1)
	}
	return true
}

// Spend marks the reservation as used for good: the write was sent, or
// may have been. A write whose outcome is unknown counts as spent, so a
// later Release frees nothing. A reservation never released counts as
// spent anyway.
func (r *Reservation) Spend() {
	if r == nil || r.l == nil {
		return
	}
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	if r.e.state == held {
		r.e.state = spent
	}
}

// Remember adds item ids to the 15-minute memory now, as touched by verb,
// without a write: for example the movie or series a Seerr retry reached,
// once the post-run check sees it (S12).
func (l *Limiter) Remember(verb Verb, keys ...ItemKey) {
	if len(keys) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(now)
	l.entries = append(l.entries, &entry{at: now, verb: verb, items: slices.Clone(keys), state: spent})
}

// Touch is the latest action on an item in the 15-minute memory.
type Touch struct {
	Verb Verb          // the verb that touched it
	At   time.Time     // when
	Ago  time.Duration // how long ago, for "Searched 2 min ago." (S22)
	Left time.Duration // how long until the item is free again
}

// Recent gives the latest touch of any of keys in the last SameItemGap.
func (l *Limiter) Recent(keys ...ItemKey) (Touch, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(now)
	return l.recentLocked(keys, now)
}

// NotRecent gives the keys that are not in the 15-minute memory, in their
// order: a season target drops the episodes Queue Goblin acted on (3.2).
func (l *Limiter) NotRecent(keys []ItemKey) []ItemKey {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(now)
	var out []ItemKey
	for _, k := range keys {
		if _, ok := l.recentLocked([]ItemKey{k}, now); !ok {
			out = append(out, k)
		}
	}
	return out
}

// AllowPreview counts one preview for session, or refuses it when the
// session made PreviewCap previews in the last PreviewWindow (S12). A
// refused preview is not counted.
func (l *Limiter) AllowPreview(session string) *Refusal {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for s, ts := range l.previews {
		if ts = inWindow(ts, now, PreviewWindow); len(ts) == 0 {
			delete(l.previews, s)
		} else {
			l.previews[s] = ts
		}
	}
	ts := l.previews[session]
	if len(ts) >= PreviewCap {
		return &Refusal{Status: http.StatusTooManyRequests,
			Text: "Queue Goblin's limit for confirmation pages is reached: 30 in 10 minutes.",
			Wait: ts[len(ts)-PreviewCap].Add(PreviewWindow).Sub(now)}
	}
	if _, ok := l.previews[session]; !ok && len(l.previews) >= maxPreviewSessions {
		oldest, at := "", time.Time{}
		for s, ts := range l.previews {
			if last := ts[len(ts)-1]; oldest == "" || last.Before(at) {
				oldest, at = s, last
			}
		}
		delete(l.previews, oldest)
	}
	l.previews[session] = append(ts, now)
	return nil
}

func (l *Limiter) previewSessions() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.previews)
}

// StartPoller takes one of MaxPollers follow-up slots. stop gives it back;
// calling stop again does nothing.
func (l *Limiter) StartPoller() (stop func(), ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pollers >= MaxPollers {
		return nil, false
	}
	l.pollers++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.pollers--
		})
	}, true
}

// SeedRecord is one record from the action log, for Seed.
type SeedRecord struct {
	// ID is the action's id. Records with the same non-empty id (the
	// started record, the result and any follow-up) are one action.
	ID string
	// At is the record's time; the zero time when it could not be read.
	At     time.Time
	Verb   Verb
	App    App
	Weight int
	// Items are the app item ids the record names, when it has them: a
	// later record may name ids the started one did not (the movie or
	// series a Seerr retry reached, seen by the post-run check).
	Items []ItemKey
	// Outcome is the record's outcome; "" for a started record without a
	// result, which counts as spent.
	Outcome Outcome
}

// Seed adds the action log's records of the last Window at start (S14).
// Refused records are skipped, so refusals can never change the budget.
// The records of one action (one id) count as one spent write, from the
// earliest of them, with the largest weight; the items each record names
// enter the 15-minute memory from that record's own time, under the
// record's verb or, when it names none, the verb another record of its
// action names (in any order: cmp.Or of them all). A record dated
// in the future, or whose time could not be read (zero), counts from now,
// a weight is clipped to 0 to MaxPerClick, and at most the newest 1024
// entries are kept.
func (l *Limiter) Seed(recs []SeedRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	writes := map[string]*entry{}
	var add []*entry
	// owner is the action each item entry belongs to, so an entry made
	// before the record naming the verb still gets it (below).
	owner := map[*entry]*entry{}
	for _, r := range recs {
		if r.Outcome == Refused {
			continue
		}
		at := r.At
		if at.IsZero() || at.After(now) {
			at = now
		}
		weight := min(max(r.Weight, 0), MaxPerClick)
		w := writes[r.ID]
		if r.ID == "" || w == nil {
			w = &entry{at: at, verb: r.Verb, app: r.App, weight: weight, write: true, state: spent}
			if r.ID != "" {
				writes[r.ID] = w
			}
			add = append(add, w)
		} else {
			w.weight = max(w.weight, weight)
			// Any record may be the one naming the verb and the app.
			w.verb, w.app = cmp.Or(w.verb, r.Verb), cmp.Or(w.app, r.App)
			if at.Before(w.at) {
				w.at = at
			}
		}
		if items := r.Items[:min(len(r.Items), maxSeedItems)]; len(items) > 0 {
			ie := &entry{at: at, verb: r.Verb, items: slices.Clone(items), state: spent}
			owner[ie] = w
			add = append(add, ie)
		}
	}
	// A record's own verb first, else the one any record of its action
	// names, whichever came first in recs.
	for ie, w := range owner {
		ie.verb = cmp.Or(ie.verb, w.verb)
	}
	add = slices.DeleteFunc(add, func(e *entry) bool { return !now.Before(e.at.Add(Window)) })
	slices.SortStableFunc(add, func(a, b *entry) int { return a.at.Compare(b.at) })
	if len(add) > maxSeeded {
		add = add[len(add)-maxSeeded:]
	}
	l.entries = append(l.entries, add...)
	slices.SortStableFunc(l.entries, func(a, b *entry) int { return a.at.Compare(b.at) })
	l.pruneLocked(now)
}

// refuseLocked checks n against every limit at now. Needs that can never
// fit are refused first (409, or 500 for a need no plan makes); of the
// limits that hold it back for now, the one that frees last answers, so
// its Retry-After holds for all of them (S14).
func (l *Limiter) refuseLocked(n Need, now time.Time) *Refusal {
	if !validNeed(n) {
		return Refuse(http.StatusInternalServerError, "Queue Goblin cannot run this action. Nothing was sent.")
	}
	if n.Weight > MaxPerClick {
		return Refuse(http.StatusConflict, fmt.Sprintf(
			"That would search %d items; Queue Goblin searches at most %d at once. Nothing was sent.", n.Weight, MaxPerClick))
	}
	if n.Weight > l.budget {
		return Refuse(http.StatusConflict, fmt.Sprintf(
			"This needs %d searches, more than Queue Goblin's limit of %d an hour (QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET). Nothing was sent.",
			n.Weight, l.budget))
	}

	var worst *Refusal
	consider := func(r *Refusal) {
		if worst == nil || r.Wait > worst.Wait {
			worst = r
		}
	}
	var writes []*entry
	for _, e := range l.entries {
		if e.write && now.Before(e.at.Add(Window)) {
			writes = append(writes, e)
		}
	}
	if len(writes) >= WriteCap {
		consider(&Refusal{Status: http.StatusTooManyRequests,
			Text: fmt.Sprintf("Queue Goblin's limit for fix-it actions is reached: %d an hour.", WriteCap),
			Wait: writes[len(writes)-WriteCap].at.Add(Window).Sub(now)})
	}
	if used := l.weightLocked(now); n.Weight > 0 && used+n.Weight > l.budget {
		text := fmt.Sprintf("Queue Goblin's limit for searches is reached: %d an hour.", l.budget)
		if left := l.budget - used; left > 0 {
			text = fmt.Sprintf("This needs %d searches, and only %d of Queue Goblin's %d an hour are left.", n.Weight, left, l.budget)
		}
		freed := 0
		for _, e := range writes {
			if e.weight == 0 {
				continue
			}
			freed += e.weight
			if used-freed+n.Weight <= l.budget {
				consider(&Refusal{Status: http.StatusTooManyRequests, Text: text, Wait: e.at.Add(Window).Sub(now)})
				break
			}
		}
	}
	if t, ok := l.recentLocked(n.Items, now); ok {
		consider(&Refusal{Status: http.StatusTooManyRequests, Text: recentText(t.Verb), Wait: t.Left})
	}
	if n.Verb == Import {
		for _, e := range slices.Backward(l.entries) {
			if e.write && e.verb == Import && e.app == n.App && now.Before(e.at.Add(ImportGap)) {
				consider(&Refusal{Status: http.StatusTooManyRequests,
					Text: "Queue Goblin asked " + n.App.Name() + " to re-check its finished downloads in the last 2 minutes.",
					Wait: e.at.Add(ImportGap).Sub(now)})
				break
			}
		}
	}
	return worst
}

// validNeed reports a need some plan could make: a known verb on an app it
// fits, and a weight that is not negative.
func validNeed(n Need) bool {
	if n.Weight < 0 {
		return false
	}
	for _, apps := range fits[n.Verb] {
		if slices.Contains(apps, n.App) {
			return true
		}
	}
	return false
}

// recentText says which action touched an item in the last 15 minutes.
func recentText(v Verb) string {
	switch v {
	case Search:
		return "Queue Goblin searched for this in the last 15 minutes."
	case Queue:
		return "Queue Goblin removed a download of this in the last 15 minutes."
	case Requests:
		return "Queue Goblin sent this request through Seerr again in the last 15 minutes."
	case Import:
		return "Queue Goblin re-checked this in the last 15 minutes."
	}
	return "Queue Goblin acted on this in the last 15 minutes."
}

func (l *Limiter) weightLocked(now time.Time) int {
	used := 0
	for _, e := range l.entries {
		if now.Before(e.at.Add(Window)) {
			used += e.weight
		}
	}
	return used
}

func (l *Limiter) recentLocked(keys []ItemKey, now time.Time) (Touch, bool) {
	if len(keys) == 0 {
		return Touch{}, false
	}
	for _, e := range slices.Backward(l.entries) {
		if !now.Before(e.at.Add(SameItemGap)) {
			continue
		}
		for _, k := range keys {
			if slices.Contains(e.items, k) {
				return Touch{Verb: e.verb, At: e.at, Ago: now.Sub(e.at), Left: e.at.Add(SameItemGap).Sub(now)}, true
			}
		}
	}
	return Touch{}, false
}

// pruneLocked drops entries no limit counts any more: older than Window,
// the longest span.
func (l *Limiter) pruneLocked(now time.Time) {
	l.entries = slices.DeleteFunc(l.entries, func(e *entry) bool { return !now.Before(e.at.Add(Window)) })
}

func inWindow(ts []time.Time, now time.Time, d time.Duration) []time.Time {
	i := 0
	for i < len(ts) && !now.Before(ts[i].Add(d)) {
		i++
	}
	return ts[i:]
}
