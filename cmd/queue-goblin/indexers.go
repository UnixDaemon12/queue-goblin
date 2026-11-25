package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/indexers"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// scoreboard reads Prowlarr's statistics, indexer list and back-off records
// concurrently. Only the statistics are required; when another read fails,
// the report says so in its notes.
func scoreboard(ctx context.Context, p *arr.Client, days int, now time.Time) (indexers.Report, error) {
	var (
		wg                sync.WaitGroup
		stats             []arr.IndexerStat
		list              []arr.Indexer
		status            []arr.IndexerStatus
		err, lErr, stsErr error
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		stats, err = p.IndexerStats(ctx, now.Add(-time.Duration(days)*24*time.Hour), now)
	}()
	go func() { defer wg.Done(); list, lErr = p.Indexers(ctx) }()
	go func() { defer wg.Done(); status, stsErr = p.IndexerStatuses(ctx) }()
	wg.Wait()
	if err != nil {
		return indexers.Report{}, err
	}
	rep := indexers.Build(stats, list, status, days, now)
	if lErr != nil {
		rep.Notes = append(rep.Notes, fmt.Sprintf("Could not read Prowlarr's indexer list (%s). Every indexer counts as enabled, and indexers without activity are not listed.", redact.Error(lErr)))
	}
	if stsErr != nil {
		rep.Notes = append(rep.Notes, fmt.Sprintf("Could not read Prowlarr's back-off records (%s). An indexer Prowlarr has paused may show as OK.", redact.Error(stsErr)))
	}
	return rep, nil
}

func prowlarrClient(clients []*arr.Client) *arr.Client {
	for _, c := range clients {
		if c.Flavor() == arr.Prowlarr {
			return c
		}
	}
	return nil
}

func runIndexers(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin indexers", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	days := fs.Int("days", 7, "period in days (1 to 90)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || *days < 1 || *days > 90 {
		fmt.Fprintln(stderr, "usage: queue-goblin indexers [-json] [-days 1..90]")
		return 2
	}
	clients, err := loadClients(getenv, arr.Prowlarr)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	p := prowlarrClient(clients)
	if p == nil {
		fmt.Fprintln(stderr, "queue-goblin: the scoreboard needs Prowlarr: set QUEUE_GOBLIN_PROWLARR_URL and QUEUE_GOBLIN_PROWLARR_API_KEY_FILE")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rep, err := scoreboard(ctx, p, *days, time.Now())
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, "queue-goblin: cannot write JSON")
			return 1
		}
	} else {
		renderIndexers(stdout, rep)
	}
	switch rep.Worst() {
	case indexers.Fail:
		return exitLinksFail
	case indexers.Warn:
		return exitLinksWarn
	}
	return exitLinksOK
}

func renderIndexers(w io.Writer, rep indexers.Report) {
	c := trace.Clean
	fmt.Fprintf(w, "Indexers over the last %d days: %d grabs in total\n\n", rep.Days, rep.TotalGrabs)
	for _, n := range rep.Notes {
		fmt.Fprintf(w, "Note: %s\n\n", c(n))
	}
	fmt.Fprintf(w, "%-5s %-20s %7s %6s %9s %8s %9s\n", "", "indexer", "grabs", "share", "requests", "failed", "avg resp")
	for _, r := range rep.Rows {
		name := r.Name
		if len(name) > 20 {
			name = name[:19] + "…"
		}
		fmt.Fprintf(w, "%-5s %-20s %7d %5.0f%% %9d %7.0f%% %7.1f s\n", strings.ToUpper(string(r.Status))[:min(4, len(r.Status))],
			c(name), r.Grabs, r.Share*100, r.Requests, r.FailRate*100, r.AvgMs/1000)
		for _, n := range r.Notes {
			fmt.Fprintf(w, "      - %s\n", c(n))
		}
	}
}
