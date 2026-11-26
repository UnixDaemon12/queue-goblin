package views

import (
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/suite/homelab"
)

// Input is one look as the views take it: built from the snapshot the
// look published and the configured addresses, with no call of its own.
type Input struct {
	// Taken is when the look started: graph's seen and the events' time.
	Taken time.Time
	// Complete says every source behind the views was read in this look:
	// the graph's edges and the problems they could show. A look that
	// could not read an app's settings is incomplete.
	Complete bool
	// Read are the owners (Problem.Owner) whose own reads this look made,
	// so their problems can resolve; a problem whose owner was not read
	// stays open.
	Read map[string]bool
	// Apps are the configured apps, each with the clients it sends to.
	Apps []homelab.AppSetting
	// Clients are the download clients Queue Goblin watches itself.
	Clients []homelab.ClientSetting
	// Problems are what the look found wrong.
	Problems []Problem
}

// Problem is one thing wrong, as the events view carries it. Every field
// that reaches the wire is a fixed value; ID and Owner never do.
type Problem struct {
	ID       string // stable while the problem lasts; internal, never written
	Owner    string // the app whose read showed it ("" for Queue Goblin's own checks, always read)
	Type     string // problem, change, source or security
	CodeName string // <family>.<detail>, from this file's fixed list
	Severity homelab.Status
	Entity   string // the native key of the entity it concerns ("app/<ref>", "client/<ref>"), "" for tool-wide
	App      string // the app it concerns, a vocabulary value ("" for none)
	Items    uint64 // the count under "items", 0 for none
}

// The fixed codes the events view writes.
const (
	CodeUnreachable    = "connectivity.unreachable"
	CodeBadKey         = "auth.bad-key"
	CodeToProwlarr     = "connectivity.prowlarr"
	CodeProwlarrBadKey = "auth.prowlarr"
	CodeAppSync        = "connectivity.app-sync"
	CodeToClients      = "connectivity.download-client"
	CodeStuck          = "stuck.downloads"
	CodeFilling        = "capacity.filling"
)

// Observe takes a published look: it rebuilds the graph answer and
// records the events. It makes no call and keeps nothing from the look but
// what the views carry.
//
// H28: when the graph starts being withheld, Config.Withheld is told once
// with the reason word, after the lock is released.
func (s *Server) Observe(in Input) {
	if note := s.observe(in); note != "" && s.withheld != nil {
		s.withheld(note)
	}
}

// observe is Observe under the lock; it returns the graph's withheld
// reason when it is new (the graph was served before, or withheld for
// another reason), "" otherwise.
func (s *Server) observe(in Input) (newNote string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observed = true
	seen, err := homelab.FormatTime(in.Taken)
	if err != nil {
		seen, _ = homelab.FormatTime(s.now())
	}
	res, err := homelab.AppsResultWith(s.ids, in.Apps, in.Clients, seen)
	complete := in.Complete && err == nil
	if complete {
		s.hist, s.last = appendHist(s.hist, homelab.FetchComplete), res
	} else {
		s.hist = appendHist(s.hist, homelab.FetchIncomplete)
	}
	last := s.last
	if last == nil {
		last = res // before the first complete look: sent stale, complete false
	}
	if last == nil {
		last = &homelab.Result{}
	}
	nowText, err := homelab.FormatTime(s.now())
	if err != nil {
		nowText = seen
	}
	sources := []homelab.Source{{History: s.hist, Last: last}}
	ents, edges := homelab.BuildGraph(sources, nowText)
	before := s.graphNote
	s.graphDoc, s.graphNote = s.pageGraph(ents, edges, homelab.GraphComplete(sources, &homelab.Doc{Entities: ents, Edges: edges}))
	s.evDone = in.Complete
	s.rec.observe(s, in)
	if s.graphNote != before {
		return s.graphNote
	}
	return ""
}

// appendHist keeps what Source.state reads: whether a complete fetch
// stands since the start, and the latest fetch. No restore happens inside
// one process (every start is one, and starts empty).
func appendHist(h []homelab.SourceEvent, ev homelab.SourceEvent) []homelab.SourceEvent {
	had := false
	for _, x := range h {
		had = had || x == homelab.FetchComplete
	}
	out := h[:0:0]
	if had && ev != homelab.FetchComplete {
		out = append(out, homelab.FetchComplete)
	}
	return append(out, ev)
}

// pageGraph cuts one graph answer into pages: entities first, then edges,
// so every edge lies on a page at or after both its ends; every page but
// the last holds at least 16,384 bytes of items, none more than the page
// size. A graph over graph.bytes (4 MiB) cannot be walked, so it is not
// served at all (a note, answered 503) rather than cut short.
func (s *Server) pageGraph(ents []homelab.Entity, edges []homelab.Edge, complete bool) (graphAnswer, string) {
	a := graphAnswer{complete: complete}
	h := sha256.New()
	if complete {
		h.Write([]byte{1})
	} else {
		h.Write([]byte{0})
	}
	var cur graphPage
	size, total := 0, 0
	flush := func() {
		a.pages = append(a.pages, cur)
		cur, size = graphPage{}, 0
	}
	room := s.pageBytes - graphHeadBytes
	for _, e := range ents {
		n := homelab.EntityBytes(e)
		if size >= graphFill && size+n > room {
			flush()
		}
		cur.ents = append(cur.ents, e)
		size += n
		total += n
		writeDigest(h, homelab.EncodeEntity(e))
	}
	for _, e := range edges {
		n := homelab.EdgeBytes(e)
		if size >= graphFill && size+n > room {
			flush()
		}
		cur.edges = append(cur.edges, e)
		size += n
		total += n
		writeDigest(h, homelab.EncodeEdge(e))
	}
	flush()
	copy(a.sum[:], h.Sum(nil))
	if total+len(a.pages)*graphHeadBytes > s.graphCap || len(a.pages) > homelab.MaxWalkPages {
		return graphAnswer{complete: false, pages: []graphPage{{}}}, WithheldOverCap
	}
	// The writer's self-test, over the whole answer at once (a page alone
	// fails it when its edges' ends are on earlier pages): an answer that
	// does not read back whole, or does not fit one page ceiling for the
	// test (over 4,000 services, far past any *arr stack), is not served.
	whole := homelab.GraphPage{Head: homelab.Head{View: Graph, ViewV: ViewV, Tool: Tool, Generated: "2026-01-01T00:00:00Z",
		Snapshot: "s", Complete: complete}, Entities: ents, Edges: edges}
	if _, err := homelab.WriteGraph(whole, nil); err != nil {
		return graphAnswer{complete: false, pages: []graphPage{{}}}, WithheldSelfTest
	}
	return a, ""
}

// graphHeadBytes bounds a graph page's bytes besides its items: the
// header at its longest (64-character snapshot and cursor tokens) and the
// two array members.
const graphHeadBytes = 512

// writeDigest adds one length-prefixed item to an answer's digest.
func writeDigest(h hash.Hash, b []byte) {
	h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(b))))
	h.Write(b)
}
