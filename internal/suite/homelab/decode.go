package homelab

import (
	"sort"
	"strings"
)

// The object drop codes, attr-dropped and unknown: the counts a decoder
// reports (Stats).
const (
	DropMissingField = "missing-field"
	DropBadType      = "bad-type"
	DropBadID        = "bad-id"
	DropBadTime      = "bad-time"
	DropBadKey       = "bad-key"
	DropDeniedKind   = "denied-kind"
	DropDuplicateID  = "duplicate-id"
	DropDangling     = "dangling"
	DropOverCap      = "over-cap"
	CountAttrDropped = "attr-dropped"
	CountUnknown     = "unknown"
)

// Stats maps each drop code, attr-dropped and unknown to its count.
type Stats map[string]int

func (s Stats) add(o Stats) {
	for k, v := range o {
		s[k] += v
	}
}

// Head is a view document's header.
type Head struct {
	Contract  string
	Rev       uint64
	Type      string
	View      string
	ViewV     uint64
	Tool      string
	Generated string
	Snapshot  string
	Complete  bool
	Next      string // "" when absent
}

// Claim is an identity claim, canonical.
type Claim struct{ T, V, Net string }

// Entity is a graph entity as read.
type Entity struct {
	ID, Kind   string
	Seen       string
	Claims     []Claim
	Attrs      map[string]string
	Status     Status // the written status as read (absent: unknown)
	StatusSet  bool   // a status was written (an absent one is not an explicit unknown)
	Since      string
	Stale      bool
	StaleSince string // as read; a malformed one reads as Seen
}

// Effective gives the entity's effective status.
func (e Entity) Effective() Status { return Effective(e.Status, e.Stale) }

// Evidence is one evidence item as read.
type Evidence struct {
	Scope, Confidence, Reason, Seen string
	Need                            string // "" when absent
	Stale                           bool
	StaleSince                      string
}

// Edge is a graph edge as read.
type Edge struct {
	From, Rel, To string
	Evidence      []Evidence
}

// Event is an events item as read.
type Event struct {
	ID, Tool, Type, State string
	Severity              Status
	CodeName              string
	Entity                string
	App                   string
	Counts                map[string]uint64
	Time                  string
}

// PlacementHost is a placement item's host.
type PlacementHost struct {
	Entity, Kind, Seen string
	Stale              bool
	Status             Status
	Run, Form          string
}

// PlacementStorage is one storage entry.
type PlacementStorage struct {
	Entity, Seen string
	Stale        bool
	Status       Status
	FillPct      int // -1 when absent
	Form         string
}

// PlacementItem is a placement item.
type PlacementItem struct {
	Subject, Entity, Kind string
	Stale                 bool
	Storage               []PlacementStorage
	StorageTruncated      bool
	Status                Status
	Run, Seen             string
	Host                  *PlacementHost
}

// Doc is one decoded page. Entities, Edges, Events and Items hold the
// objects that passed their own checks and the checks across objects.
type Doc struct {
	Head
	Entities  []Entity
	Edges     []Edge
	Events    []Event
	Truncated uint64
	Items     []PlacementItem
	Current   string
	// Body is the top-level body members of views this tool does not
	// read objects of, kept for the delivered-pages comparison.
	Body map[string]Value

	Stats Stats
	// Dropped lists each readable identity of an object dropped under an
	// object drop code, once (an ID, or the members of a compound
	// identity); Unread counts the identities that did not read.
	Dropped [][]string
	Unread  int
	// Elements is the count of the page's own view-array elements as the
	// page carried them, before any drop.
	Elements int
	// OptionalDropped counts optional members dropped alone or read as
	// absent though present (the writer self-test's optional-dropped).
	OptionalDropped int
	// ZeroID reports the all-zero ID in an ID member.
	ZeroID bool

	raw struct {
		entities []rawEntity
		edges    []rawEdge
		events   []rawEvent
		items    []rawItem
	}
}

// DecodeOptions say what the reader asked for.
type DecodeOptions struct {
	View   string
	ViewV  uint64 // the version asked; 0 means 1
	Asked  string // the ID a deps or impact request named
	Limits Limits // zero fields take the view's defaults
}

func (o DecodeOptions) limits() Limits {
	d := DefaultLimits(o.View)
	l := o.Limits
	if l.MaxBytes == 0 {
		l.MaxBytes = d.MaxBytes
	}
	if l.MaxPageBytes == 0 {
		l.MaxPageBytes = d.MaxPageBytes
	}
	if l.MaxEntities == 0 {
		l.MaxEntities = d.MaxEntities
	}
	if l.MaxEdges == 0 {
		l.MaxEdges = d.MaxEdges
	}
	if l.MaxItems == 0 {
		l.MaxItems = d.MaxItems
	}
	if l.MaxEvents == 0 {
		l.MaxEvents = d.MaxEvents
	}
	return l
}

// viewArrays names each view's own arrays.
var viewArrays = map[string][]string{
	"graph":        {"entities", "edges"},
	"events":       {"events"},
	"deps":         {"items"},
	"impact":       {"items"},
	"entity-state": {"items"},
	"placement":    {"items"},
}

// ReadsObjects reports the views whose objects this tool reads: the views
// it lists (events, graph, placement). Of the others it checks only the
// document: the encoding, the header, the top-level members and the caps.
func ReadsObjects(view string) bool {
	return view == "graph" || view == "events" || view == "placement"
}

