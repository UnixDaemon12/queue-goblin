package demo

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/apps"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/forecast"
	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/indexers"
	"github.com/UnixDaemon12/queue-goblin/internal/inflight"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/media"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/probe"
	"github.com/UnixDaemon12/queue-goblin/internal/profile"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/setup"
	"github.com/UnixDaemon12/queue-goblin/internal/stuck"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/updates"
)

// The invented stack. Every title, host, path and number here is made up:
// hosts are under .invented.lan or in 192.0.2.0/24 (RFC 5737), and no title
// is a real show or film. Nothing is ever read from, or sent to, an app.

// show is one invented series or film.
type show struct {
	id         int
	flavor     arr.Flavor
	title      string
	year       int
	have, want int
	path       string
}

// catalog is the invented library, Sonarr's series first.
var catalog = []show{
	{1, arr.Sonarr, "The Lantern Keepers", 2022, 14, 18, "/data/media/tv/The Lantern Keepers (2022)"},
	{2, arr.Sonarr, "Harbor Lights Station", 2019, 31, 32, "/data/media/tv/Harbor Lights Station (2019)"},
	{3, arr.Sonarr, "Copper Valley Rangers", 2021, 5, 10, "/data/media/tv/Copper Valley Rangers (2021)"},
	{4, arr.Sonarr, "The Quiet Engineers", 2024, 2, 8, "/data/media/tv/The Quiet Engineers (2024)"},
	{5, arr.Sonarr, "Saltmarsh Detectives", 2018, 40, 40, "/data/media/tv/Saltmarsh Detectives (2018)"},
	{6, arr.Sonarr, "Midnight Orchard", 2023, 9, 10, "/data/media/tv/Midnight Orchard (2023)"},
	{11, arr.Radarr, "Paper Comets", 2023, 0, 1, "/data/media/movies/Paper Comets (2023)"},
	{12, arr.Radarr, "Granite Choir", 2021, 1, 1, "/data/media/movies/Granite Choir (2021)"},
	{13, arr.Radarr, "Velvet Circuit", 2024, 0, 1, "/data/media/movies/Velvet Circuit (2024)"},
	{14, arr.Radarr, "Northbound Freight", 2020, 1, 1, "/data/media/movies/Northbound Freight (2020)"},
	{15, arr.Radarr, "The Ninth Lighthouse", 2025, 0, 1, "/data/media/movies/The Ninth Lighthouse (2025)"},
	{16, arr.Radarr, "Orchard of Small Clocks", 2022, 1, 1, "/data/media/movies/Orchard of Small Clocks (2022)"},
}

const (
	gb = 1e9
	tb = 1e12
)

