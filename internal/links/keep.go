package links

import (
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
)

// HistoryKeeper keeps Prowlarr's last good history read for one look, so a
// single failed read (a timeout on a busy Prowlarr) does not change what
// Prowlarr's records prove for that look. For is the refresh interval: the
// read from the look before stands in, once, when it is at most For and a
// minute old by the wall clock. A second failed read in a row, an older
// read, or a look at which Prowlarr itself could not be read leaves the
// history unread, as without a keeper.
type HistoryKeeper struct {
	For time.Duration

	mu   sync.Mutex
	last []arr.IndexerQuery
	at   time.Time // when last was read; zero when the last look's read failed
}

// Keep fills in Prowlarr's failed history read in svcs from the look
// before, setting QueriesFrom so the evidence can say so, and remembers a
// good read for the next look. It runs between Gather and Evaluate.
func (k *HistoryKeeper) Keep(svcs []Service, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i := range svcs {
		s := &svcs[i]
		if s.Flavor != arr.Prowlarr {
			continue
		}
		last, at := k.last, k.at
		k.last, k.at = nil, time.Time{}
		switch {
		case s.StatusErr != nil:
		case s.QueriesErr == nil:
			k.last, k.at = s.Queries, now
		case !at.IsZero() && now.Round(0).Sub(at.Round(0)) <= k.For+time.Minute:
			s.Queries, s.QueriesErr, s.QueriesFrom = last, nil, at
		}
	}
}
