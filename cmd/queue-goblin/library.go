package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/dl"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// readLibrary asks every Sonarr and Radarr for root folders, disk space,
// wanted counts and the calendar, all at once.
func readLibrary(ctx context.Context, clients []*arr.Client, days int, now time.Time) library.Report {
	return library.Build(readInputs(ctx, clients, days, now, nil), days, now)
}

// readInputs reads each app's library, all at once; facts, when not nil,
// adds what one app needs for the Coming up rules, read alongside.
func readInputs(ctx context.Context, clients []*arr.Client, days int, now time.Time, facts func(*arr.Client) *library.Facts) []library.Input {
	ins := make([]library.Input, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			in := library.Input{Service: string(c.Flavor())}
			var (
				inner           sync.WaitGroup
				missErr, cutErr error
			)
			inner.Add(5)
			go func() { defer inner.Done(); in.Roots, in.RootsErr = c.RootFolders(ctx) }()
			go func() { defer inner.Done(); in.Disks, _ = c.DiskSpace(ctx) }() // optional: totals only
			go func() { defer inner.Done(); in.Missing, missErr = c.WantedCount(ctx, "missing") }()
			go func() { defer inner.Done(); in.Cutoff, cutErr = c.WantedCount(ctx, "cutoff") }()
			go func() {
				defer inner.Done()
				in.Upcoming, in.UpcomingErr = c.Calendar(ctx, now, now.Add(time.Duration(days)*24*time.Hour))
			}()
			if facts != nil {
				inner.Add(1)
				go func() { defer inner.Done(); in.Facts = facts(c) }()
			}
			inner.Wait()
			if missErr != nil {
				in.WantedErr = missErr
			} else if cutErr != nil {
				in.WantedErr = cutErr
			}
			ins[i] = in
		}()
	}
	wg.Wait()
	return ins
}

// defaultUpcomingDays is QUEUE_GOBLIN_UPCOMING_DAYS when unset.
const defaultUpcomingDays = 14

