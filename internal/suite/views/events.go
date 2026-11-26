package views

import (
	"crypto/sha256"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/suite/homelab"
)

// The events view's caps (the homelab/1 contract's window rule): at most 500
// events and 256 KiB of page documents, headers included. One page always
// holds them (the page ceiling is 1 MiB), so this view never pages.
const (
	maxEvents       = 500
	maxEventsBytes  = 262144
	eventsHeadBytes = 512 // a page's bytes besides its events, at its longest
)

// recorder keeps the events: one per problem key, from open to resolved
// (and a reopen while the resolution is still held), in recording order.
// Recording order is its own counter, never a clock. Event IDs are minted
// from this process's incarnation, so no ID is reused after a restart or
// a restore.
type recorder struct {
	byID map[string]*heldEvent
	seq  uint64 // the last recording position used
	idN  uint64 // the last event number minted
	// floor is the oldest position a since is still recognised at: every
	// resolution at or after it is still held. Trimming a resolution moves
	// it past that resolution.
	floor uint64
}

type heldEvent struct {
	owner    string
	ev       homelab.Event
	seq      uint64
	recorded time.Time
}

// observe records one look's problems: a new problem (or one whose
// resolution is still held) opens, at a new position; an open one keeps
// its ID and position and takes the look's severity and count; an open
// one the look no longer shows resolves at a new position, but only when
// the look read its owner. Resolutions older than the resolution window
// are trimmed.
func (r *recorder) observe(s *Server, in Input) {
	if r.byID == nil {
		r.byID = map[string]*heldEvent{}
	}
	at, err := homelab.FormatTime(in.Taken)
	if err != nil {
		at, _ = homelab.FormatTime(s.now())
	}
	cur := map[string]Problem{}
	var keys []string
	for _, p := range in.Problems {
		if p.ID == "" || len(cur) >= maxProblems {
			continue
		}
		if _, dup := cur[p.ID]; dup {
			continue
		}
		cur[p.ID] = p
		keys = append(keys, p.ID)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := cur[k]
		h := r.byID[k]
		if h != nil && h.ev.State != "resolved" {
			h.owner = p.Owner
			h.ev = s.event(p, h.ev.ID, "open", h.ev.Time)
			continue
		}
		id := ""
		if h != nil {
			id = h.ev.ID // a reopen keeps the event's ID
		} else {
			r.idN++
			id = s.ids.Event(s.incarnation, r.idN)
		}
		r.seq++
		r.byID[k] = &heldEvent{owner: p.Owner, ev: s.event(p, id, "open", at), seq: r.seq, recorded: in.Taken}
	}
	var open []string
	for k, h := range r.byID {
		if h.ev.State != "resolved" {
			if _, still := cur[k]; !still && (h.owner == "" || in.Read[h.owner]) {
				open = append(open, k)
			}
		}
	}
	sort.Slice(open, func(i, j int) bool { return r.byID[open[i]].seq < r.byID[open[j]].seq })
	for _, k := range open {
		h := r.byID[k]
		r.seq++
		h.ev.State, h.ev.Time, h.seq, h.recorded = "resolved", at, r.seq, in.Taken
	}
	r.trim(s.now(), s.window)
}

// trim drops resolutions older than the window, then, over the held cap,
// the oldest resolutions; open events are never dropped (a look shows at
// most maxProblems).
func (r *recorder) trim(now time.Time, window time.Duration) {
	var res []string
	for k, h := range r.byID {
		if h.ev.State != "resolved" {
			continue
		}
		if now.Sub(h.recorded) > window {
			r.drop(k)
			continue
		}
		res = append(res, k)
	}
	if len(r.byID) <= maxHeldEvents {
		return
	}
	sort.Slice(res, func(i, j int) bool { return r.byID[res[i]].seq < r.byID[res[j]].seq })
	for _, k := range res {
		if len(r.byID) <= maxHeldEvents {
			break
		}
		r.drop(k)
	}
}

func (r *recorder) drop(k string) {
	if h := r.byID[k]; h != nil && h.seq+1 > r.floor {
		r.floor = h.seq + 1
	}
	delete(r.byID, k)
}

