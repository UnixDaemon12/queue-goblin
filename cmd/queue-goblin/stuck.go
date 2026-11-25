package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// readQueues reads every client's queue concurrently.
func readQueues(ctx context.Context, clients []*arr.Client) []stuck.Queue {
	out := make([]stuck.Queue, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			entries, err := c.Queue(ctx)
			out[i] = stuck.Queue{Service: string(c.Flavor()), Entries: entries, Err: err}
		}()
	}
	wg.Wait()
	return out
}

func runStuck(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin stuck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin stuck [-json]")
		return 2
	}
	clients, err := loadClients(getenv, arr.Sonarr, arr.Radarr)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if len(clients) == 0 {
		fmt.Fprintln(stderr, "queue-goblin: no services configured; set QUEUE_GOBLIN_SONARR_URL/QUEUE_GOBLIN_SONARR_API_KEY and/or the RADARR equivalents")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var base stuck.Baseline
	if pc, err := loadClients(getenv, arr.Prowlarr); err == nil && len(pc) == 1 {
		// Best effort: without Prowlarr's numbers the patterns still show,
		// only without the "how busy is this indexer" context.
		if sb, err := scoreboard(ctx, pc[0], 7, time.Now()); err == nil {
			base = stuck.Baseline{Share: sb.Shares(), Days: 7}
		}
	}
	rep := stuck.BuildWith(readQueues(ctx, clients), base)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, "queue-goblin: cannot write JSON")
			return 1
		}
	} else {
		renderStuck(stdout, rep)
	}
	if rep.Total > 0 || len(rep.Errors) > 0 {
		return exitLinksWarn
	}
	return exitLinksOK
}

func renderStuck(w io.Writer, rep stuck.Report) {
	c := trace.Clean
	switch {
	case rep.Total == 0 && len(rep.Errors) > 0:
		fmt.Fprintln(w, "Nothing is stuck in the queues that could be read, but not every queue could be read (see the warnings below).")
	case rep.Total == 0:
		fmt.Fprintln(w, "Nothing is stuck: every queued download is progressing or importing.")
	default:
		fmt.Fprintf(w, "%d download(s) need attention", rep.Total)
		sep := " ("
		for _, svc := range []string{"sonarr", "radarr"} {
			if n := rep.PerService[svc]; n > 0 {
				fmt.Fprintf(w, "%s%s %d", sep, svc, n)
				sep = ", "
			}
		}
		fmt.Fprintln(w, ")")
	}
	for _, g := range rep.Groups {
		fmt.Fprintf(w, "\n[%s] %s (%d)\n", g.Severity, c(g.Title), len(g.Items))
		for _, it := range g.Items {
			fmt.Fprintf(w, "  - %-6s %s\n", it.Service, c(it.Label()))
			fmt.Fprintf(w, "           release: %s\n", c(it.Entry.Title))
			if it.Entry.Indexer != "" || it.Entry.Client != "" {
				fmt.Fprintf(w, "           from %s via %s", c(orDash(it.Entry.Indexer)), c(orDash(it.Entry.Client)))
				if !it.Entry.Added.IsZero() {
					fmt.Fprintf(w, ", added %s", it.Entry.Added.Local().Format("2006-01-02 15:04"))
				}
				fmt.Fprintln(w)
			}
			if it.Mismatch != "" {
				fmt.Fprintf(w, "           Possible wrong release: %s\n", c(it.Mismatch))
			}
		}
		for _, p := range g.Patterns {
			fmt.Fprintf(w, "  Pattern: %s\n", c(p))
		}
		if g.Hint != "" {
			fmt.Fprintf(w, "  Hint: %s\n", c(g.Hint))
		}
	}
	for _, e := range rep.Errors {
		fmt.Fprintf(w, "\nWarning: %s\n", c(e))
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
