package main

import (
	"context"
	"math/rand/v2" // nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used -- only spreads the first update check over the hour
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/apps"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/updates"
)

// How often the Updates and backups panel asks each app.
const (
	// internetEvery bounds an update check that makes the app ask the
	// internet (the *arrs' and Lidarr's /update, Tautulli's update_check):
	// the apps keep no cache, so each call is a call out. The apps already
	// check every 6 hours on their own.
	internetEvery = 12 * time.Hour
	// firstSpread spreads the first such check over the first hour after
	// Queue Goblin first sees an app, so a start does not make every app call
	// out at once.
	firstSpread = time.Hour
	// localEvery is for reads the app answers from its own data: backup
	// lists, task lists, Bazarr's cached releases. (Maintainerr's flag
	// comes with the status read every look makes.)
	localEvery = time.Hour
	// forgetAfter drops what is kept for an app Queue Goblin has not seen for a
	// day (removed in Settings, or moved to another address).
	forgetAfter = 24 * time.Hour
)

// liveUpdates is what serve keeps between looks. It is one per process and
// keyed by app and address, so a Settings save that rebuilds the clients
// keeps the answers (and the 12-hour bound) for an app at the same address.
var liveUpdates = newUpdateWatch()

// updateWatch keeps each app's update and backup answers between looks and
// asks again only when they are due. A failed answer is kept like any
// other: an update check that fails (an app with no internet) is unknown
// and is not asked again for 12 hours.
type updateWatch struct {
	mu     sync.Mutex
	spread func() time.Duration // the first internet check's delay
	loc    *time.Location       // for dates in the backup sentences
	apps   map[string]*watchedApp
}

// watchedApp is what is kept for one app.
type watchedApp struct {
	seen      time.Time
	updateDue time.Time
	checked   bool // an update check has finished, well or not
	check     updates.Check
	how       updates.How
	backupDue time.Time
	listed    bool   // a backup read has finished, well or not
	listErr   string // why the last backup read failed
	listing   updates.Listing
}

func newUpdateWatch() *updateWatch {
	return &updateWatch{spread: func() time.Duration { return rand.N(firstSpread) }, loc: time.Local, apps: map[string]*watchedApp{}}
}

// updateSource is one app the panel lists: what it reads, and how to ask.
type updateSource struct {
	service, name string
	key           string // kind and address; "" for an app with nothing to ask
	up            bool
	version       string
	internet      bool // its update check asks the internet
	update        func(ctx context.Context, running string) (updates.Check, updates.How, error)
	// how reads how the app is updated, when that is a read of its own
	// that needs no internet: it runs with the hourly local reads, so the
	// line shows from the first look, and the update check's how is not
	// used.
	how     func(ctx context.Context) (updates.How, error)
	backups func(ctx context.Context) (updates.Listing, error)
	fixed   *updates.Update // the update cell, when nothing is asked
}

