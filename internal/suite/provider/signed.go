package provider

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/kit"
)

// View is a signed view route (6.2's views row): its own exact path,
// answered only to an active pair, from an allowed address, with the
// record's epochs and a grant for Bundle, which New requires to be a
// bundle this version offers. Serve gets the request's pair,
// grant, query and body, and its answer is signed and sealed like every
// other. Set 2 of homelab/1 defines card, events and the descriptor.
// Serve runs with the provider's lock held: it must be quick (read a
// snapshot), must not call the Provider, and returns no secret: the
// grant decides which fields it may hold.
type View struct {
	Path   string // canonical, under /api/suite/v1/
	Method string // GET or POST
	Bundle string // the grant it needs
	Serve  func(ViewRequest) ViewAnswer
}

// ViewRequest is what a view gets.
type ViewRequest struct {
	Pair  string // the pair ID's 26-character form
	Grant kit.BundleVersion
	Query string // canonical, without "?"
	Body  []byte // the exact body, at most 8 KiB
}

// ViewAnswer is what a view returns: a status, a reason code (empty or
// [a-z0-9-]{1,32}) and the plaintext body, which is sealed (6.3).
type ViewAnswer struct {
	Status int
	Reason string
	Body   []byte
}

// signedRoute is a signed route's row in 6.2's route rules.
type signedRoute struct {
	revoke bool            // every state, any key the record had, never busy
	states map[string]bool // the states it runs in
	epoch  bool            // the epoch check
	grant  bool            // a grant for bundle is needed (every view)
	bundle string          // the grant it needs
	handle func(st *state, sc *signedCall, r *http.Request)
}

// signedCall is a signed request that passed checks 1 to 7. It holds the
// provider key that answers, so it prints only its name.
type signedCall struct {
	c      *call
	in     kit.Incoming
	rec    *record
	signer kit.Identity  // the provider key the request addressed
	pub    kit.PublicKey // the consumer key that signed it
	now    time.Time
}

// String gives "provider.signedCall".
func (signedCall) String() string { return "provider.signedCall" }

// GoString gives "provider.signedCall".
func (s signedCall) GoString() string { return s.String() }

// Format gives "provider.signedCall" for every verb and flag.
func (s signedCall) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue gives "provider.signedCall" in log/slog.
func (s signedCall) LogValue() slog.Value { return slog.StringValue(s.String()) }

var (
	activeStates   = map[string]bool{stateAwaiting: true, stateActive: true}
	identityStates = map[string]bool{stateAwaiting: true, stateActive: true, stateFrozen: true, stateDormant: true}
)

// stateReason is the reason code of a route asked for outside its states.
var stateReason = map[string]string{stateFrozen: kit.ReasonFrozen, stateDormant: kit.ReasonDormant,
	stateReplaced: kit.ReasonReplaced, stateRePair: kit.ReasonRePair, stateRevoked: kit.ReasonRevoked}

