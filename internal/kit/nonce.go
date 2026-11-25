package kit

import (
	"fmt"
	"io"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultNoncesPerKey is the nonce cache's cap per key (6.2, check 7), a
// documented default, and its floor: a consumer sends one provider at
// most N = 1,024 signed requests per key in any 360 s (set 2's polling
// rule), so a lower cap could answer an honest consumer busy. N fits only
// with that window read as closed (361 whole seconds, the span of check
// 5's window) and revokes counted (13.3).
const DefaultNoncesPerKey = 1024

// MaxNoncesPerKey is the highest cap NewNonceCache takes (13.3). The cap
// bounds the memory one key can pin. Each key keeps its nonces in
// timestamp order, so a Check costs only what has expired since that
// key's last Check, and a key at its cap never slows another.
// 65,536 is 64 times the floor: room for any honest polling plan.
const MaxNoncesPerKey = 65536

// NonceVerdict is check 7's outcome.
type NonceVerdict int

const (
	// NonceFresh: not seen; stored (but for a revoke into a full cache).
	NonceFresh NonceVerdict = iota
	// NonceReplay: seen within its window: a signed 401 replay.
	NonceReplay
	// NonceBusy: the key's cache is full: a signed 503 busy. Nothing is
	// evicted.
	NonceBusy
)

// NonceCache is check 7's cache (6.2): (key ID, nonce) pairs, each kept
// until its request's own timestamp is more than 5 minutes old, capped
// per key. A full cache refuses new requests rather than evicting, but
// never a revoke. It lives in memory only: the start-up floor (check 6)
// covers what a restart forgets. Only requests that passed checks 2 to 6
// reach it. It prints as "kit.NonceCache" for every fmt verb and in
// log/slog, and is safe for concurrent use: each key has its own lock and
// keeps its nonces in expiry order, so a check costs only what has
// expired for its own key, and checks for different keys share only the
// key map's read lock. A caller that serialises its checks under a lock
// of its own (Queue Goblin's provider does) gets the expiry bound but no
// concurrency from the per-key lock. The idle drop changes no verdict but
// for a wall-clock step back (13.3): a key keeps every nonce until it has
// expired. The zero NonceCache, which NewNonceCache returns with its
// error, holds nothing and fails closed: Check answers busy to every
// request, a revoke included, and Len and Keys are 0.
type NonceCache struct{ cache **nonceState }

// nonceState is what a NonceCache holds. Lock order: mu, then a key's
// own lock; nothing takes mu while it holds a key's lock.
type nonceState struct {
	mu     sync.RWMutex
	perKey int
	ids    map[KeyID]*keyNonces // each key ID's nonces
	// idle is the Unix second of the last sweep for keys whose every
	// nonce has expired; math.MinInt64 before the first.
	idle atomic.Int64
	// elapsed is the time from a key's last check to now for the idle
	// drop: time.Time.Sub, which reads the monotonic clock when both
	// times carry it. Tests set it.
	elapsed func(from, to time.Time) time.Duration
	// beforeLock, when set, runs between a key's lookup and its lock in
	// Check. Tests set it.
	beforeLock func(KeyID)
}

// keyNonces is one key's nonces, under its own lock.
type keyNonces struct {
	mu     sync.Mutex
	seen   map[[16]byte]int64 // nonce -> its request's timestamp
	order  []heldNonce        // a min-heap on ts: the next to expire on top
	newest int64              // the highest timestamp held
	at     time.Time          // the now of the key's last check
	gone   bool               // dropped from the cache: look the key up again
}

// heldNonce is a nonce and its request's timestamp, in the expiry heap.
// The timestamp is compared as expired compares it, as a signed number.
type heldNonce struct {
	ts    int64
	nonce [16]byte
}

// String gives "kit.NonceCache".
func (NonceCache) String() string { return "kit.NonceCache" }

// GoString gives "kit.NonceCache".
func (c NonceCache) GoString() string { return c.String() }

// Format gives "kit.NonceCache" for every verb and flag.
func (c NonceCache) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives "kit.NonceCache" in log/slog.
func (c NonceCache) LogValue() slog.Value { return slog.StringValue(c.String()) }

// NewNonceCache makes a cache holding at most perKey nonces per key; 0
// means DefaultNoncesPerKey. A cap below DefaultNoncesPerKey or above
// MaxNoncesPerKey is refused with the zero NonceCache (13.3).
func NewNonceCache(perKey int) (NonceCache, error) {
	if perKey == 0 {
		perKey = DefaultNoncesPerKey
	}
	if perKey < DefaultNoncesPerKey {
		return NonceCache{}, malformed("a nonce cache holds at least 1024 nonces per key")
	}
	if perKey > MaxNoncesPerKey {
		return NonceCache{}, malformed("a nonce cache holds at most 65536 nonces per key")
	}
	return newNonceCache(perKey), nil
}

// newNonceCache makes a cache of any cap: the nonces vector's 3 is a test
// value, never a configuration.
func newNonceCache(perKey int) NonceCache {
	st := &nonceState{perKey: perKey, ids: map[KeyID]*keyNonces{}, elapsed: func(from, to time.Time) time.Duration { return to.Sub(from) }}
	st.idle.Store(math.MinInt64)
	return NonceCache{&st}
}

// state is what the cache holds, or nil for the zero NonceCache.
func (c NonceCache) state() *nonceState {
	if c.cache == nil {
		return nil
	}
	return *c.cache
}

// Check looks up and records (id, nonce) for a request whose timestamp is
// ts, at now. A revoke is checked like any request, but when the key's
// cache is full it is let through without being stored: a revoke is
// idempotent, so a replay only revokes again, and a thief who fills a
// key's cache cannot block its revoke. The zero NonceCache answers busy,
// a revoke included: with no cache, no replay can be checked.
//
// Once per second of now, Check first drops every key whose newest
// nonce, plus check 5's 60 s ahead, has expired and that no check has
// used for more than 5 minutes (dropIdle), so a key no request uses any
// more holds no memory.
func (c NonceCache) Check(id KeyID, nonce [16]byte, ts uint64, now time.Time, revoke bool) NonceVerdict {
	st := c.state()
	if st == nil {
		return NonceBusy
	}
	st.dropIdle(now)
	for {
		k := st.key(id)
		if st.beforeLock != nil {
			st.beforeLock(id)
		}
		k.mu.Lock()
		if k.gone {
			k.mu.Unlock()
			continue
		}
		v := k.check(nonce, int64(ts), now, revoke, st.perKey)
		k.mu.Unlock()
		return v
	}
}

// key is id's entry, made when it has none.
func (st *nonceState) key(id KeyID) *keyNonces {
	st.mu.RLock()
	k := st.ids[id]
	st.mu.RUnlock()
	if k != nil {
		return k
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if k = st.ids[id]; k == nil {
		k = &keyNonces{seen: map[[16]byte]int64{}}
		st.ids[id] = k
	}
	return k
}

// check is Check for one key, under its lock: drop what has expired,
// then replay, busy (fresh and unstored for a revoke), or fresh and
// stored.
func (k *keyNonces) check(nonce [16]byte, ts int64, now time.Time, revoke bool, perKey int) NonceVerdict {
	k.at = now
	for len(k.order) > 0 && expired(k.order[0].ts, now) {
		delete(k.seen, k.order[0].nonce)
		k.pop()
	}
	if _, ok := k.seen[nonce]; ok {
		return NonceReplay
	}
	if len(k.seen) >= perKey {
		if revoke {
			return NonceFresh
		}
		return NonceBusy
	}
	if len(k.seen) == 0 || ts > k.newest {
		k.newest = ts
	}
	k.seen[nonce] = ts
	k.push(heldNonce{ts, nonce})
	return NonceFresh
}

// push adds h to the expiry heap.
func (k *keyNonces) push(h heldNonce) {
	k.order = append(k.order, h)
	i := len(k.order) - 1
	for i > 0 {
		p := (i - 1) / 2
		if k.order[p].ts <= k.order[i].ts {
			break
		}
		k.order[p], k.order[i] = k.order[i], k.order[p]
		i = p
	}
}

// pop removes the heap's top.
func (k *keyNonces) pop() {
	n := len(k.order) - 1
	k.order[0] = k.order[n]
	k.order = k.order[:n]
	if n == 0 {
		k.order = nil
		return
	}
	i := 0
	for {
		l, r, m := 2*i+1, 2*i+2, i
		if l < n && k.order[l].ts < k.order[m].ts {
			m = l
		}
		if r < n && k.order[r].ts < k.order[m].ts {
			m = r
		}
		if m == i {
			return
		}
		k.order[m], k.order[i] = k.order[i], k.order[m]
		i = m
	}
}

// dropIdle drops, at most once per second of now, every key that holds
// nothing, or whose newest nonce's timestamp plus 60 s (check 5's
// furthest ahead) has expired at now and that has had no check for more
// than 5 minutes on the monotonic clock (elapsed). The monotonic
// condition keeps a forward step of the wall clock from dropping every
// idle key's nonces: a check at the stepped time drops only what has
// expired for the key it checks, as the single cache did. The 60 s keeps
// a key whose newest request came from up to 60 s ahead from going
// before that request's own 5 minutes are up. A wall-clock step back of
// D seconds can still reopen the nonces of keys dropped as idle in the
// last D - 60 seconds (13.3). Times without a monotonic reading fall
// back to the wall clock. One caller per second does it; the others go
// on.
func (st *nonceState) dropIdle(now time.Time) {
	sec := now.Unix()
	last := st.idle.Load()
	if last == sec || !st.idle.CompareAndSwap(last, sec) {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for id, k := range st.ids {
		k.mu.Lock()
		if len(k.seen) == 0 || (expired(k.newest+int64(MaxAhead/time.Second), now) && st.elapsed(k.at, now) > MaxBehind) {
			k.gone = true
			delete(st.ids, id)
		}
		k.mu.Unlock()
	}
}

// Len is how many nonces the cache holds for id, expired ones included
// until the key's next Check or until the key is dropped as idle; 0 for
// the zero NonceCache.
func (c NonceCache) Len(id KeyID) int {
	st := c.state()
	if st == nil {
		return 0
	}
	st.mu.RLock()
	k := st.ids[id]
	st.mu.RUnlock()
	if k == nil {
		return 0
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gone {
		return 0
	}
	return len(k.seen)
}

// Keys is how many key IDs the cache holds nonces for; 0 for the zero
// NonceCache.
func (c NonceCache) Keys() int {
	st := c.state()
	if st == nil {
		return 0
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	return len(st.ids)
}

// expired: the request's timestamp is more than 5 minutes old, so check 5
// refuses a replay of it on its own.
func expired(ts int64, now time.Time) bool {
	return now.Unix()-ts > int64(MaxBehind/time.Second)
}
