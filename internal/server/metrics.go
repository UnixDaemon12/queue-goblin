package server

import (
	"fmt"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"io"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/updates"
)

// StatusValue maps a link status to the number exported in metrics:
// 0 ok, 1 info, 2 unknown, 3 warn, 4 fail. Higher is worse.
func StatusValue(s links.Status) int {
	switch s {
	case links.Info:
		return 1
	case links.Unknown:
		return 2
	case links.Warn:
		return 3
	case links.Fail:
		return 4
	}
	return 0
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// labelValue escapes a Prometheus label value.
func labelValue(s string) string { return labelEscaper.Replace(s) }

// WriteMetrics renders the snapshot in Prometheus text format (version
// 0.0.4). Every series has a fixed, small label set so Orbit's exporter
// collector can select it exactly; counts are also given per status so a
// single unlabelled sum is meaningful. ml says whether label values that
// can name media or infrastructure are shown or replaced by IDs (see
// labels.go); the zero MetricLabels is minimal.
func WriteMetrics(w io.Writer, s *Snapshot, version string, now time.Time, ml MetricLabels) {
	writeMetrics(w, s, version, now, ml, time.Time{})
}

// ageHelp is queue_goblin_snapshot_age_seconds's HELP, the same before and after
// the first look.
const ageHelp = "Age of the latest snapshot; before the first one, how long Queue Goblin has waited for it."

// writeMetrics is WriteMetrics for a Queue Goblin that started at started (zero
// when unknown).
//
// Before the first look finishes there is no snapshot, and only what is
// true without one is written: Queue Goblin is up, its version, that no look has
// finished (queue_goblin_snapshot_ready 0), the stack's status as unknown (2), as
// for a stale look, and, when the start is known, how long Queue Goblin has waited
// for its first look as queue_goblin_snapshot_age_seconds. So Orbit's rules on the
// status and on the check age fire for a first look that never finishes.
// Counts (stuck downloads, links, apps up) are left out, not written as 0:
// unknown is not zero.
func writeMetrics(w io.Writer, s *Snapshot, version string, now time.Time, ml MetricLabels, started time.Time) {
	l := ml.labeler()
	p := func(format string, a ...any) { fmt.Fprintf(w, format, a...) }
	help := func(name, typ, text string) { p("# HELP %s %s\n# TYPE %s %s\n", name, text, name, typ) }

	help("queue_goblin_up", "gauge", "1 when Queue Goblin is running.")
	p("queue_goblin_up 1\n")
	help("queue_goblin_build_info", "gauge", "Queue Goblin version.")
	p("queue_goblin_build_info{version=\"%s\"} 1\n", labelValue(version))
	overallHelp := func() {
		help("queue_goblin_overall_status", "gauge", "Tool-wide worst status: 0 ok, 1 info, 2 unknown, 3 warn, 4 fail.")
	}
	if s == nil {
		help("queue_goblin_snapshot_ready", "gauge", "1 once the first look at the stack has completed.")
		p("queue_goblin_snapshot_ready 0\n")
		if !started.IsZero() {
			help("queue_goblin_snapshot_age_seconds", "gauge", ageHelp)
			p("queue_goblin_snapshot_age_seconds %.0f\n", math.Max(0, now.Sub(started).Seconds()))
		}
		overallHelp()
		p("queue_goblin_overall_status %d\n", StatusValue(links.Unknown))
		return
	}
	help("queue_goblin_snapshot_ready", "gauge", "1 once the first look at the stack has completed.")
	p("queue_goblin_snapshot_ready 1\n")
	help("queue_goblin_snapshot_timestamp_seconds", "gauge", "When the latest snapshot was taken (Unix time).")
	p("queue_goblin_snapshot_timestamp_seconds %d\n", s.Taken.Unix())
	help("queue_goblin_snapshot_age_seconds", "gauge", ageHelp)
	p("queue_goblin_snapshot_age_seconds %.0f\n", math.Max(0, now.Sub(s.Taken).Seconds()))
	help("queue_goblin_snapshot_duration_seconds", "gauge", "How long the latest snapshot took.")
	p("queue_goblin_snapshot_duration_seconds %.3f\n", s.Duration.Seconds())

	// The stack's status (Snapshot.Overall): unknown at least while the
	// snapshot is stale, and without Queue Goblin's own access warnings, which
	// only the overview's headline counts.
	overallHelp()
	p("queue_goblin_overall_status %d\n", StatusValue(links.Status(s.Overall(now))))
	help("queue_goblin_worst_status", "gauge", "Worst link status, links only: 0 ok, 1 info, 2 unknown, 3 warn, 4 fail. See queue_goblin_overall_status for the whole tool.")
	p("queue_goblin_worst_status %d\n", StatusValue(s.Worst))

	help("queue_goblin_link_status", "gauge", "Status of one directed link: 0 ok, 1 info, 2 unknown, 3 warn, 4 fail.")
	for _, ln := range uniqueLinks(s.Links) {
		p("queue_goblin_link_status{from=\"%s\",to=\"%s\"} %d\n", l.kind("from", ln.From), l.kind("to", ln.To), StatusValue(ln.Status))
	}
	help("queue_goblin_links", "gauge", "Number of links in each status.")
	counts := map[links.Status]int{}
	for _, ln := range s.Links {
		counts[ln.Status]++
	}
	for _, st := range []links.Status{links.OK, links.Info, links.Unknown, links.Warn, links.Fail} {
		p("queue_goblin_links{status=\"%s\"} %d\n", st, counts[st])
	}

	help("queue_goblin_service_up", "gauge", "1 when Queue Goblin reaches the service and its API key is accepted.")
	for _, svc := range s.Services {
		up := 0
		if svc.Up {
			up = 1
		}
		p("queue_goblin_service_up{service=\"%s\"} %d\n", l.kind("service", svc.Name), up)
	}
	help("queue_goblin_service_info", "gauge", "Service version as reported by the service.")
	for _, svc := range s.Services {
		if svc.Version != "" {
			p("queue_goblin_service_info{service=\"%s\",version=\"%s\"} 1\n", l.kind("service", svc.Name), l.version("version", svc.Version))
		}
	}
	help("queue_goblin_cert_expiry_days", "gauge", "Days until the service's TLS certificate expires (negative when expired).")
	for _, svc := range s.Services {
		if !svc.CertNotAfter.IsZero() {
			p("queue_goblin_cert_expiry_days{service=\"%s\"} %.1f\n", l.kind("service", svc.Name), svc.CertNotAfter.Sub(now).Hours()/24)
		}
	}

	if ix := s.Indexers; ix != nil {
		help("queue_goblin_indexer_grabs", "gauge", fmt.Sprintf("Grabs per indexer over the last %d days (Prowlarr).", ix.Days))
		for _, r := range ix.Rows {
			p("queue_goblin_indexer_grabs{indexer=\"%s\"} %d\n", l.name("indexer", r.Name), r.Grabs)
		}
		help("queue_goblin_indexer_requests", "gauge", "Searches, RSS and auth requests per indexer over the same period.")
		for _, r := range ix.Rows {
			p("queue_goblin_indexer_requests{indexer=\"%s\"} %d\n", l.name("indexer", r.Name), r.Requests)
		}
		help("queue_goblin_indexer_failure_ratio", "gauge", "Failed requests divided by all requests and grabs, per indexer.")
		for _, r := range ix.Rows {
			p("queue_goblin_indexer_failure_ratio{indexer=\"%s\"} %.4f\n", l.name("indexer", r.Name), r.FailRate)
		}
		help("queue_goblin_indexer_response_seconds", "gauge", "Average response time per indexer.")
		for _, r := range ix.Rows {
			p("queue_goblin_indexer_response_seconds{indexer=\"%s\"} %.3f\n", l.name("indexer", r.Name), r.AvgMs/1000)
		}
		help("queue_goblin_indexer_status", "gauge", "Indexer status: 0 ok, 1 info, 3 warn, 4 fail.")
		for _, r := range ix.Rows {
			p("queue_goblin_indexer_status{indexer=\"%s\"} %d\n", l.name("indexer", r.Name), StatusValue(links.Status(r.Status)))
		}
	}

	help("queue_goblin_stuck_total", "gauge", "Downloads that need attention across all services.")
	p("queue_goblin_stuck_total %d\n", s.Stuck.Total)
	help("queue_goblin_stuck", "gauge", "Downloads that need attention, per service and cause.")
	type key struct{ svc, cause string }
	per := map[key]int{}
	for _, g := range s.Stuck.Groups {
		for _, it := range g.Items {
			per[key{it.Service, g.Code}]++
		}
	}
	keys := make([]key, 0, len(per))
	for k := range per {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].svc != keys[j].svc {
			return keys[i].svc < keys[j].svc
		}
		return keys[i].cause < keys[j].cause
	})
	for _, k := range keys {
		p("queue_goblin_stuck{service=\"%s\",cause=\"%s\"} %d\n", l.kind("service", k.svc), labelValue(k.cause), per[k])
	}
	writeLibrary(p, help, s, l)
	writeDownloads(p, help, s, l)
	writeSetup(p, help, s, l)
	writeApps(p, help, s, l)
	writeHosts(p, help, s, l)
	writeRequests(p, help, s, l)
	writeUpdates(p, help, s, l, now)
}