// DecodePage reads one page: the caps, the encoding, the header and the
// top-level members (any fault refuses the page), then each object's own
// checks. The checks across objects run in Resolve, over the delivered
// pages of one walk; Decode runs both for a single page.
func DecodePage(b []byte, o DecodeOptions) (*Doc, error) {
	l := o.limits()
	if len(b) > l.MaxBytes || len(b) > l.MaxPageBytes {
		return nil, RefuseTooLarge
	}
	root, err := Parse(b, MaxDepth)
	if err != nil {
		return nil, err
	}
	d := &Doc{Stats: Stats{}}
	if err := d.header(root, o); err != nil {
		return nil, err
	}
	if err := d.topLevel(root, o); err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, a := range viewArrays[o.View] {
		if v, ok := root.Present(a); ok {
			counts[a] = len(v.A)
			d.Elements += len(v.A)
		}
	}
	if counts["entities"] > l.MaxEntities || counts["edges"] > l.MaxEdges || counts["events"] > l.MaxEvents || counts["items"] > l.MaxItems {
		return nil, RefuseTooMany
	}
	if !ReadsObjects(o.View) {
		return d, nil
	}
	d.objects(root, o.View)
	return d, nil
}

// Decode reads a single-page answer: DecodePage, then the checks across
// objects.
func Decode(b []byte, o DecodeOptions) (*Doc, error) {
	d, err := DecodePage(b, o)
	if err != nil {
		return nil, err
	}
	return Resolve([]*Doc{d}, o.View), nil
}

func (d *Doc) header(root Value, o DecodeOptions) error {
	get := func(k string) (Value, bool) { return root.Present(k) }
	c, ok := get("contract")
	if !ok || c.K != String || !reContract.MatchString(c.S) {
		return RefuseBadHeader
	}
	if c.S != "homelab/1" {
		return RefuseContractMajor
	}
	t, ok := get("type")
	if !ok || t.K != String || t.S != "view" {
		return RefuseBadHeader
	}
	v, ok := get("view")
	if !ok || v.K != String || !reName.MatchString(v.S) || v.S != o.View {
		return RefuseBadHeader
	}
	vv, ok := get("view_v")
	if !ok || vv.K != Number || vv.N < 1 {
		return RefuseBadHeader
	}
	asked := o.ViewV
	if asked == 0 {
		asked = 1
	}
	if vv.N < asked {
		return RefuseViewVersion
	}
	rev, ok := get("rev")
	if !ok || rev.K != Number || rev.N < 1 {
		return RefuseBadHeader
	}
	tool, ok := get("tool")
	if !ok || tool.K != String || !reName.MatchString(tool.S) {
		return RefuseBadHeader
	}
	gen, ok := get("generated")
	if !ok || gen.K != String {
		return RefuseBadHeader
	}
	if _, ok := ParseTime(gen.S); !ok {
		return RefuseBadHeader
	}
	snap, ok := get("snapshot")
	if !ok || snap.K != String || !reToken.MatchString(snap.S) {
		return RefuseBadHeader
	}
	comp, ok := get("complete")
	if !ok || comp.K != Bool {
		return RefuseBadHeader
	}
	next := ""
	if n, ok := get("next"); ok {
		if n.K != String || !reToken.MatchString(n.S) {
			return RefuseBadHeader
		}
		next = n.S
	}
	d.Head = Head{Contract: c.S, Rev: rev.N, Type: t.S, View: v.S, ViewV: vv.N, Tool: tool.S,
		Generated: gen.S, Snapshot: snap.S, Complete: comp.B, Next: next}
	return nil
}

var headerMembers = map[string]bool{"contract": true, "rev": true, "type": true, "view": true, "view_v": true,
	"tool": true, "generated": true, "snapshot": true, "complete": true, "next": true}

var bodyMembers = map[string]map[string]bool{
	"graph":        {"entities": true, "edges": true},
	"events":       {"events": true, "truncated": true},
	"deps":         {"subject": true, "current": true, "items": true, "counts": true, "truncated": true},
	"impact":       {"root": true, "current": true, "mode": true, "items": true, "counts": true, "truncated": true, "incomplete": true, "withheld": true},
	"entity-state": {"items": true},
	"placement":    {"current": true, "items": true},
}

func (d *Doc) topLevel(root Value, o DecodeOptions) error {
	known := bodyMembers[o.View]
	d.Body = map[string]Value{}
	isID := func(v Value) bool { return v.K == String && ValidID(v.S, PrefixEntity) }
	for _, m := range root.O {
		if headerMembers[m.Name] {
			continue
		}
		if !known[m.Name] {
			if m.V.K != Null {
				d.Stats[CountUnknown]++
			}
			continue
		}
		v := m.V
		if v.K == Null {
			continue
		}
		switch m.Name {
		case "entities", "edges", "events", "items":
			if v.K != Array {
				return RefuseBadHeader
			}
			continue
		case "truncated":
			if o.View == "events" {
				if v.K != Number {
					return RefuseBadHeader
				}
				d.Truncated = v.N
			} else if v.K != Bool {
				return RefuseBadHeader
			}
		case "subject", "root":
			if !isID(v) || (o.Asked != "" && v.S != o.Asked) {
				return RefuseBadHeader
			}
		case "current":
			if !isID(v) {
				return RefuseBadHeader
			}
			d.Current = v.S
		case "mode":
			if v.K != String {
				return RefuseBadHeader
			}
		case "incomplete":
			if v.K != Bool {
				return RefuseBadHeader
			}
		case "withheld":
			if v.K != Number {
				return RefuseBadHeader
			}
		case "counts":
			if err := d.checkCounts(v, o.View); err != nil {
				return err
			}
		}
		d.Body[m.Name] = v
	}
	for _, req := range map[string][]string{"deps": {"subject", "counts", "truncated"}, "impact": {"root", "mode", "counts", "truncated"}}[o.View] {
		if _, ok := root.Present(req); !ok {
			return RefuseBadHeader
		}
	}
	return nil
}

