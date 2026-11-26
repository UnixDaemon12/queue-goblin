// Package views serves Queue Goblin's homelab/1 views (the contract's
// rev 1, vector set 11): graph and events, built from what the latest look
// already read, never from a call of their own. It holds the answers and
// pages them; the provider (internal/suite/provider) runs every pairing
// check first and calls Serve only for an active pair holding the view's
// grant, so nothing here decides who may read.
//
// What it serves and never serves:
//   - graph: one service entity per configured app and download client,
//     a depends-on edge from each app to each client it sends to, and
//     each one's host and port as identity claims. Never an indexer or
//     tracker (no kind carries one), a key, a title, a path or a name.
//   - events: problems the look found, as fixed codes (connectivity.*,
//     auth.*, stuck.*, capacity.*), each with the app it concerns and the
//     entity ID graph uses. Never a title, release name, path, indexer or
//     free text.
//   - placement is not offered: Queue Goblin would read it from Map
//     Goblin, and that reader moved to 1.1.
//
// Snapshots and cursors carry no readable data: a snapshot is a MAC over
// the pair, the view, the position (events) and the answer, never the
// query, so an unchanged answer keeps its snapshot whatever since was
// sent; a cursor is the snapshot reference, a page number and a MAC,
// under a key kept apart from the ID key. A cursor whose snapshot is no
// longer the answer, or whose MAC fails, gets cursor-expired, and the
// reader starts again.
//
// Answers outside the contract's handler codes: a graph that cannot be
// served whole (over 4 MiB summed or 256 pages, or failing its own
// self-test at Observe), a grant at a view_v other than ViewV, and a
// clock or encode failure all answer 503 with an empty reason. A reader's
// walk fails them closed as bad-status (homelab.ReasonBadStatus), never as
// a page. None is reachable with a real *arr stack: the graph caps need
// thousands of configured services, and Grant offers only ViewV.
package views

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/homelab"
)

// The views, their bundles and their routes. Each bundle carries the one
// view of its name, at view_v 1.
const (
	Graph     = "graph"
	Events    = "events"
	Placement = "placement" // never offered (moved to 1.1)

	PathGraph     = "/api/suite/v1/graph"
	PathEvents    = "/api/suite/v1/events"
	PathPlacement = "/api/suite/v1/placement" // no route: the guard's unknown path

	// ViewV is the one view version this release writes.
	ViewV = 1
	// Tool is the header's tool member: the suite wire name, pinned by the
	// pairing spec and its vectors, so it stays the rev-1 name after the
	// rename (homelab.WireName).
	Tool = homelab.WireName
)

// The handler codes this provider answers (the homelab/1 contract, "Handler
// reason codes"). Placement's absence is the guard's unknown path, never
// a code here.
const (
	ReasonCursorExpired = "cursor-expired"
	ReasonBadQuery      = "bad-query"
)

// Config is what New takes.
type Config struct {
	// Secret is the per-install secret (at least 32 bytes) the view IDs and
	// the snapshot and cursor MACs are derived from, each under its own
	// label. It must persist, or every entity ID changes at restart. It
	// prints as a placeholder (hidden.Text).
	Secret hidden.Text
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// ResolutionWindow is how long a resolved event is served; 0, or less
	// than 24 hours, is 24 hours (the contract's floor).
	ResolutionWindow time.Duration
	// GraphPageBytes is the most one graph page body holds; 0 is
	// DefaultGraphPageBytes. Below MinGraphPageBytes it is raised to it.
	GraphPageBytes int
	// Withheld, when set, is told once each time the graph starts being
	// withheld (answered 503), with the fixed reason word (WithheldOverCap
	// or WithheldSelfTest), and again only after it was served in between
	// or the reason changed. Observe calls it after releasing its lock, on
	// Observe's goroutine. It carries no part of the graph.
	Withheld func(reason string)
}

// Why the graph is withheld: fixed words, safe for the journal (H28).
const (
	WithheldOverCap  = "over-cap"  // over 4 MiB summed or 256 pages
	WithheldSelfTest = "self-test" // the answer does not read back whole
)

// String gives "views.Config": it prints as its name only.
func (Config) String() string { return "views.Config" }

// GoString gives "views.Config".
func (c Config) GoString() string { return c.String() }

// Format gives "views.Config" for every verb and flag.
func (c Config) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives "views.Config" in log/slog.
func (c Config) LogValue() slog.Value { return slog.StringValue(c.String()) }

// The page sizes. Every graph page but the last is at least 16,384 bytes
// (the contract's fill rule, so a walk meets the summed cap before the
// page cap), and no page is above the page ceiling.
const (
	DefaultGraphPageBytes = 256 << 10
	MinGraphPageBytes     = 32 << 10
	graphFill             = 16384
	maxGraphBytes         = 4 << 20 // graph.bytes, summed over a walk
	maxHeldEvents         = 2000
	maxProblems           = 512
	maxSincePerPair       = 64
	maxSincePairs         = 256
)