// writeUpdates says per app whether it reports an update waiting and how
// old its newest backup is. Unknown is left out, not written as 0, and the
// app's kind is the only label.
func writeUpdates(p func(string, ...any), help func(string, string, string), s *Snapshot, l labeler, now time.Time) {
	u := s.Updates
	if u == nil || len(u.Rows) == 0 {
		return
	}
	help("queue_goblin_update_available", "gauge", "1 when the app reports a newer release waiting, 0 when it reports none (absent when Queue Goblin cannot tell).")
	for _, r := range u.Rows {
		switch r.Update.State {
		case updates.Waiting:
			p("queue_goblin_update_available{service=\"%s\"} 1\n", l.kind("service", r.Service))
		case updates.Current:
			p("queue_goblin_update_available{service=\"%s\"} 0\n", l.kind("service", r.Service))
		}
	}
	help("queue_goblin_backup_age_seconds", "gauge", "Age of the app's newest backup file (absent when it has none, or Queue Goblin cannot read or judge its backups: the list or its Backup task cannot be read or found, or Bazarr's schedule cannot be told).")
	for _, r := range u.Rows {
		if b := r.Backups; b.Status != "" && b.Status != "unknown" && !b.Time.IsZero() {
			p("queue_goblin_backup_age_seconds{service=\"%s\"} %.0f\n", l.kind("service", r.Service), math.Max(0, now.Sub(b.Time).Seconds()))
		}
	}
}

