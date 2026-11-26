package journal

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Pairing's audit records (pairing spec 9, lane P7). The journal is their
// durable home: one event per record, of kind action, so the read token
// never sees them and no alert is sent for them, under a key of the form
// "pairing:" and the record's kind. Their text is made here from a few
// checked fields, never taken from the caller, so no code, key,
// signature, nonce, name or address can ride on it: the kind, the pair
// ID's 8-character short form, a fixed reason word, counts, and for a
// dismissal the time it reaches, and whether an admin made the change. An
// event is warn when the record raised Needs you, info otherwise. They are
// kept in journal.jsonl, appended, like every journal event, but within
// bounds of their own (MaxPairingAdmin, MaxPairingPeer), so no flood of
// them evicts another event, and no peer's record evicts an admin's.

// PairingPrefix starts the key of every pairing record.
const PairingPrefix = "pairing:"

// PairingDismissed is the kind of the record an admin's dismissal of
// pairing's Needs-you item writes: it hides the alerts up to Upto, and a
// later alert raises the item again. Nothing is removed.
const PairingDismissed = "needs-dismissed"

// PairingHref is where every pairing record links.
const PairingHref = "/paired"

// PairingRecord is one pairing audit record as the journal keeps it.
type PairingRecord struct {
	At       time.Time
	Kind     string // the audit record's kind: lower-case letters and hyphens
	Pair     string // the pair ID's short form, 8 Crockford characters, or ""
	Reason   string // a fixed reason word, or ""
	Accepted int    // pair-day: the signed requests accepted
	Refused  int    // pair-day and pre-trust: the requests refused
	Lost     int    // audit-dropped: the records lost
	Upto     time.Time
	NeedsYou bool // the record raised Needs you
	Admin    bool // an admin made the change: kept within MaxPairingAdmin
}

// pairingAdminMark ends the text of an admin's record.
const pairingAdminMark = ", by an admin"

var (
	pairingKind   = regexp.MustCompile(`^[a-z][a-z-]{0,39}$`)
	pairingReason = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	pairingShort  = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{8}$`)
)

// errPairing is every refusal of a pairing record: it never names what
// was refused.
var errPairing = errors.New("journal: not a pairing record")

// check reports whether every field has its shape.
func (p PairingRecord) check() bool {
	return !p.At.IsZero() && pairingKind.MatchString(p.Kind) &&
		(p.Pair == "" || pairingShort.MatchString(p.Pair)) &&
		(p.Reason == "" || pairingReason.MatchString(p.Reason)) &&
		p.Accepted >= 0 && p.Refused >= 0 && p.Lost >= 0 &&
		(p.Kind == PairingDismissed) == !p.Upto.IsZero()
}

// text is the record's sentence: "Pairing: kind, pair X, reason, accepted
// N, refused N, lost N, up to T, by an admin." with only the fields it has.
func (p PairingRecord) text() string {
	var b strings.Builder
	b.WriteString("Pairing: " + p.Kind)
	if p.Pair != "" {
		b.WriteString(", pair " + p.Pair)
	}
	if p.Reason != "" {
		b.WriteString(", " + p.Reason)
	}
	for _, n := range []struct {
		word string
		v    int
	}{{"accepted", p.Accepted}, {"refused", p.Refused}, {"lost", p.Lost}} {
		if n.v > 0 {
			b.WriteString(", " + n.word + " " + strconv.Itoa(n.v))
		}
	}
	if !p.Upto.IsZero() {
		b.WriteString(", up to " + p.Upto.UTC().Format(time.RFC3339Nano))
	}
	if p.Admin {
		b.WriteString(pairingAdminMark)
	}
	b.WriteString(".")
	return b.String()
}

// event is the journal event of the record.
func (p PairingRecord) event() Event {
	st := Info
	if p.NeedsYou {
		st = Warn
	}
	return Event{Time: p.At.UTC(), Key: PairingPrefix + p.Kind, Kind: KindAction, Status: st, Text: p.text(), Href: PairingHref}
}

// RecordPairing adds one pairing record. A field without its shape
// refuses the whole record, and nothing is kept. A record kept in memory
// but not written to journal.jsonl (a full or read-only disk) returns the
// write's error.
func (j *Journal) RecordPairing(p PairingRecord) error {
	if !p.check() {
		return errPairing
	}
	// The write's error is returned: its caller must say the record was
	// not kept. It is forgotten too, so it never reaches the disk later
	// (a rewrite) and does not take effect after a restart.
	return j.add(p.event(), true)
}

// ParsePairing reads a pairing record back from its event, as the journal
// wrote it; ok is false for any other event, or one whose text is not
// exactly the one its fields make.
func ParsePairing(e Event) (p PairingRecord, ok bool) {
	kind, found := strings.CutPrefix(e.Key, PairingPrefix)
	if !found || e.Kind != KindAction || e.Href != PairingHref || (e.Status != Info && e.Status != Warn) {
		return p, false
	}
	p = PairingRecord{At: e.Time, Kind: kind, NeedsYou: e.Status == Warn}
	body, found := strings.CutPrefix(e.Text, "Pairing: "+kind)
	if !found || !strings.HasSuffix(body, ".") {
		return PairingRecord{}, false
	}
	body = strings.TrimSuffix(body, ".")
	if body != "" {
		if !strings.HasPrefix(body, ", ") {
			return PairingRecord{}, false
		}
		for _, part := range strings.Split(body[2:], ", ") {
			word, rest, _ := strings.Cut(part, " ")
			n, nerr := strconv.Atoi(rest)
			switch {
			case ", "+part == pairingAdminMark:
				p.Admin = true
			case word == "pair":
				p.Pair = rest
			case word == "accepted" && nerr == nil:
				p.Accepted = n
			case word == "refused" && nerr == nil:
				p.Refused = n
			case word == "lost" && nerr == nil:
				p.Lost = n
			case strings.HasPrefix(part, "up to "):
				t, err := time.Parse(time.RFC3339Nano, strings.TrimPrefix(part, "up to "))
				if err != nil {
					return PairingRecord{}, false
				}
				p.Upto = t
			default:
				p.Reason = part
			}
		}
	}
	if !p.check() || p.event().Text != e.Text {
		return PairingRecord{}, false
	}
	return p, true
}
