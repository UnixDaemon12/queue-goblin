package server

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/provider"
	hviews "github.com/UnixDaemon12/queue-goblin/internal/suite/views"
)

// SuiteLog is the provider's Auditor (pairing spec 9): one log line per
// audit record, at warn for what needs a person and info otherwise, and
// the records that raise Needs you kept in memory for Paired tools and the
// Overview: the newest 32, each for 7 days (documented defaults). A record
// holds no secret (provider.Event); the other tool's self-declared name is
// already printable text, and the log line quotes it. It prints only its
// name.
//
// With a journal (UseJournal) every record is also kept there, one
// journal event each (journal.RecordPairing: kind, short pair ID, a fixed
// reason word and counts only), so the audit survives a restart and the
// Needs-you items of the last 7 days come back from it. An admin's change
// is marked so, and the journal bounds those records apart from the rest.
// What the other tool causes reaches the journal at most suitePeerPerDay
// times per kind, pairing and UTC day, then once as an audit-capped record
// (the log keeps every one): a flood from a paired key, even a stolen one,
// evicts only older peer records. An admin may dismiss the item
// (Dismiss): that is one more record, the alerts it saw stay hidden, and
// a later alert raises the item again, whatever the clock says.
type SuiteLog struct {
	logf func(level, format string, args ...any)
	now  func() time.Time
	mu   sync.Mutex
	need []SuiteNeed // oldest first
	jr   *journal.Journal
	// The day's count of peer records per kind and pairing (admit).
	capDay string
	capN   map[string]int
}

// SuiteNeed is one Needs-you item from pairing: when, which tool (its
// self-declared name, or "Pairing"), and the whole sentence.
type SuiteNeed struct {
	At   time.Time
	Who  string
	Text string
	pair string // a bundles request's pairing: only its latest list is kept (12.4.5)
	// hidden: a dismissal saw it. A dismissal hides only the items there
	// when it was made, so no clock change hides a later alert.
	hidden bool
}

// Documented defaults of the Needs-you list.
const (
	suiteNeedsKept = 32
	suiteNeedsFor  = 7 * 24 * time.Hour
)

// Documented defaults of the journal's records of what the other tool, or
// a client without a pairing, causes: per kind, pairing and UTC day, the
// first suitePeerPerDay (suiteUnpairedPerDay for records without a
// pairing) are kept one by one, then one audit-capped record names the
// kind; the rest are logged only. At most suiteCapKeys kinds and pairings
// are counted in a day; past that, records are logged only.
const (
	suitePeerPerDay     = 20
	suiteUnpairedPerDay = 100
	suiteCapKeys        = 4096
	suiteCapped         = "audit-capped"
)

// NewSuiteLog makes the Auditor; logf is serve's logger, now the clock.
func NewSuiteLog(logf func(level, format string, args ...any), now func() time.Time) *SuiteLog {
	if logf == nil {
		logf = func(string, string, ...any) {}
	}
	if now == nil {
		now = time.Now
	}
	return &SuiteLog{logf: logf, now: now}
}

// String gives "server.SuiteLog".
func (l *SuiteLog) String() string { return "server.SuiteLog" }

// GoString gives the same as String.
func (l *SuiteLog) GoString() string { return l.String() }

// Format gives the same as String for every verb and flag.
func (l *SuiteLog) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, l.String()) }

// LogValue gives the same as String in log/slog.
func (l *SuiteLog) LogValue() slog.Value { return slog.StringValue(l.String()) }

// warnKinds are the records logged at warn even without a Needs-you text.
var warnKinds = map[string]bool{
	provider.KindTripwire: true, provider.KindStartCap: true, provider.KindWordsMismatch: true,
	provider.KindFrozen: true, provider.KindRolledBack: true, provider.KindForeignRotation: true,
	provider.KindAddress: true, provider.KindAuditDropped: true, provider.KindRotationClash: true,
	provider.KindDisconnectAll: true,
}

