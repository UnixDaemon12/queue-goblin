package links

import (
	"context"
	"sync"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/probe"
)

// logDepth is how many recent error entries are read per application.
const logDepth = 200

// Gather collects evidence from every client concurrently. The API key is
// only sent to a service whose probe passed every layer, so a hijacked name,
// a wrong certificate or a stray redirect never receives it.
func Gather(ctx context.Context, p *probe.Prober, clients []*arr.Client) []Service {
	out := make([]Service, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = gatherOne(ctx, p, c)
		}()
	}
	wg.Wait()
	return out
}

func gatherOne(ctx context.Context, p *probe.Prober, c *arr.Client) Service {
	s := Service{Name: string(c.Flavor()), Flavor: c.Flavor(), Host: c.Host(), URL: c.URL()}
	s.Probe = p.Probe(ctx, c.URL(), c.StatusPath())
	if !s.Probe.Passed() {
		skipped := errSkipped
		s.StatusErr, s.HealthErr, s.LogsErr, s.IndexErr, s.AppsErr, s.QueriesErr = skipped, skipped, skipped, skipped, skipped, skipped
		return s
	}
	s.Status, s.StatusErr = c.Status(ctx)
	if s.StatusErr != nil {
		s.HealthErr, s.LogsErr, s.IndexErr, s.AppsErr, s.QueriesErr = s.StatusErr, s.StatusErr, s.StatusErr, s.StatusErr, s.StatusErr
		return s
	}
	var wg sync.WaitGroup
	run := func(f func()) {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}
	run(func() { s.Health, s.HealthErr = c.Health(ctx) })
	run(func() { s.Logs, s.LogsErr = c.Logs(ctx, "error", logDepth) })
	run(func() { s.Indexers, s.IndexErr = c.Indexers(ctx) })
	if c.Flavor() == arr.Prowlarr {
		run(func() { s.Apps, s.AppsErr = c.Applications(ctx) })
		run(func() { s.IndexerStatus, _ = c.IndexerStatuses(ctx) })
		run(func() { s.Queries, s.QueriesErr = c.IndexerHistory(ctx) })
	} else {
		run(func() { s.Grabs, s.GrabsErr = c.RecentGrabs(ctx, 50) })
	}
	wg.Wait()
	return s
}

type skippedError struct{}

func (skippedError) Error() string { return "not called because the connection checks failed" }

var errSkipped error = skippedError{}