// serveSigned runs 6.2's provider checks in order. Checks 1 to 4 end in
// the identical unsigned 401: no well-formed header; a key ID no record
// holds or a bad signature; a pair ID that names no record of this key;
// an audience that is not this tool's key for that record. From check 5
// on every answer is signed by the key the request addressed: the time,
// the start-up floor and the nonce; then a tombstoned record answers
// revoked, and a key the record no longer holds goes straight to its
// terminal answer (rotated-away, or the revoke itself), before any state,
// epoch, generation or route rule. Then, for a request from an allowed
// address only ("active" includes it) on a record that is not replaced
// or re-pair, the generation checks and what an accepted request
// changes; then the route's states, the address list,
// the epochs and the grant; then the handler.
func (st *state) serveSigned(c *call, r *http.Request, rt signedRoute) {
	if !c.guarded() {
		writeUnsigned(c.w)
		return
	}
	now := st.lock()
	defer st.mu.Unlock()
	in, ok := readSigned(c, r)
	if !ok {
		writeUnsigned(c.w)
		return
	}
	pub, ok := st.consumerKey(in.Consumer)
	if !ok || in.Verify(pub) != nil {
		writeUnsigned(c.w)
		return
	}
	if len(in.Pair) != len(kit.PairID{}) {
		writeUnsigned(c.w)
		return
	}
	rec := st.records[kit.PairID(in.Pair)]
	if rec == nil || !rec.had(in.Consumer) {
		writeUnsigned(c.w)
		return
	}
	signer, ok := st.audienceFor(rec, in.Audience, now)
	if !ok {
		writeUnsigned(c.w)
		return
	}
	sc := &signedCall{c: c, in: in, rec: rec, signer: signer, pub: pub, now: now}
	if r := st.freshness(&in, now, rt.revoke); r.status != 0 {
		st.answer(sc, r.status, r.reason, nil)
		return
	}
	if rec.state == stateRevoked {
		if rt.revoke {
			st.answer(sc, http.StatusOK, kit.ReasonRevoked, nil)
		} else {
			st.answer(sc, http.StatusForbidden, kit.ReasonRevoked, nil)
		}
		return
	}
	if !rec.holds(in.Consumer, now) {
		if rt.revoke {
			rt.handle(st, sc, r) // any key the record had may revoke it, from anywhere
			return
		}
		st.answer(sc, http.StatusForbidden, kit.ReasonRotatedAway, []byte(rec.consumer.ID().Fingerprint()))
		return
	}
	inList := rec.allows(st.clientAddr(r))
	ended := rec.state == stateReplaced || rec.state == stateRePair
	if inList && !ended { // a replaced or re-pair record never changes (13.8)
		if err := st.accepted(sc, rt.revoke); err != nil {
			st.answer(sc, http.StatusServiceUnavailable, "", nil)
			return
		}
		if rec.state == stateFrozen && rec.frozeNow {
			rec.frozeNow = false
			if !rt.revoke {
				st.answer(sc, http.StatusForbidden, kit.ReasonBackwards, nil)
				return
			}
		}
	}
	if !rt.revoke {
		if !rt.states[rec.state] {
			var body []byte
			if rec.state == stateReplaced {
				body = []byte(rec.replacedBy.Fingerprint())
			}
			st.answer(sc, http.StatusForbidden, stateReason[rec.state], body)
			return
		}
		if !inList {
			if !rec.addrWarned {
				rec.addrWarned = true
				st.audit(Event{Kind: KindAddress, Pair: shortPair(rec.pair), Name: rec.name, Addr: st.clientAddr(r).String(), NeedsYou: NeedsAddress})
			}
			st.answer(sc, http.StatusForbidden, kit.ReasonAddress, nil)
			return
		}
		if rt.epoch && !rec.epochOK(&in, now) {
			st.answer(sc, http.StatusForbidden, kit.ReasonEpoch, nil)
			return
		}
		if rt.grant && !rec.granted(rt.bundle) {
			st.answer(sc, http.StatusForbidden, kit.ReasonNoGrant, nil)
			return
		}
	}
	rt.handle(st, sc, r)
}

