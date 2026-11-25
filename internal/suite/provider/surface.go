package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/kit"
)

// The provider surface after pairing (P3): the descriptor (6.4), more
// bundles (6.4), the reverse direction's delivery (3.10), and the admin's
// grant and reverse-address commands (7). Each signed route runs behind
// serveSigned's nine checks and its row in 6.2's table; each statement
// must belong to its request (6.1, 12.4.3); nothing here returns a key,
// a code or another record's data.

// Errors Grant and SetReverseAddress return, each a fixed text.
var (
	ErrNoReverse = errors.New("that pairing has no reverse direction: the other tool has not offered one")
)

// descriptorContract is the descriptor's contract member: the newest
// homelab major this version serves.
const descriptorContract = "homelab/1"

// maxDescriptor is the descriptor body's cap (the homelab/1 contract's
// 4,096 bytes).
const maxDescriptor = 4096

// healthPath reports a descriptor health path this tool may name: empty
// (left out), or a canonical route path (6.2's path rules but for the
// /api/suite/v1/ prefix) of at most 64 bytes, with no query, that does
// not start with /api/suite in any case.
func healthPath(h string) bool {
	if h == "" {
		return true
	}
	if len(h) > 64 || !strings.HasPrefix(h, "/") || strings.Contains(h, "?") ||
		strings.HasPrefix(strings.ToLower(h), "/api/suite") {
		return false
	}
	p, q, err := kit.CanonicalTarget("/api/suite/v1" + h)
	return err == nil && q == "" && p == "/api/suite/v1"+h
}