func (d *Doc) checkCounts(v Value, view string) error {
	if v.K != Object {
		return RefuseBadHeader
	}
	want := map[string][]string{"deps": {"needs_unlinked", "needed_by_unlinked"}, "impact": {"stop", "cutoff", "degrade", "unknown"}}[view]
	known := map[string]bool{}
	for _, k := range want {
		known[k] = true
		c, ok := v.Present(k)
		if !ok || c.K != Number {
			return RefuseBadHeader
		}
	}
	for _, m := range v.O {
		if !known[m.Name] && m.V.K != Null {
			d.Stats[CountUnknown]++
		}
	}
	return nil
}

// ---- objects ----

// objFault is an object's own fault: its drop code.
type objFault string

// reqID reads a required ID member.
func reqID(o Value, name string, p byte) (string, objFault) {
	v, ok := o.Present(name)
	switch {
	case !ok:
		return "", DropMissingField
	case v.K != String:
		return "", DropBadType
	case !ValidID(v.S, p):
		return "", DropBadID
	}
	return v.S, ""
}

func reqString(o Value, name string) (string, objFault) {
	v, ok := o.Present(name)
	switch {
	case !ok:
		return "", DropMissingField
	case v.K != String:
		return "", DropBadType
	}
	return v.S, ""
}

func reqGrammar(o Value, name string, ok func(string) bool) (string, objFault) {
	s, f := reqString(o, name)
	if f != "" {
		return "", f
	}
	if !ok(s) {
		return "", DropMissingField
	}
	return s, ""
}

func reqTime(o Value, name string) (string, objFault) {
	s, f := reqString(o, name)
	if f != "" {
		return "", f
	}
	if _, ok := ParseTime(s); !ok {
		return "", DropBadTime
	}
	return s, ""
}

func reqBool(o Value, name string) (bool, objFault) {
	v, ok := o.Present(name)
	switch {
	case !ok:
		return false, DropMissingField
	case v.K != Bool:
		return false, DropBadType
	}
	return v.B, ""
}

// elemFault is the fault of an array element that should be an object.
func elemFault(v Value) objFault {
	switch v.K {
	case Null:
		return DropMissingField
	case Object:
		return ""
	}
	return DropBadType
}

// countUnknownMembers counts each unknown, non-null member of o.
func countUnknownMembers(o Value, known map[string]bool, s Stats) {
	for _, m := range o.O {
		if !known[m.Name] && m.V.K != Null {
			s[CountUnknown]++
		}
	}
}

type rawEntity struct {
	e    Entity
	ok   bool
	idOK bool
}

type rawEdge struct {
	e       Edge
	ok      bool
	relRead bool // rel is a rev-1 relation
	idOK    bool // the identity reads
}

type rawEvent struct {
	e    Event
	ok   bool
	idOK bool
}

type rawItem struct {
	it   PlacementItem
	ok   bool
	idOK bool
}

func (d *Doc) objects(root Value, view string) {
	switch view {
	case "graph":
		if v, ok := root.Present("entities"); ok {
			for _, e := range v.A {
				d.raw.entities = append(d.raw.entities, d.entity(e))
			}
		}
		if v, ok := root.Present("edges"); ok {
			for _, e := range v.A {
				d.raw.edges = append(d.raw.edges, d.edge(e))
			}
		}
	case "events":
		if v, ok := root.Present("events"); ok {
			for _, e := range v.A {
				d.raw.events = append(d.raw.events, d.event(e))
			}
		}
	case "placement":
		if v, ok := root.Present("items"); ok {
			for _, e := range v.A {
				d.raw.items = append(d.raw.items, d.placement(e))
			}
		}
	}
}

func (d *Doc) drop(f objFault, idOK bool, id ...string) {
	d.Stats[string(f)]++
	if idOK {
		d.Dropped = append(d.Dropped, id)
	} else {
		d.Unread++
	}
}

func (d *Doc) noteZero(id string) {
	if id != "" && IsZeroID(id) {
		d.ZeroID = true
	}
}

var entityKnown = map[string]bool{"id": true, "kind": true, "seen": true, "claims": true, "attrs": true, "status": true, "since": true, "stale_since": true}