// accepted records what a request from an allowed address that passed
// checks 2 to 7, from a key the record holds, changes: the consumer moved
// to this tool's new key, the consumer's overlap ended (the new key's
// first request), the end of awaiting first use, the generation checks
// (6.7) and the last accepted time. A change of pairing state is written
// before the answer, and its audit records are queued only once it is; a
// failed write answers busy and keeps nothing.
//
// Check 8 runs both generation checks, on an active, confirmed record
// only, and never for a revoke (6.2, 12.4 item 2): a revoke is accepted
// in every state, so it neither freezes its record nor reports this tool
// went backwards. A record whose consumer went backwards is frozen, and
// the second check still runs on the same request. A revoke does not
// confirm a record awaiting first use either: it is tombstoned from
// there. serveSigned never calls this for a replaced or re-pair record.
func (st *state) accepted(sc *signedCall, revoke bool) error {
	rec, in, now := sc.rec, &sc.in, sc.now
	before := map[*record]record{}
	for _, r := range st.records {
		before[r] = *r
	}
	gen := st.gen
	changed := false
	var evs []Event
	if rec.hasOld && in.Audience.Equal(st.id.ID()) {
		rec.hasOld, rec.attached, changed = false, nil, true
	}
	if rec.inOverlap(now) && rec.consumer.ID().Equal(in.Consumer) {
		rec.prevUntil, changed = time.Time{}, true
		evs = append(evs, Event{Kind: KindOverlapEnded, Pair: shortPair(rec.pair), Fingerprint: rec.consumer.ID().Grouped(), Name: rec.name})
	}
	var all []*record
	switch rec.state {
	case stateAwaiting:
		if revoke {
			break // the tombstone is the revoke's only change (12.4 item 2)
		}
		rec.state, changed = stateActive, true
		if in.Generation > rec.peerGen {
			rec.peerGen, rec.peerGenAt = in.Generation, in.Time
		}
		evs = append(evs, Event{Kind: KindConfirmed, Pair: shortPair(rec.pair), Name: rec.name})
	case stateActive:
		if revoke {
			break
		}
		if in.Time > rec.peerGenAt && in.Generation < rec.peerGen {
			rec.state, rec.ended, rec.frozeNow, changed = stateFrozen, now, true, true
			evs = append(evs, Event{Kind: KindFrozen, Pair: shortPair(rec.pair), Name: rec.name, Reason: kit.ReasonBackwards, NeedsYou: NeedsPeerBack})
		} else if in.Generation > rec.peerGen {
			rec.peerGen, rec.peerGenAt, changed = in.Generation, in.Time, true
		}
		if in.SeenGeneration > st.gen {
			next, adopted := kit.AdoptGeneration(st.gen, in.SeenGeneration)
			for _, r := range st.records {
				if r.state == stateAwaiting || r.state == stateActive || r.state == stateDormant {
					all = append(all, r)
				}
			}
			for _, r := range all {
				if r != rec {
					r.state, r.ended = stateFrozen, now
				}
			}
			rec.state, rec.ended, changed = stateFrozen, now, true
			if adopted {
				st.gen = next - 1 // the change below adds the one
			}
			why := "adopted"
			if !adopted {
				why = "not-adopted"
			}
			evs = append(evs, Event{Kind: KindRolledBack, Fingerprint: in.Consumer.Grouped(), Name: rec.name, Reason: why, NeedsYou: NeedsSelfBack})
		}
	}
	rec.lastSeen = now
	if changed {
		st.gen++
	}
	if changed || now.Sub(rec.seenSaved) > 24*time.Hour {
		if err := st.save(); err != nil {
			for r, b := range before {
				*r = b
			}
			st.gen = gen
			return err
		}
		rec.seenSaved = now
	}
	for _, e := range evs {
		st.audit(e)
	}
	return nil
}

// consumerKey is the public key of a consumer key ID that a record holds
// or held (6.2 check 2: current, in overlap, retired, revoked, tombstoned).
func (st *state) consumerKey(id kit.KeyID) (kit.PublicKey, bool) {
	for _, r := range st.records {
		for _, k := range r.past {
			if k.ID().Equal(id) {
				return k, true
			}
		}
	}
	return kit.PublicKey{}, false
}

// audienceFor is 6.2 check 4: this tool's current key; for a record
// whose consumer has not moved yet, the previous key of this tool's
// rotation; for a tombstoned record, any old key this tool still keeps
// (the one Disconnect all replaced, or a rotation's the record had not
// followed yet), whose only answer is a signed revoked. It returns the
// key that signs the answer.
func (st *state) audienceFor(rec *record, aud kit.KeyID, now time.Time) (kit.Identity, bool) {
	if aud.Equal(st.id.ID()) {
		return st.id, true
	}
	if rec.state != stateRevoked && (!rec.hasOld || !rec.providerOld.Equal(aud)) {
		return kit.Identity{}, false
	}
	for _, o := range st.old {
		if o.id.ID().Equal(aud) && now.Before(o.until) {
			return o.id, true
		}
	}
	return kit.Identity{}, false
}

