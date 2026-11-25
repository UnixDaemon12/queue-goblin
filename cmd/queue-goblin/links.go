package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/probe"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// Exit codes for links, so scripts and monitors can act on the result.
const (
	exitLinksOK   = 0 // every link ok or informational
	exitLinksWarn = 3 // at least one warning or unknown
	exitLinksFail = 4 // at least one failure
)

type linksReport struct {
	Checked time.Time    `json:"checked"`
	Window  string       `json:"window"`
	Worst   links.Status `json:"worst"`
	Links   []links.Link `json:"links"`
}

func runLinks(args []string, getenv func(string) string, stdout, stderr io.Writer, p *probe.Prober) int {
	fs := flag.NewFlagSet("queue-goblin links", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	verbose := fs.Bool("v", false, "show every layer of every check, not only problems")
	since := fs.Duration("since", 24*time.Hour, "how far back logged errors count (for example 6h, 72h)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || *since < time.Minute || *since > 30*24*time.Hour {
		fmt.Fprintln(stderr, "usage: queue-goblin links [-json] [-v] [-since 1m..720h]")
		return 2
	}
	clients, err := loadClients(getenv, arr.Sonarr, arr.Radarr, arr.Prowlarr)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if len(clients) == 0 {
		fmt.Fprintln(stderr, "queue-goblin: no services configured; set QUEUE_GOBLIN_<APP>_URL and QUEUE_GOBLIN_<APP>_API_KEY_FILE for sonarr, radarr and/or prowlarr")
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	now := time.Now()
	services := links.Gather(ctx, p, clients)
	ls := links.Evaluate(links.Input{Services: services, Now: now, Window: *since})
	rep := linksReport{Checked: now.UTC(), Window: windowText(*since), Worst: links.Worst(ls), Links: ls}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, "queue-goblin: cannot write JSON")
			return 1
		}
	} else {
		renderLinks(stdout, rep, *verbose)
	}
	switch rep.Worst {
	case links.Fail:
		return exitLinksFail
	case links.Warn, links.Unknown:
		return exitLinksWarn
	}
	return exitLinksOK
}

// windowText is the window without empty trailing units: 24h, 1h30m, 10m,
// 1m30s (time.Duration says 24h0m0s, 1h30m0s, 10m0s).
func windowText(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func renderLinks(w io.Writer, rep linksReport, verbose bool) {
	c := trace.Clean
	fmt.Fprintf(w, "Queue Goblin link doctor: %s, logged errors from the last %s\n\n",
		rep.Checked.Local().Format("2006-01-02 15:04 MST"), rep.Window)
	width := 0
	for _, l := range rep.Links {
		if n := len(linkEnd(l.From)) + len(l.To) + 3; n > width {
			width = n
		}
	}
	for _, l := range rep.Links {
		from := linkEnd(l.From)
		name := from + " → " + l.To
		pad := width - len(from) - len(l.To) - 3
		fmt.Fprintf(w, "%-5s %s%s  %s\n", label(l.Status), c(name), strings.Repeat(" ", max(pad, 0)), c(l.Summary))
		problem := l.Status != links.OK && l.Status != links.Info
		if verbose || problem {
			for _, s := range l.Steps {
				if verbose || s.Status == probe.Fail || s.Status == probe.Warn {
					fmt.Fprintf(w, "        %-4s %-7s %s\n", s.Layer, s.Status, c(s.Detail))
				}
			}
		}
		if verbose || l.Status != links.OK {
			for _, e := range l.Evidence {
				fmt.Fprintf(w, "        - %s\n", c(e))
			}
			if l.Hint != "" && problem {
				fmt.Fprintf(w, "        Hint: %s\n", c(l.Hint))
			}
		}
	}
	fmt.Fprintf(w, "\nOverall: %s\n", label(rep.Worst))
}

func label(s links.Status) string {
	switch s {
	case links.Fail:
		return "FAIL"
	case links.Warn:
		return "WARN"
	case links.Unknown:
		return "?"
	case links.Info:
		return "info"
	}
	return "ok"
}

// linkEnd is how the text report names a link's end. Links from this
// program keep their internal source name (the metrics' from label and
// saved snoozes use it), and show the program's name.
func linkEnd(name string) string {
	if name == "gluarr" {
		return "queue-goblin"
	}
	return name
}