// demoQueues are Sonarr's and Radarr's invented download queues.
func demoQueues(now time.Time) []stuck.Queue {
	yes := true
	ago := func(h float64) time.Time { return now.Add(-time.Duration(h * float64(time.Hour))) }
	son := []arr.QueueEntry{
		{ID: 101, ItemID: 1, Title: "The.Lantern.Keepers.S02E04.1080p.WEB-DL.DDP5.1.H.264-INVENTED", ItemTitle: "The Lantern Keepers", Episode: "S02E04",
			Status: "downloading", TrackedStatus: "ok", TrackedState: "downloading", Client: "qBittorrent", Indexer: "Lamplight Tracker (Prowlarr)",
			Size: 3.1 * gb, SizeLeft: 1.2 * gb, Added: ago(1.5), Protocol: "torrent", TimeLeft: 14 * time.Minute, EstimatedCompletion: now.Add(14 * time.Minute)},
		{ID: 102, ItemID: 1, Title: "The.Lantern.Keepers.S02E05.1080p.WEB-DL.DDP5.1.H.264-INVENTED", ItemTitle: "The Lantern Keepers", Episode: "S02E05",
			Status: "queued", TrackedStatus: "ok", TrackedState: "downloading", Client: "SABnzbd", Indexer: "Northwind Usenet (Prowlarr)",
			Size: 2.9 * gb, SizeLeft: 2.9 * gb, Added: ago(0.5), Protocol: "usenet"},
		{ID: 103, ItemID: 2, Title: "Harbor.Lights.Station.S03E02.720p.HDTV.x264-SAMPLER", ItemTitle: "Harbor Lights Station", Episode: "S03E02",
			Status: "completed", TrackedStatus: "warning", TrackedState: "importBlocked", Client: "SABnzbd", Indexer: "Northwind Usenet (Prowlarr)",
			Size: 1.1 * gb, Added: ago(9), Protocol: "usenet", HasFile: &yes,
			StatusMessages: []arr.StatusMessage{{File: "harbor.lights.station.s03e02.sample.mkv", Messages: []string{"Sample"}}}},
		{ID: 104, ItemID: 3, Title: "Copper.Valley.Rangers.S01E06.1080p.WEB.h264-QUILL", ItemTitle: "Copper Valley Rangers", Episode: "S01E06",
			Status: "warning", TrackedStatus: "warning", TrackedState: "downloading", Client: "qBittorrent", Indexer: "Lamplight Tracker (Prowlarr)",
			Size: 2.2 * gb, SizeLeft: 1.9 * gb, Added: ago(30), Protocol: "torrent",
			ErrorMessage: "The download is stalled with no connections"},
		{ID: 105, ItemID: 4, Title: "The.Quiet.Engineers.S01E03.2160p.WEB-DL.DV.HDR.H.265-BRASS", ItemTitle: "The Quiet Engineers", Episode: "S01E03",
			Status: "completed", TrackedStatus: "warning", TrackedState: "importPending", Client: "Transmission", Indexer: "Copperline (Prowlarr)",
			Size: 7.4 * gb, Added: ago(5), Protocol: "torrent",
			StatusMessages: []arr.StatusMessage{{Messages: []string{"No files found are eligible for import in /downloads/complete/tv/The.Quiet.Engineers.S01E03"}}}},
	}
	rad := []arr.QueueEntry{
		{ID: 201, ItemID: 11, Title: "Paper.Comets.2023.1080p.BluRay.x264-INVENTED", ItemTitle: "Paper Comets", ItemYear: 2023,
			Status: "downloading", TrackedStatus: "ok", TrackedState: "downloading", Client: "SABnzbd", Indexer: "Northwind Usenet (Prowlarr)",
			Size: 9.8 * gb, SizeLeft: 3.3 * gb, Added: ago(0.8), Protocol: "usenet", TimeLeft: 6 * time.Minute, EstimatedCompletion: now.Add(6 * time.Minute)},
		{ID: 202, ItemID: 12, Title: "Granite.Choir.2021.720p.WEB-DL.AAC2.0.H.264-TIN", ItemTitle: "Granite Choir", ItemYear: 2021,
			Status: "completed", TrackedStatus: "warning", TrackedState: "importBlocked", Client: "qBittorrent", Indexer: "Copperline (Prowlarr)",
			Size: 2.4 * gb, Added: ago(20), Protocol: "torrent", HasFile: &yes,
			StatusMessages: []arr.StatusMessage{{Messages: []string{"Not an upgrade for existing movie file. Existing quality: Bluray-1080p. New Quality WEBDL-720p."}}}},
		{ID: 203, ItemID: 13, Title: "Velvet.Circuit.2024.2160p.UHD.BluRay.x265-ORBITAL", ItemTitle: "Velvet Circuit", ItemYear: 2024,
			Status: "failed", TrackedStatus: "warning", TrackedState: "downloading", Client: "SABnzbd", Indexer: "Northwind Usenet (Prowlarr)",
			Size: 41 * gb, SizeLeft: 41 * gb, Added: ago(3), Protocol: "usenet",
			ErrorMessage: "Download failed: not enough repair blocks (412 missing)"},
	}
	return []stuck.Queue{{Service: "sonarr", Entries: son}, {Service: "radarr", Entries: rad}}
}