// read asks every app whose answers are due, reachable ones only, and
// builds the panel from what is kept. A look cut short before it starts
// asks nothing. A look whose deadline passes during its reads keeps the
// 12-hour spend of an update check that went out (the app may have asked
// the internet), but records no read that failed then: the last answers
// stand, and the next look asks again.
func (w *updateWatch) read(ctx context.Context, st *stack, snap *server.Snapshot, now time.Time) *updates.Report {
	sources := updateSources(st, snap)
	type job struct {
		src           updateSource
		update, local bool // the update check; how and backups (hourly)
	}
	var jobs []job
	w.mu.Lock()
	for _, s := range sources {
		if s.key == "" {
			continue
		}
		e := w.apps[s.key]
		if e == nil {
			e = &watchedApp{updateDue: now, backupDue: now}
			if s.internet {
				e.updateDue = now.Add(w.spread())
			}
			w.apps[s.key] = e
		}
		e.seen = now
		if !s.up || ctx.Err() != nil {
			continue
		}
		j := job{src: s, update: s.update != nil && !now.Before(e.updateDue),
			local: (s.backups != nil || s.how != nil) && !now.Before(e.backupDue)}
		if j.update || j.local {
			jobs = append(jobs, j)
		}
	}
	for k, e := range w.apps {
		if now.Sub(e.seen) > forgetAfter {
			delete(w.apps, k)
		}
	}
	w.mu.Unlock()

	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var (
				check          updates.Check
				how, ownHow    updates.How
				listing        updates.Listing
				err, howErr    error
				listErr        error
				hasHow, hasBkp = j.src.how != nil, j.src.backups != nil
			)
			if j.update {
				if check, how, err = j.src.update(ctx, j.src.version); err != nil {
					check = updates.Check{} // unknown, never a problem; how it is updated still shows
				}
			}
			if j.local && hasHow {
				ownHow, howErr = j.src.how(ctx)
			}
			if j.local && hasBkp {
				listing, listErr = j.src.backups(ctx)
			}
			cut := ctx.Err() != nil // the look's deadline passed during the reads
			w.mu.Lock()
			defer w.mu.Unlock()
			e := w.apps[j.src.key]
			if j.update {
				if err == nil || !cut {
					e.checked, e.check = true, check
					if !hasHow {
						e.how = how
					}
				}
				e.updateDue = now.Add(localEvery)
				if j.src.internet {
					e.updateDue = now.Add(internetEvery)
				}
			}
			if j.local {
				if hasHow && howErr == nil {
					e.how = ownHow // a failed read keeps the last answer
				}
				if hasBkp && (listErr == nil || !cut) {
					e.listed, e.listing, e.listErr = true, listing, ""
					if listErr != nil {
						e.listing, e.listErr = updates.Listing{}, readReason(listErr)
					}
				}
				if !cut || (howErr == nil && listErr == nil) {
					e.backupDue = now.Add(localEvery)
				}
			}
		}()
	}
	wg.Wait()

	w.mu.Lock()
	defer w.mu.Unlock()
	r := &updates.Report{Rows: []updates.Row{}}
	for _, s := range sources {
		row := updates.Row{Service: s.service, Name: s.name, Version: s.version}
		e := w.apps[s.key]
		switch {
		case s.fixed != nil:
			row.Update = *s.fixed
		case s.update == nil:
			row.Update = updates.NotAvailable()
		case e != nil && e.checked:
			row.Update = updates.UpdateOf(s.name, e.check, s.version, e.how)
		case e != nil:
			row.Update = updates.UpdateOf(s.name, updates.Check{}, s.version, e.how)
		default:
			row.Update = updates.UpdateOf(s.name, updates.Check{}, s.version, updates.How{})
		}
		if s.backups != nil {
			switch {
			case !s.up:
				row.Backups = updates.Unreadable(s.name, s.name+" is not reachable")
			case e == nil || !e.listed:
				row.Backups = updates.Unreadable(s.name, "not read yet")
			case e.listErr != "":
				row.Backups = updates.Unreadable(s.name, e.listErr)
			default:
				row.Backups = e.listing.Judge(s.name, now, w.loc)
			}
		}
		r.Rows = append(r.Rows, row)
	}
	return r
}