// allows is the record's optional address list (6.7).
func (r *record) allows(a netip.Addr) bool {
	if len(r.onlyFrom) == 0 {
		return true
	}
	for _, p := range r.onlyFrom {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// epochOK is the epoch check: both epochs the record's, or the previous
// value of a side in its rotation overlap.
func (r *record) epochOK(in *kit.Incoming, now time.Time) bool {
	c := in.EpochC == r.epochC || (r.inOverlap(now) && in.EpochC == r.epochC-1)
	p := in.EpochP == r.epochP || (r.hasOld && in.EpochP == r.epochP-1)
	return c && p
}

func (r *record) granted(bundle string) bool {
	for _, g := range r.grants {
		if g.Name == bundle {
			return true
		}
	}
	return false
}

func (r *record) grant(bundle string) kit.BundleVersion {
	for _, g := range r.grants {
		if g.Name == bundle {
			return g
		}
	}
	return kit.BundleVersion{}
}

// answer seals an answer for a record and counts it (9).
func (st *state) answer(sc *signedCall, status int, reason string, body []byte) {
	st.seal(sc.c, &sc.in, sc.signer, status, reason, body, sc.rec, sc.now)
	st.count(sc.rec, status, reason, sc.now)
}

// refuseStatement answers a statement its route refuses (one that does
// not read, names another record or audience, 6.1 and 12.4.3, or does
// not fit the record) with a signed 400. The statement has no effect.
// Its request passed checks 1 to 9, so from a key the record holds it
// counts as the route's accepted request (12.4.5): serveSigned already
// applied first use, the end of an overlap and the last accepted time,
// and the daily counters count it as accepted. From an older key the
// record no longer holds it changes nothing at all, and is counted as
// refused.
func (st *state) refuseStatement(sc *signedCall) {
	if !sc.rec.holds(sc.in.Consumer, sc.now) {
		st.answer(sc, http.StatusBadRequest, "", nil)
		return
	}
	st.seal(sc.c, &sc.in, sc.signer, http.StatusBadRequest, "", nil, sc.rec, sc.now)
	st.dayOf(sc.rec, sc.now).accepted++
}

// handleRevoke is revoke (6.6): the statement names this request's pair
// and audience (6.1, 12.4.3: otherwise a signed 400 and no change); the
// record, and its reverse record with it (3.10), is tombstoned and
// written, then the
// signed 200 revoked, and only then the audit records. A revoke signed by
// a key the record no longer holds raises Needs you: that key was
// replaced, by its holder (a revoke it still had pending) or by a thief
// (6.5); this tool cannot tell which.
func (st *state) handleRevoke(sc *signedCall, _ *http.Request) {
	if _, err := kit.RevokeFor(&sc.in.Request, sc.c.body); err != nil {
		st.refuseStatement(sc) // check 8 skipped it: no generation mark moves (12.4.5)
		return
	}
	in := Event{Kind: KindRevokeIn, Pair: shortPair(sc.rec.pair), Fingerprint: sc.in.Consumer.Grouped(), Name: sc.rec.name}
	after := []Event{}
	if !sc.rec.holds(sc.in.Consumer, sc.now) {
		after = append(after, Event{Kind: KindForeignRotation, Pair: shortPair(sc.rec.pair), Name: sc.rec.name, NeedsYou: NeedsForeign})
	}
	if err := st.tombstone(sc.rec, sc.now, "consumer", in); err != nil {
		st.answer(sc, http.StatusServiceUnavailable, "", nil)
		return
	}
	for _, e := range after {
		st.audit(e)
	}
	st.answer(sc, http.StatusOK, kit.ReasonRevoked, nil)
}

// handleIdentity is identity (3.5): frame("homelab/1 tls-identity v1",
// pair ID, epoch_p, tls value) for this connection.
func (st *state) handleIdentity(sc *signedCall, r *http.Request) {
	tlsP, ok := st.tlsOf(r)
	if !ok {
		st.answer(sc, http.StatusServiceUnavailable, "", nil)
		return
	}
	ch := kit.TLSChange{Pair: sc.rec.pair, EpochP: sc.rec.epochP, TLS: tlsP}
	body, err := ch.Frame()
	if err != nil {
		st.answer(sc, http.StatusServiceUnavailable, "", nil)
		return
	}
	st.answer(sc, http.StatusOK, "", body)
}

// handleView runs a view for a pair that holds its grant.
func (st *state) handleView(sc *signedCall, v View) {
	if v.Serve == nil {
		st.answer(sc, http.StatusNotFound, "", nil)
		return
	}
	a := v.Serve(ViewRequest{Pair: kit.KeyID(sc.rec.pair).Fingerprint(), Grant: sc.rec.grant(v.Bundle), Query: sc.c.query, Body: sc.c.body})
	if a.Status < 200 || a.Status > 599 || (a.Status >= 300 && a.Status < 400) || a.Status == http.StatusNotModified || a.Status == http.StatusPartialContent {
		a = ViewAnswer{Status: http.StatusInternalServerError}
	}
	st.answer(sc, a.Status, a.Reason, a.Body)
}

// handleRotate applies a consumer's rotation (6.5): both signatures by the
// key that signed this request (the record's current key, or its previous
// key for a retry) and by the new key, the pair, the consumer role, the
// epoch the record's plus 1, and an audience that is this tool's current
// or previous key for the record. An applied statement again gets the
// same 200 rotated; two statements from one old key for one epoch naming
// different new keys freeze the record; any other statement is ignored
// and recorded (a signed 400).
func (st *state) handleRotate(sc *signedCall, _ *http.Request) {
	rec, now := sc.rec, sc.now
	ignore := func() {
		st.audit(Event{Kind: KindRotationIgnored, Pair: shortPair(rec.pair), Name: rec.name, NeedsYou: NeedsRotationLost})
		st.refuseStatement(sc)
	}
	rot, err := kit.RotationFor(&sc.in.Request, sc.c.body, sc.pub) // its pair is this request's (12.4.3)
	if err != nil || rot.Role != kit.RoleConsumer {
		ignore()
		return
	}
	audOK := rot.Audience.Equal(st.id.ID()) || (rec.hasOld && rot.Audience.Equal(rec.providerOld))
	if !audOK {
		ignore()
		return
	}
	if rec.rotation != nil {
		prev, _, _, err := kit.ParseAttached(rec.rotation)
		if err == nil {
			if p, err := kit.ParseRotation(prev); err == nil && p.Old.Equal(rot.Old) && p.Epoch == rot.Epoch {
				if p.New == rot.New {
					st.answer(sc, http.StatusOK, "", []byte("rotated"))
					return
				}
				st.freeze(sc, KindRotationClash, NeedsConflict)
				return
			}
		}
	}
	if !rot.Old.Equal(rec.consumer.ID()) || rot.Epoch != rec.epochC+1 {
		ignore()
		return
	}
	before := *rec
	rec.prev, rec.prevUntil = rec.consumer, now.Add(st.lim.Overlap)
	rec.consumer, rec.epochC, rec.rotation = rot.New, rot.Epoch, append([]byte(nil), sc.c.body...)
	if !rec.had(rot.New.ID()) {
		rec.past = append(rec.past, rot.New)
	}
	st.gen++
	if err := st.save(); err != nil {
		*rec = before
		st.gen--
		st.answer(sc, http.StatusServiceUnavailable, "", nil)
		return
	}
	st.audit(Event{Kind: KindRotationIn, Pair: shortPair(rec.pair), Fingerprint: rot.New.ID().Grouped(), Name: rec.name})
	st.answer(sc, http.StatusOK, "", []byte("rotated"))
}

// freeze freezes the call's record, writes it and answers frozen.
func (st *state) freeze(sc *signedCall, kind, needs string) {
	rec := sc.rec
	was, wasEnded := rec.state, rec.ended
	rec.state, rec.ended = stateFrozen, sc.now
	st.gen++
	if err := st.save(); err != nil {
		rec.state, rec.ended = was, wasEnded
		st.gen--
		st.answer(sc, http.StatusServiceUnavailable, "", nil)
		return
	}
	st.audit(Event{Kind: kind, Pair: shortPair(rec.pair), Name: rec.name, NeedsYou: needs})
	st.answer(sc, http.StatusForbidden, kit.ReasonFrozen, nil)
}

// Errors RotateIdentity returns, each a fixed text.
var (
	ErrRotating        = errors.New("this tool's previous key change is still in progress: a paired tool has not moved to the new key yet")
	ErrPairingUnderWay = errors.New("a pairing is under way: close the pairing window, and let each pairing be allowed and first used, denied or expire, before changing this tool's key")
)

// RotateIdentity replaces this tool's identity key (6.5): one statement
// per live record (provider role, its epoch_p plus 1, the consumer's key
// as audience) signed by the old and the new key, attached to every
// signed answer for that record until its consumer addresses the new key.
// The old key is kept sealed for 30 days to answer requests still
// addressed to it; a record that has not moved by then needs re-pairing.
// It refuses while a pairing is under way (a window open, a request
// pending, a pair awaiting first use): those consumers know only the old
// key, and pending requests carry no rotation statement.
func (p *Provider) RotateIdentity() error {
	st := p.state()
	now := st.lock()
	defer st.mu.Unlock()
	if st.win != nil {
		return ErrPairingUnderWay
	}
	for _, pe := range st.pending {
		if pe.outcome == outcomePending {
			return ErrPairingUnderWay
		}
	}
	for _, r := range st.records {
		if r.state == stateAwaiting {
			return ErrPairingUnderWay
		}
	}
	for _, r := range st.records {
		if r.hasOld && r.state != stateRevoked && st.keptOld(r.providerOld, now) {
			return ErrRotating
		}
	}
	old, next := st.id, kit.NewIdentity()
	type was struct {
		r        *record
		epochP   uint64
		attached []byte
		prov     kit.KeyID
		hasOld   bool
	}
	var undo []was
	for _, r := range st.sortedRecords() {
		if r.state == stateRevoked || r.state == stateReplaced {
			continue
		}
		undo = append(undo, was{r, r.epochP, r.attached, r.providerOld, r.hasOld})
		att, err := kit.SignRotation(old, next, kit.Rotation{Pair: r.pair, Role: kit.RoleProvider, Epoch: r.epochP + 1,
			Audience: r.consumer.ID(), Time: uint64(now.Unix())})
		if err != nil {
			for _, u := range undo {
				u.r.epochP, u.r.attached, u.r.providerOld, u.r.hasOld = u.epochP, u.attached, u.prov, u.hasOld
			}
			return err
		}
		r.epochP++
		r.attached, r.providerOld, r.hasOld = att, old.ID(), true
	}
	st.old = append(st.old, &oldKey{id: old, until: now.Add(st.lim.OldKeys), why: whyRotated})
	st.id = next
	st.gen++
	if err := st.save(); err != nil {
		for _, u := range undo {
			u.r.epochP, u.r.attached, u.r.providerOld, u.r.hasOld = u.epochP, u.attached, u.prov, u.hasOld
		}
		st.old = st.old[:len(st.old)-1]
		st.id = old
		st.gen--
		next.Erase()
		return err
	}
	st.audit(Event{Kind: KindProviderRotated, Fingerprint: next.ID().Grouped()})
	return nil
}

// keptOld reports an old key of this tool that is kept and still valid.
func (st *state) keptOld(id kit.KeyID, now time.Time) bool {
	for _, o := range st.old {
		if o.id.ID().Equal(id) && now.Before(o.until) {
			return true
		}
	}
	return false
}

// DisconnectAll ends every pairing where this tool is the provider (6.6):
// each record is tombstoned, the window closes and pending requests are
// denied, and this tool's identity key is replaced. The old key is kept
// sealed for 30 days only to answer requests still addressed to it with
// a signed revoked. It is allowed under UI lockdown: it only removes
// access. The caller checked the password and the CSRF token.
func (p *Provider) DisconnectAll() error {
	st := p.state()
	now := st.lock()
	defer st.mu.Unlock()
	old, next := st.id, kit.NewIdentity()
	type was struct {
		r   record
		ptr *record
	}
	var undo []was
	for _, r := range st.records {
		undo = append(undo, was{*r, r})
		if r.state != stateRevoked {
			r.state, r.ended = stateRevoked, now
		}
		// A record still in this tool's rotation keeps naming that old
		// key, so it stays kept for its 30 days; the replaced key is kept
		// for 30 days whatever names it.
		if !r.hasOld {
			r.providerOld, r.hasOld = old.ID(), true
		}
		r.attached = nil
	}
	st.old = append(st.old, &oldKey{id: old, until: now.Add(st.lim.OldKeys), why: whyDisconnected})
	st.id = next
	st.gen++
	if err := st.save(); err != nil {
		for _, u := range undo {
			*u.ptr = u.r
		}
		st.old = st.old[:len(st.old)-1]
		st.id = old
		st.gen--
		next.Erase()
		return err
	}
	for _, pe := range st.pending {
		if pe.outcome == outcomePending {
			st.resolve(pe, outcomeDenied, "")
		}
	}
	st.closeWindow(now, "disconnect-all")
	st.audit(Event{Kind: KindDisconnectAll, Fingerprint: next.ID().Grouped()})
	return nil
}

// Resume makes a dormant pair active again (6.4); the caller checked the
// password or is the CLI.
func (p *Provider) Resume(pair string) error {
	st := p.state()
	now := st.lock()
	defer st.mu.Unlock()
	r := st.findPair(pair)
	if r == nil || r.state != stateDormant {
		return ErrNoPair
	}
	r.state, r.lastSeen = stateActive, now
	st.gen++
	if err := st.save(); err != nil {
		r.state = stateDormant
		st.gen--
		return err
	}
	st.audit(Event{Kind: KindDormant, Pair: shortPair(r.pair), Name: r.name, Reason: "resumed"})
	return nil
}

// dayCount is one pair's counters for one day (9): accepted requests, and
// refused ones by reason.
type dayCount struct {
	accepted    int
	refused     map[string]int
	listChanges int // changes of the requested bundle list recorded one by one today
	listOver    int // changes beyond BundleChangesPerDay, counted only
}

// dayOf is rec's counters for now's day (UTC). When the day changes it
// first writes every pair's counters for the day before to the audit.
func (st *state) dayOf(rec *record, now time.Time) *dayCount {
	day := now.UTC().Unix() / 86400
	if day != st.day {
		for pair, dc := range st.daily {
			st.audit(Event{Kind: KindPairDay, Pair: shortPair(pair), Accepted: dc.accepted, RefusedBy: dc.refused, ListChangesOverCap: dc.listOver})
		}
		st.daily = map[kit.PairID]*dayCount{}
		st.day = day
	}
	dc := st.daily[rec.pair]
	if dc == nil {
		dc = &dayCount{refused: map[string]int{}}
		st.daily[rec.pair] = dc
	}
	return dc
}

// count adds a signed answer to its pair's counters for the day.
func (st *state) count(rec *record, status int, reason string, now time.Time) {
	dc := st.dayOf(rec, now)
	if status < 300 {
		dc.accepted++
		return
	}
	key := reason
	if key == "" {
		key = strconv.Itoa(status)
	}
	dc.refused[key]++
}