// Server holds the views' answers. It is safe for concurrent use.
type Server struct {
	mu          sync.Mutex
	now         func() time.Time
	ids         *homelab.IDKey
	mac         []byte // the snapshot and cursor key, apart from the ID key
	incarnation string
	window      time.Duration
	pageBytes   int
	graphCap    int // graph.bytes (maxGraphBytes); a field so a test can lower it
	withheld    func(reason string)

	observed bool
	// graph
	hist      []homelab.SourceEvent
	last      *homelab.Result // the last complete look's result
	graphDoc  graphAnswer
	graphNote string // why the graph cannot be served: a Withheld word, "" when it can
	// events
	rec       recorder
	evDone    bool // the latest look was complete for events
	since     map[string]*sinceMap
	sinceTick uint64
}

// graphAnswer is the graph answer every pair reads, paged once.
type graphAnswer struct {
	complete bool
	pages    []graphPage
	sum      [32]byte
}

type graphPage struct {
	ents  []homelab.Entity
	edges []homelab.Edge
}

// ErrSecret is a secret under 32 bytes.
var ErrSecret = errors.New("views: the secret needs at least 256 bits")

// New makes a Server. Before the first Observe both views answer with
// complete false and nothing in them.
func New(cfg Config) (*Server, error) {
	secret := []byte(cfg.Secret.Value())
	defer clear(secret)
	if len(secret) < 32 {
		return nil, ErrSecret
	}
	sub := func(label string) []byte {
		m := hmac.New(sha256.New, secret)
		m.Write([]byte(label))
		return m.Sum(nil)
	}
	idSecret := sub("queue-goblin homelab-1 id-key v1")
	ids, err := homelab.NewIDKey(idSecret)
	clear(idSecret)
	if err != nil {
		return nil, err
	}
	var inc [16]byte
	_, _ = rand.Read(inc[:]) // fresh at every start: every start counts as a restore for event IDs
	s := &Server{now: cfg.Now, ids: ids, mac: sub("queue-goblin homelab-1 cursor-key v1"), incarnation: hex.EncodeToString(inc[:]),
		window: cfg.ResolutionWindow, pageBytes: cfg.GraphPageBytes, since: map[string]*sinceMap{},
		graphCap: maxGraphBytes, withheld: cfg.Withheld}
	if s.now == nil {
		s.now = time.Now
	}
	if s.window < 24*time.Hour {
		s.window = 24 * time.Hour
	}
	if s.pageBytes == 0 {
		s.pageBytes = DefaultGraphPageBytes
	}
	if s.pageBytes < MinGraphPageBytes {
		s.pageBytes = MinGraphPageBytes
	}
	if s.pageBytes > homelab.MaxPageBytes-4096 {
		s.pageBytes = homelab.MaxPageBytes - 4096
	}
	s.graphDoc = graphAnswer{pages: []graphPage{{}}}
	return s, nil
}

// String hides the keys.
func (*Server) String() string { return "views.Server" }

// GoString hides the keys.
func (s *Server) GoString() string { return s.String() }

// Format gives "views.Server" for every verb and flag.
func (s *Server) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue gives "views.Server" in log/slog.
func (s *Server) LogValue() slog.Value { return slog.StringValue(s.String()) }

// EntityID is the entity ID graph and events give the thing with this
// native key ("app/<ref>" or "client/<ref>").
func (s *Server) EntityID(native string) string { return s.ids.Entity("service", native) }

// Answer is what Serve returns: a status, a reason code and the plaintext
// body the provider seals.
type Answer struct {
	Status int
	Reason string
	Body   []byte
}

var tokenRE = regexp.MustCompile(`\A[A-Za-z0-9_-]{1,64}\z`)

// query is a view request's parsed query.
type query struct {
	cursor, since string
	rest          string // the canonical query minus cursor
}

// parseQuery reads a canonical query (the guard and the pairing kit made
// it canonical): only the keys the view defines, each once, each value in
// the token grammar; anything else is bad-query.
func parseQuery(view, raw string) (query, bool) {
	var q query
	if raw == "" {
		return q, true
	}
	var keep []string
	seen := map[string]bool{}
	for _, kv := range strings.Split(raw, "&") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || seen[k] || !tokenRE.MatchString(v) {
			return q, false
		}
		seen[k] = true
		switch {
		case k == "cursor":
			q.cursor = v
		case k == "since" && view == Events:
			q.since = v
			keep = append(keep, kv)
		default:
			return q, false
		}
	}
	q.rest = strings.Join(keep, "&")
	return q, true
}