// Audit logs one record and keeps it when it raises Needs you.
func (l *SuiteLog) Audit(e provider.Event) {
	var b strings.Builder
	b.WriteString("pairing: ")
	b.WriteString(e.Kind)
	field := func(name, v string) {
		if v != "" {
			b.WriteString(" " + name + " ")
			b.WriteString(quoteName(v))
		}
	}
	field("pair", e.Pair)
	field("key", e.Fingerprint)
	field("name", e.Name)
	field("from", e.Addr)
	field("reason", e.Reason)
	field("bundles", e.Bundles)
	if e.Kind == provider.KindPreTrustRefused || e.Kind == provider.KindAuditDropped {
		n := e.Overflow
		for _, c := range e.Counts {
			n += c.Refused
		}
		b.WriteString(" count " + strconv.Itoa(n))
	}
	if e.Kind == provider.KindPairDay {
		b.WriteString(" accepted " + strconv.Itoa(e.Accepted))
		refused := 0
		for _, n := range e.RefusedBy {
			refused += n
		}
		b.WriteString(" refused " + strconv.Itoa(refused))
	}
	level := "info"
	if e.NeedsYou != "" || warnKinds[e.Kind] {
		level = "warn"
	}
	l.logf(level, "%s", b.String())
	at := e.At
	if at.IsZero() {
		at = l.now()
	}
	e.At = at
	rec := pairingRecord(e)
	l.mu.Lock()
	jr := l.jr
	keep := jr != nil && l.admit(&rec)
	l.mu.Unlock()
	if keep {
		if rec.Kind == suiteCapped {
			l.logf("warn", "pairing: more %s records today than the journal keeps; the log has every one", rec.Reason)
		}
		if err := jr.RecordPairing(rec); err != nil {
			l.logf("warn", "pairing: the audit record of %s was not kept", quoteName(e.Kind))
		}
	}
	if e.NeedsYou == "" {
		return
	}
	who := e.Name
	if who == "" {
		who = "Pairing"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keep(SuiteNeed{At: at, Who: who, Text: needsText(e)}, e.Kind, e.Pair)
}

// admit reports whether the journal keeps p, a record not of an admin's
// change past the day's cap, which it turns into the audit-capped record
// at the cap. The caller holds mu.
func (l *SuiteLog) admit(p *journal.PairingRecord) bool {
	if p.Admin {
		return true
	}
	if day := p.At.UTC().Format(time.DateOnly); day != l.capDay || l.capN == nil {
		l.capDay, l.capN = day, map[string]int{}
	}
	key := p.Kind + " " + p.Pair
	n, seen := l.capN[key]
	if !seen && len(l.capN) >= suiteCapKeys {
		return false
	}
	limit := suitePeerPerDay
	if p.Pair == "" {
		limit = suiteUnpairedPerDay
	}
	if n > limit {
		return false
	}
	l.capN[key] = n + 1
	if n == limit {
		*p = journal.PairingRecord{At: p.At, Kind: suiteCapped, Pair: p.Pair, Reason: p.Kind}
	}
	return true
}

// keep adds a Needs-you item. The caller holds mu.
func (l *SuiteLog) keep(n SuiteNeed, kind, pair string) {
	if (kind == provider.KindBundlesAsked || kind == provider.KindBundlesOverCap) && pair != "" {
		// Needs you shows only the latest requested list per pairing
		// (9, 12.4.5): the earlier item for that pairing goes.
		n.pair = pair
		l.need = slices.DeleteFunc(l.need, func(o SuiteNeed) bool { return o.pair == pair })
	}
	l.need = append(l.need, n)
	if len(l.need) > suiteNeedsKept {
		l.need = append([]SuiteNeed(nil), l.need[len(l.need)-suiteNeedsKept:]...)
	}
}

// suiteKinds are the audit record kinds the journal keeps by name; any
// other is kept as "unknown".
var suiteKinds = map[string]bool{}

func init() {
	for _, k := range []string{provider.KindWindowOpen, provider.KindWindowClose, provider.KindProvenStart, provider.KindFinish,
		provider.KindFinishFailed, provider.KindStartFailed, provider.KindPreTrustRefused, provider.KindAllow, provider.KindDeny,
		provider.KindWordsMismatch, provider.KindTripwire, provider.KindStartCap, provider.KindFirstUseExpired, provider.KindConfirmed,
		provider.KindRotationIn, provider.KindRotationIgnored, provider.KindRotationClash, provider.KindOverlapEnded,
		provider.KindProviderRotated, provider.KindRevokeIn, provider.KindRevoked, provider.KindDisconnectAll, provider.KindFrozen,
		provider.KindRolledBack, provider.KindDormant, provider.KindAddress, provider.KindRePair, provider.KindReplaced,
		provider.KindForeignRotation, provider.KindPairDay, provider.KindBundlesAsked, provider.KindBundlesOverCap,
		provider.KindGrant, provider.KindReverse, provider.KindReverseAddress, provider.KindAuditDropped} {
		suiteKinds[k] = true
	}
}

// suiteReasons are the provider's fixed reason words the journal keeps;
// any other reason is left out of the record.
var suiteReasons = map[string]bool{
	// where a change came from
	"ui": true, "cli": true, "unset": true,
	// why a window closed
	"words": true, "allow": true, "start-cap": true, "tripwire": true, "deny": true, "expired": true, "closed": true, "disconnect-all": true,
	// who revoked
	"admin": true, "first-use": true, "consumer": true,
	// the rest
	"resumed": true, "code-used-twice": true, "adopted": true, "not-adopted": true, "backwards": true,
}

// suiteAdminKinds are the records of an admin's change: kept within the
// journal's bound of admin records, never capped per day. A window closes
// once per window an admin opened, whoever closed it.
var suiteAdminKinds = map[string]bool{
	provider.KindWindowOpen: true, provider.KindWindowClose: true, provider.KindAllow: true, provider.KindDeny: true,
	provider.KindGrant: true, provider.KindProviderRotated: true, provider.KindDisconnectAll: true,
}

// suiteShort is the shape of a pair ID's short form (kit.KeyID.ShortID).
func suiteShort(s string) bool {
	if len(s) != 8 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", r) {
			return false
		}
	}
	return true
}