// descriptorBody is the descriptor (6.4) in the homelab/1 contract's
// form: {"contract", "bundles" (name=version, sorted), "health"}. It
// names only what this version offers, never a grant or a record.
func (st *state) descriptorBody() ([]byte, error) {
	joined, err := kit.JoinBundleVersions(st.cfg.Offered)
	if err != nil {
		return nil, err
	}
	d := struct {
		Contract string   `json:"contract"`
		Bundles  []string `json:"bundles"`
		Health   string   `json:"health,omitempty"`
	}{Contract: descriptorContract, Bundles: []string{}, Health: st.cfg.Health}
	if joined != "" {
		d.Bundles = strings.Split(joined, ",")
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	out := bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	if len(out) > maxDescriptor {
		return nil, errors.New("the descriptor is over 4,096 bytes")
	}
	return out, nil
}

// handleDescriptor is GET descriptor (6.4): for a paired key only, in an
// active, frozen or dormant record (the identity row).
func (st *state) handleDescriptor(sc *signedCall, _ *http.Request) {
	body, err := st.descriptorBody()
	if err != nil {
		st.answer(sc, http.StatusServiceUnavailable, "", nil)
		return
	}
	st.answer(sc, http.StatusOK, "", body)
}

// BundleChangesPerDay is the documented daily cap of section 9: changes
// of one pairing's requested bundle list recorded one by one per day;
// beyond it a change is only counted (12.4.5).
const BundleChangesPerDay = 20

// handleBundles is POST bundles (6.4): a bundles statement for this
// request's pair (12.4.3, otherwise a signed 400 and no change). It keeps
// the latest list asked for, in memory until a grant (a restart drops it,
// and the consumer asks again), and never grants anything: the admin
// does, with the password or the CLI (Grant), naming the list it was
// shown. A list other than the one kept is a change: each change is
// recorded one by one, with Needs you, up to BundleChangesPerDay per
// pairing per day, and beyond that only counted in the pair's daily
// counters (9, 12.4.5). Every request is counted there as accepted.
func (st *state) handleBundles(sc *signedCall, _ *http.Request) {
	br, err := kit.BundleRequestFor(&sc.in.Request, sc.c.body)
	if err != nil || len(br.Bundles) == 0 {
		st.refuseStatement(sc)
		return
	}
	rec := sc.rec
	if !slices.Equal(rec.requested, br.Bundles) {
		rec.requested = slices.Clone(br.Bundles)
		dc := st.dayOf(rec, sc.now)
		if dc.listChanges < BundleChangesPerDay {
			dc.listChanges++
			st.audit(Event{Kind: KindBundlesAsked, Pair: shortPair(rec.pair), Name: rec.name, Bundles: strings.Join(br.Bundles, ","), NeedsYou: NeedsBundles})
		} else {
			dc.listOver++
			if dc.listOver == 1 {
				// Past the cap the list is only counted, so Needs you
				// stops naming a list: its item for this pairing is
				// replaced once by one pointing at the live request,
				// which `pairs list` and Paired tools show (12.4.5).
				st.audit(Event{Kind: KindBundlesOverCap, Pair: shortPair(rec.pair), Name: rec.name, NeedsYou: NeedsBundlesOften})
			}
		}
	}
	st.answer(sc, http.StatusOK, "", nil)
}

// handleReverse is POST reverse (3.10): the other tool, the consumer of
// this forward record, offers the reverse direction. The delivery names
// this request's pair as its forward pair (12.4.3); its reverse pair ID
// is not one this tool already uses, as a record's or another reverse
// record's. The reverse record is stored inside the forward one, so the
// two share one lifecycle, written before the signed 200; the same
// delivery again gets the same 200, a different one for a forward record
// that has one a signed 400, as does anything else that does not fit.
// Nothing pulls until the admin sets the other tool's address.
func (st *state) handleReverse(sc *signedCall, _ *http.Request) {
	rd, err := kit.ReverseDeliveryFor(&sc.in.Request, sc.c.body)
	if err != nil {
		st.refuseStatement(sc)
		return
	}
	rec := sc.rec
	if rv := rec.reverse; rv != nil {
		if rv.pair == rd.Reverse && slices.Equal(rv.bundles, rd.Bundles) {
			st.answer(sc, http.StatusOK, "", nil)
			return
		}
		st.refuseStatement(sc)
		return
	}
	if st.pairInUse(rd.Reverse) {
		st.refuseStatement(sc)
		return
	}
	rec.reverse = &reverseRecord{pair: rd.Reverse, bundles: slices.Clone(rd.Bundles), at: sc.now}
	st.gen++
	if err := st.save(); err != nil {
		rec.reverse = nil
		st.gen--
		st.answer(sc, http.StatusServiceUnavailable, "", nil)
		return
	}
	joined, _ := kit.JoinBundleVersions(rd.Bundles)
	st.audit(Event{Kind: KindReverse, Pair: shortPair(rec.pair), Name: rec.name, Bundles: joined, NeedsYou: NeedsReverse})
	st.answer(sc, http.StatusOK, "", nil)
}

// pairInUse reports a pair ID this tool uses already: a record's, or a
// reverse record's.
func (st *state) pairInUse(p kit.PairID) bool {
	for _, r := range st.records {
		if r.pair == p || (r.reverse != nil && r.reverse.pair == p) {
			return true
		}
	}
	return false
}

// GrantRequest grants bundles to a pair (6.4, 7: pairs grant).
type GrantRequest struct {
	Pair    string   // the forward pair ID's 26-character form
	Bundles []string // bundles this version offers; each is granted at its offered version
	Shown   []string // the requested list the admin was shown (PairView.Requested), or none when nothing was pending (6.4, 12.4.5)
	Via     Via      // ViaUI (password and CSRF checked) or ViaCLI
}

// Grant gives a pair the bundles named, each at the version this version
// offers (6.4: approving a newer version of a bundle already granted
// widens it, which only the admin does). It is the admin's act, with the
// password or the CLI, and under QUEUE_GOBLIN_UI_LOCKDOWN the CLI's only.
// It names the requested list the admin was shown (Shown, none when
// nothing was pending): when the pending list is another, it is refused
// with ErrRequestChanged and nothing changes (6.4, 12.4.5).
// Only a live pairing (awaiting first use, active or dormant) takes a
// grant. The change is written before it returns; the bundles the
// consumer asked for are cleared.
func (p *Provider) Grant(req GrantRequest) (PairView, error) {
	st := p.state()
	st.lock()
	defer st.mu.Unlock()
	switch {
	case req.Via != ViaUI && req.Via != ViaCLI:
		return PairView{}, ErrVia
	case req.Via == ViaUI && st.cfg.Lockdown:
		return PairView{}, ErrLockdown
	}
	r := st.findPair(req.Pair)
	if r == nil || r.reverseOnly(req.Pair) || (r.state != stateAwaiting && r.state != stateActive && r.state != stateDormant) {
		return PairView{}, ErrNoPair
	}
	if !slices.Equal(req.Shown, r.requested) {
		return PairView{}, ErrRequestChanged // the approval names the list it was shown (12.4.5)
	}
	if len(req.Bundles) == 0 {
		return PairView{}, ErrNotOffered
	}
	grants := slices.Clone(r.grants)
	for _, b := range req.Bundles {
		ver, ok := st.offered(b)
		if !ok {
			return PairView{}, ErrNotOffered
		}
		i := slices.IndexFunc(grants, func(g kit.BundleVersion) bool { return g.Name == b })
		if i < 0 {
			grants = append(grants, kit.BundleVersion{Name: b, Version: ver})
		} else {
			grants[i].Version = ver
		}
	}
	slices.SortFunc(grants, func(a, b kit.BundleVersion) int { return strings.Compare(a.Name, b.Name) })
	joined, err := kit.JoinBundleVersions(grants)
	if err != nil {
		return PairView{}, ErrNotOffered
	}
	was, wasAsked := r.grants, r.requested
	r.grants, r.requested = grants, nil
	st.gen++
	if err := st.save(); err != nil {
		r.grants, r.requested = was, wasAsked
		st.gen--
		return PairView{}, err
	}
	st.audit(Event{Kind: KindGrant, Pair: shortPair(r.pair), Name: r.name, Bundles: joined, Reason: req.Via.String()})
	return st.pairView(r), nil
}

// ReverseRequest sets the other tool's address for a reverse record
// (3.10, 7: pairs reverse).
type ReverseRequest struct {
	Pair    string // the forward or the reverse pair ID's 26-character form
	Address string // scheme://host[:port], http or https
	Via     Via
}

// SetReverseAddress sets the address this tool would pull the reverse
// direction from (3.10: only the admin gives it, with the password or
// the CLI; never a source address or a payload field). It opens a way in
// for the other tool's data, so under QUEUE_GOBLIN_UI_LOCKDOWN it is the
// CLI's only. Only a live pairing (awaiting first use, active or
// dormant) with a reverse record takes one. The address is normalised
// (3.1) and written before it returns. Queue Goblin has no consumer role
// yet, so nothing pulls from it in this version; 3.5's TLS checks run on
// the first connection when that role ships.
func (p *Provider) SetReverseAddress(req ReverseRequest) (PairView, error) {
	st := p.state()
	st.lock()
	defer st.mu.Unlock()
	switch {
	case req.Via != ViaUI && req.Via != ViaCLI:
		return PairView{}, ErrVia
	case req.Via == ViaUI && st.cfg.Lockdown:
		return PairView{}, ErrLockdown
	}
	r := st.findPair(req.Pair)
	if r == nil || (r.state != stateAwaiting && r.state != stateActive && r.state != stateDormant) {
		return PairView{}, ErrNoPair
	}
	if r.reverse == nil {
		return PairView{}, ErrNoReverse
	}
	addr, err := normalizeAddress(strings.TrimSpace(req.Address))
	if err != nil {
		return PairView{}, ErrAddress
	}
	was := r.reverse.address
	r.reverse.address = addr
	st.gen++
	if err := st.save(); err != nil {
		r.reverse.address = was
		st.gen--
		return PairView{}, err
	}
	st.audit(Event{Kind: KindReverseAddress, Pair: shortPair(r.pair), Name: r.name, Reason: req.Via.String()})
	return st.pairView(r), nil
}

// reverseOnly reports that id named r by its reverse pair ID.
func (r *record) reverseOnly(id string) bool {
	k, err := kit.ParseFingerprint(id)
	return err == nil && r.reverse != nil && kit.PairID(k) == r.reverse.pair && kit.PairID(k) != r.pair
}

// ReverseView is a reverse record as the pages and the CLI list it, in
// its forward record's row: one relationship, one row, one state (3.10).
type ReverseView struct {
	PairID  string   // the reverse pair ID in base32, 26 characters
	Bundles []string // name=version: what the other tool offers back
	Address string   // the address the admin set, or "" (nothing pulls)
}
