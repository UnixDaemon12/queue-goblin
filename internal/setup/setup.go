// Package setup checks how Sonarr, Radarr and Prowlarr are configured: the
// settings that break the hand-off between them when they are wrong
// (completed download handling, indexers that never search, Prowlarr
// syncing the wrong categories), and the recommendations of the TRaSH
// Guides (https://trash-guides.info). Every check names the setting, where
// it is in the app, what it is, what is recommended and why. It is
// read-only: Queue Goblin never changes a setting.
package setup

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/trash"
	"github.com/UnixDaemon12/queue-goblin/internal/words"
)

// Status values, as elsewhere in Queue Goblin.
const (
	OK      = "ok"
	Info    = "info"
	Unknown = "unknown"
	Warn    = "warn"
	Fail    = "fail"
)

var rank = map[string]int{OK: 0, Info: 1, Unknown: 2, Warn: 3, Fail: 4}

// Check is one setting compared with what works.
type Check struct {
	App    string `json:"app"`  // sonarr, radarr, prowlarr
	Area   string `json:"area"` // Download handling, Media management, Naming, Indexers, Prowlarr
	Name   string `json:"name"` // the setting, as the app names it
	Status string `json:"status"`
	Have   string `json:"have,omitempty"`
	Want   string `json:"want,omitempty"`
	Why    string `json:"why"`
	Where  string `json:"where,omitempty"`  // the path in the app's settings
	Source string `json:"source,omitempty"` // "TRaSH Guides" when the advice is theirs
	Key    string `json:"key"`              // stable, for the journal
}

// Report is every check, worst first within each app.
type Report struct {
	// CheckedAt is when these diagnostics were read, not the snapshot refresh time.
	CheckedAt time.Time `json:"checkedAt,omitzero"`
	Checks    []Check   `json:"checks"`
	Errors    []string  `json:"errors,omitempty"`
	Apps      []string  `json:"apps"` // the apps that were read
	Worst     string    `json:"worst"`
	Counts    StatusSum `json:"counts"`
	// Guide names the TRaSH Guides snapshot the checks marked with it use.
	Guide *GuideInfo `json:"guide,omitempty"`
}

// GuideInfo is the TRaSH Guides commit the snapshot was built from.
type GuideInfo struct {
	Commit string `json:"commit"`
	Date   string `json:"date"`
}

// StatusSum counts checks by status.
type StatusSum struct {
	OK, Info, Warn, Fail, Unknown int
}

// App is Sonarr or Radarr.
type App interface {
	Flavor() arr.Flavor
	ReadSettings(ctx context.Context) (arr.Settings, error)
	Indexers(ctx context.Context) ([]arr.Indexer, error)
}

// Prowlarr is Prowlarr's side.
type Prowlarr interface {
	Applications(ctx context.Context) ([]arr.Application, error)
}

// Proxied is Prowlarr's indexers and indexer proxies (FlareSolverr).
type Proxied interface {
	Indexers(ctx context.Context) ([]arr.Indexer, error)
	IndexerProxies(ctx context.Context) ([]arr.IndexerProxy, error)
}

type appData struct {
	app      App
	settings arr.Settings
	setErr   error
	indexers []arr.Indexer
	idxErr   error
	guided   guided
	isGuided bool
}