// pairingRecord is the journal's record of an audit record: its kind, its
// short pair ID, a fixed reason word, its counts and whether it raised
// Needs you. The fingerprint, the other tool's name, the address and the
// bundles never reach it.
func pairingRecord(e provider.Event) journal.PairingRecord {
	p := journal.PairingRecord{At: e.At, Kind: "unknown", NeedsYou: e.NeedsYou != "",
		Admin: suiteAdminKinds[e.Kind] || e.Kind == provider.KindRevoked && e.Reason == "admin"}
	if suiteKinds[e.Kind] {
		p.Kind = e.Kind
	}
	if suiteShort(e.Pair) {
		p.Pair = e.Pair
	}
	if suiteReasons[e.Reason] {
		p.Reason = e.Reason
	}
	switch e.Kind {
	case provider.KindPairDay:
		p.Accepted = max(e.Accepted, 0)
		for _, n := range e.RefusedBy {
			p.Refused += max(n, 0)
		}
	case provider.KindPreTrustRefused:
		p.Refused = max(e.Overflow, 0)
		for _, c := range e.Counts {
			p.Refused += max(c.Refused, 0)
		}
	case provider.KindAuditDropped:
		p.Lost = max(e.Overflow, 0)
	}
	return p
}

// suiteNeedsByKind is the Needs-you text of each kind that raises one,
// for the items read back from the journal after a restart.
var suiteNeedsByKind = map[string]string{
	provider.KindStartCap: provider.NeedsStartCap, provider.KindWordsMismatch: provider.NeedsWords,
	provider.KindTripwire: provider.NeedsTwice, provider.KindStartFailed: provider.NeedsFailure,
	provider.KindFinishFailed: provider.NeedsFailure, provider.KindFirstUseExpired: provider.NeedsFirstUse,
	provider.KindForeignRotation: provider.NeedsForeign, provider.KindFrozen: provider.NeedsPeerBack,
	provider.KindRolledBack: provider.NeedsSelfBack, provider.KindDormant: provider.NeedsDormant,
	provider.KindAddress: provider.NeedsAddress, provider.KindRePair: provider.NeedsRePair,
	provider.KindRotationIgnored: provider.NeedsRotationLost, provider.KindRotationClash: provider.NeedsConflict,
	provider.KindBundlesAsked: provider.NeedsBundles, provider.KindBundlesOverCap: provider.NeedsBundlesOften,
	provider.KindReverse: provider.NeedsReverse,
}

// UseJournal makes jr the durable home of the audit records, and reads
// back from it the Needs-you items of the last 7 days, each hidden when a
// dismissal after it in the journal saw it. Call it once, before the provider starts. A restored item
// names its pairing by short pair ID, since the journal keeps no name.
func (l *SuiteLog) UseJournal(jr *journal.Journal) {
	if l == nil || jr == nil {
		return
	}
	events := jr.Recent(0) // every event kept, newest first
	l.mu.Lock()
	defer l.mu.Unlock()
	l.jr = jr
	for i := len(events) - 1; i >= 0; i-- {
		p, ok := journal.ParsePairing(events[i])
		switch {
		case !ok:
		case p.Kind == journal.PairingDismissed:
			l.hide(p.Upto)
		case p.NeedsYou && suiteNeedsByKind[p.Kind] != "":
			e := provider.Event{Kind: p.Kind, NeedsYou: suiteNeedsByKind[p.Kind]}
			who := "Pairing"
			if p.Pair != "" {
				who = "Pair " + p.Pair
				e.Name = who
			}
			l.keep(SuiteNeed{At: p.At, Who: who, Text: needsText(e)}, p.Kind, p.Pair)
		}
	}
}