func (d *Doc) entity(v Value) rawEntity {
	var r rawEntity
	if f := elemFault(v); f != "" {
		d.drop(f, false)
		return r
	}
	idv, idPresent := v.Present("id")
	r.idOK = idPresent && idv.K == String && ValidID(idv.S, PrefixEntity)
	fail := func(f objFault) rawEntity {
		d.drop(f, r.idOK, idv.S)
		return r
	}
	local := Stats{}
	e := &r.e
	var f objFault
	if e.ID, f = reqID(v, "id", PrefixEntity); f != "" {
		return fail(f)
	}
	kind, f := reqString(v, "kind")
	if f != "" {
		return fail(f)
	}
	if KindDenied(kind) {
		return fail(DropDeniedKind)
	}
	if KnownKind(kind) {
		e.Kind = kind
	} else {
		e.Kind = "unknown"
		local[CountUnknown]++
	}
	if e.Seen, f = reqTime(v, "seen"); f != "" {
		return fail(f)
	}
	claims, hasClaims := v.Present("claims")
	if hasClaims && claims.K == Array && len(claims.A) > MaxClaims {
		return fail(DropOverCap)
	}
	attrs, hasAttrs := v.Present("attrs")
	if hasAttrs && attrs.K == Object {
		n := 0
		for _, m := range attrs.O {
			if m.V.K != Null {
				n++
			}
		}
		if n > MaxAttrs {
			return fail(DropOverCap)
		}
	}
	// The entity passed its own checks; read its optional members.
	if hasClaims {
		if claims.K != Array {
			d.OptionalDropped++
		} else {
			seen := map[Claim]bool{}
			for _, c := range claims.A {
				cl, ok := d.claim(c, local)
				if ok && !seen[cl] {
					seen[cl] = true
					e.Claims = append(e.Claims, cl)
				}
			}
		}
	}
	if hasAttrs {
		if attrs.K != Object {
			d.OptionalDropped++
		} else {
			for _, m := range attrs.O {
				if m.V.K == Null {
					continue
				}
				val, res := ReadAttr(e.Kind, m.Name, m.V)
				switch res {
				case AttrDropped:
					local[CountAttrDropped]++
				case AttrUnknown:
					local[CountUnknown]++
					if val != "" {
						if e.Attrs == nil {
							e.Attrs = map[string]string{}
						}
						e.Attrs[m.Name] = val
					}
				default:
					if e.Attrs == nil {
						e.Attrs = map[string]string{}
					}
					e.Attrs[m.Name] = val
				}
			}
		}
	}
	e.Status = StatusUnknown
	if s, ok := v.Present("status"); ok {
		if s.K != String {
			d.OptionalDropped++
		} else {
			st, known := ReadStatus(s.S)
			e.Status, e.StatusSet = st, true
			if !known {
				local[CountUnknown]++
			}
		}
	}
	if s, ok := v.Present("since"); ok {
		if _, valid := ParseTime(s.S); s.K == String && valid {
			e.Since = s.S
		} else {
			d.OptionalDropped++
		}
	}
	if s, ok := v.Present("stale_since"); ok {
		e.Stale = true
		if _, valid := ParseTime(s.S); s.K == String && valid {
			e.StaleSince = s.S
		} else {
			e.StaleSince = e.Seen
			d.OptionalDropped++
		}
	}
	countUnknownMembers(v, entityKnown, local)
	d.Stats.add(local)
	d.noteZero(e.ID)
	r.ok = true
	return r
}

var claimKnown = map[string]bool{"t": true, "v": true, "net": true}

var reClaimType = reName

// claim reads one claim: any fault drops it alone (bad-key); a
// well-formed type rev 1 does not know is ignored, counted unknown.
func (d *Doc) claim(c Value, s Stats) (Claim, bool) {
	if c.K != Object {
		s[DropBadKey]++
		return Claim{}, false
	}
	t, ok := c.Present("t")
	if !ok || t.K != String || !reClaimType.MatchString(t.S) {
		s[DropBadKey]++
		return Claim{}, false
	}
	if !KnownClaimType(t.S) {
		s[CountUnknown]++
		return Claim{}, false
	}
	v, ok := c.Present("v")
	if !ok || v.K != String {
		s[DropBadKey]++
		return Claim{}, false
	}
	canon, _, why := NormaliseClaim(t.S, v.S)
	if why != "" {
		s[DropBadKey]++
		return Claim{}, false
	}
	cl := Claim{T: t.S, V: canon}
	if t.S == "ip" {
		if n, ok := c.Present("net"); ok {
			if n.K != String || !ValidID(n.S, PrefixEntity) {
				s[DropBadKey]++
				return Claim{}, false
			}
			cl.Net = n.S
			d.noteZero(n.S)
		}
	}
	countUnknownMembers(c, claimKnown, s)
	return cl, true
}

var edgeKnown = map[string]bool{"from": true, "to": true, "rel": true, "evidence": true}

func (d *Doc) edge(v Value) rawEdge {
	var r rawEdge
	if f := elemFault(v); f != "" {
		d.drop(f, false)
		return r
	}
	fv, _ := v.Present("from")
	tv, _ := v.Present("to")
	rv, _ := v.Present("rel")
	r.relRead = rv.K == String && KnownRel(rv.S)
	r.idOK = fv.K == String && ValidID(fv.S, PrefixEntity) && tv.K == String && ValidID(tv.S, PrefixEntity) && r.relRead
	fail := func(f objFault) rawEdge {
		d.drop(f, r.idOK, fv.S, rv.S, tv.S)
		return r
	}
	local := Stats{}
	e := &r.e
	var f objFault
	if e.From, f = reqID(v, "from", PrefixEntity); f != "" {
		return fail(f)
	}
	if e.To, f = reqID(v, "to", PrefixEntity); f != "" {
		return fail(f)
	}
	rel, f := reqString(v, "rel")
	if f != "" {
		return fail(f)
	}
	if KnownRel(rel) {
		e.Rel = rel
	} else {
		e.Rel = "unknown"
		local[CountUnknown]++
	}
	ev, ok := v.Present("evidence")
	switch {
	case !ok:
		return fail(DropMissingField)
	case ev.K != Array:
		return fail(DropBadType)
	case len(ev.A) == 0:
		return fail(DropMissingField)
	case len(ev.A) > MaxEvidence:
		return fail(DropOverCap)
	}
	for _, item := range ev.A {
		if x, ok := d.evidence(item, local); ok {
			e.Evidence = appendEvidence(e.Evidence, x)
		}
	}
	if len(e.Evidence) == 0 {
		return fail(DropMissingField)
	}
	countUnknownMembers(v, edgeKnown, local)
	d.Stats.add(local)
	d.noteZero(e.From)
	d.noteZero(e.To)
	r.ok = true
	return r
}

// appendEvidence keeps evidence items once by their readings.
func appendEvidence(list []Evidence, x Evidence) []Evidence {
	for _, y := range list {
		if y == x {
			return list
		}
	}
	return append(list, x)
}

