package main

import (
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/inflight"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
)

// liveFlight is the stalled tracker serve keeps between looks. It is one
// per process and keyed by app, queue entry, release and size, so a
// Settings save that rebuilds the clients keeps how long each download has
// not moved. It holds sizes and times only, in memory.
var liveFlight = inflight.NewTracker()

// inFlight is every download in the queues one look read, for the
// Downloads page; nil when the look asked no queue (no Sonarr or Radarr).
// Nothing in it is logged: titles stay on the signed-in pages.
func inFlight(queues []stuck.Queue, now time.Time) *inflight.Report {
	if len(queues) == 0 {
		return nil
	}
	r := inflight.Build(queues, liveFlight, now)
	return &r
}