// demoLinks are the links between the invented apps.
func demoLinks(now time.Time) []links.Link {
	steps := func(ip string) []probe.Step {
		return []probe.Step{{Layer: "dns", Status: probe.OK, Detail: "resolves to " + ip}, {Layer: "tcp", Status: probe.OK, Detail: "connects in 1 ms"},
			{Layer: "http", Status: probe.OK, Detail: "answers 200"}, {Layer: "app", Status: probe.OK, Detail: "key accepted"}}
	}
	at := now.Add(-47 * time.Minute).Format("01-02 15:04")
	return []links.Link{
		{From: "sonarr", To: "qbittorrent", Status: links.Warn, Layer: "app", Summary: "a timeout 47 min ago, fine since",
			Evidence: []string{at + " DownloadClientCheck: Unable to communicate with qBittorrent: the operation has timed out"}},
		{From: "prowlarr", To: "Copperline", Status: links.Fail, Layer: "http", Kind: links.KindTimeout, Summary: "answers 503 since " + now.Add(-2*time.Hour).Format("15:04"),
			Evidence: []string{now.Add(-2*time.Hour).Format("01-02 15:04") + " Copperline: HTTP 503 Service Unavailable"}, Hint: "The site is down; nothing to fix here. Prowlarr tries it again on its own."},
		{From: "queue-goblin", To: "sonarr", Status: links.OK, Summary: "reachable, key accepted: Sonarr 4.0.20", Steps: steps("192.0.2.21")},
		{From: "queue-goblin", To: "radarr", Status: links.OK, Summary: "reachable, key accepted: Radarr 6.4.4", Steps: steps("192.0.2.22")},
		{From: "queue-goblin", To: "prowlarr", Status: links.OK, Summary: "reachable, key accepted: Prowlarr 2.7.0", Steps: steps("192.0.2.25")},
		{From: "sonarr", To: "prowlarr", Status: links.OK, Summary: "synced 4 indexers, test passed"},
		{From: "radarr", To: "prowlarr", Status: links.OK, Summary: "synced 4 indexers, test passed"},
		{From: "sonarr", To: "sabnzbd", Status: links.OK, Summary: "test passed"},
		{From: "radarr", To: "sabnzbd", Status: links.OK, Summary: "test passed"},
		{From: "radarr", To: "qbittorrent", Status: links.OK, Summary: "test passed"},
		{From: "sonarr", To: "transmission", Status: links.OK, Summary: "test passed"},
		{From: "prowlarr", To: "flaresolverr", Status: links.Info, Summary: "one challenge timed out 6 h ago, fine since"},
	}
}

// demoIndexers is Prowlarr's invented scoreboard for the last 7 days.
func demoIndexers(now time.Time) *indexers.Report {
	rows := []indexers.Row{
		{ID: 1, Name: "Northwind Usenet", Enabled: true, Requests: 612, Grabs: 48, Failures: 3, FailRate: .005, AvgMs: 240, Status: indexers.OK},
		{ID: 2, Name: "Lamplight Tracker", Enabled: true, Requests: 540, Grabs: 31, Failures: 9, FailRate: .017, AvgMs: 610, Status: indexers.OK},
		{ID: 3, Name: "Copperline", Enabled: true, Requests: 488, Grabs: 6, FailedGrabs: 2, Failures: 141, FailRate: .29, AvgMs: 1880, Status: indexers.Fail,
			BackoffUntil: now.Add(40 * time.Minute), Notes: []string{"Disabled by Prowlarr for 40 min after repeated failures", "29% of requests failed"}},
		{ID: 4, Name: "Quarry Index", Enabled: true, Requests: 301, Grabs: 12, Failures: 31, FailRate: .1, AvgMs: 930, Status: indexers.Warn,
			Notes: []string{"10% of requests failed"}},
		{ID: 5, Name: "Fernhill Archive", Enabled: false, Requests: 0, Grabs: 0, Status: indexers.OK, Notes: []string{"Disabled in Prowlarr"}},
	}
	r := &indexers.Report{Days: 7}
	for _, row := range rows {
		r.TotalGrabs += row.Grabs
	}
	for i := range rows {
		rows[i].Share = float64(rows[i].Grabs) / float64(r.TotalGrabs)
	}
	r.Rows = rows
	return r
}