// Run reads every app and checks it.
func Run(ctx context.Context, apps []App, prowlarr Prowlarr) Report {
	data := make([]*appData, len(apps))
	var wg sync.WaitGroup
	for i, a := range apps {
		d := &appData{app: a}
		data[i] = d
		wg.Add(2)
		go func() { defer wg.Done(); d.settings, d.setErr = a.ReadSettings(ctx) }()
		go func() { defer wg.Done(); d.indexers, d.idxErr = a.Indexers(ctx) }()
		if g, ok := a.(Guided); ok {
			d.isGuided = true
			wg.Add(1)
			go func() { defer wg.Done(); d.guided = readGuided(ctx, g) }()
		}
	}
	var papps []arr.Application
	var perr error
	var pidx []arr.Indexer
	var proxies []arr.IndexerProxy
	var pxErr error
	if prowlarr != nil {
		wg.Add(1)
		go func() { defer wg.Done(); papps, perr = prowlarr.Applications(ctx) }()
		if px, ok := prowlarr.(Proxied); ok {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var inner sync.WaitGroup
				var proxErr, idxErr error
				inner.Add(2)
				go func() { defer inner.Done(); proxies, proxErr = px.IndexerProxies(ctx) }()
				go func() { defer inner.Done(); pidx, idxErr = px.Indexers(ctx) }()
				inner.Wait()
				if pxErr = proxErr; pxErr == nil {
					pxErr = idxErr
				}
			}()
		}
	}
	wg.Wait()

	r := Report{Checks: []Check{}, Apps: []string{}}
	snap, snapErr := trash.Load()
	if snapErr == nil && snap != nil && snap.Commit != "" {
		r.Guide = &GuideInfo{Commit: snap.Commit, Date: snap.Date}
	}
	for _, d := range data {
		svc := string(d.app.Flavor())
		r.Apps = append(r.Apps, svc)
		if d.setErr != nil {
			r.Errors = append(r.Errors, unread(svc, "settings", d.setErr))
		} else {
			r.Checks = append(r.Checks, settingsChecks(svc, d.settings)...)
		}
		if d.idxErr != nil {
			r.Errors = append(r.Errors, unread(svc, "indexers", d.idxErr))
		} else {
			r.Checks = append(r.Checks, indexerChecks(svc, d.indexers)...)
		}
		if d.isGuided && r.Guide != nil {
			for _, e := range d.guided.errs {
				r.Errors = append(r.Errors, unread(svc, e.what, e.err))
			}
			r.Checks = append(r.Checks, trashChecks(svc, d.settings, d.setErr == nil, d.guided, snap)...)
		}
	}
	if prowlarr != nil {
		r.Apps = append(r.Apps, "prowlarr")
		if perr != nil {
			r.Errors = append(r.Errors, unread("prowlarr", "apps", perr))
		} else {
			r.Checks = append(r.Checks, prowlarrChecks(papps)...)
		}
		if pxErr != nil {
			r.Errors = append(r.Errors, unread("prowlarr", "indexer proxies", pxErr))
		} else {
			r.Checks = append(r.Checks, proxyChecks(proxies, pidx)...)
		}
	}
	order := map[string]int{"sonarr": 0, "radarr": 1, "prowlarr": 2}
	sort.SliceStable(r.Checks, func(i, j int) bool {
		a, b := r.Checks[i], r.Checks[j]
		if order[a.App] != order[b.App] {
			return order[a.App] < order[b.App]
		}
		return rank[a.Status] > rank[b.Status]
	})
	r.Worst = OK
	for _, c := range r.Checks {
		if rank[c.Status] > rank[r.Worst] {
			r.Worst = c.Status
		}
		switch c.Status {
		case OK:
			r.Counts.OK++
		case Info:
			r.Counts.Info++
		case Warn:
			r.Counts.Warn++
		case Fail:
			r.Counts.Fail++
		default:
			r.Counts.Unknown++
		}
	}
	return r
}

// unread says what could not be read from which app, in plain words:
// "Sonarr's settings could not be read: name not found." words.Reason
// redacts the error first, and never passes on Go's "dial tcp …" text.
func unread(svc, what string, err error) string {
	return fmt.Sprintf("%s's %s could not be read: %s.", words.App(svc), what, words.Reason(err))
}

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// settingsChecks are the checks that hold whatever guide one follows.
func settingsChecks(svc string, s arr.Settings) []Check {
	app := title(svc)
	var out []Check
	add := func(c Check) {
		c.App = svc
		if c.Key == "" {
			c.Key = "setup:" + svc + ":" + strings.ToLower(strings.ReplaceAll(c.Name, " ", "-"))
		}
		out = append(out, c)
	}
	c := Check{Area: "Download handling", Name: "Completed Download Handling", Have: onOff(s.CompletedHandling), Want: "on",
		Where: "Settings > Download Clients > Completed Download Handling", Status: OK,
		Why: fmt.Sprintf("%s imports finished downloads on its own.", app)}
	if !s.CompletedHandling {
		c.Status = Fail
		c.Why = fmt.Sprintf("Without it %s never imports a finished download on its own: every download stays in the client until someone imports it by hand.", app)
	}
	add(c)
	c = Check{Area: "Download handling", Name: "Redownload Failed", Have: onOff(s.RedownloadFailed), Want: "on",
		Where: "Settings > Download Clients > Failed Download Handling", Status: OK,
		Why: fmt.Sprintf("A failed download is blocklisted and %s looks for another release.", app)}
	if !s.RedownloadFailed {
		c.Status = Warn
		c.Why = fmt.Sprintf("A failed download is not replaced: %s waits until someone searches again.", app)
	}
	add(c)
	c = Check{Area: "Media management", Name: "Skip Free Space Check", Have: onOff(s.SkipFreeSpaceCheck), Want: "off",
		Where: "Settings > Media Management > Root Folders", Status: OK,
		Why: fmt.Sprintf("%s refuses an import that would fill the disk.", app)}
	if s.SkipFreeSpaceCheck {
		c.Status = Info
		c.Why = fmt.Sprintf("%s imports even when the disk is about to fill; some network shares need this, but otherwise it is safer off.", app)
	}
	add(c)
	return out
}

