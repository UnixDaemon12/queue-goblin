package calllog

import (
	"slices"
	"sync"
	"time"
)

// Call counters (F12). Every call that goes through Call or CallHost is
// counted by the kind of app it went to, whether trace lines are on or
// not: how many calls, how many failed or got an HTTP error, and how many
// timed out. Only the kind is kept, one of AppKinds, never the path, the
// host or the instance, so the counts stay a small fixed set and name
// nothing about the setup. Kinds that are not apps (the reachability
// probe, alert destinations) are not counted.
//
// A look at the stack ends with EndLook, which also judges whether an app
// is slow: an app whose longest call in a look took 10 times its usual
// longest call (the median over its last looks) or more, and at least a
// second, has a slow look; three slow looks in a row make it slow. One
// slow look is noise and says nothing. Slow looks join the usual time
// too, so an app that stays slow becomes its new usual: after about 8
// looks in a row (half of slowWindow) it is no longer called slow.
//
// Transport counters (F12, H05): the response bytes Queue Goblin read and
// the new connections it opened, by kind, since start and in the latest
// look. Bytes are counted as a connector reads an answer's body (after
// any gzip the transport undid); a new connection is one a call had to
// open rather than reuse (Trace). Again by kind only.
//
// Errors are every failed call and every HTTP answer of 400 or above,
// including answers a connector expects and handles, such as a session
// handshake or a probe of a closed endpoint; a healthy setup can show
// some.

// AppKinds are the kinds counted: the apps, clients, media servers and
// hosts Queue Goblin reads, as each connector names its calls. A new copy
// each time, so no caller can change the list.
func AppKinds() []string { return slices.Clone(appKinds) }

// appKinds is AppKinds' list.
var appKinds = []string{
	"sonarr", "radarr", "prowlarr",
	"sabnzbd", "nzbget", "qbittorrent", "transmission", "deluge",
	"seerr", "jellyfin", "emby", "plex",
	"bazarr", "lidarr", "flaresolverr", "autobrr", "tautulli", "unpackerr", "maintainerr", "cleanuparr", "gluetun", "jackett", "tdarr",
	"docker", "proxmox",
}

// The slow-app rule's numbers.
const (
	slowWindow = 15              // looks kept per app for its usual time
	slowMinRef = 5               // looks needed before any look is judged
	slowFactor = 10              // a slow look takes this many times the usual
	slowFloor  = time.Second     // a look under this is never slow
	SlowLooks  = 3               // slow looks in a row before an app is slow
	maxCount   = ^uint64(0) >> 1 // counters stop here rather than wrap
)

// AppCalls is one kind of app's counts and timing, as of a look.
type AppCalls struct {
	Kind                       string
	Requests, Errors, Timeouts uint64        // since Queue Goblin started
	Bytes, NewConns            uint64        // response bytes read and new connections, since Queue Goblin started
	LookBytes, LookConns       uint64        // the same in the look that just ended
	Latest                     time.Duration // the longest call since the look before; 0 when none
	Usually                    time.Duration // the median of Latest over recent looks; 0 until slowMinRef looks
	SlowRun                    int           // slow looks in a row, up to this one
	Slow                       bool          // SlowRun >= SlowLooks
}

// Stats counts calls by kind. The zero value is ready.
type Stats struct {
	mu    sync.Mutex
	kinds map[string]*kindStats
}

type kindStats struct {
	requests, errors, timeouts uint64
	bytes, conns               uint64        // since start
	lookBytes, lookConns       uint64        // since the last EndLook
	longest                    time.Duration // since the last EndLook
	called                     bool          // a call was timed since the last EndLook
	ring                       []time.Duration
	next                       int
	run                        int
}

// stats is the process's counters, fed by Call and CallHost.
var stats Stats

// EndLook ends the process's look and gives every kind's counts.
func EndLook() []AppCalls { return stats.EndLook() }

// outcome is how one call went, for the counters.
type outcome int