// demoLibrary is storage, wanted counts and the week ahead.
func demoLibrary(now time.Time) library.Report {
	day := func(d, h int) time.Time {
		y, m, dd := now.Date()
		return time.Date(y, m, dd+d, h, 0, 0, 0, now.Location())
	}
	son := library.Input{Service: "sonarr",
		Roots: []arr.RootFolder{{ID: 1, Path: "/data/media/tv", Accessible: true, FreeSpace: int64(1.4 * tb), TotalSpace: 8 * tb, Unmapped: 2,
			UnmappedNames: []string{"Old Recordings", "Holiday Specials"}}},
		Disks:   []arr.Disk{{Path: "/data/media", Label: "media", FreeSpace: int64(1.4 * tb), TotalSpace: 8 * tb}},
		Missing: 37, Cutoff: 12,
		Upcoming: []arr.Upcoming{
			{When: day(0, 21), Title: "The Lantern Keepers", Episode: "S02E06", Kind: "airing", Monitored: true},
			{When: day(1, 20), Title: "Midnight Orchard", Episode: "S01E10", Kind: "airing", Monitored: true},
			{When: day(2, 22), Title: "Copper Valley Rangers", Episode: "S01E11", Kind: "airing", Monitored: true},
			{When: day(4, 21), Title: "The Quiet Engineers", Episode: "S01E09", Kind: "airing", Monitored: true},
			{When: day(5, 19), Title: "Harbor Lights Station", Episode: "S04E01", Kind: "airing", Monitored: false},
		}}
	rad := library.Input{Service: "radarr",
		Roots: []arr.RootFolder{{ID: 1, Path: "/data/media/movies", Accessible: true, FreeSpace: int64(1.4 * tb), Unmapped: 0},
			{ID: 2, Path: "/data/media/kids-movies", Accessible: false}},
		Disks:   []arr.Disk{{Path: "/data/media", Label: "media", FreeSpace: int64(1.4 * tb), TotalSpace: 8 * tb}},
		Missing: 9, Cutoff: 4,
		Upcoming: []arr.Upcoming{
			{When: day(3, 0), Title: "The Ninth Lighthouse", Year: 2025, Kind: "digital", Monitored: true},
			{When: day(6, 0), Title: "A Map of Rivers", Year: 2026, Kind: "cinemas", Monitored: true},
		}}
	return library.Build([]library.Input{son, rad}, 7, now)
}

// demoDownloads is the download clients and the folder hand-off.
func demoDownloads() *paths.Report {
	r := &paths.Report{Errors: []string{}}
	r.Clients = []paths.Client{
		{Kind: "sabnzbd", Name: "SABnzbd", Version: "4.5.1", Up: true, Queued: 3, Speed: 38e6, Free: int64(2.1 * tb), Failed: 1, Status: "ok", Summary: "SABnzbd is running."},
		{Kind: "qbittorrent", Name: "qBittorrent", Version: "5.0.4", Up: true, Queued: 2, Speed: 4e6, Free: int64(1.4 * tb), ListenPort: 51413, Status: "warn",
			Summary: "qBittorrent has 1 stalled torrent."},
		{Kind: "transmission", Name: "Transmission", Version: "4.0.6", Up: true, Queued: 1, Free: int64(1.4 * tb), Status: "ok", Summary: "Transmission is running."},
	}
	r.Rows = []paths.Row{
		{Service: "sonarr", Client: "SABnzbd", Kind: "sabnzbd", Protocol: "usenet", Category: "tv", Local: "/data/usenet/complete/tv",
			Visible: paths.Yes, SameDisk: paths.Yes, Status: "ok", Summary: "Sonarr can see it, on the same disk as the library."},
		{Service: "radarr", Client: "SABnzbd", Kind: "sabnzbd", Protocol: "usenet", Category: "movies", Local: "/data/usenet/complete/movies",
			Visible: paths.Yes, SameDisk: paths.Yes, Status: "ok", Summary: "Radarr can see it, on the same disk as the library."},
		{Service: "radarr", Client: "qBittorrent", Kind: "qbittorrent", Protocol: "torrent", Category: "movies", Local: "/data/torrents/movies",
			Visible: paths.Yes, SameDisk: paths.Yes, Status: "ok", Summary: "Radarr can see it, on the same disk as the library."},
		{Service: "sonarr", Client: "Transmission", Kind: "transmission", Protocol: "torrent", Category: "tv", Remote: "/downloads/complete/tv",
			Visible: paths.No, SameDisk: "unknown", Status: "fail", Summary: "Sonarr cannot see /downloads/complete/tv, where Transmission puts finished downloads.",
			Fix: "Add a remote path mapping in Sonarr from /downloads/complete/tv to /data/torrents/tv, or mount the same folder at the same path in both."},
	}
	for _, row := range r.Rows {
		if row.Status != "ok" {
			r.Findings = append(r.Findings, library.Finding{Service: row.Service, Status: row.Status, Summary: row.Summary + " " + row.Fix,
				Key: "folder:" + row.Service + ":" + row.Client + ":" + row.Category})
		}
	}
	return r
}