// uniqueLinks keeps one link per (from, to), the worst, in first-seen order:
// two series with the same labels are invalid, and Prometheus would keep
// only one of them, perhaps the better one.
func uniqueLinks(ls []links.Link) []links.Link {
	type ft struct{ from, to string }
	at := map[ft]int{}
	var out []links.Link
	for _, l := range ls {
		k := ft{l.From, l.To}
		if i, ok := at[k]; ok {
			if StatusValue(l.Status) > StatusValue(out[i].Status) {
				out[i] = l
			}
			continue
		}
		at[k] = len(out)
		out = append(out, l)
	}
	return out
}

func writeRequests(p func(string, ...any), help func(string, string, string), s *Snapshot, l labeler) {
	rq := s.Requests
	if rq == nil {
		return
	}
	b := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	if rq.Seerr {
		help("queue_goblin_seerr_up", "gauge", "1 when Queue Goblin can read Seerr.")
		p("queue_goblin_seerr_up %d\n", b(rq.Up))
		if rq.Up {
			help("queue_goblin_seerr_requests", "gauge", "Seerr's request totals by state.")
			for _, kv := range []struct {
				k string
				v int
			}{{"pending", rq.Counts.Pending}, {"processing", rq.Counts.Processing}, {"available", rq.Counts.Available},
				{"declined", rq.Counts.Declined}, {"failed", rq.Counts.Failed}, {"total", rq.Counts.Total}} {
				if kv.k == "failed" && rq.Counts.FailedUnknown {
					continue // unknown is not zero
				}
				p("queue_goblin_seerr_requests{state=\"%s\"} %d\n", kv.k, kv.v)
			}
			help("queue_goblin_request_stage", "gauge", "The newest requests by the stage Queue Goblin followed them to.")
			for _, c := range rq.Stages() {
				p("queue_goblin_request_stage{stage=\"%s\"} %d\n", labelValue(c.Stage), c.N)
			}
		}
	}
	if sv := rq.Server; sv != nil {
		help("queue_goblin_media_server_up", "gauge", "1 when Queue Goblin can read the media server.")
		p("queue_goblin_media_server_up{server=\"%s\"} %d\n", l.kind("server", strings.ToLower(sv.Name)), b(sv.Up))
		if sv.Up {
			help("queue_goblin_media_server_items", "gauge", "Items the media server shows, by kind.")
			for _, kv := range []struct {
				k string
				v int
			}{{"movies", sv.Movies}, {"series", sv.Series}, {"episodes", sv.Episodes}} {
				p("queue_goblin_media_server_items{server=\"%s\",kind=\"%s\"} %d\n", l.kind("server", strings.ToLower(sv.Name)), kv.k, kv.v)
			}
			help("queue_goblin_media_server_scan_failed", "gauge", "1 when the last library scan failed.")
			p("queue_goblin_media_server_scan_failed{server=\"%s\"} %d\n", l.kind("server", strings.ToLower(sv.Name)), b(sv.Scan.Result == "Failed"))
		}
	}
}

