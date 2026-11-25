package action

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
)

const (
	// MaxStrikes is the wrong passwords one session may give, on any
	// password form, before Queue Goblin ends it (S25). The third ends it.
	MaxStrikes = 3
	// StrikeKeep is how long an untouched counter is kept: a session's
	// absolute life (auth's 30 days), so a counter, and the mark of an
	// ended session, outlives its session.
	StrikeKeep = 30 * 24 * time.Hour
	// maxStrikeSessions bounds the counters. Sessions are fewer (auth
	// keeps at most 64) and only a session that checked a password or
	// ended gets one.
	maxStrikeSessions = 256
	// endedHold is how long the mark of an ended session is never dropped
	// to make room, even in a full store: longer than any request, so one
	// that passed the guard before the session was deleted finds the mark.
	endedHold = 10 * time.Minute
)

// strikeCount is one session's counter.
type strikeCount struct {
	fails    int  // wrong passwords since the last right one
	inflight int  // checks holding a slot now
	ended    bool // the session ended: never another slot
	guessed  bool // it ended by MaxStrikes wrong passwords (S25)
	seen     time.Time
}

// clean reports a counter that holds nothing worth keeping: dropping it
// and making it again later gives the same answers.
func (c *strikeCount) clean() bool { return c.fails == 0 && c.inflight == 0 && !c.ended }

// Strikes is the per-session wrong-password counter of S25, to be shared
// by every form that will check the Queue Goblin password inside a session: the
// planned fix-it actions, the Settings forms and the password change. No
// form uses it yet. Before the slow
// check a form takes a slot (Begin); a slot is free only while the
// session's failures plus its checks in flight are fewer than MaxStrikes,
// so parallel posts can never run more checks than that without a
// success. A session that ended (its third failure, or Forget) is kept
// as ended and never gets another slot, so a request that passed the
// guard before the server deleted the session cannot guess again. It
// lives in memory, is safe for concurrent use, and takes an injected
// clock. Sessions are named by their stored digest, never the cookie, and
// the counter never prints them: it prints "action strikes" for every fmt
// verb but %p and %T, and in log/slog. Its state sits two pointers deep:
// where fmt prints fields instead of calling Format (%w with a format that
// is not a constant, a value copy, an unexported field of another struct)
// it follows one pointer at most, so it shows an address, never a digest.
type Strikes struct{ *strikesRef }

// strikesRef is the first of the two pointers (see Strikes).
type strikesRef struct{ *strikesState }

// strikesState is what a Strikes holds.
type strikesState struct {
	mu  sync.Mutex
	now func() time.Time
	by  map[string]*strikeCount
}

// NewStrikes makes an empty counter with a clock (time.Now outside tests).
func NewStrikes(now func() time.Time) (*Strikes, error) {
	if now == nil {
		return nil, errors.New("action: the strike counter needs a clock")
	}
	return &Strikes{&strikesRef{&strikesState{now: now, by: map[string]*strikeCount{}}}}, nil
}

// String hides the session digests the counter holds.
func (s *Strikes) String() string { return "action strikes" }

// GoString hides them from %#v too.
func (s *Strikes) GoString() string { return s.String() }

// Format prints String for every verb and flag, so %d, %o and the like
// never print the digests.
func (s *Strikes) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue prints String in log/slog.
func (s *Strikes) LogValue() slog.Value { return slog.StringValue(s.String()) }

// Strike is one password check holding a slot. Exactly one of Succeed,
// Fail or Cancel resolves it; later calls do nothing, so a form can defer
// Cancel to give the slot back on every early return. It holds no digest,
// only its counter.
type Strike struct {
	s        *Strikes
	c        *strikeCount
	resolved bool // guarded by s.mu
}

// String hides the check's session digest.
func (k *Strike) String() string { return "action strike" }

// GoString hides it from %#v too.
func (k *Strike) GoString() string { return k.String() }

// Format prints String for every verb and flag.
func (k *Strike) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, k.String()) }

// LogValue prints String in log/slog.
func (k *Strike) LogValue() slog.Value { return slog.StringValue(k.String()) }