// demoSetup is how the invented apps are set up, against what works.
func demoSetup(now time.Time) *setup.Report {
	r := &setup.Report{CheckedAt: now.Add(-3 * time.Minute), Apps: []string{"sonarr", "radarr", "prowlarr"},
		Guide: &setup.GuideInfo{Commit: "0a1b2c3d4e5f6789", Date: "2026-10-30"}}
	add := func(c setup.Check) {
		r.Checks = append(r.Checks, c)
		switch c.Status {
		case "fail":
			r.Counts.Fail++
		case "warn":
			r.Counts.Warn++
		case "info":
			r.Counts.Info++
		default:
			r.Counts.OK++
		}
	}
	mm := "Settings → Media Management"
	add(setup.Check{App: "sonarr", Area: "Media management", Name: "Use hardlinks instead of copy", Status: "ok", Have: "on", Why: "Copies take the space of every import twice.", Where: mm + " → Importing", Key: "setup:sonarr:hardlinks"})
	add(setup.Check{App: "sonarr", Area: "Media management", Name: "Propers and repacks", Status: "warn", Have: "prefer and upgrade", Want: "do not prefer", Source: "TRaSH Guides",
		Why: "Lets a repack replace a release your custom formats scored higher.", Where: mm + " → File Management", Key: "setup:sonarr:propers"})
	add(setup.Check{App: "sonarr", Area: "Media management", Name: "Rename episodes", Status: "ok", Have: "on", Why: "Keeps file names readable for the media server.", Where: mm + " → Episode Naming", Key: "setup:sonarr:rename"})
	add(setup.Check{App: "radarr", Area: "Media management", Name: "Use hardlinks instead of copy", Status: "fail", Have: "off", Want: "on",
		Why: "Copies take the space of every import twice.", Where: mm + " → Importing", Key: "setup:radarr:hardlinks"})
	add(setup.Check{App: "radarr", Area: "Media management", Name: "Minimum free space", Status: "warn", Have: "100 MB", Want: "at least 1 GB",
		Why: "A nearly full disk fails imports halfway.", Where: mm + " → Disk Space", Key: "setup:radarr:freespace"})
	add(setup.Check{App: "radarr", Area: "Download clients", Name: "Completed download handling", Status: "ok", Have: "on", Why: "Imports what finishes without a person.", Where: "Settings → Download Clients", Key: "setup:radarr:cdh"})
	add(setup.Check{App: "prowlarr", Area: "Apps", Name: "Sync level", Status: "ok", Have: "full sync", Why: "Keeps indexers the same in every app.", Where: "Settings → Apps", Key: "setup:prowlarr:sync"})
	add(setup.Check{App: "prowlarr", Area: "Indexers", Name: "FlareSolverr tag", Status: "info", Have: "1 of 4 indexers", Source: "TRaSH Guides",
		Why: "Only indexers behind a challenge page need it.", Where: "Settings → Indexers", Key: "setup:prowlarr:flaresolverr"})
	r.Worst = "fail"
	return r
}

// demoApps are the supporting apps.
func demoApps() []apps.Status {
	return []apps.Status{
		{Kind: apps.Bazarr, Name: "Bazarr", Up: true, Version: "1.5.2", Status: "ok", Summary: "Bazarr is up.",
			Facts: []apps.Fact{{Label: "Connected to", Value: "Sonarr, Radarr"}, {Label: "Wanted", Value: "6 episodes, 2 movies"}}},
		{Kind: apps.FlareSolverr, Name: "FlareSolverr", Up: true, Version: "3.3.21", Status: "ok", Summary: "FlareSolverr is up."},
		{Kind: apps.Gluetun, Name: "Gluetun", Up: true, Version: "3.40.0", Status: "ok", Summary: "Gluetun is up.", ForwardedPort: 51413,
			Facts: []apps.Fact{{Label: "VPN", Value: "connected"}, {Label: "Forwarded port", Value: "51413"}}},
		{Kind: apps.Tdarr, Name: "Tdarr", Up: true, Version: "2.27.2", Status: "warn", Summary: "Tdarr has 1 warning.",
			Notes: []string{"2 files failed to transcode in the last day."}, Facts: []apps.Fact{{Label: "Queue", Value: "5 files"}}},
	}
}