var evidenceKnown = map[string]bool{"scope": true, "confidence": true, "reason": true, "seen": true, "need": true, "stale_since": true}

func (d *Doc) evidence(v Value, s Stats) (Evidence, bool) {
	if f := elemFault(v); f != "" {
		s[string(f)]++
		return Evidence{}, false
	}
	local := Stats{}
	var x Evidence
	var f objFault
	if x.Scope, f = reqGrammar(v, "scope", reScope.MatchString); f != "" {
		s[string(f)]++
		return x, false
	}
	conf, f := reqString(v, "confidence")
	if f != "" {
		s[string(f)]++
		return x, false
	}
	if KnownConfidence(conf) {
		x.Confidence = conf
	} else {
		x.Confidence = "inferred"
		local[CountUnknown]++
	}
	if x.Reason, f = reqGrammar(v, "reason", reCode.MatchString); f != "" {
		s[string(f)]++
		return x, false
	}
	if x.Seen, f = reqTime(v, "seen"); f != "" {
		s[string(f)]++
		return x, false
	}
	if n, ok := v.Present("need"); ok {
		// Read as written; a relation that carries no need ignores it
		// only when its need is derived (EffectiveNeed).
		switch {
		case n.K != String:
			d.OptionalDropped++
		case needs[n.S]:
			x.Need = n.S
		default:
			x.Need = "hard"
			local[CountUnknown]++
		}
	}
	if st, ok := v.Present("stale_since"); ok {
		x.Stale = true
		if _, valid := ParseTime(st.S); st.K == String && valid {
			x.StaleSince = st.S
		} else {
			x.StaleSince = x.Seen
			d.OptionalDropped++
		}
	}
	countUnknownMembers(v, evidenceKnown, local)
	s.add(local)
	return x, true
}

var eventKnown = map[string]bool{"id": true, "tool": true, "type": true, "state": true, "severity": true, "code": true,
	"entity": true, "app": true, "counts": true, "time": true}

func (d *Doc) event(v Value) rawEvent {
	var r rawEvent
	if f := elemFault(v); f != "" {
		d.drop(f, false)
		return r
	}
	idv, _ := v.Present("id")
	r.idOK = idv.K == String && ValidID(idv.S, PrefixEvent)
	fail := func(f objFault) rawEvent {
		d.drop(f, r.idOK, idv.S)
		return r
	}
	local := Stats{}
	e := &r.e
	var f objFault
	if e.ID, f = reqID(v, "id", PrefixEvent); f != "" {
		return fail(f)
	}
	if e.Tool, f = reqGrammar(v, "tool", reName.MatchString); f != "" {
		return fail(f)
	}
	typ, f := reqString(v, "type")
	if f != "" {
		return fail(f)
	}
	if eventTypes[typ] {
		e.Type = typ
	} else {
		e.Type = "unknown"
		local[CountUnknown]++
	}
	state, f := reqString(v, "state")
	if f != "" {
		return fail(f)
	}
	if eventStates[state] {
		e.State = state
	} else {
		e.State = "unknown"
		local[CountUnknown]++
	}
	sev, f := reqString(v, "severity")
	if f != "" {
		return fail(f)
	}
	st, known := ReadStatus(sev)
	e.Severity = st
	if !known {
		local[CountUnknown]++
	}
	if e.CodeName, f = reqGrammar(v, "code", reCode.MatchString); f != "" {
		return fail(f)
	}
	if en, ok := v.Present("entity"); ok {
		switch {
		case en.K != String:
			return fail(DropBadType)
		case !ValidID(en.S, PrefixEntity):
			return fail(DropBadID)
		}
		e.Entity = en.S
	}
	app, hasApp := v.Present("app")
	counts, hasCounts := v.Present("counts")
	if hasCounts && counts.K == Object {
		n := 0
		for _, m := range counts.O {
			if m.V.K != Null {
				n++
			}
		}
		if n > MaxCounts {
			return fail(DropOverCap)
		}
	}
	if e.Time, f = reqTime(v, "time"); f != "" {
		return fail(f)
	}
	if hasApp {
		switch {
		case app.K != String || !reName.MatchString(app.S):
			local[CountAttrDropped]++
		default:
			a, known := ReadApp(app.S)
			e.App = a
			if !known {
				local[CountUnknown]++
			}
		}
	}
	if hasCounts {
		if counts.K != Object {
			d.OptionalDropped++
		} else {
			for _, m := range counts.O {
				if m.V.K == Null {
					continue
				}
				if !reCountKey.MatchString(m.Name) || m.V.K != Number {
					local[CountAttrDropped]++
					continue
				}
				if e.Counts == nil {
					e.Counts = map[string]uint64{}
				}
				e.Counts[m.Name] = m.V.N
			}
		}
	}
	countUnknownMembers(v, eventKnown, local)
	d.Stats.add(local)
	d.noteZero(e.ID)
	d.noteZero(e.Entity)
	r.ok = true
	return r
}

var itemKnown = map[string]bool{"subject": true, "entity": true, "kind": true, "stale": true, "storage": true,
	"storage_truncated": true, "status": true, "run": true, "seen": true, "host": true}
var hostKnown = map[string]bool{"entity": true, "kind": true, "seen": true, "stale": true, "status": true, "run": true, "form": true}
var storageKnown = map[string]bool{"entity": true, "seen": true, "stale": true, "status": true, "fill_pct": true, "form": true}

func readStatusMember(v Value, name string, s Stats, d *Doc) Status {
	st := StatusUnknown
	if x, ok := v.Present(name); ok {
		if x.K != String {
			d.OptionalDropped++
			return st
		}
		var known bool
		st, known = ReadStatus(x.S)
		if !known {
			s[CountUnknown]++
		}
	}
	return st
}

