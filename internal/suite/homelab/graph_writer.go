package homelab

import (
	"errors"
	"sort"
)

// SourceEvent is what happened to a source behind a view, in order.
type SourceEvent string

// The source events. A restart is a start the writer has shown is not a
// restore; a writer that cannot show it feeds every start as a restore.
const (
	FetchComplete   SourceEvent = "complete"
	FetchIncomplete SourceEvent = "incomplete"
	FetchFailed     SourceEvent = "failed"
	SourceRestart   SourceEvent = "restart"
	SourceRestore   SourceEvent = "restore"
)

// Result is one source's last complete result as read.
type Result struct {
	Entities []Entity
	Edges    []Edge
}

// Source is one source of a view and what the writer knows of it.
type Source struct {
	// History is what happened to it since the install, in order.
	History []SourceEvent
	// Last is its last complete result (nil: none, or not known).
	Last *Result
	// Paused is a paused or disabled source: not behind the view, so it
	// never keeps complete at false, and it never covers another source's
	// entity.
	Paused bool
}

// state reads a source's history: the latest fetch since the last
// restore ("" for none) and whether a complete fetch since the last
// restore stands behind it. A restart ends nothing; a restore resets the
// source to unread until its next complete fetch.
func (s Source) state() (latest SourceEvent, hasComplete bool) {
	for _, ev := range s.History {
		switch ev {
		case FetchComplete:
			latest, hasComplete = ev, true
		case FetchIncomplete, FetchFailed:
			latest = ev
		case SourceRestore:
			latest, hasComplete = "", false
		}
	}
	return latest, hasComplete
}

// covers reports a source whose latest fetch was complete with no restore
// after it, behind the view.
func (s Source) covers() bool {
	latest, _ := s.state()
	return !s.Paused && latest == FetchComplete
}

func (r *Result) entity(id string) (Entity, bool) {
	if r == nil {
		return Entity{}, false
	}
	for _, e := range r.Entities {
		if e.ID == id {
			return e, true
		}
	}
	return Entity{}, false
}

// coveringFor gives the covering results' copies of an entity: from every
// source other than skip that covers and whose result carries it.
func coveringFor(sources []Source, skip int, id string) []Entity {
	var out []Entity
	for i, s := range sources {
		if i == skip || !s.covers() {
			continue
		}
		if e, ok := s.Last.entity(id); ok {
			out = append(out, e)
		}
	}
	return out
}