// Serve answers one view request for a pair (its 26-character form) that
// holds the view's grant at grantV. A 503 it gives carries no reason
// code; see the package comment for when, and how a reader takes it. The provider calls it with its own
// lock held, after every pairing check; it reads only what Observe built.
func (s *Server) Serve(view, pair string, grantV uint64, rawQuery string, body []byte) Answer {
	if view != Graph && view != Events {
		return Answer{Status: http.StatusNotFound}
	}
	if grantV != ViewV {
		// A provider writes exactly the granted view_v; this release
		// offers only 1, so another grant cannot be served.
		return Answer{Status: http.StatusServiceUnavailable}
	}
	if len(body) != 0 {
		return Answer{Status: http.StatusBadRequest, Reason: ReasonBadQuery} // no view accepts data
	}
	q, ok := parseQuery(view, rawQuery)
	if !ok {
		return Answer{Status: http.StatusBadRequest, Reason: ReasonBadQuery}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	generated, err := homelab.FormatTime(now)
	if err != nil {
		return Answer{Status: http.StatusServiceUnavailable}
	}
	if view == Graph {
		return s.serveGraph(pair, q, generated)
	}
	return s.serveEvents(pair, q, generated, now)
}

func (s *Server) serveGraph(pair string, q query, generated string) Answer {
	if s.graphNote != "" {
		return Answer{Status: http.StatusServiceUnavailable}
	}
	a := s.graphDoc
	snap := s.snapshot(pair, Graph, "", a.sum)
	page, ok := s.pageOf(pair, Graph, q, snap, len(a.pages))
	if !ok {
		return Answer{Status: http.StatusConflict, Reason: ReasonCursorExpired}
	}
	head := homelab.Head{View: Graph, ViewV: ViewV, Tool: Tool, Generated: generated, Snapshot: encodeToken(snap[:]), Complete: a.complete}
	if page+1 < len(a.pages) {
		head.Next = s.cursor(pair, Graph, q.rest, snap, page+1)
	}
	p := a.pages[page]
	b, err := homelab.EncodeGraphPage(homelab.GraphPage{Head: head, Entities: p.ents, Edges: p.edges}) // self-tested whole at Observe
	if err != nil {
		return Answer{Status: http.StatusServiceUnavailable}
	}
	return Answer{Status: http.StatusOK, Body: b}
}

// snapshot is the answer's snapshot: a MAC over the pair, the view, its
// version, the position (events) and the answer's digest. Two pairs never
// share one, and it changes only when the pair's answer or position does
// (the contract's "Snapshot privacy and stability"). The query is left
// out on purpose: in events a since value shows only through the position
// and the served answer, so binding it would mint a new snapshot on every
// unchanged poll that sends since. The cursor MAC still binds the query.
func (s *Server) snapshot(pair, view, position string, digest [32]byte) [16]byte {
	m := hmac.New(sha256.New, s.mac)
	m.Write(frame("queue-goblin homelab-1 snapshot v2", pair, view, "1", position, string(digest[:])))
	var out [16]byte
	copy(out[:], m.Sum(nil))
	return out
}

// cursor is the next page's cursor: the snapshot reference, the page
// number (the only clear part) and a 128-bit MAC over the pair, the view,
// its version, the snapshot, the page and the query minus cursor. 36
// bytes: 48 characters of the token grammar.
func (s *Server) cursor(pair, view, rest string, snap [16]byte, page int) string {
	var raw [36]byte
	copy(raw[:16], snap[:])
	binary.BigEndian.PutUint32(raw[16:20], uint32(page))
	tag := s.cursorMAC(pair, view, rest, raw[:20])
	copy(raw[20:], tag[:])
	return encodeToken(raw[:])
}

func (s *Server) cursorMAC(pair, view, rest string, head []byte) [16]byte {
	m := hmac.New(sha256.New, s.mac)
	m.Write(frame("queue-goblin homelab-1 cursor v1", pair, view, "1", rest, string(head)))
	var out [16]byte
	copy(out[:], m.Sum(nil))
	return out
}

// pageOf is the page a request asks for: 0 without a cursor; a cursor's
// page when its MAC verifies (constant time), its snapshot is the current
// answer's and the page exists. Anything else is cursor-expired.
func (s *Server) pageOf(pair, view string, q query, snap [16]byte, pages int) (int, bool) {
	if q.cursor == "" {
		return 0, true
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(q.cursor)
	if err != nil || len(raw) != 36 {
		return 0, false
	}
	want := s.cursorMAC(pair, view, q.rest, raw[:20])
	if !hmac.Equal(want[:], raw[20:]) || !hmac.Equal(raw[:16], snap[:]) {
		return 0, false
	}
	page := int(binary.BigEndian.Uint32(raw[16:20]))
	if page < 1 || page >= pages {
		return 0, false
	}
	return page, true
}

func encodeToken(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// frame is pairing spec 3.1's framing: a 4-byte big-endian length before
// the label and before each field.
func frame(label string, fields ...string) []byte {
	var out []byte
	put := func(s string) {
		out = binary.BigEndian.AppendUint32(out, uint32(len(s)))
		out = append(out, s...)
	}
	put(label)
	for _, f := range fields {
		put(f)
	}
	return out
}