func writeDownloads(p func(string, ...any), help func(string, string, string), s *Snapshot, l labeler) {
	d := s.Downloads
	if d == nil {
		return
	}
	b := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	if len(d.Clients) > 0 {
		help("queue_goblin_download_client_up", "gauge", "1 when Queue Goblin can read the download client.")
		for _, c := range d.Clients {
			p("queue_goblin_download_client_up{client=\"%s\"} %d\n", l.kind("client", c.Kind), b(c.Up))
		}
		help("queue_goblin_download_client_status", "gauge", "Download client status: 0 ok, 1 info, 3 warn, 4 fail.")
		for _, c := range d.Clients {
			p("queue_goblin_download_client_status{client=\"%s\"} %d\n", l.kind("client", c.Kind), StatusValue(links.Status(c.Status)))
		}
		// Shown whether or not the client answered: a standby that is down
		// is a note, and a rule can tell it from a client in use.
		help("queue_goblin_download_client_standby", "gauge", "1 when Sonarr and Radarr were read and neither has this client switched on.")
		for _, c := range d.Clients {
			p("queue_goblin_download_client_standby{client=\"%s\"} %d\n", l.kind("client", c.Kind), b(c.Standby))
		}
		// Each family is one group: HELP, TYPE, then all of its samples.
		// Values a client did not report (free space, failed jobs) are left
		// out rather than shown as a number.
		for _, fam := range []struct {
			name, text string
			value      func(paths.Client) (int64, bool)
		}{
			{"queue_goblin_download_client_paused", "1 when the download client is paused.", func(c paths.Client) (int64, bool) { return int64(b(c.Paused)), true }},
			{"queue_goblin_download_client_queued", "Downloads still in the client's queue.", func(c paths.Client) (int64, bool) { return int64(c.Queued), true }},
			{"queue_goblin_download_client_failed", "Failed downloads in the client's history, when it could be read.", func(c paths.Client) (int64, bool) { return int64(c.Failed), c.Failed >= 0 }},
			{"queue_goblin_download_client_errored", "Torrents in an error state.", func(c paths.Client) (int64, bool) { return int64(c.Errored), true }},
			{"queue_goblin_download_client_speed_bytes", "Download speed now, in bytes per second.", func(c paths.Client) (int64, bool) { return int64(c.Speed), true }},
			{"queue_goblin_download_client_free_bytes", "Free space where the client finishes downloads, when reported.", func(c paths.Client) (int64, bool) { return int64(c.Free), c.Free >= 0 }},
		} {
			help(fam.name, "gauge", fam.text)
			for _, c := range d.Clients {
				if v, ok := fam.value(c); c.Up && ok {
					p("%s{client=\"%s\"} %d\n", fam.name, l.kind("client", c.Kind), v)
				}
			}
		}
	}
	if len(d.Rows) > 0 {
		help("queue_goblin_download_folder_status", "gauge", "Hand-off from each download client to the app: 0 ok, 1 info, 2 unknown, 3 warn, 4 fail.")
		for _, r := range d.Rows {
			p("queue_goblin_download_folder_status{service=\"%s\",client=\"%s\"} %d\n", l.kind("service", r.Service), l.kind("client", r.Client), StatusValue(links.Status(r.Status)))
		}
		help("queue_goblin_download_folder_visible", "gauge", "1 when the app can see the folder the client finishes downloads in (only when checked).")
		for _, r := range d.Rows {
			if r.Visible != "unknown" {
				p("queue_goblin_download_folder_visible{service=\"%s\",client=\"%s\"} %d\n", l.kind("service", r.Service), l.kind("client", r.Client), b(r.Visible == "yes"))
			}
		}
		help("queue_goblin_download_hardlink_possible", "gauge", "1 when finished downloads and every root folder share one mount (only when checked).")
		for _, r := range d.Rows {
			if r.SameDisk != "unknown" {
				p("queue_goblin_download_hardlink_possible{service=\"%s\",client=\"%s\"} %d\n", l.kind("service", r.Service), l.kind("client", r.Client), b(r.SameDisk == "yes"))
			}
		}
	}
}