// Begin takes a slot for one password check in session, before the check
// runs. ok is false when none is free, and the form checks nothing: when
// EndedByWrongPasswords(session) it answers 401 "Your Queue Goblin password was
// wrong 3 times, so Queue Goblin signed you out. Sign in again."; when
// Ended(session) otherwise (signed out, password changed) it sends the
// browser to /login; else another check of this session is in flight, and
// it answers 429 with Retry-After: 5, "Another password check is running.
// Try again in a few seconds." An empty session never gets a slot, and
// nor does a new session when every kept counter holds a failure, a check
// in flight or an end less than 10 minutes old.
func (s *Strikes) Begin(session string) (k *Strike, ok bool) {
	if session == "" {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.sweepLocked(now)
	c := s.by[session]
	if c == nil {
		if !s.roomLocked(now) {
			return nil, false
		}
		c = &strikeCount{}
		s.by[session] = c
	}
	c.seen = now
	if c.ended || c.fails+c.inflight >= MaxStrikes {
		return nil, false
	}
	c.inflight++
	return &Strike{s: s, c: c}, true
}

// Ended reports whether session ended by S25 or Forget, so Begin will
// never give it a slot again.
func (s *Strikes) Ended(session string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.by[session]
	return c != nil && c.ended
}

// EndedByWrongPasswords reports whether session ended by its third wrong
// password (S25), as opposed to a sign-out or a password change; a later
// Forget keeps the reason. Begin's caller picks its answer by it.
func (s *Strikes) EndedByWrongPasswords(session string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.by[session]
	return c != nil && c.guessed
}

// Succeed resolves a right password: the slot is given back and the
// session's count goes back to 0.
func (k *Strike) Succeed() {
	k.resolve(func(c *strikeCount) { c.fails = 0 })
}

// Fail resolves a wrong password: the slot becomes a failure. ended is true
// for the session's third failure: the caller ends the session (and its
// tickets and flashes), logs at warn and records security:session-ended.
// The counter keeps the session as ended, so it never gets another slot.
func (k *Strike) Fail() (ended bool) {
	k.resolve(func(c *strikeCount) {
		c.fails++
		if c.fails >= MaxStrikes {
			ended = true
			c.ended, c.guessed = true, true
		}
	})
	return ended
}

// Cancel resolves a check that did not run (for example the sign-in limit
// refused it first): the slot is given back and nothing is counted.
func (k *Strike) Cancel() {
	k.resolve(func(*strikeCount) {})
}

// resolve gives the slot back and applies f, once. A check of a session
// that ended meanwhile only gives its slot back: it neither counts nor
// resets anything, and never reports a second end.
func (k *Strike) resolve(f func(*strikeCount)) {
	if k == nil || k.s == nil {
		return
	}
	k.s.mu.Lock()
	defer k.s.mu.Unlock()
	if k.resolved {
		return
	}
	k.resolved = true
	k.c.inflight--
	k.c.seen = k.s.now()
	if !k.c.ended {
		f(k.c)
	}
}

// Forget marks session as ended: it was signed out, the password was
// changed, or S25 ended it. Checks still in flight then count nowhere, and
// the session never gets another slot. It is kept like any counter, for
// StrikeKeep.
func (s *Strikes) Forget(session string) {
	if session == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.sweepLocked(now)
	c := s.by[session]
	if c == nil {
		if !s.roomLocked(now) {
			// Every kept counter holds a failure, a check in flight or a
			// young end; this session has none of them, so it is not kept.
			return
		}
		c = &strikeCount{}
		s.by[session] = c
	}
	c.ended, c.seen = true, now
}

func (s *Strikes) sessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.by)
}

// sweepLocked drops counters untouched for StrikeKeep with no check in
// flight: their sessions cannot live any longer.
func (s *Strikes) sweepLocked(now time.Time) {
	for k, c := range s.by {
		if c.inflight == 0 && !now.Before(c.seen.Add(StrikeKeep)) {
			delete(s.by, k)
		}
	}
}

// roomLocked makes room for one more counter when the bound is reached:
// it drops the clean counter seen longest ago, else the ended session
// with no check in flight, last seen at least endedHold ago, seen longest
// ago. It never drops a failure, a check in flight or a younger end, and
// reports whether there is room.
func (s *Strikes) roomLocked(now time.Time) bool {
	if len(s.by) < maxStrikeSessions {
		return true
	}
	for _, drop := range []func(*strikeCount) bool{
		(*strikeCount).clean,
		func(c *strikeCount) bool { return c.ended && c.inflight == 0 && !now.Before(c.seen.Add(endedHold)) },
	} {
		oldest, at := "", time.Time{}
		for k, c := range s.by {
			if drop(c) && (oldest == "" || c.seen.Before(at)) {
				oldest, at = k, c.seen
			}
		}
		if oldest != "" {
			delete(s.by, oldest)
			return true
		}
	}
	return false
}