func readEnumMember(v Value, name string, vocab map[string]bool, unknown string, s Stats, d *Doc) string {
	x, ok := v.Present(name)
	if !ok {
		return ""
	}
	if x.K != String {
		d.OptionalDropped++
		return ""
	}
	if vocab[x.S] {
		return x.S
	}
	s[CountUnknown]++
	return unknown
}

func (d *Doc) placement(v Value) rawItem {
	var r rawItem
	if f := elemFault(v); f != "" {
		d.drop(f, false)
		return r
	}
	sv, _ := v.Present("subject")
	r.idOK = sv.K == String && ValidID(sv.S, PrefixEntity)
	fail := func(f objFault) rawItem {
		d.drop(f, r.idOK, sv.S)
		return r
	}
	local := Stats{}
	it := &r.it
	var f objFault
	if it.Subject, f = reqID(v, "subject", PrefixEntity); f != "" {
		return fail(f)
	}
	en, hasEntity := v.Present("entity")
	if hasEntity {
		switch {
		case en.K != String:
			return fail(DropBadType)
		case !ValidID(en.S, PrefixEntity):
			return fail(DropBadID)
		}
		it.Entity = en.S
	}
	if k, ok := v.Present("kind"); ok {
		switch {
		case !hasEntity:
			d.OptionalDropped++ // a kind without its entity: dropped alone, uncounted
		case k.K != String:
			d.OptionalDropped++
		case KindDenied(k.S):
			return fail(DropDeniedKind)
		case KnownKind(k.S):
			it.Kind = k.S
		default:
			it.Kind = "unknown"
			local[CountUnknown]++
		}
	}
	if it.Stale, f = reqBool(v, "stale"); f != "" {
		return fail(f)
	}
	stor, hasStorage := v.Present("storage")
	if hasStorage && stor.K == Array && len(stor.A) > MaxStorage {
		return fail(DropOverCap)
	}
	if hasStorage {
		if stor.K != Array {
			local[DropBadType]++
		} else {
			var entries []PlacementStorage
			var ok []bool
			for _, s := range stor.A {
				x, good := d.storage(s, local)
				entries = append(entries, x)
				ok = append(ok, good)
			}
			// Storage entries sharing an entity are all dropped.
			n := map[string]int{}
			for i, x := range entries {
				if ok[i] {
					n[x.Entity]++
				}
			}
			for i, x := range entries {
				if !ok[i] {
					continue
				}
				if n[x.Entity] > 1 {
					local[DropDuplicateID]++
					continue
				}
				it.Storage = append(it.Storage, x)
			}
		}
	}
	if st, ok := v.Present("storage_truncated"); ok {
		if st.K == Bool && st.B {
			it.StorageTruncated = true
		} else {
			d.OptionalDropped++
		}
	}
	it.Status = readStatusMember(v, "status", local, d)
	it.Run = readEnumMember(v, "run", runs, "unknown", local, d)
	if s, ok := v.Present("seen"); ok {
		if _, valid := ParseTime(s.S); s.K == String && valid {
			it.Seen = s.S
		} else {
			d.OptionalDropped++
		}
	}
	if h, ok := v.Present("host"); ok {
		if h.K != Object {
			local[DropBadType]++
		} else if host, good := d.host(h, local); good {
			it.Host = &host
		}
	}
	countUnknownMembers(v, itemKnown, local)
	d.Stats.add(local)
	d.noteZero(it.Subject)
	d.noteZero(it.Entity)
	r.ok = true
	return r
}

func (d *Doc) host(v Value, s Stats) (PlacementHost, bool) {
	local := Stats{}
	var h PlacementHost
	var f objFault
	if h.Entity, f = reqID(v, "entity", PrefixEntity); f != "" {
		s[string(f)]++
		return h, false
	}
	kind, f := reqString(v, "kind")
	if f != "" {
		s[string(f)]++
		return h, false
	}
	switch {
	case KindDenied(kind):
		s[DropDeniedKind]++
		return h, false
	case KnownKind(kind):
		h.Kind = kind
	default:
		h.Kind = "unknown"
		local[CountUnknown]++
	}
	if h.Seen, f = reqTime(v, "seen"); f != "" {
		s[string(f)]++
		return h, false
	}
	if h.Stale, f = reqBool(v, "stale"); f != "" {
		s[string(f)]++
		return h, false
	}
	h.Status = readStatusMember(v, "status", local, d)
	h.Run = readEnumMember(v, "run", runs, "unknown", local, d)
	h.Form = readEnumMember(v, "form", hostForms, "other", local, d)
	countUnknownMembers(v, hostKnown, local)
	s.add(local)
	d.noteZero(h.Entity)
	return h, true
}

func (d *Doc) storage(v Value, s Stats) (PlacementStorage, bool) {
	x := PlacementStorage{FillPct: -1}
	if f := elemFault(v); f != "" {
		s[string(f)]++
		return x, false
	}
	local := Stats{}
	var f objFault
	if x.Entity, f = reqID(v, "entity", PrefixEntity); f != "" {
		s[string(f)]++
		return x, false
	}
	if x.Seen, f = reqTime(v, "seen"); f != "" {
		s[string(f)]++
		return x, false
	}
	if x.Stale, f = reqBool(v, "stale"); f != "" {
		s[string(f)]++
		return x, false
	}
	x.Status = readStatusMember(v, "status", local, d)
	if fp, ok := v.Present("fill_pct"); ok {
		if fp.K == Number && fp.N <= 100 {
			x.FillPct = int(fp.N)
		} else {
			d.OptionalDropped++
		}
	}
	x.Form = readEnumMember(v, "form", storageForms, "other", local, d)
	countUnknownMembers(v, storageKnown, local)
	s.add(local)
	d.noteZero(x.Entity)
	return x, true
}