func writeLibrary(p func(string, ...any), help func(string, string, string), s *Snapshot, l labeler) {
	lib := s.Library
	if lib == nil {
		return
	}
	services := func(st library.Storage) []string {
		seen := map[string]bool{}
		var out []string
		for _, f := range st.Folders {
			if !seen[f.Service] {
				seen[f.Service] = true
				out = append(out, f.Service)
			}
		}
		return out
	}
	help("queue_goblin_storage_free_bytes", "gauge", "Free space on each volume that holds root folders.")
	for _, st := range lib.Storage {
		for _, svc := range services(st) {
			p("queue_goblin_storage_free_bytes{service=\"%s\",mount=\"%s\"} %d\n", l.kind("service", svc), l.name("mount", st.Mount), st.Free)
		}
	}
	help("queue_goblin_storage_total_bytes", "gauge", "Size of each volume that holds root folders, when reported.")
	for _, st := range lib.Storage {
		if st.Total > 0 {
			for _, svc := range services(st) {
				p("queue_goblin_storage_total_bytes{service=\"%s\",mount=\"%s\"} %d\n", l.kind("service", svc), l.name("mount", st.Mount), st.Total)
			}
		}
	}
	help("queue_goblin_storage_status", "gauge", "Volume status: 0 ok, 1 info, 3 warn, 4 fail.")
	for _, st := range lib.Storage {
		for _, svc := range services(st) {
			p("queue_goblin_storage_status{service=\"%s\",mount=\"%s\"} %d\n", l.kind("service", svc), l.name("mount", st.Mount), StatusValue(links.Status(st.Status)))
		}
	}
	help("queue_goblin_storage_days_left", "gauge", "Days until the volume is full at the past week's rate (only for volumes filling by 1 GB a day or more).")
	for _, st := range lib.Storage {
		if f := s.ForecastFor(st); f.Known && f.Filling {
			for _, svc := range services(st) {
				p("queue_goblin_storage_days_left{service=\"%s\",mount=\"%s\"} %.1f\n", l.kind("service", svc), l.name("mount", st.Mount), f.DaysLeft)
			}
		}
	}
	help("queue_goblin_root_folder_accessible", "gauge", "1 when the application can reach the root folder.")
	for _, st := range lib.Storage {
		for _, f := range st.Folders {
			ok := 0
			if f.Accessible {
				ok = 1
			}
			p("queue_goblin_root_folder_accessible{service=\"%s\",path=\"%s\"} %d\n", l.kind("service", f.Service), l.name("path", f.Path), ok)
		}
	}
	help("queue_goblin_unmapped_folders", "gauge", "Folders on disk inside a root folder that are not in the library.")
	for _, st := range lib.Storage {
		for _, f := range st.Folders {
			p("queue_goblin_unmapped_folders{service=\"%s\",path=\"%s\"} %d\n", l.kind("service", f.Service), l.name("path", f.Path), f.Unmapped)
		}
	}
	help("queue_goblin_missing", "gauge", "Monitored episodes or movies with no file.")
	for _, c := range lib.Counts {
		if c.Known {
			p("queue_goblin_missing{service=\"%s\"} %d\n", l.kind("service", c.Service), c.Missing)
		}
	}
	help("queue_goblin_cutoff_unmet", "gauge", "Monitored episodes or movies below their profile's cutoff.")
	for _, c := range lib.Counts {
		if c.Known {
			p("queue_goblin_cutoff_unmet{service=\"%s\"} %d\n", l.kind("service", c.Service), c.CutoffUnmet)
		}
	}
	help("queue_goblin_upcoming", "gauge", "Episodes airing or movies released in the look-ahead window.")
	type uk struct {
		svc       string
		monitored bool
	}
	up := map[uk]int{}
	for _, u := range lib.Upcoming {
		up[uk{u.Service, u.Monitored}]++
	}
	for _, svc := range []string{"radarr", "sonarr"} {
		for _, m := range []bool{true, false} {
			if n, ok := up[uk{svc, m}]; ok {
				p("queue_goblin_upcoming{service=\"%s\",monitored=\"%t\"} %d\n", svc, m, n)
			}
		}
	}
}

