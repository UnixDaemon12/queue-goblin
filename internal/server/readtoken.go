package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The read token's failure limit: wrong or missing tokens per client, an
// IPv6 /64 counting as one client, as for sign-in. Over it, the client gets
// 429 with Retry-After until its oldest counted failure is tokenFailWindow
// old, even with the right token: if the right token passed, the limit
// would tell a guesser when it hit the token and slow guessing not at all.
//
// The limit is per client, not global, so a guesser elsewhere never locks
// Prometheus or Orbit out. But hosts that share a client's address share its
// limit: behind one NAT, or behind a reverse proxy that is not in
// QUEUE_GOBLIN_TRUSTED_PROXIES, every host is one client. For IPv6, an address
// that has presented the right token is its own client from then on (for
// tokenKnownFor, while Queue Goblin runs), so other hosts in its /64 cannot lock it
// out; its own failures still count. Reaching the limit is logged, once per
// window per client, naming the address. A scraper whose token was wrong
// works again at most tokenFailWindow after it is fixed.
const (
	tokenFailLimit   = 10
	tokenFailMinutes = 5
	tokenFailWindow  = tokenFailMinutes * time.Minute
	tokenFailClients = 4096 // clients remembered at once, so memory stays bounded
	tokenKnownFor    = 30 * 24 * time.Hour
	tokenKnownMax    = 64 // IPv6 addresses remembered as having the right token
)

const (
	tokenRequired  = "a valid read token is required"
	tokenThrottled = "too many wrong read tokens from this address; try again later"
)

// tokenKey is the client a failure counts against.
type tokenKey struct {
	addr  netip.Addr
	exact bool // one IPv6 address that has presented the right token; else an IPv4 address or an IPv6 /64
}

// tokenBucket holds one client's failures in the window, oldest first.
type tokenBucket struct {
	fails  []time.Time
	warned time.Time // when reaching the limit was last logged
}

// tokenLimiter counts wrong or missing read tokens per client. The zero
// value is ready to use.
type tokenLimiter struct {
	mu    sync.Mutex
	fails map[tokenKey]*tokenBucket
	known map[netip.Addr]time.Time // IPv6 addresses that presented the right token, and when last
}

// keyLocked is the client addr counts as: an IPv6 address on its own once
// it has presented the right token, else its /64; an IPv4 address as it is.
func (t *tokenLimiter) keyLocked(addr netip.Addr, now time.Time) tokenKey {
	a := addr.Unmap().WithZone("")
	if !a.Is6() {
		return tokenKey{addr: a}
	}
	if seen, ok := t.known[a]; ok {
		if now.Sub(seen) < tokenKnownFor {
			return tokenKey{addr: a, exact: true}
		}
		delete(t.known, a)
	}
	p, _ := a.Prefix(64) // cannot fail for an IPv6 address
	return tokenKey{addr: p.Addr()}
}

// begin counts an attempt from addr as a failure before its token is
// checked, so attempts sent in parallel cannot all slip under the limit;
// passed takes it back when the token was right. It reports the client the
// attempt counts against, whether addr may try now and, if not, how long
// until it may (a refused attempt is not counted).
func (t *tokenLimiter) begin(addr netip.Addr, now time.Time) (tokenKey, bool, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := t.keyLocked(addr, now)
	if t.fails == nil {
		t.fails = map[tokenKey]*tokenBucket{}
	}
	b := t.fails[k]
	if b == nil {
		if len(t.fails) >= tokenFailClients {
			t.forgetLocked(now)
		}
		b = &tokenBucket{}
		t.fails[k] = b
	}
	i := 0
	for i < len(b.fails) && now.Sub(b.fails[i]) >= tokenFailWindow {
		i++
	}
	b.fails = b.fails[i:]
	if len(b.fails) >= tokenFailLimit {
		return k, false, b.fails[0].Add(tokenFailWindow).Sub(now)
	}
	b.fails = append(b.fails, now)
	return k, true, 0
}