// ErrDismissLater refuses a dismissal that reaches past now.
var ErrDismissLater = errors.New("pairing: a dismissal cannot reach past now")

// Dismiss hides pairing's Needs-you alerts there now at or before upto:
// the time of the newest alert the admin saw, so one that came after
// stays, whatever its time. It is a record of its own, written first; the
// alerts' records stay as they are.
func (l *SuiteLog) Dismiss(upto time.Time) error {
	now := l.now()
	if upto.IsZero() || upto.After(now) {
		return ErrDismissLater
	}
	l.mu.Lock()
	jr := l.jr
	l.mu.Unlock()
	if jr != nil {
		if err := jr.RecordPairing(journal.PairingRecord{At: now, Kind: journal.PairingDismissed, Upto: upto, Admin: true}); err != nil {
			return err
		}
	}
	l.logf("info", "pairing: %s", journal.PairingDismissed)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hide(upto)
	return nil
}

// hide marks the items kept now at or before upto as dismissed. The caller
// holds mu.
func (l *SuiteLog) hide(upto time.Time) {
	for i := range l.need {
		if !l.need[i].At.After(upto) {
			l.need[i].hidden = true
		}
	}
}

// Records are the newest n pairing audit records the journal keeps,
// newest first; none without a journal.
func (l *SuiteLog) Records(n int) []journal.PairingRecord {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	jr := l.jr
	l.mu.Unlock()
	if jr == nil {
		return nil
	}
	var out []journal.PairingRecord
	for _, e := range jr.Recent(0) {
		if p, ok := journal.ParsePairing(e); ok {
			out = append(out, p)
			if len(out) == n {
				break
			}
		}
	}
	return out
}

// Needs are the Needs-you items of the last 7 days, newest first.
func (l *SuiteLog) Needs() []SuiteNeed {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := l.now().Add(-suiteNeedsFor)
	var out []SuiteNeed
	for i := len(l.need) - 1; i >= 0; i-- {
		if !l.need[i].hidden && l.need[i].At.After(cut) {
			out = append(out, l.need[i])
		}
	}
	return out
}

// needsText is the item's sentence: a text that names the other tool
// (provider.Needs* starting in lower case) gets its name in front.
func needsText(e provider.Event) string {
	t := e.NeedsYou
	if e.Kind == provider.KindBundlesAsked && e.Bundles != "" && t == provider.NeedsBundles {
		// The list the item stands for: bundle names, [a-z0-9-] each.
		t = "asks for " + strings.ReplaceAll(e.Bundles, ",", ", ") + ". Nothing changes until you grant it: queue-goblin pairs grant."
	}
	if t == "" || !unicode.IsLower(rune(t[0])) {
		return t
	}
	name := e.Name
	if name == "" {
		name = "The other tool"
	}
	return name + " " + t
}

// quoteName writes a remote or fixed value for the log: as it is when it
// is plain (letters, digits, and . : - _ space), otherwise quoted with Go
// escapes, so no byte of it can start a new line or look like a field.
func quoteName(v string) string {
	plain := true
	for _, r := range v {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(".:-_ ", r)) || r > unicode.MaxASCII {
			plain = false
			break
		}
	}
	if plain && !strings.Contains(v, " ") {
		return v
	}
	return strconv.Quote(v)
}

// SuiteGraphWithheld is the kind of the record GraphWithheld writes.
const SuiteGraphWithheld = "graph-withheld"

// GraphWithheld records that the homelab/1 graph view started being
// withheld (answered 503 with no reason, internal/suite/views), with the
// views' fixed reason word: one log warning and one journal record, so an
// admin can see why a paired tool gets no graph (H28). The views call it
// once per condition (views.Config.Withheld). Any other reason is left
// out of the record; nothing of the graph reaches it.
func (l *SuiteLog) GraphWithheld(reason string) {
	if l == nil {
		return
	}
	if reason != hviews.WithheldOverCap && reason != hviews.WithheldSelfTest {
		reason = ""
	}
	if l.logf != nil {
		l.logf("warn", "pairing: the graph view is withheld (%s); paired tools get no graph until it fits", cmp.Or(reason, "unknown"))
	}
	l.mu.Lock()
	jr := l.jr
	l.mu.Unlock()
	if jr == nil {
		return
	}
	if err := jr.RecordPairing(journal.PairingRecord{At: l.now(), Kind: SuiteGraphWithheld, Reason: reason}); err != nil && l.logf != nil {
		l.logf("warn", "pairing: the audit record of %s was not kept", SuiteGraphWithheld)
	}
}