// updateSources lists every app the snapshot shows, in the panel's order:
// Sonarr, Radarr and Prowlarr, Seerr, the media server, the supporting
// apps, then the download clients.
func updateSources(st *stack, snap *server.Snapshot) []updateSource {
	var out []updateSource
	byFlavor := map[string]*arr.Client{}
	for _, c := range st.clients {
		byFlavor[string(c.Flavor())] = c
	}
	for _, svc := range snap.Services {
		c := byFlavor[svc.Name]
		if c == nil {
			continue
		}
		out = append(out, updateSource{service: svc.Name, name: arrTitle(svc.Name), key: svc.Name + "\x00" + c.URL(), up: svc.Up,
			version: svc.Version, internet: true,
			update: func(ctx context.Context, running string) (updates.Check, updates.How, error) {
				rel, ok, err := c.Update(ctx)
				if err != nil {
					return updates.Check{}, updates.How{}, err
				}
				check := updates.Check{Running: running}
				if ok {
					check.Waiting, check.Newest = &rel.Installable, rel.Version
				}
				return check, updates.How{}, nil
			},
			// How it is updated needs no internet: read hourly, whether
			// /update answered or not; without it the cell just says less.
			how: c.UpdateHow,
			// The task first: a backup run that starts between the two
			// reads then shows its file too, never a run without one.
			backups: func(ctx context.Context) (updates.Listing, error) {
				task, err := c.BackupTask(ctx)
				if err != nil {
					return updates.Listing{}, err
				}
				list, err := c.Backups(ctx)
				if err != nil {
					return updates.Listing{}, err
				}
				return updates.Listing{List: list, Task: task}, nil
			}})
	}
	if rq := snap.Requests; rq != nil {
		if rq.Seerr {
			u := updates.UpdateOf("Seerr", updates.Check{}, rq.Version, updates.How{})
			if rq.Up {
				u = updates.UpdateOf("Seerr", updates.Check{Waiting: rq.UpdateAvailable}, rq.Version, updates.How{})
				if rq.RestartRequired {
					u.Notes = append(u.Notes, "Seerr needs a restart to apply a setting.")
				}
			}
			out = append(out, updateSource{service: "seerr", name: "Seerr", up: rq.Up, version: rq.Version, fixed: &u})
		}
		if sv := rq.Server; sv != nil {
			out = append(out, updateSource{service: strings.ToLower(sv.Name), name: sv.Name, up: sv.Up, version: sv.Version})
		}
	}
	clients := map[apps.Kind]*apps.Client{}
	for _, c := range st.appClients {
		clients[c.Kind()] = c
	}
	for _, a := range snap.Apps {
		s := updateSource{service: string(a.Kind), name: a.Name, up: a.Up, version: a.Version}
		if a.Kind == apps.Maintainerr {
			// The status read every look makes carries Maintainerr's
			// flag, so it is not asked again here.
			u := updates.UpdateOf(a.Name, updates.Check{}, a.Version, updates.How{})
			if a.Up {
				u = updates.UpdateOf(a.Name, updates.Check{Waiting: a.UpdateWaiting()}, a.Version, updates.How{})
			}
			s.fixed = &u
		}
		if c := clients[a.Kind]; c != nil && (apps.HasUpdateCheck(a.Kind) || apps.HasBackups(a.Kind)) {
			s.key = string(a.Kind) + "\x00" + c.URL()
			s.internet = a.Kind == apps.Lidarr || a.Kind == apps.Tautulli
			if apps.HasUpdateCheck(a.Kind) {
				s.update = c.UpdateCheck
			}
			if apps.HasUpdateHow(a.Kind) {
				// Lidarr's how needs no internet: read hourly, as the
				// arrs' is.
				s.how = c.UpdateHow
			}
			if apps.HasBackups(a.Kind) {
				s.backups = c.Backups
			}
		}
		out = append(out, s)
	}
	if d := snap.Downloads; d != nil {
		for _, c := range d.Clients {
			out = append(out, updateSource{service: c.Kind, name: c.Name, up: c.Up, version: c.Version})
		}
	}
	return out
}

// arrTitle is Sonarr, Radarr or Prowlarr.
func arrTitle(kind string) string {
	if kind == "" {
		return kind
	}
	return strings.ToUpper(kind[:1]) + kind[1:]
}

// readErrorPrefix is a read error's head: the app and the call ("sonarr: GET
// /api/v3/system/task: ", or "... failed: "), left out of the reason.
var readErrorPrefix = regexp.MustCompile(`^[^:]*: GET \S+?(?: failed)?: `)

// readReason is why a read failed, without the app and the call: "HTTP 401".
func readReason(err error) string {
	return readErrorPrefix.ReplaceAllString(redact.Error(err), "")
}
