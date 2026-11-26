package homelab

import "time"

// The walk's outcomes.
const (
	OutcomeComplete   = "complete"
	OutcomeIncomplete = "incomplete"
	OutcomeFailed     = "failed"
)

// The reasons the walk gives itself.
const (
	ReasonSnapshotChanged = "snapshot-changed"
	ReasonPageIncomplete  = "page-incomplete"
	ReasonCursorRepeated  = "cursor-repeated"
	ReasonDeadline        = "deadline"
	ReasonBadStatus       = "bad-status"
	ReasonUnknownReason   = "unknown-reason"
	ReasonUnsigned        = "unsigned"
	ReasonBadResponse     = "bad-response"
	ReasonRedirect        = "redirect"
	ReasonTimeout         = "timeout"
)

// MaxWalkRestarts is how often cursor-expired restarts a walk.
const MaxWalkRestarts = 2

// MaxWalkPages bounds one attempt's pages.
const MaxWalkPages = 256

// handlerStatus is each handler code's HTTP status.
var handlerStatus = map[string]int{"not-found": 404, "gone": 404, "not-linked": 404, "cursor-expired": 409, "bad-query": 400}

// PairingAnswers are the pairing spec's answers on a view route; each
// fails a walk with its own code, whatever its status.
var PairingAnswers = map[string]bool{"rotated-away": true, "revoked": true, "time": true, "starting": true, "replay": true,
	"busy": true, "frozen": true, "dormant": true, "replaced": true, "re-pair": true, "address": true, "epoch": true,
	"no-grant": true, "backwards": true}

// Answer is one answer a walk receives.
type Answer struct {
	Deadline  bool    // the walk's deadline had passed by this answer
	Transport string  // a failed exchange: unsigned, bad-response, redirect or timeout
	Reason    string  // the signed reason code; "" is a view page
	Status    int     // the signed status; 0 means the row's status (200 for a page)
	Refusal   Refusal // the page's own refusal ("" for none)
	Page      *Doc    // the decoded page (for a page the reader read)
	// Bytes, Snapshot, Complete, Next and Counts describe the page when
	// Page is nil (the paging cases' summaries).
	Bytes    int
	Snapshot string
	Complete bool
	Next     string
	Counts   map[string]int
}

// Walk is a reader's walk over one answer's pages.
type Walk struct {
	View     string
	Limits   Limits
	Restarts int
	Outcome  string // "" while the walk runs
	Reason   string
	// Delivered are the pages of the walk's last attempt that it
	// delivers (decoded pages only).
	Delivered []*Doc

	attempt struct {
		bytes    int
		counts   map[string]int
		pages    int
		snapshot string
		cursors  map[string]bool
		complete bool
		first    *Doc
	}
}

// NewWalk starts a walk of a view under limits (zero fields take the
// view's defaults).
func NewWalk(view string, l Limits) *Walk {
	w := &Walk{View: view, Limits: DecodeOptions{View: view, Limits: l}.limits()}
	w.reset()
	return w
}

func (w *Walk) reset() {
	w.attempt.bytes, w.attempt.pages, w.attempt.snapshot = 0, 0, ""
	w.attempt.counts = map[string]int{}
	w.attempt.cursors = map[string]bool{}
	w.attempt.complete = true
	w.attempt.first = nil
	w.Delivered = nil
}

func (w *Walk) end(outcome, reason string) bool {
	w.Outcome, w.Reason = outcome, reason
	if outcome == OutcomeFailed {
		w.Delivered = nil
	}
	return true
}

// pageCap is the attempt's page cap: the summed byte cap over 1,024,
// never above 256.
func (w *Walk) pageCap() int {
	n := w.Limits.MaxBytes / 1024
	if n > MaxWalkPages {
		n = MaxWalkPages
	}
	return n
}