// latestTie picks a member's value among participants: the value of the
// latest seen, equal seen settled by the value that sorts first, byte by
// byte ("" for absent sorts first).
func latestTie(seen, vals []string) string {
	best := -1
	for i := range vals {
		switch {
		case best < 0, seen[i] > seen[best]:
			best = i
		case seen[i] == seen[best] && vals[i] < vals[best]:
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	return vals[best]
}

// Covered computes an entity sent live as covered, from the covering
// results only: the worst status (an absent one counting unknown), since
// from the results that explicitly carry that status, kind and each
// attribute from the latest seen (ties: the value that sorts first), seen
// the latest, and the claims the covering results carry.
func Covered(cov []Entity) Entity {
	if len(cov) == 0 {
		return Entity{}
	}
	out := Entity{ID: cov[0].ID, Status: StatusOK}
	var seens, kinds []string
	for _, e := range cov {
		out.Status = Worst(out.Status, e.Status)
		if e.StatusSet {
			out.StatusSet = true
		}
		if e.Seen > out.Seen {
			out.Seen = e.Seen
		}
		seens = append(seens, e.Seen)
		kinds = append(kinds, e.Kind)
	}
	out.Kind = latestTie(seens, kinds)
	var ss, sv []string
	for _, e := range cov {
		if e.StatusSet && e.Status == out.Status {
			ss = append(ss, e.Seen)
			sv = append(sv, e.Since)
		}
	}
	out.Since = latestTie(ss, sv)
	out.StatusSet = out.StatusSet && (out.Status != StatusUnknown || anyExplicit(cov, StatusUnknown))
	keys := map[string]bool{}
	for _, e := range cov {
		for k := range e.Attrs {
			keys[k] = true
		}
	}
	for k := range keys {
		var as, av []string
		for _, e := range cov {
			if v, ok := e.Attrs[k]; ok {
				as = append(as, e.Seen)
				av = append(av, v)
			}
		}
		if out.Attrs == nil {
			out.Attrs = map[string]string{}
		}
		out.Attrs[k] = latestTie(as, av)
	}
	seenClaim := map[Claim]bool{}
	for _, e := range cov {
		for _, c := range e.Claims {
			if !seenClaim[c] {
				seenClaim[c] = true
				out.Claims = append(out.Claims, c)
			}
		}
	}
	sort.Slice(out.Claims, func(i, j int) bool { return claimLess(out.Claims[i], out.Claims[j]) })
	return out
}

func anyExplicit(cov []Entity, s Status) bool {
	for _, e := range cov {
		if e.StatusSet && e.Status == s {
			return true
		}
	}
	return false
}

func claimLess(a, b Claim) bool {
	if a.T != b.T {
		return a.T < b.T
	}
	if a.V != b.V {
		return a.V < b.V
	}
	return a.Net < b.Net
}

// matchesCovered reports a live entity whose every member the covering
// results support.
func matchesCovered(sent, want Entity) bool {
	if sent.Kind != want.Kind || sent.Status != want.Status || sent.Since != want.Since || sent.Seen != want.Seen {
		return false
	}
	if len(sent.Attrs) != len(want.Attrs) {
		return false
	}
	for k, v := range sent.Attrs {
		if w, ok := want.Attrs[k]; !ok || w != v {
			return false
		}
	}
	have := map[Claim]bool{}
	for _, c := range want.Claims {
		have[c] = true
	}
	for _, c := range sent.Claims {
		if !have[c] {
			return false
		}
	}
	return true
}

// GraphComplete is the cold-start rule for one graph answer: true only
// when every source behind the view counts as read. A complete latest
// fetch counts. A failed or incomplete one counts only after a complete
// fetch since the last restore, and only while the answer still sends
// that complete result whole with its live items turned stale: every
// entity sent with stale_since, or sent live as covered with every member
// from the covering results only; every edge present with each of the
// result's evidence items on it sent stale.
//
// Where it is lenient, on purpose (the P4 review's low, documented
// rather than tightened):
//   - A source whose last complete result is not known apart (Last nil)
//     is held to the whole sent answer: every sent entity must then be
//     stale or covered. That is stricter, never looser, than holding it
//     to its own result.
//   - A live covered entity may carry fewer claims than the covering
//     results (a subset): every member it does carry comes "from the
//     covering results only", which is the rule; a claim left out only
//     weakens identity matching at the reader, never adds a fact.
//   - Evidence is matched by (scope, reason) on the edge, the identity a
//     reader keys it by; its seen and need are not compared.
//
// Call it over the whole answer, never one page of it: a multi-page
// answer passes nil sources to WriteGraph and sets Head.Complete from
// this function over every page's entities and edges together.
func GraphComplete(sources []Source, sent *Doc) bool {
	ents := map[string]Entity{}
	for _, e := range sent.Entities {
		ents[e.ID] = e
	}
	type key struct{ from, rel, to string }
	edges := map[key]Edge{}
	for _, e := range sent.Edges {
		edges[key{e.From, e.Rel, e.To}] = e
	}
	for i, s := range sources {
		if s.Paused {
			continue
		}
		latest, hasComplete := s.state()
		if latest == FetchComplete {
			continue
		}
		if latest == "" || !hasComplete {
			return false
		}
		res := s.Last
		if res == nil {
			// The result is not known apart: hold the whole answer to it.
			res = &Result{Entities: sent.Entities, Edges: sent.Edges}
		}
		for _, e := range res.Entities {
			got, ok := ents[e.ID]
			if !ok {
				return false
			}
			if got.Stale {
				continue
			}
			cov := coveringFor(sources, i, e.ID)
			if len(cov) == 0 || !matchesCovered(got, Covered(cov)) {
				return false
			}
		}
		for _, e := range res.Edges {
			got, ok := edges[key{e.From, e.Rel, e.To}]
			if !ok {
				return false
			}
			for _, x := range e.Evidence {
				found := false
				for _, y := range got.Evidence {
					if y.Scope == x.Scope && y.Reason == x.Reason {
						found = true
						if !y.Stale {
							return false
						}
					}
				}
				if !found {
					return false
				}
			}
		}
	}
	return true
}

// GraphPage is one graph answer a writer means to send.
type GraphPage struct {
	Head     Head // Complete is set by the cold-start rule when Sources are given
	Entities []Entity
	Edges    []Edge
}

// WriteGraph writes a graph page: complete by the cold-start rule over
// sources (when sources is nil, the header's Complete stands), every
// member in its one form, and then decodes its own output in self-test
// mode, refusing to return a page that fails it.
func WriteGraph(p GraphPage, sources []Source) ([]byte, error) {
	if sources != nil {
		p.Head.Complete = GraphComplete(sources, &Doc{Entities: p.Entities, Edges: p.Edges})
	}
	v := headerValue(p.Head)
	ea := make([]Value, 0, len(p.Entities))
	for _, e := range p.Entities {
		ea = append(ea, writeEntity(e))
	}
	ga := make([]Value, 0, len(p.Edges))
	for _, e := range p.Edges {
		ga = append(ga, writeEdge(e))
	}
	v = v.Add("entities", Arr(ea...)).Add("edges", Arr(ga...))
	b := Encode(v)
	if len(b) > MaxPageBytes {
		return nil, ErrPageTooLarge
	}
	if c := SelfTest(b, "graph"); c != "" {
		return nil, ErrSelfTest
	}
	return b, nil
}

// EncodeGraphPage writes one page of a multi-page graph answer: like
// WriteGraph with nil sources, but without the self-test, which a page
// alone cannot pass when an edge's ends lie on earlier pages (a reader
// joins the pages before its checks across objects). The caller
// self-tests the whole answer once with WriteGraph on a single page, as
// internal/suite/views does whenever the answer changes.
func EncodeGraphPage(p GraphPage) ([]byte, error) {
	v := headerValue(p.Head)
	ea := make([]Value, 0, len(p.Entities))
	for _, e := range p.Entities {
		ea = append(ea, writeEntity(e))
	}
	ga := make([]Value, 0, len(p.Edges))
	for _, e := range p.Edges {
		ga = append(ga, writeEdge(e))
	}
	b := Encode(v.Add("entities", Arr(ea...)).Add("edges", Arr(ga...)))
	if len(b) > MaxPageBytes {
		return nil, ErrPageTooLarge
	}
	return b, nil
}

// ErrPageTooLarge is a page above the page ceiling. A page that does not
// fit is refused, never cut: the provider (internal/suite/views) pages a
// larger answer before it writes each page.
var ErrPageTooLarge = errors.New("homelab: the page is above the page ceiling")

func headerValue(h Head) Value {
	v := Obj().Add("contract", Str("homelab/1")).Add("rev", Num(1)).Add("type", Str("view")).
		Add("view", Str(h.View)).Add("view_v", Num(max(h.ViewV, 1))).Add("tool", Str(h.Tool)).
		Add("generated", Str(h.Generated)).Add("snapshot", Str(h.Snapshot)).Add("complete", Boolean(h.Complete))
	if h.Next != "" {
		v = v.Add("next", Str(h.Next))
	}
	return v
}

func writeEntity(e Entity) Value {
	v := Obj().Add("id", Str(e.ID)).Add("kind", Str(e.Kind))
	if e.StatusSet {
		v = v.Add("status", Str(e.Status.String()))
	}
	if e.Since != "" {
		v = v.Add("since", Str(e.Since))
	}
	v = v.Add("seen", Str(e.Seen))
	if e.Stale {
		v = v.Add("stale_since", Str(e.StaleSince))
	}
	if len(e.Claims) > 0 {
		ca := make([]Value, 0, len(e.Claims))
		for _, c := range e.Claims {
			cv := Obj().Add("t", Str(c.T)).Add("v", Str(c.V))
			if c.Net != "" {
				cv = cv.Add("net", Str(c.Net))
			}
			ca = append(ca, cv)
		}
		v = v.Add("claims", Arr(ca...))
	}
	if len(e.Attrs) > 0 {
		keys := make([]string, 0, len(e.Attrs))
		for k := range e.Attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		av := Obj()
		for _, k := range keys {
			av = av.Add(k, Str(e.Attrs[k]))
		}
		v = v.Add("attrs", av)
	}
	return v
}

func writeEdge(e Edge) Value {
	ea := make([]Value, 0, len(e.Evidence))
	for _, x := range e.Evidence {
		xv := Obj().Add("scope", Str(x.Scope)).Add("confidence", Str(x.Confidence)).Add("reason", Str(x.Reason))
		if x.Need != "" {
			xv = xv.Add("need", Str(x.Need))
		}
		xv = xv.Add("seen", Str(x.Seen))
		if x.Stale {
			xv = xv.Add("stale_since", Str(x.StaleSince))
		}
		ea = append(ea, xv)
	}
	return Obj().Add("from", Str(e.From)).Add("rel", Str(e.Rel)).Add("to", Str(e.To)).Add("evidence", Arr(ea...))
}

// BuildGraph builds the graph a writer sends from its sources' last
// complete results: every entity and edge of every source that has one.
// An entity of a source whose latest fetch failed or was incomplete is
// sent live only when covered, with every member from the covering
// results; else it is sent stale (stale_since now). A paused or disabled
// source supplies no member of an entity an enabled source covers, and
// an item only it sends reads at least unknown (sent stale). The evidence
// of such a source is sent stale. Entities come sorted by ID, edges by
// (from, rel, to).
func BuildGraph(sources []Source, now string) ([]Entity, []Edge) {
	type copyOf struct {
		e   Entity
		src int
	}
	byID := map[string][]copyOf{}
	var ids []string
	for i, s := range sources {
		if s.Last == nil {
			continue
		}
		for _, e := range s.Last.Entities {
			if _, ok := byID[e.ID]; !ok {
				ids = append(ids, e.ID)
			}
			byID[e.ID] = append(byID[e.ID], copyOf{e, i})
		}
	}
	sort.Strings(ids)
	var ents []Entity
	for _, id := range ids {
		var live []Entity
		for _, c := range byID[id] {
			if sources[c.src].covers() {
				live = append(live, c.e)
			}
		}
		if len(live) > 0 {
			ents = append(ents, Covered(live))
			continue
		}
		// No source covers it: send the latest copy stale.
		cs := byID[id]
		best := cs[0].e
		for _, c := range cs[1:] {
			if c.e.Seen > best.Seen {
				best = c.e
			}
		}
		best.Stale, best.StaleSince = true, now
		ents = append(ents, best)
	}
	type key struct{ from, rel, to string }
	edgeAt := map[key]int{}
	var edges []Edge
	for _, s := range sources {
		if s.Last == nil {
			continue
		}
		live := s.covers()
		for _, e := range s.Last.Edges {
			k := key{e.From, e.Rel, e.To}
			at, ok := edgeAt[k]
			if !ok {
				at = len(edges)
				edgeAt[k] = at
				edges = append(edges, Edge{From: e.From, Rel: e.Rel, To: e.To})
			}
			for _, x := range e.Evidence {
				if !live && !x.Stale {
					x.Stale, x.StaleSince = true, now
				}
				edges[at].Evidence = appendEvidence(edges[at].Evidence, x)
			}
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		a, b := edges[i], edges[j]
		if a.From != b.From {
			return a.From < b.From
		}
		if a.Rel != b.Rel {
			return a.Rel < b.Rel
		}
		return a.To < b.To
	})
	return ents, edges
}

// EncodeEntity gives an entity as a graph page writes it.
func EncodeEntity(e Entity) []byte { return Encode(writeEntity(e)) }

// EncodeEdge gives an edge as a graph page writes it.
func EncodeEdge(e Edge) []byte { return Encode(writeEdge(e)) }

// EntityBytes gives an entity's encoded size in a graph page, its
// separator included: what a provider pages by.
func EntityBytes(e Entity) int { return len(EncodeEntity(e)) + 1 }

// EdgeBytes gives an edge's encoded size in a graph page, its separator
// included.
func EdgeBytes(e Edge) int { return len(EncodeEdge(e)) + 1 }

// EncodeEvent gives an event as an events page writes it.
func EncodeEvent(e Event) []byte { return Encode(writeEvent(e)) }
