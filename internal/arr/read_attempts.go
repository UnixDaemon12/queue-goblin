package arr

import (
	"context"
	"math"
	"sync"
)

// ReadAttemptCount is an application-layer read count. AtLeast means attempts
// exceeded the bounded counter and Count is a lower bound, not an exact total.
type ReadAttemptCount struct {
	Count   uint32
	AtLeast bool
}

// ReadAttempts is a value snapshot. It contains only fixed app-type counters,
// not the identity of any client instance or request.
type ReadAttempts struct {
	Sonarr, Radarr, Prowlarr ReadAttemptCount
}

type readAttemptKey struct{}

// ReadAttemptScope owns one collection's counters. Workers share the scope via
// their context; only the completed collection retains the counts, by value.
type ReadAttemptScope struct {
	mu     sync.Mutex
	counts ReadAttempts
}

func WithReadAttemptScope(ctx context.Context) (context.Context, *ReadAttemptScope) {
	scope := new(ReadAttemptScope)
	return context.WithValue(ctx, readAttemptKey{}, scope), scope
}

func (s *ReadAttemptScope) Counts() ReadAttempts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts
}

func recordReadAttempt(ctx context.Context, flavor Flavor) {
	scope, ok := ctx.Value(readAttemptKey{}).(*ReadAttemptScope)
	if !ok {
		return
	}
	scope.mu.Lock()
	defer scope.mu.Unlock()
	var count *ReadAttemptCount
	switch flavor {
	case Sonarr:
		count = &scope.counts.Sonarr
	case Radarr:
		count = &scope.counts.Radarr
	case Prowlarr:
		count = &scope.counts.Prowlarr
	default:
		return
	}
	if count.Count == math.MaxUint32 {
		count.AtLeast = true
	} else {
		count.Count++
	}
}