// event builds the wire event for a problem: fixed values only.
func (s *Server) event(p Problem, id, state, at string) homelab.Event {
	e := homelab.Event{ID: id, Tool: Tool, Type: p.Type, State: state, Severity: p.Severity, CodeName: p.CodeName, Time: at}
	if p.Entity != "" {
		e.Entity = s.ids.Entity("service", p.Entity)
	}
	if p.App != "" {
		e.App, _ = homelab.ReadApp(p.App)
	}
	if p.Items > 0 {
		e.Counts = map[string]uint64{"items": min(p.Items, 1<<53-1)}
	}
	return e
}

// held lists the held events in recording order, sized for the window.
func (r *recorder) held() []homelab.Held {
	out := make([]homelab.Held, 0, len(r.byID))
	for _, h := range r.byID {
		out = append(out, homelab.Held{Event: h.ev, Seq: h.seq, Recorded: h.recorded, Bytes: homelab.EventBytes(h.ev)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

func (s *Server) serveEvents(pair string, q query, generated string, now time.Time) Answer {
	opts := homelab.WindowOptions{Now: now, ResolutionWindow: s.window, MaxEvents: maxEvents, MaxBytes: maxEventsBytes,
		PageOverhead: eventsHeadBytes, Partial: !s.observed || !s.evDone}
	if q.since != "" {
		if pos, ok := s.sinceAt(pair, q.since); ok {
			opts.Since, opts.HasSince = pos, true
		} // a since this writer does not recognise is served as if absent
	}
	w := homelab.EventsWindow(s.rec.held(), opts)
	position := s.rec.seq + 1 // after every event recorded so far
	if !w.End {
		position = w.StandsAt // the oldest resolution the caps cut
	}
	events := make([]homelab.Event, 0, len(w.Served))
	h := sha256.New()
	h.Write([]byte{boolByte(w.Complete)})
	h.Write([]byte(strconv.Itoa(w.Truncated)))
	for _, e := range w.Served {
		events = append(events, e.Event)
		writeDigest(h, homelab.EncodeEvent(e.Event))
	}
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	pos := strconv.FormatUint(position, 10)
	snap := s.snapshot(pair, Events, pos, digest)
	if _, ok := s.pageOf(pair, Events, q, snap, 1); !ok {
		return Answer{Status: http.StatusConflict, Reason: ReasonCursorExpired}
	}
	token := encodeToken(snap[:])
	head := homelab.Head{View: Events, ViewV: ViewV, Tool: Tool, Generated: generated, Snapshot: token, Complete: w.Complete}
	b, err := homelab.WriteEvents(homelab.EventsPage{Head: head, Events: events, Truncated: uint64(w.Truncated)}, nil)
	if err != nil {
		return Answer{Status: http.StatusServiceUnavailable}
	}
	s.remember(pair, token, position)
	return Answer{Status: http.StatusOK, Body: b}
}

func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}

// sinceMap is one pair's snapshot-to-position map, newest last, bounded.
type sinceMap struct {
	order []string
	pos   map[string]uint64
	used  uint64 // when the pair last added one, for the pair bound
}

// remember keeps the position a served snapshot stands for, for that
// pair's later since. At most maxSincePerPair per pair and maxSincePairs
// pairs are kept; a since that was dropped is served as if absent.
func (s *Server) remember(pair, token string, position uint64) {
	m := s.since[pair]
	if m == nil {
		if len(s.since) >= maxSincePairs {
			oldest, at := "", ^uint64(0)
			for p, x := range s.since {
				if x.used < at {
					oldest, at = p, x.used
				}
			}
			delete(s.since, oldest)
		}
		m = &sinceMap{pos: map[string]uint64{}}
		s.since[pair] = m
	}
	s.sinceTick++
	m.used = s.sinceTick
	if _, ok := m.pos[token]; ok {
		return
	}
	m.pos[token] = position
	m.order = append(m.order, token)
	if len(m.order) > maxSincePerPair {
		delete(m.pos, m.order[0])
		m.order = m.order[1:]
	}
}

// sinceAt is the position a pair's since stands for, while this writer
// still holds every resolution and once-event at or after it.
func (s *Server) sinceAt(pair, token string) (uint64, bool) {
	m := s.since[pair]
	if m == nil {
		return 0, false
	}
	p, ok := m.pos[token]
	if !ok || p < s.rec.floor {
		return 0, false
	}
	return p, true
}