// demoUpdates is each app's update check and backups.
func demoUpdates(now time.Time) *updates.Report {
	return &updates.Report{Rows: []updates.Row{
		{Service: "sonarr", Name: "Sonarr", Version: "4.0.20.3014", Update: updates.Update{State: updates.Current, Text: "Up to date"},
			Backups: updates.Backups{Status: updates.Info, Text: "Sonarr makes a backup every 7 days.", Newest: "2 days ago, scheduled", Name: "sonarr_backup_v4.0.20.3014.zip", Time: now.Add(-50 * time.Hour)}},
		{Service: "radarr", Name: "Radarr", Version: "6.4.4.10685", Update: updates.Update{State: updates.Waiting, Newest: "6.4.5.10712", Text: "6.4.5.10712 is out",
			How: "Pull the new image and recreate the container."},
			Backups: updates.Backups{Status: updates.Warn, Text: "The newest backup is 12 days old; Radarr makes one every 7 days.", Newest: "12 days ago, scheduled", Name: "radarr_backup_v6.4.3.10650.zip", Time: now.Add(-288 * time.Hour)}},
		{Service: "prowlarr", Name: "Prowlarr", Version: "2.7.0.5723", Update: updates.Update{State: updates.Current, Text: "Up to date"}},
		{Service: "bazarr", Name: "Bazarr", Version: "1.5.2", Update: updates.NotAvailable()},
	}}
}

// demoRequests is Seerr's requests and the media server.
func demoRequests(now time.Time) *journey.Report {
	r := &journey.Report{Seerr: true, Up: true, Version: "2.7.3", Errors: []string{},
		Counts: media.Counts{Total: 26, Pending: 1, Approved: 3, Processing: 3, Available: 19, Failed: 1}}
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	r.Journeys = []journey.Journey{
		{ID: 41, Kind: "movie", Service: "radarr", Title: "The Ninth Lighthouse (2025)", Requested: ago(5), Stage: journey.StageWaiting, Status: "info", Detail: "Waiting for approval for 5 hours."},
		{ID: 42, Kind: "movie", Service: "radarr", Title: "Velvet Circuit (2024)", Requested: ago(30), Stage: journey.StageStuck, Status: "fail", Detail: "The download failed in SABnzbd: not enough repair blocks.", Href: "/stuck"},
		{ID: 43, Kind: "tv", Service: "sonarr", Title: "The Lantern Keepers (2022)", Seasons: []int{2}, Requested: ago(70), Stage: journey.StageDownloading, Status: "info", Detail: "Episode 4 is 61% done in qBittorrent."},
		{ID: 44, Kind: "movie", Service: "radarr", Title: "Paper Comets (2023)", Requested: ago(2), Stage: journey.StageDownloading, Status: "info", Detail: "66% done in SABnzbd."},
		{ID: 45, Kind: "tv", Service: "sonarr", Title: "The Quiet Engineers (2024)", Seasons: []int{1}, Requested: ago(120), Stage: journey.StagePartly, Status: "warn", Detail: "2 of 8 episodes are in the library; episode 3 waits to import."},
		{ID: 46, Kind: "movie", Service: "radarr", Title: "Orchard of Small Clocks (2022)", Requested: ago(200), Stage: journey.StageAvailable, Status: "ok", Detail: "In Jellyfin since last week."},
		{ID: 47, Kind: "tv", Service: "sonarr", Title: "Saltmarsh Detectives (2018)", Seasons: []int{1, 2, 3, 4}, Requested: ago(400), Stage: journey.StageAvailable, Status: "ok", Detail: "All 40 episodes are in Jellyfin."},
	}
	r.Server = &journey.Server{Name: "Jellyfin", Up: true, Version: "10.10.7", Movies: 412, Series: 38, Episodes: 2213, Status: "ok", Summary: "Jellyfin is up and scanned its library 2 hours ago.",
		Compare:  []journey.Compare{{What: "movies", App: "radarr", InApp: 414, Server: 412}, {What: "episodes", App: "sonarr", InApp: 2213, Server: 2213}},
		Connects: []journey.Connect{{App: "sonarr", Status: "ok", Text: "Sonarr tells Jellyfin about new files."}, {App: "radarr", Status: "warn", Text: "Radarr does not tell Jellyfin about new files, so they wait for the next scan."}}}
	r.Findings = []library.Finding{{Service: "seerr", Status: "warn", Summary: "1 request could not be sent to Radarr: Radarr answered 400 (the quality profile no longer exists)."}}
	return r
}

// demoHosts is where the invented apps run.
func demoHosts() *hosts.Report {
	r := &hosts.Report{Docker: &hosts.Source{Version: "28.3.2", API: "1.51", Seen: 11}}
	for i, svc := range []string{"sonarr", "radarr", "prowlarr", "sabnzbd", "qbittorrent", "transmission", "bazarr", "flaresolverr"} {
		r.Placements = append(r.Placements, hosts.Placement{Service: svc, Source: hosts.SourceDocker, Kind: hosts.KindContainer,
			ID: fmt.Sprintf("4f%02da1c9e7d", i), Name: svc, State: "running", Health: "healthy", Uptime: int64(86400*3 + i*3600), Match: "compose",
			Status: hosts.OK, Summary: fmt.Sprintf("Container %s is running.", svc)})
	}
	return r
}

