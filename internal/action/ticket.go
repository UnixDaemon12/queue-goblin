package action

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
)

// Ticket limits (S9).
const (
	// TicketLife is how long a ticket stays live after its preview.
	TicketLife = 5 * time.Minute
	// TicketsPerSession is the most tickets one session holds; the oldest
	// goes first.
	TicketsPerSession = 16
	// TicketsInAll is the most tickets in the store; the oldest goes first.
	TicketsInAll = 128
	// UsedTicketKept is how long a used ticket is kept, with its result,
	// so a second run with it sends nothing and says what the first did.
	UsedTicketKept = 10 * time.Minute
)

// TicketState is what S8 step 6 found for a posted ticket.
type TicketState uint8

// The ticket states.
const (
	// TicketUnknown: no such ticket, expired, another session's, or for
	// another target tuple. "This confirmation has expired. Nothing was
	// sent. Start again from the page."
	TicketUnknown TicketState = iota
	// TicketLive: may run.
	TicketLive
	// TicketRunning: used, its run in flight. "This action is already
	// running. Nothing more was sent."
	TicketRunning
	// TicketDone: used and finished. "Already done: <first result>".
	TicketDone
)

// Lookup is what Look found.
type Lookup struct {
	State TicketState
	// Plan is a copy of the ticket's plan, for a live ticket only.
	Plan Plan
	// Result is the first run's result, for a done ticket only.
	Result Result
}

// ticket is one stored ticket. Its token is never stored, only its digest
// as the map key. The session digest is a Secret and the plan's facts hold
// Secrets, so a ticket printed by mistake, in an unexported field too,
// shows neither; at the top level it prints its own line.
type ticket struct {
	session Secret
	plan    Plan
	created time.Time
	used    bool
	done    bool
	until   time.Time // a used ticket is forgotten then
	result  Result
}

// String names a ticket without its session or plan.
func (t ticket) String() string { return "action ticket" }

// GoString hides the ticket from %#v too.
func (t ticket) GoString() string { return t.String() }

// Format prints String for every verb (see Fact.Format).
func (t ticket) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, t.String()) }

// LogValue prints String in log/slog.
func (t ticket) LogValue() slog.Value { return slog.StringValue(t.String()) }

// TicketStore holds the single-use confirmation tickets (S9) in memory
// only, so a restart drops them. A ticket is bound to its session, its
// target tuple and its plan (with the services generation); it lives
// TicketLife, is used up only at S8 step 12 (Use), and is kept
// UsedTicketKept after that with its result. Tickets and their digests are
// secrets: the store never prints them. It is safe for concurrent use; the
// clock is injected. Sessions are named by their stored digest, never the
// cookie. Its state sits two pointers deep, as Strikes'.
type TicketStore struct{ *ticketRef }

// ticketRef is the first of the two pointers (see Strikes).
type ticketRef struct{ *ticketState }

// ticketState is what a TicketStore holds.
type ticketState struct {
	mu  sync.Mutex
	now func() time.Time
	by  map[[sha256.Size]byte]*ticket
}

// NewTicketStore makes an empty store with a clock (time.Now outside
// tests).
func NewTicketStore(now func() time.Time) (*TicketStore, error) {
	if now == nil {
		return nil, errors.New("action: the ticket store needs a clock")
	}
	return &TicketStore{&ticketRef{&ticketState{now: now, by: map[[sha256.Size]byte]*ticket{}}}}, nil
}

// String hides the store's contents.
func (s *TicketStore) String() string { return "action tickets" }

// GoString hides the store's contents from %#v too.
func (s *TicketStore) GoString() string { return s.String() }

// Format prints String for every verb and flag, so %d, %o and the like
// never print the tickets' digests.
func (s *TicketStore) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue prints String in log/slog.
func (s *TicketStore) LogValue() slog.Value { return slog.StringValue(s.String()) }

// Issue makes a new ticket for session holding a copy of plan, and gives
// it: 32 random bytes in base64url, 43 characters. Past TicketsPerSession
// for the session, or TicketsInAll in the store, the oldest goes.
func (s *TicketStore) Issue(session string, plan Plan) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked(session, plan)
}