// passed takes back the attempt begin counted against k, and remembers an
// IPv6 addr as a client of its own from now on.
func (t *tokenLimiter) passed(k tokenKey, addr netip.Addr, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if b := t.fails[k]; b != nil {
		if len(b.fails) > 0 {
			b.fails = b.fails[:len(b.fails)-1]
		}
		if len(b.fails) == 0 && b.warned.IsZero() {
			delete(t.fails, k)
		}
	}
	a := addr.Unmap().WithZone("")
	if !a.Is6() {
		return
	}
	if t.known == nil {
		t.known = map[netip.Addr]time.Time{}
	}
	if _, ok := t.known[a]; !ok && len(t.known) >= tokenKnownMax {
		oldest, at := netip.Addr{}, time.Time{}
		for x, seen := range t.known {
			if at.IsZero() || seen.Before(at) {
				oldest, at = x, seen
			}
		}
		delete(t.known, oldest)
	}
	t.known[a] = now
}

// failed reports whether a wrong token just took client k to the limit and
// Queue Goblin has not said so in the last tokenFailWindow: the caller logs it.
func (t *tokenLimiter) failed(k tokenKey, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.fails[k]
	if b == nil || len(b.fails) < tokenFailLimit || (!b.warned.IsZero() && now.Sub(b.warned) < tokenFailWindow) {
		return false
	}
	b.warned = now
	return true
}

// forgetLocked makes room for new clients: it drops the clients whose
// failures have all expired, then arbitrary ones (a map walk starts at a
// random place) until a sixteenth of the room is free. Freeing a batch keeps
// the work per new client small however many clients fail.
func (t *tokenLimiter) forgetLocked(now time.Time) {
	for k, b := range t.fails {
		if len(b.fails) == 0 || now.Sub(b.fails[len(b.fails)-1]) >= tokenFailWindow {
			delete(t.fails, k)
		}
	}
	for k := range t.fails {
		if len(t.fails) <= tokenFailClients-tokenFailClients/16 {
			break
		}
		delete(t.fails, k)
	}
}

// retryAfter is a Retry-After value: whole seconds, rounded up, at least 1.
func retryAfter(d time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(d.Seconds()))))
}

// bearerCredential is the token in an Authorization header that uses the
// Bearer scheme. The scheme is case-insensitive (RFC 9110, section 11.1)
// and is followed by one or more spaces (section 11.4); white space around
// the token is ignored, as it always was.
func bearerCredential(header string) (string, bool) {
	const scheme = "bearer"
	if len(header) <= len(scheme) || header[len(scheme)] != ' ' {
		return "", false
	}
	for i := 0; i < len(scheme); i++ {
		if c := header[i]; c != scheme[i] && c != scheme[i]-'a'+'A' {
			return "", false
		}
	}
	return strings.TrimSpace(header[len(scheme):]), true
}

// tokenCompare compares two digests in constant time; a variable so a test
// can see what it is given.
var tokenCompare = subtle.ConstantTimeCompare

// tokenSum is a SHA-256 digest.
type tokenSum = [sha256.Size]byte

// tokenDigest is the SHA-256 of the read token, made once at start so no
// request hashes the token itself; nil when no read token is set.
func tokenDigest(token string) *tokenSum {
	if token == "" {
		return nil
	}
	d := sha256.Sum256([]byte(token))
	return &d
}

// readTokenMatches reports whether header carries the token whose digest is
// want as a Bearer token. It compares SHA-256 digests, which always have the
// same length, and hashes only the guess, so the time it takes says nothing
// about how long the token is, whether one is set, or how much of it a guess
// got right. With no read token (want is nil), nothing matches.
func readTokenMatches(header string, want *tokenSum) bool {
	got, ok := bearerCredential(header)
	g := sha256.Sum256([]byte(got))
	var w tokenSum
	if want != nil {
		w = *want
	}
	same := tokenCompare(g[:], w[:]) == 1
	return same && ok && want != nil
}