// writeSetup counts the setup checks per app and status.
func writeSetup(p func(string, ...any), help func(string, string, string), s *Snapshot, l labeler) {
	if s.Setup == nil {
		return
	}
	n := map[[2]string]int{}
	for _, c := range s.Setup.Checks {
		n[[2]string{c.App, c.Status}]++
	}
	help("queue_goblin_setup_checks", "gauge", "Setup checks per app and status (ok, info, warn, fail, unknown).")
	for _, app := range s.Setup.Apps {
		for _, st := range []string{"ok", "info", "warn", "fail", "unknown"} {
			p("queue_goblin_setup_checks{app=\"%s\",status=\"%s\"} %d\n", l.kind("app", app), st, n[[2]string{app, st}])
		}
	}
}

// writeApps says which supporting apps Queue Goblin can read, and their status.
func writeApps(p func(string, ...any), help func(string, string, string), s *Snapshot, l labeler) {
	if len(s.Apps) == 0 {
		return
	}
	help("queue_goblin_app_up", "gauge", "1 when Queue Goblin can read the supporting app.")
	for _, a := range s.Apps {
		up := 0
		if a.Up {
			up = 1
		}
		p("queue_goblin_app_up{app=\"%s\"} %d\n", l.kind("app", string(a.Kind)), up)
	}
	help("queue_goblin_app_status", "gauge", "The supporting app's status: 0 ok, 1 info, 2 unknown, 3 warn, 4 fail.")
	for _, a := range s.Apps {
		p("queue_goblin_app_status{app=\"%s\"} %d\n", l.kind("app", string(a.Kind)), journal.Rank(a.Status))
	}
}

// writeHosts says whether the VM, LXC or container each app runs in is up.
func writeHosts(p func(string, ...any), help func(string, string, string), s *Snapshot, l labeler) {
	h := s.Hosts
	if h == nil || len(h.Placements) == 0 {
		return
	}
	help("queue_goblin_host_running", "gauge", "1 when the VM, LXC or container an app runs in is running.")
	for _, pl := range h.Placements {
		running := 0
		if pl.State == "running" {
			running = 1
		}
		p("queue_goblin_host_running{service=\"%s\",source=\"%s\"} %d\n", l.kind("service", pl.Service), l.kind("source", pl.Source), running)
	}
	help("queue_goblin_host_status", "gauge", "Where the app runs, judged: 0 ok, 1 info, 2 unknown, 3 warn, 4 fail.")
	for _, pl := range h.Placements {
		p("queue_goblin_host_status{service=\"%s\",source=\"%s\"} %d\n", l.kind("service", pl.Service), l.kind("source", pl.Source), journal.Rank(pl.Status))
	}
}
