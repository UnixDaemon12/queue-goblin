package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/media"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// mediaClients are the request app and media server Queue Goblin reads:
//
//	QUEUE_GOBLIN_SEERR_URL,    QUEUE_GOBLIN_SEERR_API_KEY    (or _API_KEY_FILE)
//	QUEUE_GOBLIN_JELLYFIN_URL, QUEUE_GOBLIN_JELLYFIN_API_KEY (or _API_KEY_FILE)
//	QUEUE_GOBLIN_PLEX_URL,     QUEUE_GOBLIN_PLEX_TOKEN       (or _TOKEN_FILE)
//	QUEUE_GOBLIN_EMBY_URL,     QUEUE_GOBLIN_EMBY_API_KEY     (or _API_KEY_FILE)
//
// One media server at a time: Jellyfin, Plex or Emby.
type mediaClients struct {
	seerr  *media.Seerr
	server mediaServer
	name   string // "Jellyfin", "Plex" or "Emby"
	totals *totalsCache
}

// totalsCache keeps each app's library totals for the media server check
// for an hour: counting them lists the whole library, and they move slowly.
type totalsCache struct {
	mu sync.Mutex
	m  map[*arr.Client]cachedTotals
}

type cachedTotals struct {
	t  arr.Totals
	at time.Time
}

const totalsFor = time.Hour

// cachedApp is an app whose Totals come from the cache while fresh.
type cachedApp struct {
	*arr.Client
	cache *totalsCache
	now   time.Time
}

func (c cachedApp) Totals(ctx context.Context) (arr.Totals, error) {
	c.cache.mu.Lock()
	hit, ok := c.cache.m[c.Client]
	c.cache.mu.Unlock()
	if ok && c.now.Sub(hit.at) < totalsFor && !hit.at.After(c.now) {
		return hit.t, nil
	}
	t, err := c.Client.Totals(ctx)
	if err == nil {
		c.cache.mu.Lock()
		c.cache.m[c.Client] = cachedTotals{t, c.now}
		c.cache.mu.Unlock()
	}
	return t, err
}

// mediaServer is Jellyfin, Plex or Emby.
type mediaServer interface {
	Read(ctx context.Context) (media.ServerStatus, error)
}

func (m mediaClients) any() bool { return m.seerr != nil || m.server != nil }

// errOneMediaServer: Queue Goblin checks one media server, and more than one is set.
var errOneMediaServer = errors.New("set only one of QUEUE_GOBLIN_JELLYFIN_URL, QUEUE_GOBLIN_PLEX_URL and QUEUE_GOBLIN_EMBY_URL: Queue Goblin checks one media server")

func loadMedia(getenv func(string) string) (mediaClients, error) {
	m := mediaClients{totals: &totalsCache{m: map[*arr.Client]cachedTotals{}}}
	if u := getenv("QUEUE_GOBLIN_SEERR_URL"); u != "" {
		key, err := secret(getenv, "QUEUE_GOBLIN_SEERR_API_KEY")
		if err != nil {
			return m, err
		}
		if m.seerr, err = media.NewSeerr(u, key); err != nil {
			return m, err
		}
	}
	jf, px, em := getenv("QUEUE_GOBLIN_JELLYFIN_URL"), getenv("QUEUE_GOBLIN_PLEX_URL"), getenv("QUEUE_GOBLIN_EMBY_URL")
	set := 0
	for _, u := range []string{jf, px, em} {
		if u != "" {
			set++
		}
	}
	switch {
	case set > 1:
		return m, errOneMediaServer
	case em != "":
		key, err := secret(getenv, "QUEUE_GOBLIN_EMBY_API_KEY")
		if err != nil {
			return m, err
		}
		e, err := media.NewEmby(em, key)
		if err != nil {
			return m, err
		}
		m.server, m.name = e, "Emby"
	case jf != "":
		key, err := secret(getenv, "QUEUE_GOBLIN_JELLYFIN_API_KEY")
		if err != nil {
			return m, err
		}
		j, err := media.NewJellyfin(jf, key, version)
		if err != nil {
			return m, err
		}
		m.server, m.name = j, "Jellyfin"
	case px != "":
		token, err := secret(getenv, "QUEUE_GOBLIN_PLEX_TOKEN")
		if err != nil {
			return m, err
		}
		p, err := media.NewPlex(px, token, version)
		if err != nil {
			return m, err
		}
		m.server, m.name = p, "Plex"
	}
	return m, nil
}