// Add takes the next answer and reports whether the walk has ended.
func (w *Walk) Add(a Answer) bool {
	if w.Outcome != "" {
		return true
	}
	if a.Deadline {
		return w.end(OutcomeFailed, ReasonDeadline)
	}
	if a.Transport != "" {
		switch a.Transport {
		case ReasonUnsigned, ReasonRedirect, ReasonTimeout:
			return w.end(OutcomeFailed, a.Transport)
		}
		return w.end(OutcomeFailed, ReasonBadResponse)
	}
	if a.Reason != "" {
		if !reName.MatchString(a.Reason) {
			return w.end(OutcomeFailed, ReasonBadResponse)
		}
		if PairingAnswers[a.Reason] {
			return w.end(OutcomeFailed, a.Reason)
		}
		row, ok := handlerStatus[a.Reason]
		if !ok {
			return w.end(OutcomeFailed, ReasonUnknownReason)
		}
		if a.Status != 0 && a.Status != row {
			return w.end(OutcomeFailed, ReasonBadStatus)
		}
		if a.Reason == "cursor-expired" {
			if w.Restarts >= MaxWalkRestarts {
				return w.end(OutcomeFailed, "cursor-expired")
			}
			w.Restarts++
			w.reset()
			return false
		}
		return w.end(OutcomeFailed, a.Reason)
	}
	if a.Status != 0 && a.Status != 200 {
		return w.end(OutcomeFailed, ReasonBadStatus)
	}
	if a.Refusal != "" {
		return w.end(OutcomeFailed, string(a.Refusal))
	}
	bytes, snap, complete, next, counts := a.Bytes, a.Snapshot, a.Complete, a.Next, a.Counts
	if a.Page != nil {
		snap, complete, next = a.Page.Snapshot, a.Page.Complete, a.Page.Next
		counts = map[string]int{viewArrayKey(w.View): a.Page.Elements}
		if a.Page.View == "graph" {
			counts = map[string]int{"entities": len(a.Page.raw.entities), "edges": len(a.Page.raw.edges)}
		}
	}
	if bytes > w.Limits.MaxPageBytes {
		return w.end(OutcomeFailed, string(RefuseTooLarge))
	}
	w.attempt.bytes += bytes
	if w.attempt.bytes > w.Limits.MaxBytes {
		return w.end(OutcomeFailed, string(RefuseTooLarge))
	}
	for k, n := range counts {
		w.attempt.counts[k] += n
	}
	c := w.attempt.counts
	if c["entities"] > w.Limits.MaxEntities || c["edges"] > w.Limits.MaxEdges || c["items"] > w.Limits.MaxItems || c["events"] > w.Limits.MaxEvents {
		return w.end(OutcomeFailed, string(RefuseTooMany))
	}
	w.attempt.pages++
	if w.attempt.pages > w.pageCap() {
		return w.end(OutcomeFailed, string(RefuseTooMany))
	}
	if w.attempt.snapshot == "" {
		w.attempt.snapshot = snap
	} else if snap != w.attempt.snapshot {
		return w.end(OutcomeIncomplete, ReasonSnapshotChanged)
	}
	if a.Page != nil {
		if w.attempt.first != nil && !sameBodyMembers(w.attempt.first, a.Page) {
			return w.end(OutcomeFailed, string(RefuseBadHeader))
		}
		if w.attempt.first == nil {
			w.attempt.first = a.Page
		}
		w.Delivered = append(w.Delivered, a.Page)
	}
	if !complete {
		w.attempt.complete = false
	}
	if next == "" {
		if w.attempt.complete {
			return w.end(OutcomeComplete, "")
		}
		return w.end(OutcomeIncomplete, ReasonPageIncomplete)
	}
	if w.attempt.cursors[next] {
		return w.end(OutcomeFailed, ReasonCursorRepeated)
	}
	w.attempt.cursors[next] = true
	return false
}

func viewArrayKey(view string) string {
	switch view {
	case "events":
		return "events"
	case "graph":
		return "entities"
	}
	return "items"
}

// sameBodyMembers compares the non-array top-level body members of two
// pages as read: an absent optional member reads as its default, mode by
// its reading, counts by its required members.
func sameBodyMembers(a, b *Doc) bool {
	if a.View == "events" {
		return a.Truncated == b.Truncated
	}
	keys := map[string]bool{}
	for k := range a.Body {
		keys[k] = true
	}
	for k := range b.Body {
		keys[k] = true
	}
	for k := range keys {
		switch k {
		case "entities", "edges", "events", "items":
			continue
		}
		if !sameMember(k, a.Body[k], b.Body[k]) {
			return false
		}
	}
	return true
}

func sameMember(k string, x, y Value) bool {
	switch k {
	case "mode":
		rx, _ := ReadEnum("mode", x.S)
		ry, _ := ReadEnum("mode", y.S)
		if x.K == Null {
			rx = ""
		}
		if y.K == Null {
			ry = ""
		}
		return rx == ry
	case "incomplete":
		return (x.K == Bool && x.B) == (y.K == Bool && y.B)
	case "withheld":
		return x.N == y.N
	case "truncated":
		return x.B == y.B
	case "counts":
		for _, m := range []string{"needs_unlinked", "needed_by_unlinked", "stop", "cutoff", "degrade", "unknown"} {
			cx, _ := x.Present(m)
			cy, _ := y.Present(m)
			if cx.N != cy.N || cx.K != cy.K {
				return false
			}
		}
		return true
	}
	return x.K == y.K && x.S == y.S
}

// Floor is a reader's version floor for one (pair, bundle).
type Floor struct {
	floor, pending uint64
}

// NewFloor starts at version 1 with nothing pending.
func NewFloor() *Floor { return &Floor{floor: 1} }

// Post records the reader's signed POST bundles carrying name=n: it
// replaces the pending one; one at or below the floor leaves nothing
// pending.
func (f *Floor) Post(n uint64) {
	if n <= f.floor {
		f.pending = 0
		return
	}
	f.pending = n
}

// Page reports whether a page with view_v k is read, and moves the floor
// to the pending version once a page reaches it.
func (f *Floor) Page(k uint64) bool {
	if k < f.floor {
		return false
	}
	if f.pending != 0 && k >= f.pending {
		f.floor, f.pending = f.pending, 0
	}
	return true
}

// Value gives the floor.
func (f *Floor) Value() uint64 { return f.floor }

// AheadBound is how far ahead of a reader's fetch start a provider time
// may stand before the reader uses the bound instead.
const AheadBound = 5 * time.Minute

// TimeUsed gives the time a reader's decisions use for a provider time:
// at most the fetch start plus the bound; counted reports a time-ahead
// count. The reader still shows and passes on the time as received.
func TimeUsed(start, t time.Time) (used time.Time, counted bool) {
	if lim := start.Add(AheadBound); t.After(lim) {
		return lim, true
	}
	return t, false
}

// Resolved gives a walk's resolved document: the delivered pages joined
// and checked across objects once, with the first delivered page's
// header, no next, and complete as the walk ended. nil for a failed walk.
func (w *Walk) Resolved() *Doc {
	if w.Outcome == "" || w.Outcome == OutcomeFailed || len(w.Delivered) == 0 {
		return nil
	}
	d := Resolve(w.Delivered, w.View)
	d.Next = ""
	d.Complete = w.Outcome == OutcomeComplete
	return d
}