// indexerChecks: at least one indexer must be able to find new releases on
// its own (RSS) and when an item is added or wanted (automatic search).
func indexerChecks(svc string, ixs []arr.Indexer) []Check {
	app := title(svc)
	var rss, auto, none []string
	for _, ix := range ixs {
		switch {
		case ix.RSS && ix.Automatic:
			rss, auto = append(rss, ix.Name), append(auto, ix.Name)
		case ix.RSS:
			rss = append(rss, ix.Name)
		case ix.Automatic:
			auto = append(auto, ix.Name)
		case !ix.Interactive:
			none = append(none, ix.Name)
		}
	}
	where := "Settings > Indexers (for indexers synced from Prowlarr: Prowlarr > Settings > Apps > Sync Profiles)"
	var out []Check
	have := fmt.Sprintf("%d of %d", len(rss), len(ixs))
	if len(ixs) == 0 {
		have = "No indexers" // not "0 of 0" (B10)
	}
	c := Check{App: svc, Area: "Indexers", Name: "RSS", Key: "setup:" + svc + ":indexer-rss", Where: where, Want: "on for at least one indexer",
		Have: have, Status: OK,
		Why: fmt.Sprintf("%s picks up new releases from the indexers' feeds as they appear.", app)}
	if len(rss) == 0 {
		c.Status = Warn
		c.Why = fmt.Sprintf("No indexer has RSS on, so %s never notices a new release on its own; it only grabs when someone searches.", app)
		if len(ixs) == 0 {
			c.Status, c.Why = Fail, fmt.Sprintf("%s has no indexers, so it can never find a release.", app)
		}
	}
	out = append(out, c)
	c = Check{App: svc, Area: "Indexers", Name: "Automatic Search", Key: "setup:" + svc + ":indexer-search", Where: where, Want: "on for at least one indexer",
		Have: fmt.Sprintf("%d of %d", len(auto), len(ixs)), Status: OK,
		Why: fmt.Sprintf("%s searches for missing items and upgrades by itself.", app)}
	if len(auto) == 0 && len(ixs) > 0 {
		c.Status = Warn
		c.Why = fmt.Sprintf("No indexer has Automatic Search on, so %s never searches for what is missing; it relies on RSS alone.", app)
	}
	if len(ixs) > 0 {
		out = append(out, c)
	}
	if len(none) > 0 {
		sort.Strings(none)
		out = append(out, Check{App: svc, Area: "Indexers", Name: "Unused indexers", Key: "setup:" + svc + ":indexer-unused", Where: where,
			Status: Info, Have: strings.Join(none, ", "), Want: "used, or removed",
			Why: "These indexers have RSS, Automatic Search and Interactive Search all off, so they are never used."})
	}
	return out
}

// Newznab category ranges.
func isTV(c int) bool    { return c >= 5000 && c < 6000 }
func isMovie(c int) bool { return c >= 2000 && c < 3000 }