const (
	callOK outcome = iota
	callError
	callTimeout
	callCancelled
)

// outcomeOf classes a call by its answer and error, as failure names it.
func outcomeOf(status int, err error) outcome {
	if err != nil {
		switch failure(err) {
		case "timeout":
			return callTimeout
		case "cancelled":
			return callCancelled
		}
		return callError
	}
	if status >= 400 || status == 0 {
		return callError
	}
	return callOK
}

func appKind(kind string) bool { return slices.Contains(appKinds, kind) }

// Record counts one call to kind that took took. A kind not in AppKinds
// is ignored. A cancelled call (Queue Goblin stopped waiting) counts as a
// call, never as an error, and its time is not used.
func (s *Stats) Record(kind string, status int, err error, took time.Duration) {
	if !appKind(kind) {
		return
	}
	o := outcomeOf(status, err)
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kindOf(kind)
	add := func(n *uint64) {
		if *n < maxCount {
			*n++
		}
	}
	add(&k.requests)
	switch o {
	case callError:
		add(&k.errors)
	case callTimeout:
		add(&k.timeouts)
	}
	if o != callCancelled {
		k.called = true
		k.longest = max(k.longest, took)
	}
}

// kindOf is kind's counters, made on first use. The caller holds mu.
func (s *Stats) kindOf(kind string) *kindStats {
	if s.kinds == nil {
		s.kinds = map[string]*kindStats{}
	}
	k := s.kinds[kind]
	if k == nil {
		k = &kindStats{}
		s.kinds[kind] = k
	}
	return k
}

// saturating adds n to *v, stopping at maxCount rather than wrapping.
func saturating(v *uint64, n uint64) {
	if n > maxCount-*v {
		*v = maxCount
		return
	}
	*v += n
}

// AddBytes counts n response bytes read from kind. A kind not in AppKinds
// is ignored.
func (s *Stats) AddBytes(kind string, n int) {
	if n <= 0 || !appKind(kind) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kindOf(kind)
	saturating(&k.bytes, uint64(n))
	saturating(&k.lookBytes, uint64(n))
}

// AddConn counts one new connection to kind. A kind not in AppKinds is
// ignored.
func (s *Stats) AddConn(kind string) {
	if !appKind(kind) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kindOf(kind)
	saturating(&k.conns, 1)
	saturating(&k.lookConns, 1)
}

// EndLook judges the look that just ended for every kind called in it and
// starts the next. A kind not called in it is not slow.
func (s *Stats) EndLook() []AppCalls {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AppCalls, 0, len(s.kinds))
	for kind, k := range s.kinds {
		a := AppCalls{Kind: kind, Requests: k.requests, Errors: k.errors, Timeouts: k.timeouts,
			Bytes: k.bytes, NewConns: k.conns, LookBytes: k.lookBytes, LookConns: k.lookConns}
		k.lookBytes, k.lookConns = 0, 0
		if !k.called {
			k.run = 0
		} else {
			a.Latest = k.longest
			if len(k.ring) >= slowMinRef {
				a.Usually = median(k.ring)
				if a.Latest >= slowFloor && a.Latest >= slowFactor*a.Usually {
					k.run++
				} else {
					k.run = 0
				}
			}
			if len(k.ring) < slowWindow {
				k.ring = append(k.ring, k.longest)
			} else {
				k.ring[k.next] = k.longest
				k.next = (k.next + 1) % slowWindow
			}
		}
		a.SlowRun, a.Slow = k.run, k.run >= SlowLooks
		k.longest, k.called = 0, false
		out = append(out, a)
	}
	slices.SortFunc(out, func(a, b AppCalls) int {
		switch {
		case a.Kind < b.Kind:
			return -1
		case a.Kind > b.Kind:
			return 1
		}
		return 0
	})
	return out
}

// median is the middle of d (the lower middle for an even count).
func median(d []time.Duration) time.Duration {
	c := slices.Clone(d)
	slices.Sort(c)
	return c[(len(c)-1)/2]
}
