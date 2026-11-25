package auth

import (
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"sync"
	"time"
)

// Session is one signed-in browser.
type Session struct {
	CSRF    string
	Created time.Time
	Seen    time.Time
}

// Sessions is an in-memory store keyed by a digest of the cookie token. It
// prints as "auth.Sessions", for every fmt verb and in log/slog (String,
// GoString, Format, LogValue), and holds the digests two pointers deep:
// where fmt prints the fields instead of calling Format (%w with a format
// that is not a constant, an unexported field), it follows one pointer at
// most and prints the next as an address.
type Sessions struct {
	mu sync.Mutex
	*sessionsRef
	Idle     time.Duration
	Absolute time.Duration
	Max      int
	Now      func() time.Time
	// Ended, when set, is told of every session that ends, whatever the
	// reason: a sign-out or another Delete, DeleteAll (a password change),
	// the idle or absolute limit (when Get or Create's sweep finds it), and
	// the oldest one dropped past Max. The server drops what it keeps for
	// that session (its wrong-password counter, tickets and flashes), so a
	// dead session never holds them. It runs after the store's lock is
	// released, once per session; set it before the store is used.
	Ended func(Session)
}

// sessionsRef is the first of the two pointers (see Sessions).
type sessionsRef struct{ *sessionsByDigest }

// sessionsByDigest is what a Sessions holds.
type sessionsByDigest struct {
	byDigest map[string]*Session
}

// String gives "auth.Sessions".
func (s *Sessions) String() string { return "auth.Sessions" }

// GoString gives the same as String.
func (s *Sessions) GoString() string { return s.String() }

// Format gives the same as String for every verb and flag.
func (s *Sessions) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue gives the same as String in log/slog.
func (s *Sessions) LogValue() slog.Value { return slog.StringValue(s.String()) }

// NewSessions returns a store with Queue Goblin's defaults: 7 days idle, 30 days
// absolute (wall displays should not have to sign in daily), at most 64.
func NewSessions() *Sessions {
	return &Sessions{sessionsRef: &sessionsRef{&sessionsByDigest{byDigest: map[string]*Session{}}}, Idle: 7 * 24 * time.Hour,
		Absolute: 30 * 24 * time.Hour, Max: 64, Now: time.Now}
}

// Create starts a session and returns the cookie token (never stored).
func (s *Sessions) Create() (token string, sess Session) {
	s.mu.Lock()
	gone := s.sweepLocked()
	if len(s.byDigest) >= s.Max {
		var oldestKey string
		var oldest time.Time
		for k, v := range s.byDigest {
			if oldestKey == "" || v.Seen.Before(oldest) {
				oldestKey, oldest = k, v.Seen
			}
		}
		gone = s.dropLocked(gone, oldestKey)
	}
	token = Token(32)
	now := s.Now()
	ss := &Session{CSRF: Token(32), Created: now, Seen: now}
	s.byDigest[digest(token)] = ss
	s.unlockEnded(gone)
	return token, *ss
}

// Get returns the live session for token and refreshes its idle timer.
func (s *Sessions) Get(token string) (Session, bool) {
	if token == "" || len(token) > 128 {
		return Session{}, false
	}
	s.mu.Lock()
	k := digest(token)
	ss, ok := s.byDigest[k]
	if !ok {
		s.mu.Unlock()
		return Session{}, false
	}
	now := s.Now()
	if now.Sub(ss.Seen) > s.Idle || now.Sub(ss.Created) > s.Absolute {
		s.unlockEnded(s.dropLocked(nil, k))
		return Session{}, false
	}
	ss.Seen = now
	out := *ss
	s.mu.Unlock()
	return out, true
}

// Delete ends one session.
func (s *Sessions) Delete(token string) {
	s.mu.Lock()
	s.unlockEnded(s.dropLocked(nil, digest(token)))
}

// DeleteAll ends every session (after a password change).
func (s *Sessions) DeleteAll() {
	s.mu.Lock()
	gone := make([]Session, 0, len(s.byDigest))
	for _, v := range s.byDigest {
		gone = append(gone, *v)
	}
	s.byDigest = map[string]*Session{}
	s.unlockEnded(gone)
}

// sweepLocked drops the sessions past the idle or absolute limit and gives
// them.
func (s *Sessions) sweepLocked() []Session {
	now := s.Now()
	var gone []Session
	for k, v := range s.byDigest {
		if now.Sub(v.Seen) > s.Idle || now.Sub(v.Created) > s.Absolute {
			gone = s.dropLocked(gone, k)
		}
	}
	return gone
}