// readJourneys reads Seerr and Jellyfin and follows the requests through
// the apps. queues and the stuck report come from the same look. down names
// the apps that are set up but were not reachable in this look, and prev is
// the last look's journeys (nil for a one-off run).
func readJourneys(ctx context.Context, m mediaClients, apps []*arr.Client, down map[string]bool, prev []journey.Journey,
	queues []stuck.Queue, st stuck.Report, roots map[string][]string, now time.Time, retryRequests bool) journey.Report {
	in := journey.Input{Queued: map[string]map[int]bool{}, Stuck: map[string]map[int]string{}, Roots: roots, Now: now,
		Down: down, Previous: prev}
	for _, a := range apps {
		switch {
		case a.Flavor() == arr.Prowlarr:
		case m.totals != nil:
			in.Apps = append(in.Apps, cachedApp{a, m.totals, now})
		default:
			in.Apps = append(in.Apps, a)
		}
	}
	for _, q := range queues {
		for _, e := range q.Entries {
			if in.Queued[q.Service] == nil {
				in.Queued[q.Service] = map[int]bool{}
			}
			in.Queued[q.Service][e.ItemID] = true
		}
	}
	for _, g := range st.Groups {
		for _, it := range g.Items {
			if in.Stuck[it.Service] == nil {
				in.Stuck[it.Service] = map[int]string{}
			}
			in.Stuck[it.Service][it.Entry.ItemID] = g.Title
		}
	}
	var wg sync.WaitGroup
	if m.seerr != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			readSeerr := m.seerr.Read
			if retryRequests {
				readSeerr = m.seerr.ReadWithFailed
			}
			s, err := readSeerr(ctx)
			if err != nil {
				in.SeerrErr = err
			} else {
				in.Seerr = &s
				in.RequestProofTopUp = retryRequests && s.Failed != nil
				// A server list Seerr could not give means a request may
				// belong to another instance: do not guess which.
				in.ServersUnknown = len(s.ServersFailed) > 0
			}
		}()
		in.Titles = m.seerr
	}
	if m.server != nil {
		in.ServerName = m.name
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := m.server.Read(ctx)
			if err != nil {
				in.ServerErr = err
			} else {
				in.Server = &st
			}
		}()
	}
	wg.Wait()
	return journey.Build(ctx, in)
}

func runRequests(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin requests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin requests [-json]")
		return 2
	}
	m, err := loadMedia(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if !m.any() {
		fmt.Fprintln(stderr, "queue-goblin: set QUEUE_GOBLIN_SEERR_URL and/or one of QUEUE_GOBLIN_JELLYFIN_URL, QUEUE_GOBLIN_PLEX_URL and QUEUE_GOBLIN_EMBY_URL, with their key files (see README)")
		return 1
	}
	apps, err := loadClients(getenv, arr.Sonarr, arr.Radarr)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	queues := readQueues(ctx, apps)
	roots := map[string][]string{}
	for _, a := range apps {
		if rf, err := a.RootFolders(ctx); err == nil {
			for _, r := range rf {
				roots[string(a.Flavor())] = append(roots[string(a.Flavor())], r.Path)
			}
		}
	}
	rep := readJourneys(ctx, m, apps, nil, nil, queues, stuck.BuildWith(queues, stuck.Baseline{}), roots, time.Now(), false)
	if *asJSON {
		if !writeJSON(stdout, stderr, rep) {
			return 1
		}
	} else {
		renderRequests(stdout, rep)
	}
	switch {
	case rep.Worst() == journey.Fail:
		return exitLinksFail
	case len(rep.Errors) > 0 || rep.Worst() == journey.Warn:
		return exitLinksWarn
	}
	return exitLinksOK
}

func renderRequests(w io.Writer, r journey.Report) {
	c := trace.Clean
	if r.Seerr {
		if r.Version != "" {
			fmt.Fprintf(w, "Requests (Seerr %s)\n", c(r.Version))
		} else {
			fmt.Fprintln(w, "Requests (Seerr)")
		}
		if len(r.Journeys) == 0 && r.Up {
			fmt.Fprintln(w, "  no requests yet")
		}
		for _, j := range r.Journeys {
			fmt.Fprintf(w, "  %-4s %-22s %s\n", strings.ToUpper(j.Status), j.Stage, c(j.Title))
			fmt.Fprintf(w, "       %s\n", c(j.Detail))
			if j.Note != "" {
				fmt.Fprintf(w, "       (%s)\n", c(j.Note))
			}
		}
	}
	if s := r.Server; s != nil {
		fmt.Fprintf(w, "Media server\n  %-4s %s\n", strings.ToUpper(s.Status), c(s.Summary))
		for _, cmp := range s.Compare {
			fmt.Fprintf(w, "       %s: %d with files in %s, %d in %s\n", cmp.What, cmp.InApp, cmp.App, cmp.Server, s.Name)
		}
		for _, cn := range s.Connects {
			if cn.Status == "ok" {
				fmt.Fprintf(w, "       %s\n", c(cn.Text))
			}
		}
	}
	for _, f := range r.Findings {
		if strings.HasPrefix(f.Key, "seerr:") {
			fmt.Fprintf(w, "  %-4s %s\n", strings.ToUpper(f.Status), c(f.Summary))
		}
	}
	for _, e := range r.Errors {
		fmt.Fprintf(w, "error: %s\n", c(e))
	}
}
