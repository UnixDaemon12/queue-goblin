package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/setup"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// readSetup checks Sonarr's, Radarr's and Prowlarr's settings.
func readSetup(ctx context.Context, clients []*arr.Client) setup.Report {
	var apps []setup.App
	var prowlarr setup.Prowlarr
	for _, c := range clients {
		switch c.Flavor() {
		case arr.Prowlarr:
			prowlarr = c
		default:
			apps = append(apps, c)
		}
	}
	return setup.Run(ctx, apps, prowlarr)
}

func runSetup(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	all := fs.Bool("all", false, "also list the settings that are fine")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin setup [-json] [-all]")
		return 2
	}
	clients, err := loadClients(getenv, arr.Sonarr, arr.Radarr, arr.Prowlarr)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if len(clients) == 0 {
		fmt.Fprintln(stderr, "queue-goblin: no services configured; set QUEUE_GOBLIN_SONARR_URL, QUEUE_GOBLIN_RADARR_URL and/or QUEUE_GOBLIN_PROWLARR_URL with their key files")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rep := readSetup(ctx, clients)
	if *asJSON {
		if !writeJSON(stdout, stderr, rep) {
			return 1
		}
	} else {
		renderSetup(stdout, rep, *all)
	}
	switch {
	case rep.Worst == setup.Fail:
		return exitLinksFail
	case len(rep.Errors) > 0 || rep.Worst == setup.Warn:
		return exitLinksWarn
	}
	return exitLinksOK
}

func renderSetup(w io.Writer, r setup.Report, all bool) {
	c := trace.Clean
	fmt.Fprintf(w, "Setup: %d fine, %d notes, %d warnings, %d failures\n", r.Counts.OK, r.Counts.Info, r.Counts.Warn, r.Counts.Fail)
	app := ""
	for _, k := range r.Checks {
		if k.Status == setup.OK && !all {
			continue
		}
		if k.App != app {
			app = k.App
			fmt.Fprintf(w, "\n%s\n", strings.ToUpper(app[:1])+app[1:])
		}
		fmt.Fprintf(w, "  %-4s %s: %s", strings.ToUpper(k.Status), c(k.Name), c(k.Have))
		if k.Want != "" && k.Status != setup.OK {
			fmt.Fprintf(w, " (recommended: %s)", c(k.Want))
		}
		fmt.Fprintln(w)
		fmt.Fprintf(w, "       %s\n", c(k.Why))
		if k.Where != "" && k.Status != setup.OK {
			fmt.Fprintf(w, "       Where: %s\n", c(k.Where))
		}
		if k.Source != "" {
			fmt.Fprintf(w, "       Source: %s\n", c(k.Source))
		}
	}
	for _, e := range r.Errors {
		fmt.Fprintf(w, "error: %s\n", c(e))
	}
}