// demoForecast is each volume's fill forecast.
func demoForecast(lib *library.Report) map[string]forecast.Result {
	out := map[string]forecast.Result{}
	for i, st := range lib.Storage {
		if i == 0 {
			out[server.StorageKey(st)] = forecast.Result{Known: true, Filling: true, PerDay: 42e9, DaysLeft: 33, Samples: 168, SpanDays: 7}
			continue
		}
		out[server.StorageKey(st)] = forecast.Result{Known: true, PerDay: 3e9, Samples: 168, SpanDays: 7}
	}
	return out
}

// snapshot is one look at the invented stack, taken at now; seen keeps
// the Downloads page's stall clock between looks.
func snapshot(now time.Time, seen *inflight.Tracker) server.Snapshot {
	snap := server.Snapshot{Taken: now, Duration: 380 * time.Millisecond}
	snap.Services = []server.ServiceSummary{
		{Name: "sonarr", Up: true, Version: "4.0.20.3014"},
		{Name: "radarr", Up: true, Version: "6.4.4.10685", CertNotAfter: now.Add(64 * 24 * time.Hour)},
		{Name: "prowlarr", Up: true, Version: "2.7.0.5723"},
	}
	queues := demoQueues(now)
	snap.Indexers = demoIndexers(now)
	snap.Stuck = stuck.BuildWith(queues, stuck.Baseline{Share: snap.Indexers.Shares(), Days: 7})
	in := inflight.Build(queues, seen, now)
	snap.InFlight = &in
	lib := demoLibrary(now)
	snap.Library = &lib
	snap.Forecast = demoForecast(&lib)
	snap.Downloads = demoDownloads()
	snap.Links = paths.Reconcile(demoLinks(now), *snap.Downloads)
	snap.Worst = links.Worst(snap.Links)
	snap.Setup = demoSetup(now)
	snap.Apps = demoApps()
	snap.Updates = demoUpdates(now)
	snap.Requests = demoRequests(now)
	snap.Hosts = demoHosts()
	return snap
}

// history is what the History page shows: a week of invented changes
// leading up to cur, the first look's observation, observed in order and
// ending an hour before now. Problems start on different days, so the
// pages say "since" something other than the demo's start.
func history(now time.Time, cur journal.Observation) ([]journal.Observation, []time.Time) {
	// Day by day, the keys of cur that are already wrong, by prefix, and
	// any extra problem of that day that is fine again now.
	days := []struct {
		since          []string
		extra          map[string]journal.State
		sonarr, radarr string
	}{
		{since: []string{"setup:"}, sonarr: "4.0.19.2979", radarr: "6.4.3.10650"},
		{since: []string{"setup:", "rootfolder:", "link:prowlarr>"}, sonarr: "4.0.19.2979", radarr: "6.4.3.10650"},
		{since: []string{"setup:", "rootfolder:"}, sonarr: "4.0.20.3014", radarr: "6.4.3.10650",
			extra: map[string]journal.State{"storage:/data/media": {Status: journal.Warn, Text: "/data/media is 91% full", Href: "/library"}}},
		{since: []string{"setup:", "rootfolder:", "backup:", "folder:"}, sonarr: "4.0.20.3014", radarr: "6.4.4.10685"},
		{since: []string{"setup:", "rootfolder:", "backup:", "folder:", "indexer:", "link:prowlarr>", "stuck:import_not_upgrade", "stuck:download_stalled"}, sonarr: "4.0.20.3014", radarr: "6.4.4.10685"},
		{since: []string{"setup:", "rootfolder:", "backup:", "folder:", "indexer:", "link:prowlarr>", "stuck:", "client:", "app:"}, sonarr: "4.0.20.3014", radarr: "6.4.4.10685"},
	}
	var obs []journal.Observation
	var at []time.Time
	for i, d := range days {
		o := journal.Observation{States: map[string]journal.State{}, Values: map[string]journal.Value{}}
		for k, st := range cur.States {
			for _, p := range d.since {
				if strings.HasPrefix(k, p) {
					o.States[k] = st
				}
			}
		}
		for k, st := range d.extra {
			o.States[k] = st
		}
		for k, v := range cur.Values {
			o.Values[k] = v
		}
		if v, ok := o.Values["version:sonarr"]; ok {
			v.Value = d.sonarr
			o.Values["version:sonarr"] = v
		}
		if v, ok := o.Values["version:radarr"]; ok {
			v.Value = d.radarr
			o.Values["version:radarr"] = v
		}
		obs = append(obs, o)
		at = append(at, now.Add(-time.Duration(len(days)-i)*26*time.Hour+time.Duration(i*37)*time.Minute))
	}
	return obs, at
}