func (s *TicketStore) issueLocked(session string, plan Plan) (string, error) {
	if session == "" {
		return "", errors.New("action: a ticket needs a session")
	}
	b := make([]byte, ticketBytes)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("action: no random bytes for a ticket")
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	now := s.now()
	s.sweepLocked(now)
	for s.countLocked(session) >= TicketsPerSession {
		s.dropOldestLocked(session)
	}
	for len(s.by) >= TicketsInAll {
		s.dropOldestLocked("")
	}
	s.by[sha256.Sum256([]byte(tok))] = &ticket{session: Hide(session), plan: plan.Clone(), created: now}
	return tok, nil
}

// Look finds the ticket for session whose target has the same tuple as t
// (S8 step 6). Anything else, a malformed token included, is
// TicketUnknown, so a stranger learns nothing.
func (s *TicketStore) Look(token, session string, t Target) Lookup {
	if s == nil {
		return Lookup{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tk := s.findLocked(token, session)
	if tk == nil || !tk.plan.Target.SameTuple(t) {
		return Lookup{}
	}
	switch {
	case tk.done:
		return Lookup{State: TicketDone, Result: tk.result}
	case tk.used:
		return Lookup{State: TicketRunning}
	}
	return Lookup{State: TicketLive, Plan: tk.plan.Clone()}
}

// Take uses up session's live ticket (S8 step 12: after the password, with
// the live state matched and the limits reserved) and says what it found:
//   - TicketLive: this call used it up; the run may send.
//   - TicketRunning: another run used it meanwhile and is in flight: 409
//     "This action is already running. Nothing more was sent."
//   - TicketDone: another run used it meanwhile and finished: "Already
//     done: <first result>" (Look gives the result).
//   - TicketUnknown: it expired or went meanwhile (a slow password check
//     and live re-read can outlast it): 409 "This confirmation has
//     expired. Nothing was sent. Start again from the page."
//
// On anything but TicketLive the caller releases its reservation and
// sends nothing.
func (s *TicketStore) Take(token, session string) TicketState {
	if s == nil {
		return TicketUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tk := s.findLocked(token, session)
	switch {
	case tk == nil:
		return TicketUnknown
	case tk.done:
		return TicketDone
	case tk.used:
		return TicketRunning
	}
	tk.used = true
	tk.until = s.now().Add(UsedTicketKept)
	return TicketLive
}

// Use is Take that reports only whether this call used the ticket up.
func (s *TicketStore) Use(token, session string) bool {
	return s.Take(token, session) == TicketLive
}

// Finish stores the result of session's used ticket, once; it is then kept
// UsedTicketKept. A live or unknown ticket is left as it is.
func (s *TicketStore) Finish(token, session string, r Result) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tk := s.findLocked(token, session)
	if tk == nil || !tk.used || tk.done {
		return
	}
	tk.done, tk.result = true, r
	tk.until = s.now().Add(UsedTicketKept)
}

// DropSession drops every ticket of session at once: the session ended
// (S25, sign-out, a password change).
func (s *TicketStore) DropSession(session string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, tk := range s.by {
		if tk.session.Value() == session {
			delete(s.by, k)
		}
	}
}

func (s *TicketStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.by)
}

// findLocked gives session's ticket for token, or nil.
func (s *TicketStore) findLocked(token, session string) *ticket {
	if session == "" || !validTicket(token) {
		return nil
	}
	s.sweepLocked(s.now())
	tk := s.by[sha256.Sum256([]byte(token))]
	if tk == nil || !tk.session.Equal(session) {
		return nil
	}
	return tk
}

// sweepLocked forgets expired tickets: live ones TicketLife after their
// preview, used ones at their until.
func (s *TicketStore) sweepLocked(now time.Time) {
	for k, tk := range s.by {
		end := tk.created.Add(TicketLife)
		if tk.used {
			end = tk.until
		}
		if !now.Before(end) {
			delete(s.by, k)
		}
	}
}

func (s *TicketStore) countLocked(session string) int {
	n := 0
	for _, tk := range s.by {
		if tk.session.Value() == session {
			n++
		}
	}
	return n
}

// dropOldestLocked drops the oldest ticket of session, or of the whole
// store for "".
func (s *TicketStore) dropOldestLocked(session string) {
	var oldest [sha256.Size]byte
	var at time.Time
	found := false
	for k, tk := range s.by {
		if session != "" && tk.session.Value() != session {
			continue
		}
		if !found || tk.created.Before(at) {
			oldest, at, found = k, tk.created, true
		}
	}
	if found {
		delete(s.by, oldest)
	}
}