// ---- checks across objects ----

// Resolve joins the delivered pages of one walk (in page order) and runs
// the checks across objects once: duplicate IDs, an ip claim's net, edge
// ends, then edge groups (duplicate triples and the unknown-relation
// join). The result carries the first page's header.
func Resolve(pages []*Doc, view string) *Doc {
	if len(pages) == 0 {
		return nil
	}
	out := &Doc{Head: pages[0].Head, Stats: Stats{}, Current: pages[0].Current, Body: pages[0].Body, Truncated: pages[0].Truncated}
	for _, p := range pages {
		out.Stats.add(p.Stats)
		out.Dropped = append(out.Dropped, p.Dropped...)
		out.Unread += p.Unread
		out.Elements += p.Elements
		out.OptionalDropped += p.OptionalDropped
		out.ZeroID = out.ZeroID || p.ZeroID
		out.raw.entities = append(out.raw.entities, p.raw.entities...)
		out.raw.edges = append(out.raw.edges, p.raw.edges...)
		out.raw.events = append(out.raw.events, p.raw.events...)
		out.raw.items = append(out.raw.items, p.raw.items...)
	}
	switch view {
	case "graph":
		out.resolveGraph()
	case "events":
		n := map[string]int{}
		for _, r := range out.raw.events {
			if r.ok {
				n[r.e.ID]++
			}
		}
		for _, r := range out.raw.events {
			if !r.ok {
				continue
			}
			if n[r.e.ID] > 1 {
				out.drop(DropDuplicateID, true, r.e.ID)
				continue
			}
			out.Events = append(out.Events, r.e)
		}
	case "placement":
		n := map[string]int{}
		for _, r := range out.raw.items {
			if r.ok {
				n[r.it.Subject]++
			}
		}
		for _, r := range out.raw.items {
			if !r.ok {
				continue
			}
			if n[r.it.Subject] > 1 {
				out.drop(DropDuplicateID, true, r.it.Subject)
				continue
			}
			out.Items = append(out.Items, r.it)
		}
	}
	out.Dropped = uniqueIdentities(out.Dropped)
	return out
}

func (d *Doc) resolveGraph() {
	n := map[string]int{}
	for _, r := range d.raw.entities {
		if r.ok {
			n[r.e.ID]++
		}
	}
	kept := map[string]string{} // ID to kind
	for _, r := range d.raw.entities {
		if !r.ok {
			continue
		}
		if n[r.e.ID] > 1 {
			d.drop(DropDuplicateID, true, r.e.ID)
			continue
		}
		kept[r.e.ID] = r.e.Kind
		d.Entities = append(d.Entities, r.e)
	}
	for i := range d.Entities {
		e := &d.Entities[i]
		var cl []Claim
		for _, c := range e.Claims {
			if c.Net != "" && kept[c.Net] != "network" {
				d.Stats[DropDangling]++
				continue
			}
			cl = append(cl, c)
		}
		e.Claims = cl
	}
	type key struct{ from, rel, to string }
	var edges []rawEdge
	for _, r := range d.raw.edges {
		if !r.ok {
			continue
		}
		_, fromOK := kept[r.e.From]
		_, toOK := kept[r.e.To]
		if !fromOK || !toOK || r.e.From == r.e.To {
			d.drop(DropDangling, r.idOK, r.e.From, r.e.Rel, r.e.To)
			continue
		}
		edges = append(edges, r)
	}
	groups := map[key][]int{}
	var order []key
	for i, r := range edges {
		k := key{r.e.From, r.e.Rel, r.e.To}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], i)
	}
	for _, k := range order {
		g := groups[k]
		if k.rel != "unknown" {
			if len(g) > 1 {
				for range g {
					d.drop(DropDuplicateID, true, k.from, k.rel, k.to)
				}
				continue
			}
			d.Edges = append(d.Edges, edges[g[0]].e)
			continue
		}
		joined := Edge{From: k.from, Rel: "unknown", To: k.to}
		for _, i := range g {
			for _, x := range edges[i].e.Evidence {
				joined.Evidence = appendEvidence(joined.Evidence, x)
			}
		}
		if len(joined.Evidence) > MaxEvidence {
			d.Stats[CountUnknown]++
			continue
		}
		d.Edges = append(d.Edges, joined)
	}
}

func uniqueIdentities(ids [][]string) [][]string {
	seen := map[string]bool{}
	var out [][]string
	for _, id := range ids {
		k := strings.Join(id, "\x00")
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, id)
	}
	return out
}

// ---- comparison form ----