// prowlarrChecks: each app gets the categories of its kind of media.
func prowlarrChecks(apps []arr.Application) []Check {
	var out []Check
	for _, a := range apps {
		kind := strings.ToLower(a.Implementation)
		if kind != "sonarr" && kind != "radarr" {
			continue
		}
		name := a.Name
		if name == "" {
			name = a.Implementation
		}
		c := Check{App: "prowlarr", Area: "Prowlarr", Name: name + " sync categories", Key: fmt.Sprintf("setup:prowlarr:app-%d-categories", a.ID),
			Where: "Prowlarr > Settings > Apps > " + name + " > Sync Categories", Have: cats(a.Categories), Status: OK}
		all := a.Categories
		if kind == "sonarr" && len(a.AnimeCategories) > 0 {
			// Sonarr also gets the anime categories, from their own field.
			all = append(append([]int(nil), a.Categories...), a.AnimeCategories...)
			c.Have += "; anime: " + cats(a.AnimeCategories)
			c.Where += " and Anime Sync Categories"
		}
		var right, wrong int
		for _, cat := range all {
			switch {
			case kind == "sonarr" && isTV(cat), kind == "radarr" && isMovie(cat):
				right++
			case kind == "sonarr" && isMovie(cat), kind == "radarr" && isTV(cat):
				wrong++
			}
		}
		noun, from := "TV categories", "5000"
		if kind == "radarr" {
			noun, from = "movie categories", "2000"
		}
		c.Want = fmt.Sprintf("%s (%s and up)", noun, from)
		switch {
		case right == 0:
			c.Status = Fail
			c.Why = fmt.Sprintf("%s gets no %s, so the indexers Prowlarr syncs to it return nothing it can use.", name, noun)
		case wrong > 0:
			c.Status = Warn
			c.Why = fmt.Sprintf("%s also gets categories of the other kind, so its searches return releases it can never import.", name)
		default:
			c.Why = fmt.Sprintf("%s gets %s only.", name, noun)
		}
		out = append(out, c)
		s := Check{App: "prowlarr", Area: "Prowlarr", Name: name + " sync level", Key: fmt.Sprintf("setup:prowlarr:app-%d-sync", a.ID),
			Where: "Prowlarr > Settings > Apps > " + name + " > Sync Level", Have: words.SyncLevel(a.SyncLevel), Want: words.SyncLevel("fullSync"), Status: OK,
			Why: "Prowlarr adds, updates and removes the app's indexers, so they stay in step."}
		switch a.SyncLevel {
		case "addOnly":
			s.Status, s.Why = Info, "Prowlarr adds and removes indexers but does not update them, so changes made to an indexer in Prowlarr do not reach the app."
		case "disabled":
			s.Status, s.Why = Info, "Prowlarr does not sync indexers to this app; it relies on indexers added by hand."
		}
		out = append(out, s)
	}
	return out
}

// proxyChecks: Prowlarr uses a FlareSolverr proxy only for indexers that
// share one of its tags, so a proxy without tags, or with tags no enabled
// indexer has, is never used.
func proxyChecks(proxies []arr.IndexerProxy, indexers []arr.Indexer) []Check {
	var out []Check
	for _, p := range proxies {
		if !strings.EqualFold(p.Implementation, "FlareSolverr") {
			continue
		}
		name := p.Name + " (FlareSolverr)"
		if strings.EqualFold(strings.TrimSpace(p.Name), "FlareSolverr") || p.Name == "" {
			name = "FlareSolverr proxy"
		}
		c := Check{App: "prowlarr", Area: "Prowlarr", Name: name, Key: fmt.Sprintf("setup:prowlarr:proxy-%d", p.ID),
			Where: "Prowlarr > Settings > Indexers > " + p.Name + " > Tags, and the same tag on each indexer behind Cloudflare", Status: OK}
		tags := map[int]bool{}
		for _, t := range p.Tags {
			tags[t] = true
		}
		var users []string
		for _, ix := range indexers {
			if !ix.Enabled {
				continue
			}
			for _, t := range ix.Tags {
				if tags[t] {
					users = append(users, ix.Name)
					break
				}
			}
		}
		sort.Strings(users)
		c.Have = plural(len(users), "indexer", "indexers")
		switch {
		case len(p.Tags) == 0:
			c.Status, c.Want = Warn, "a tag, shared with the indexers that need it"
			c.Why = "A proxy without tags is not used: Prowlarr sends an indexer through FlareSolverr only when they share a tag."
		case len(users) == 0:
			c.Status, c.Want = Info, "its tag on the indexers that need it"
			c.Why = "No enabled indexer has its tag, so FlareSolverr is never used."
		default:
			c.Why = fmt.Sprintf("Used by %s.", strings.Join(users, ", "))
		}
		out = append(out, c)
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func cats(cs []int) string {
	if len(cs) == 0 {
		return "none"
	}
	s := make([]string, len(cs))
	for i, c := range cs {
		s[i] = fmt.Sprint(c)
	}
	return strings.Join(s, ", ")
}