// upcomingDays reads QUEUE_GOBLIN_UPCOMING_DAYS: how many days ahead the Library's
// Coming up looks, a whole number from 1 to 30 (the bound of queue-goblin library
// -days), 14 when unset. Anything else stops the start, so a typo never
// quietly picks a window; the error never repeats the value.
func upcomingDays(getenv func(string) string) (int, error) {
	v := strings.TrimSpace(getenv("QUEUE_GOBLIN_UPCOMING_DAYS"))
	if v == "" {
		return defaultUpcomingDays, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || strings.Trim(v, "0123456789") != "" || n < 1 || n > 30 {
		return 0, errors.New("QUEUE_GOBLIN_UPCOMING_DAYS must be a whole number of days from 1 to 30 (how far ahead the Library's Coming up looks)")
	}
	return n, nil
}

// comingUp is what serve's looks need for the Library's Coming up: the
// window (QUEUE_GOBLIN_UPCOMING_DAYS), Radarr's availability delay (read at most
// once an hour), the hosts of the download clients Queue Goblin reads itself,
// and the runs that confirm each condition (see library.Runs). Settings
// saves build a new one, so the runs start again.
type comingUp struct {
	days       int
	mu         sync.Mutex
	delay      int
	delayKnown bool              // a delay was read
	delayAt    time.Time         // the last read, good or not; zero until one was made
	hosts      map[string]string // host by kind, as the last look read them
	runs       *library.Runs
}

func newComingUp(getenv func(string) string) (*comingUp, error) {
	days, err := upcomingDays(getenv)
	if err != nil {
		return nil, err
	}
	return &comingUp{days: days}, nil
}

// delayEvery is how often Radarr's availability delay is read again;
// delayRetry is how soon a failed read is tried again while no delay is
// known.
const (
	delayEvery = time.Hour
	delayRetry = 10 * time.Minute
)

// delayFor is Radarr's availability delay, read at most once an hour. A
// failed read keeps the delay read before; with none read yet it is
// unknown (false), and tried again after delayRetry, not at every look.
func (cu *comingUp) delayFor(ctx context.Context, c *arr.Client, now time.Time) (int, bool) {
	if c.Flavor() != arr.Radarr {
		return 0, false
	}
	cu.mu.Lock()
	defer cu.mu.Unlock()
	wait := delayEvery
	if !cu.delayKnown {
		wait = delayRetry
	}
	if !cu.delayAt.IsZero() && !now.Before(cu.delayAt) && now.Sub(cu.delayAt) < wait {
		return cu.delay, cu.delayKnown
	}
	cu.delayAt = now
	if d, err := c.AvailabilityDelay(ctx); err == nil {
		cu.delay, cu.delayKnown = d, true
	}
	return cu.delay, cu.delayKnown
}

// read is readLibrary for serve's look, over QUEUE_GOBLIN_UPCOMING_DAYS, with
// what the Coming up rules need from each app: its health checks and
// indexers from the links' own reads (svcs), and its download clients. It
// notes the hosts of the clients Queue Goblin reads itself (dls), to tell two
// clients of one kind apart. A nil comingUp (a stack built in a test) uses
// the default window.
func (cu *comingUp) read(ctx context.Context, clients []*arr.Client, svcs []links.Service, dls []*dl.Client, now time.Time) library.Report {
	if cu == nil {
		cu = &comingUp{days: defaultUpcomingDays}
	}
	hosts := map[string]string{}
	for _, d := range dls {
		if u, err := url.Parse(d.URL()); err == nil {
			hosts[string(d.Kind())] = strings.ToLower(u.Hostname())
		}
	}
	cu.mu.Lock()
	cu.hosts = hosts
	cu.mu.Unlock()
	byFlavor := map[arr.Flavor]*links.Service{}
	prowlarrHosts := map[string]bool{}
	for i := range svcs {
		s := &svcs[i]
		byFlavor[s.Flavor] = s
		if s.Flavor == arr.Prowlarr {
			prowlarrHosts[strings.ToLower(s.Host)] = true
			for _, a := range s.Apps {
				if u, err := url.Parse(strings.TrimSpace(a.ProwlarrURL)); err == nil && u.Hostname() != "" {
					prowlarrHosts[strings.ToLower(u.Hostname())] = true
				}
			}
		}
	}
	facts := func(c *arr.Client) *library.Facts {
		f := &library.Facts{}
		if s, ok := byFlavor[c.Flavor()]; ok {
			f.Health, f.HealthRead = library.HealthOf(s.Health), s.HealthErr == nil
			f.Indexers, f.IndexersRead = library.IndexersOf(s.Indexers, prowlarrHosts), s.IndexErr == nil
		}
		dcs, err := c.DownloadClients(ctx)
		f.Clients, f.ClientsRead = library.ClientsOf(dcs), err == nil
		f.Delay, f.DelayRead = cu.delayFor(ctx, c, now)
		return f
	}
	return library.Build(readInputs(ctx, clients, cu.days, now, facts), cu.days, now)
}

// assess judges the Coming up items once the journal has seen this look: a
// problem counts once it held in confirm looks in a row
// (QUEUE_GOBLIN_JOURNAL_CONFIRM) and, where the journal tracks it, once since
// (journal.Since) has its key. It runs once per look, as it advances the
// runs. It is a view: it changes nothing the journal or alerts read.
func (cu *comingUp) assess(snap *server.Snapshot, since map[string]time.Time, confirm int, now time.Time) {
	if cu == nil || snap.Library == nil {
		return
	}
	cu.mu.Lock()
	if cu.runs == nil {
		cu.runs = library.NewRuns(confirm)
	}
	runs, hosts := cu.runs, cu.hosts
	cu.mu.Unlock()
	st := comingUpState(snap, since, hosts, now)
	st.Runs = runs
	snap.Library.Assess(st)
}

// comingUpState is what the rest of the snapshot says, keyed the way the
// journal keys each problem (see Snapshot.Observation); hosts are the
// hosts Queue Goblin reads its own download clients at, by kind.
func comingUpState(snap *server.Snapshot, since map[string]time.Time, hosts map[string]string, now time.Time) library.State {
	st := library.State{Now: now, Since: since, Links: map[string]string{}, Prowlarr: map[int]library.ProwlarrRow{},
		Direct: map[string]library.DirectClient{}, Folders: map[string]string{}, Fills: map[string]library.Fill{}}
	for _, s := range snap.Services {
		if !s.Up && (s.Name == string(arr.Sonarr) || s.Name == string(arr.Radarr)) {
			st.Down = append(st.Down, s.Name)
		}
	}
	for _, l := range snap.Links {
		// A failure Queue Goblin explained as a folder hand-off problem is the
		// folder row's, as in Snapshot.Observation.
		if l.Kind == paths.FoldersKind {
			continue
		}
		k := "link:" + l.From + ">" + l.To
		if l.IndexerID != 0 {
			k = "link:prowlarr>indexer:" + strconv.Itoa(l.IndexerID)
		}
		st.Links[k] = string(l.Status)
	}
	if ix := snap.Indexers; ix != nil {
		for _, r := range ix.Rows {
			st.Prowlarr[r.ID] = library.ProwlarrRow{Name: r.Name, Status: string(r.Status), BackoffUntil: r.BackoffUntil}
		}
	}
	if d := snap.Downloads; d != nil {
		for _, c := range d.Clients {
			st.Direct[c.Kind] = library.DirectClient{Name: c.Name, Up: c.Up, Paused: c.Paused, Host: hosts[c.Kind]}
		}
		for _, r := range d.Rows {
			st.Folders["folder:"+r.Service+":"+r.Client] = r.Status
		}
	}
	fills := map[string]server.FillWarning{}
	for _, w := range snap.Filling() {
		fills[w.Key] = w
	}
	for _, vol := range snap.Library.Storage {
		k := "forecast:" + vol.Mount
		if vol.Key != "" {
			k = "forecast:" + strings.TrimPrefix(vol.Key, "storage:")
		}
		if w, ok := fills[k]; ok {
			st.Fills[vol.Key] = library.Fill{Key: w.Key, DaysLeft: w.Days}
		}
	}
	return st
}

func runLibrary(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin library", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	days := fs.Int("days", 7, "how far ahead to look, in days (1 to 30)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || *days < 1 || *days > 30 {
		fmt.Fprintln(stderr, "usage: queue-goblin library [-json] [-days 7]   (days: 1 to 30)")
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
	rep := readLibrary(ctx, clients, *days, time.Now())
	if *asJSON {
		if !writeJSON(stdout, stderr, rep) {
			return 1
		}
	} else {
		renderLibrary(stdout, rep)
	}
	switch {
	case rep.Worst() == library.Fail:
		return exitLinksFail
	case len(rep.Errors) > 0 || rep.Worst() == library.Warn:
		return exitLinksWarn
	}
	return exitLinksOK
}

func renderLibrary(w io.Writer, r library.Report) {
	fmt.Fprintln(w, "Storage")
	if len(r.Storage) == 0 {
		fmt.Fprintln(w, "  no root folders reported")
	}
	for _, s := range r.Storage {
		fmt.Fprintf(w, "  %-4s %s: %s\n", strings.ToUpper(s.Status), trace.Clean(s.Mount), s.Note)
		for _, f := range s.Folders {
			extra := ""
			if !f.Accessible {
				extra = " (not reachable)"
			}
			if f.Unmapped > 0 {
				extra += fmt.Sprintf(" (%d folder(s) not in the library)", f.Unmapped)
			}
			fmt.Fprintf(w, "       %s %s%s\n", f.Service, trace.Clean(f.Path), extra)
		}
	}
	fmt.Fprintln(w, "Wanted (monitored)")
	for _, c := range r.Counts {
		if !c.Known {
			fmt.Fprintf(w, "  %s: unknown\n", c.Service)
			continue
		}
		fmt.Fprintf(w, "  %s: %d missing, %d below cutoff\n", c.Service, c.Missing, c.CutoffUnmet)
	}
	fmt.Fprintf(w, "Next %d days: %d item(s)\n", r.Days, len(r.Upcoming))
	for _, u := range r.Upcoming {
		state := "monitored"
		switch {
		case u.HasFile:
			state = "have it"
		case !u.Monitored:
			state = "NOT monitored"
		}
		label := trace.Clean(u.Title)
		if u.Episode != "" {
			label += " " + u.Episode
		} else {
			label += " (" + u.Kind + ")"
		}
		fmt.Fprintf(w, "  %s  %-8s %s  [%s]\n", u.When.Local().Format("Mon 02 Jan 15:04"), u.Service, label, state)
	}
	if len(r.Findings) > 0 {
		fmt.Fprintln(w, "Findings")
	}
	for _, f := range r.Findings {
		fmt.Fprintf(w, "  %-4s %s\n", strings.ToUpper(f.Status), trace.Clean(f.Summary))
	}
	for _, e := range r.Errors {
		fmt.Fprintln(w, "note:", trace.Clean(e))
	}
}