// Comparison gives the decoded document in the vector set's comparison
// form: arrays sorted, effective statuses, required arrays present,
// empty optional members left out.
func (d *Doc) Comparison() Value {
	o := Obj().Add("contract", Str(d.Contract)).Add("rev", Num(d.Rev)).Add("type", Str(d.Type)).
		Add("view", Str(d.View)).Add("view_v", Num(d.ViewV)).Add("tool", Str(d.Tool)).
		Add("generated", Str(d.Generated)).Add("snapshot", Str(d.Snapshot)).Add("complete", Boolean(d.Complete))
	if d.Next != "" {
		o = o.Add("next", Str(d.Next))
	}
	switch d.View {
	case "graph":
		ents := append([]Entity(nil), d.Entities...)
		sort.Slice(ents, func(i, j int) bool { return ents[i].ID < ents[j].ID })
		ea := []Value{}
		for _, e := range ents {
			ea = append(ea, entityValue(e))
		}
		edges := append([]Edge(nil), d.Edges...)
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
		ga := []Value{}
		for _, e := range edges {
			ga = append(ga, edgeValue(e))
		}
		o = o.Add("entities", Arr(ea...)).Add("edges", Arr(ga...))
	case "events":
		evs := append([]Event(nil), d.Events...)
		sort.Slice(evs, func(i, j int) bool {
			if evs[i].Time != evs[j].Time {
				return evs[i].Time < evs[j].Time
			}
			return evs[i].ID < evs[j].ID
		})
		va := []Value{}
		for _, e := range evs {
			va = append(va, eventValue(e))
		}
		o = o.Add("events", Arr(va...))
		if d.Truncated > 0 {
			o = o.Add("truncated", Num(d.Truncated))
		}
	case "placement":
		if d.Current != "" {
			o = o.Add("current", Str(d.Current))
		}
		items := append([]PlacementItem(nil), d.Items...)
		sort.Slice(items, func(i, j int) bool { return items[i].Subject < items[j].Subject })
		ia := []Value{}
		for _, it := range items {
			ia = append(ia, placementValue(it))
		}
		o = o.Add("items", Arr(ia...))
	}
	return o
}

func entityValue(e Entity) Value {
	v := Obj().Add("id", Str(e.ID)).Add("kind", Str(e.Kind)).Add("status", Str(e.Effective().String()))
	if e.Since != "" {
		v = v.Add("since", Str(e.Since))
	}
	v = v.Add("seen", Str(e.Seen))
	if e.Stale {
		v = v.Add("stale_since", Str(e.StaleSince))
	}
	if len(e.Claims) > 0 {
		cl := append([]Claim(nil), e.Claims...)
		sort.Slice(cl, func(i, j int) bool {
			if cl[i].T != cl[j].T {
				return cl[i].T < cl[j].T
			}
			if cl[i].V != cl[j].V {
				return cl[i].V < cl[j].V
			}
			return cl[i].Net < cl[j].Net
		})
		ca := []Value{}
		for _, c := range cl {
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

// evidenceLess is the comparison form's evidence order: scope, reason,
// then the confidence name, need, seen and stale_since, absent first.
func evidenceLess(a, b Evidence) bool {
	ka := []string{a.Scope, a.Reason, a.Confidence, a.Need, a.Seen, staleKey(a)}
	kb := []string{b.Scope, b.Reason, b.Confidence, b.Need, b.Seen, staleKey(b)}
	for i := range ka {
		if ka[i] != kb[i] {
			return ka[i] < kb[i]
		}
	}
	return false
}

func staleKey(e Evidence) string {
	if !e.Stale {
		return ""
	}
	return "\x01" + e.StaleSince
}

func edgeValue(e Edge) Value {
	ev := append([]Evidence(nil), e.Evidence...)
	sort.Slice(ev, func(i, j int) bool { return evidenceLess(ev[i], ev[j]) })
	ea := []Value{}
	for _, x := range ev {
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

func eventValue(e Event) Value {
	v := Obj().Add("id", Str(e.ID)).Add("tool", Str(e.Tool)).Add("type", Str(e.Type)).Add("state", Str(e.State)).
		Add("severity", Str(e.Severity.String())).Add("code", Str(e.CodeName))
	if e.Entity != "" {
		v = v.Add("entity", Str(e.Entity))
	}
	if e.App != "" {
		v = v.Add("app", Str(e.App))
	}
	if len(e.Counts) > 0 {
		keys := make([]string, 0, len(e.Counts))
		for k := range e.Counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		cv := Obj()
		for _, k := range keys {
			cv = cv.Add(k, Num(e.Counts[k]))
		}
		v = v.Add("counts", cv)
	}
	return v.Add("time", Str(e.Time))
}

func placementValue(it PlacementItem) Value {
	v := Obj().Add("subject", Str(it.Subject))
	if it.Entity != "" {
		v = v.Add("entity", Str(it.Entity))
		if it.Kind != "" {
			v = v.Add("kind", Str(it.Kind))
		}
	}
	v = v.Add("status", Str(Effective(it.Status, it.Stale).String())).Add("run", Str(orUnknown(it.Run)))
	if it.Seen != "" {
		v = v.Add("seen", Str(it.Seen))
	}
	v = v.Add("stale", Boolean(it.Stale))
	if it.Host != nil {
		h := it.Host
		hv := Obj().Add("entity", Str(h.Entity)).Add("kind", Str(h.Kind)).Add("status", Str(Effective(h.Status, h.Stale).String())).
			Add("seen", Str(h.Seen)).Add("run", Str(orUnknown(h.Run))).Add("stale", Boolean(h.Stale))
		if h.Form != "" {
			hv = hv.Add("form", Str(h.Form))
		}
		v = v.Add("host", hv)
	}
	if len(it.Storage) > 0 {
		st := append([]PlacementStorage(nil), it.Storage...)
		sort.Slice(st, func(i, j int) bool { return st[i].Entity < st[j].Entity })
		sa := []Value{}
		for _, s := range st {
			sv := Obj().Add("entity", Str(s.Entity)).Add("status", Str(Effective(s.Status, s.Stale).String())).
				Add("seen", Str(s.Seen)).Add("stale", Boolean(s.Stale))
			if s.Form != "" {
				sv = sv.Add("form", Str(s.Form))
			}
			if s.FillPct >= 0 {
				sv = sv.Add("fill_pct", Num(uint64(s.FillPct)))
			}
			sa = append(sa, sv)
		}
		v = v.Add("storage", Arr(sa...))
	}
	if it.StorageTruncated {
		v = v.Add("storage_truncated", Boolean(true))
	}
	return v
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