// dropLocked deletes the session under digest k, if there is one, and
// adds it to gone.
func (s *Sessions) dropLocked(gone []Session, k string) []Session {
	if v, ok := s.byDigest[k]; ok {
		delete(s.byDigest, k)
		gone = append(gone, *v)
	}
	return gone
}

// unlockEnded releases the lock, then tells Ended of each session in gone.
func (s *Sessions) unlockEnded(gone []Session) {
	ended := s.Ended
	s.mu.Unlock()
	if ended == nil {
		return
	}
	for _, v := range gone {
		ended(v)
	}
}

// Throttle limits failed sign-ins per client address and overall.
type Throttle struct {
	mu       sync.Mutex
	fails    map[netip.Addr][]time.Time
	global   []time.Time
	PerAddr  int           // failures allowed per address per Window
	Global   int           // failures allowed across all addresses per Window
	Window   time.Duration // sliding window
	Now      func() time.Time
	maxAddrs int
	// known holds addresses that signed in successfully in the last
	// knownFor: the global limit does not lock them out, so an attack from
	// many addresses cannot keep the admin from signing in.
	known map[netip.Addr]time.Time
}

const (
	knownFor = 30 * 24 * time.Hour
	maxKnown = 64
)

// key is the address a limit counts against: IPv6 by its /64, since one
// host usually holds a whole /64.
func key(a netip.Addr) netip.Addr {
	a = a.Unmap()
	if a.Is6() {
		p, err := a.Prefix(64)
		if err == nil {
			return p.Addr()
		}
	}
	return a
}

// NewThrottle returns Queue Goblin's defaults: 5 failures per address and 50
// overall per 15 minutes.
func NewThrottle() *Throttle {
	return &Throttle{fails: map[netip.Addr][]time.Time{}, PerAddr: 5, Global: 50,
		Window: 15 * time.Minute, Now: time.Now, maxAddrs: 4096, known: map[netip.Addr]time.Time{}}
}

// Begin counts an attempt from addr before its secret is checked, so
// attempts that run in parallel cannot all slip under the limit: each one
// counts as a failure until Succeed or Refund takes it back. It reports
// whether addr may try now and, if not, how long to wait (a refused attempt
// is not counted).
func (t *Throttle) Begin(addr netip.Addr) (bool, time.Duration) {
	addr = key(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.Now()
	t.global = prune(t.global, now, t.Window)
	t.fails[addr] = prune(t.fails[addr], now, t.Window)
	if len(t.fails[addr]) == 0 {
		delete(t.fails, addr)
	}
	if f := t.fails[addr]; len(f) >= t.PerAddr {
		return false, f[0].Add(t.Window).Sub(now)
	}
	if seen, ok := t.known[addr]; ok && now.Sub(seen) > knownFor {
		delete(t.known, addr)
	}
	if _, trusted := t.known[addr]; len(t.global) >= t.Global && !trusted {
		return false, t.global[0].Add(t.Window).Sub(now)
	}
	if _, ok := t.fails[addr]; !ok && len(t.fails) >= t.maxAddrs {
		for k := range t.fails { // bounded memory: drop an arbitrary entry
			delete(t.fails, k)
			break
		}
	}
	t.fails[addr] = append(t.fails[addr], now)
	t.global = append(t.global, now)
	return true, 0
}

// Refund takes back one attempt counted by Begin that tested no secret,
// for example because the two new passwords did not match.
func (t *Throttle) Refund(addr netip.Addr) {
	addr = key(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	if f := t.fails[addr]; len(f) > 0 {
		t.fails[addr] = f[:len(f)-1]
		if len(t.fails[addr]) == 0 {
			delete(t.fails, addr)
		}
	}
	t.refundGlobalLocked()
}

// Succeed clears an address's failures and takes back the attempt counted
// by Begin.
func (t *Throttle) Succeed(addr netip.Addr) {
	addr = key(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.fails, addr)
	t.refundGlobalLocked()
	if t.known == nil {
		t.known = map[netip.Addr]time.Time{}
	}
	if _, ok := t.known[addr]; !ok && len(t.known) >= maxKnown {
		oldest, at := netip.Addr{}, time.Time{}
		for k, v := range t.known {
			if at.IsZero() || v.Before(at) {
				oldest, at = k, v
			}
		}
		delete(t.known, oldest)
	}
	t.known[addr] = t.Now()
}

func (t *Throttle) refundGlobalLocked() {
	if len(t.global) > 0 {
		t.global = t.global[:len(t.global)-1]
	}
}

func prune(ts []time.Time, now time.Time, window time.Duration) []time.Time {
	i := 0
	for i < len(ts) && now.Sub(ts[i]) > window {
		i++
	}
	return ts[i:]
}