// The Trace page asks the invented Sonarr and Radarr (backend), through
// trace.Run, so its answers are the real diagnosis of invented data.

// backend is one invented app, read from memory.
type backend struct {
	flavor arr.Flavor
	now    time.Time
}

func (b backend) Flavor() arr.Flavor { return b.flavor }

// Find gives the catalog's titles of this app that hold query.
func (b backend) Find(_ context.Context, query string) ([]arr.Item, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []arr.Item
	for _, s := range catalog {
		if s.flavor == b.flavor && q != "" && strings.Contains(strings.ToLower(s.title), q) {
			out = append(out, arr.Item{ID: s.id, Title: s.title, Year: s.year, Path: s.path, Monitored: true, Have: s.have, Total: s.want, Counted: true})
		}
	}
	return out, nil
}

// Queue is this app's invented queue.
func (b backend) Queue(context.Context) ([]arr.QueueEntry, error) {
	for _, q := range demoQueues(b.now) {
		if q.Service == string(b.flavor) {
			return q.Entries, nil
		}
	}
	return nil, nil
}

// History is an item's invented history: grabbed and, for the ones in
// trouble, a failure before.
func (b backend) History(_ context.Context, itemID int) ([]arr.HistoryEvent, error) {
	var out []arr.HistoryEvent
	for _, q := range demoQueues(b.now) {
		for _, e := range q.Entries {
			if q.Service == string(b.flavor) && e.ItemID == itemID {
				out = append(out, arr.HistoryEvent{Type: "grabbed", Date: e.Added, SourceTitle: e.Title, Indexer: strings.TrimSuffix(e.Indexer, " (Prowlarr)"), Client: e.Client})
			}
		}
	}
	if len(out) == 0 {
		out = append(out, arr.HistoryEvent{Type: "downloadFolderImported", Date: b.now.Add(-9 * 24 * time.Hour), SourceTitle: "Imported from SABnzbd", Client: "SABnzbd"})
	}
	return out, nil
}

// Health is the app's invented health list.
func (b backend) Health(context.Context) ([]arr.HealthIssue, error) {
	if b.flavor == arr.Radarr {
		return []arr.HealthIssue{{Source: "RootFolderCheck", Type: "warning", Message: "Missing root folder: /data/media/kids-movies"}}, nil
	}
	return nil, nil
}

// traceRun answers the Trace page.
func traceRun(ctx context.Context, q string, now time.Time) trace.Outcome {
	return trace.Run(ctx, []trace.Backend{backend{arr.Sonarr, now}, backend{arr.Radarr, now}}, q, now)
}

// profilesRun answers the Profiles page: invented profiles, and one
// worked verdict for any release asked.
func profilesRun(req profile.Request) profile.Outcome {
	out := profile.Outcome{
		Profiles: []profile.ProfileName{{Service: "sonarr", Name: "WEB-1080p"}, {Service: "sonarr", Name: "Any"}, {Service: "radarr", Name: "HD Bluray + WEB"}, {Service: "radarr", Name: "UHD"}},
		Findings: []profile.Finding{{Service: "radarr", Profile: "UHD", Status: "warn", Summary: "The cutoff score (9000) is higher than any format in this profile can reach."}},
	}
	if strings.TrimSpace(req.Release) == "" {
		return out
	}
	out.Verdicts = []profile.Verdict{{Service: "sonarr", Release: req.Release, Item: "The Lantern Keepers", Profile: "WEB-1080p", Decision: profile.Reject,
		Summary: "Sonarr would not grab it: the custom format score is below the minimum.", Quality: "WEBDL-1080p", Score: -750,
		Parts:      []profile.Part{{Name: "Low quality group", Score: -1000}, {Name: "Streaming service", Score: 250}},
		Checks:     []profile.Check{{Name: "Quality allowed", Status: "ok", Detail: "WEBDL-1080p is in the profile"}, {Name: "Minimum score", Status: "fail", Detail: "-750 is below 0"}},
		NotChecked: "Demo: this verdict is invented and the same for every release."}}
	return out
}
