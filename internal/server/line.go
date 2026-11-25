package server

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/indexers"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// Station is one stop on the overview's line: the path a download takes
// from the indexers to the library. Track is the status of the stretch
// from this stop to the next one.
type Station struct {
	Name   string
	Detail string
	Status string
	Track  string
	Href   string
}

var order = map[string]int{"ok": 0, "info": 1, "unknown": 2, "warn": 3, "fail": 4}

func worse(a, b string) string {
	if order[b] > order[a] {
		return b
	}
	return a
}

// statusRank is a status's place in the order fail > warn > unknown >
// info > ok. A status Queue Goblin does not know ranks as unknown, never as ok,
// as the overview counts it.
func statusRank(status string) int {
	if r, ok := order[status]; ok {
		return r
	}
	return order["unknown"]
}

// overallOf is the worst status among what needs a person and the notes
// (ok when there are none), as one of ok, info, unknown, warn or fail.
// Snapshot.Overall and Overview both use it.
func overallOf(needs, notes []Attention) string {
	w := "ok"
	for _, list := range [][]Attention{needs, notes} {
		for _, a := range list {
			if statusRank(a.Status) > statusRank(w) {
				w = a.Status
			}
		}
	}
	if _, ok := order[w]; !ok {
		w = "unknown"
	}
	return w
}

func short(version string) string {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return version
}

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Line lays the snapshot out as the path a download takes.
func (s *Snapshot) Line() []Station {
	svc := map[string]ServiceSummary{}
	for _, x := range s.Services {
		svc[x.Name] = x
	}
	linkStatus := func(match func(links.Link) bool) string {
		st, any := "ok", false
		for _, l := range s.Links {
			if match(l) {
				ls := string(l.Status)
				if l.Kind == paths.FoldersKind {
					ls = "ok" // a folder problem, shown on the hand-off to Import instead
				}
				st, any = worse(st, ls), true
			}
		}
		if !any {
			return "unknown"
		}
		return st
	}
	isArr := func(n string) bool { return n == "sonarr" || n == "radarr" }

	var line []Station
	ix := Station{Name: "Indexers", Href: "/indexers", Status: "unknown", Detail: "Needs Prowlarr's statistics"}
	switch none, unread := indexersNone(s.Indexers); {
	case s.Indexers == nil:
	case none: // B3: no indexer is no search at all, never "OK, 0 grabs"
		ix.Status, ix.Detail = "fail", "No indexers"
	case unread:
		ix.Detail = "Not read"
	default:
		ix.Status = string(s.Indexers.Worst())
		ix.Detail = fmt.Sprintf("%s in %d days", library.Plural(s.Indexers.TotalGrabs, "grab", "grabs"), s.Indexers.Days)
	}
	ix.Track = ix.Status
	line = append(line, ix)

	pr := Station{Name: "Prowlarr", Href: "/links", Status: "unknown", Detail: "Not configured"}
	if p, ok := svc["prowlarr"]; ok {
		pr.Status, pr.Detail = "fail", "Not reachable"
		if p.Up {
			pr.Status, pr.Detail = "ok", "Version "+short(p.Version)
		}
	}
	pr.Track = linkStatus(func(l links.Link) bool {
		return (l.From == "prowlarr" && isArr(l.To)) || (isArr(l.From) && l.To == "prowlarr")
	})
	line = append(line, pr)

	var names, versions []string
	apps := Station{Href: "/links", Status: "ok"}
	for _, n := range []string{"sonarr", "radarr"} {
		if a, ok := svc[n]; ok {
			names = append(names, title(n))
			if a.Up {
				versions = append(versions, short(a.Version))
			} else {
				apps.Status = "fail"
				versions = append(versions, "down")
			}
		}
	}
	if len(names) == 0 {
		apps.Name, apps.Status, apps.Detail = "Sonarr and Radarr", "unknown", "Not configured"
	} else {
		apps.Name = strings.Join(names, " and ")
		// A version not read is left out, never shown as a gap
		// ("Version and").
		versions = slices.DeleteFunc(versions, func(v string) bool { return v == "" })
		apps.Detail = "Running"
		if len(versions) > 0 {
			apps.Detail = "Version " + strings.Join(versions, " and ")
		}
	}
	apps.Track = linkStatus(func(l links.Link) bool { return isArr(l.From) && l.To == "download clients" })
	line = append(line, apps)

	dl := Station{Name: "Download clients", Href: "/downloads", Status: apps.Track}
	dl.Detail = map[string]string{"ok": "Connected", "info": "Connected, with a note", "warn": "Need attention",
		"fail": "Failing", "unknown": "Not checked"}[dl.Status]
	if s.Downloads != nil && len(s.Downloads.Clients) > 0 {
		// Queue Goblin reads the clients itself, so the stop shows their own
		// health; the apps' connection to them colours the track before it.
		dl.Status = "ok"
		var trouble []string
		for _, c := range s.Downloads.Clients {
			dl.Status = worse(dl.Status, c.Status)
			switch {
			case !c.Up:
				trouble = append(trouble, c.Name+" unreachable")
			case c.Paused && !c.Standby:
				trouble = append(trouble, c.Name+" paused")
			case c.Status == "warn" || c.Status == "fail":
				trouble = append(trouble, c.Name+" needs a look")
			}
		}
		if len(trouble) > 0 {
			dl.Detail = strings.Join(trouble, ", ")
		} else {
			// A client no app has switched on is named as a standby, not
			// counted as running.
			var running, standby []string
			for _, c := range s.Downloads.Clients {
				if c.Standby {
					standby = append(standby, c.Name)
				} else {
					running = append(running, c.Name)
				}
			}
			var parts []string
			switch len(running) {
			case 0:
			case 1:
				parts = append(parts, running[0]+" running")
			default:
				parts = append(parts, fmt.Sprintf("%d running", len(running)))
			}
			if len(standby) > 0 {
				parts = append(parts, strings.Join(standby, " and ")+" on standby")
			}
			dl.Detail = strings.Join(parts, ", ")
		}
	}
	dl.Track = "ok"
	if s.Stuck.Total > 0 {
		dl.Track = "warn"
	}
	if s.Downloads != nil {
		for _, r := range s.Downloads.Rows {
			if r.Status != "unknown" {
				dl.Track = worse(dl.Track, r.Status)
			}
		}
	}
	line = append(line, dl)

	im := Station{Name: "Import", Href: "/stuck", Status: dl.Track, Detail: "Nothing stuck"}
	blind := 0
	mountSplit, folderWarning := false, false
	if s.Downloads != nil {
		for _, r := range s.Downloads.Rows {
			switch {
			case r.Status == "fail":
				blind++
			case r.Status == "warn" && r.SameDisk == paths.No:
				mountSplit = true
			case r.Status == "warn":
				folderWarning = true
			}
		}
	}
	switch {
	case s.Stuck.Total > 0:
		im.Detail = fmt.Sprintf("%d stuck", s.Stuck.Total)
	case blind > 0:
		im.Detail, im.Href = library.Plural(blind, "folder", "folders")+" out of sight", "/downloads"
	case mountSplit:
		im.Detail, im.Href = "Reported mount split", "/downloads"
	case folderWarning:
		im.Detail, im.Href = "Check download folders", "/downloads"
	}
	if len(s.Stuck.Errors) > 0 {
		im.Status = worse(im.Status, "unknown")
	}
	lib := Station{Name: "Library", Href: "/library", Status: "unknown", Detail: "Not read yet"}
	if s.Library != nil {
		lib.Status = s.Library.Worst()
		var parts []string
		if f := s.Library.FreeLabel(); f != "" {
			parts = append(parts, f)
		}
		parts = append(parts, fmt.Sprintf("%s missing", num(s.Library.MissingTotal())))
		lib.Detail = strings.Join(parts, ", ")
	}
	im.Track = lib.Status
	line = append(line, im, lib)
	if rq := s.Requests; rq != nil && rq.Server != nil {
		jf := Station{Name: rq.Server.Name, Href: "/library", Status: rq.Server.Status}
		switch {
		case !rq.Server.Up:
			jf.Detail = "Not reachable"
		case rq.Server.Scan.Running:
			jf.Detail = fmt.Sprintf("Scanning, %.0f%%", rq.Server.Scan.Progress)
		default:
			jf.Detail = fmt.Sprintf("%s, %s", plural(rq.Server.Movies, "movie", "movies"), plural(rq.Server.Series, "series", "series"))
		}
		line[len(line)-1].Track = jf.Status
		line = append(line, jf)
	}
	if rq := s.Requests; rq != nil && rq.Seerr {
		st := Station{Name: "Requests", Href: "/requests", Status: "ok", Track: "ok"}
		switch {
		case !rq.Up:
			st.Status, st.Detail, st.Track = "fail", "Not reachable", "unknown"
		case len(rq.Journeys) == 0:
			st.Detail = "None yet"
		default:
			for _, j := range rq.Journeys {
				st.Status = worse(st.Status, j.Status)
				if j.Stage == journeyNotSent || j.Stage == journeyMissing {
					st.Track = worse(st.Track, j.Status)
				}
			}
			// The stages still on their way first, then the settled ones
			// (available, declined, removed, blocklisted) when nothing is.
			var moving, settled []string
			all := true
			for _, c := range rq.Stages() {
				part := fmt.Sprintf("%d %s", c.N, strings.ToLower(c.Stage))
				switch c.Stage {
				case journey.StageAvailable:
					settled = append(settled, part)
				case journey.StageDeclined, journey.StageRemoved, journey.StageBlocklisted:
					settled, all = append(settled, part), false
				default:
					moving, all = append(moving, part), false
				}
			}
			switch {
			case all:
				st.Detail = "All available"
			case len(moving) > 0:
				st.Detail = strings.Join(moving[:min(2, len(moving))], ", ")
			default:
				st.Detail = strings.Join(settled[:min(2, len(settled))], ", ")
			}
		}
		// Seerr's own settings (a root folder its apps do not have, say)
		// stop requests before they reach the apps: the stop and the
		// hand-off after it show that too.
		if rq.Up {
			for _, f := range rq.Findings {
				if strings.HasPrefix(f.Key, "seerr:") && (f.Status == "warn" || f.Status == "fail") {
					st.Status, st.Track, st.Detail = worse(st.Status, f.Status), worse(st.Track, f.Status), "Seerr's settings need a look"
				}
			}
		}
		line = append([]Station{st}, line...)
	}
	return line
}

// noIndexersKey is the key of Attention's item for Prowlarr without
// indexers (B3): a setup problem of Prowlarr's, so it can be snoozed.
const noIndexersKey = "setup:prowlarr:no-indexers"

// diskName is the name the Library page gives the disk w's volume is on:
// volumeCards' title, the first volume of its group of sameDisk volumes,
// so a disk two apps see under two mounts has one name. w's key is
// Filling's ("forecast:" and the volume's key without "storage:", or its
// mount); its own mount when no volume matches.
func diskName(vols []library.Storage, w FillWarning) string {
	var heads []library.Storage
	for _, st := range vols {
		head, found := st, false
		for _, h := range heads {
			if sameDisk(h, st) {
				head, found = h, true
				break
			}
		}
		if !found {
			heads = append(heads, st)
		}
		key := "forecast:" + st.Mount
		if st.Key != "" {
			key = "forecast:" + strings.TrimPrefix(st.Key, "storage:")
		}
		if key == w.Key {
			return head.Mount
		}
	}
	return w.Mount
}

// indexersNone is the Indexers page's rule for a scoreboard without rows
// (buildIxBoard): none when Prowlarr's list was read and holds no indexer,
// so Sonarr and Radarr cannot search at all; unread when a note says a
// record other than the back-off records could not be read, so Queue Goblin
// cannot tell. Both are false with rows, or without a scoreboard.
func indexersNone(r *indexers.Report) (none, unread bool) {
	if r == nil || len(r.Rows) > 0 {
		return false, false
	}
	for _, n := range r.Notes {
		if n = strings.TrimSpace(trace.Clean(n)); n != "" && !strings.Contains(strings.ToLower(n), ixBackoffPhrase) {
			return false, true
		}
	}
	return true, false
}

// Attention is one thing that needs a person, for the overview.
type Attention struct {
	Status string
	Who    string // what it is about, short: "Sonarr → Deluge", "Radarr: RSS"
	Text   string // the whole finding, as the detail page says it
	Href   string
	Area   string    // the page it belongs to, by its menu name
	Key    string    // the journal's key, for "since"
	Since  time.Time // when the journal confirmed it; zero when unknown
	// Short is the effect in the words its page uses, for the Overview's
	// cell under Who: "Connection refused", "Not reachable". "" when the
	// cell says Brief.
	Short string
}

// Label is Who, or nothing when the brief already starts with it.
func (a Attention) Label() string {
	if a.Who == "" || strings.HasPrefix(strings.ToLower(a.Brief()), strings.ToLower(a.Who)) {
		return ""
	}
	return a.Who
}

// Brief is the finding's first clause, for the overview: the detail page
// has the rest.
func (a Attention) Brief() string { return brief(a.Text) }

// brief cuts a finding at its first clause boundary past a short head, so
// the overview reads as a list rather than paragraphs. A boundary inside a
// bracket is not one: the cut moves past the bracket's end, or, when the
// bracket never closes, to just before it, so the line never ends inside
// one (links' counted keeps its counts out of the way of this cut).
func brief(s string) string {
	s = strings.TrimSpace(s)
	const head = 24
	var cut int
	from := min(head, len(s))
	for {
		cut = len(s)
		for _, sep := range []string{". ", "; ", ": ", ", ", " ("} {
			if i := strings.Index(s[from:], sep); i >= 0 && from+i < cut {
				cut = from + i
			}
		}
		start, end := unclosed(s, cut)
		if start < 0 {
			break
		}
		if end < 0 {
			cut = start
			break
		}
		from = end + 1
	}
	if len(s) <= head {
		cut = len(s)
	}
	out := strings.TrimRight(s[:cut], ".:;, ")
	if out == "" {
		return s
	}
	return title(out)
}

// unclosed finds the first bracket still open at cut in s, and where it
// closes after cut: -1, -1 when every bracket before cut is closed, and an
// end of -1 when it never closes.
func unclosed(s string, cut int) (start, end int) {
	depth, start := 0, -1
	for i := 0; i < cut; i++ {
		switch s[i] {
		case '(':
			if depth == 0 {
				start = i
			}
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		}
	}
	if depth == 0 {
		return -1, -1
	}
	for i := cut; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return start, i
			}
		}
	}
	return start, -1
}

// AreaGroup is one page's share of the overview's list.
type AreaGroup struct {
	Name   string
	Href   string
	Status string // the worst in the group
	Items  []Attention
	More   int // items not shown; the page has them
}

// Count is every item in the group, shown or not.
func (g AreaGroup) Count() int { return len(g.Items) + g.More }

// areas is the overview's order: the path a download takes, then the
// stack around it.
// accessHref is Account's Access section, where the access warnings link;
// hostsHref is the Apps page's Hosts section.
// certHref is where a certificate that ends soon leads: its app's cell in
// the Apps page's Core section.
const (
	accessHref = "/account#access"
	hostsHref  = "/apps#hosts"
	certHref   = "/apps#core"
)

var areas = []struct{ name, href string }{
	{"Links", "/links"}, {"Certificates", certHref}, {"Requests", "/requests"}, {"Indexers", "/indexers"},
	{"Downloads", "/downloads"}, {"Stuck", "/stuck"}, {"Library", "/library"}, {"Config", "/config"}, {"Apps", "/apps"},
	{"Hosts", hostsHref}, {"Access", accessHref},
}

// kindNames are the apps' names as people write them, by Queue Goblin's kind.
var kindNames = map[string]string{
	"sonarr": "Sonarr", "radarr": "Radarr", "prowlarr": "Prowlarr", "sabnzbd": "SABnzbd", "nzbget": "NZBGet",
	"qbittorrent": "qBittorrent", "transmission": "Transmission", "deluge": "Deluge", "plex": "Plex",
	"jellyfin": "Jellyfin", "emby": "Emby", "seerr": "Seerr", "bazarr": "Bazarr", "lidarr": "Lidarr",
	"jackett": "Jackett", "flaresolverr": "FlareSolverr", "gluetun": "Gluetun", "autobrr": "Autobrr",
	"tautulli": "Tautulli", "unpackerr": "Unpackerr", "tdarr": "Tdarr", "maintainerr": "Maintainerr",
	"cleanuparr": "Cleanuparr", "gluarr": "Queue Goblin",
}

// where is a placement in a few words: "VM 101, running", or
// "Container, exited" (container names are long; the Apps page has them).
func where(p hosts.Placement) string {
	box := "Container"
	switch p.Kind {
	case hosts.KindVM:
		box = "VM " + p.ID
	case hosts.KindLXC:
		box = "LXC " + p.ID
	}
	if s := stateText(p); s != "" {
		return box + ", " + strings.ToLower(s)
	}
	return box
}

// box names the VM, LXC or container: "VM 101 on pve1", "Container sonarr".
func box(p hosts.Placement) string {
	switch p.Kind {
	case hosts.KindVM, hosts.KindLXC:
		s := strings.ToUpper(p.Kind) + " " + p.ID
		if p.Name != "" {
			s += " (" + p.Name + ")"
		}
		if p.Node != "" {
			s += " on " + p.Node
		}
		return s
	case hosts.KindContainer:
		return "Container " + p.Name
	}
	return ""
}

// stateText is the state as a word or two: "Running, healthy".
func stateText(p hosts.Placement) string {
	if p.Match == "several" || p.State == "" {
		return ""
	}
	s := title(p.State)
	switch {
	case p.Lock != "":
		s += ", locked (" + p.Lock + ")"
	case p.Health == "unhealthy" || p.Health == "healthy":
		s += ", " + p.Health
	case p.Health == "starting":
		s += ", starting"
	}
	return s
}

// kindName is an app's name for its kind; unknown kinds are capitalised.
func kindName(kind string) string {
	if n, ok := kindNames[strings.ToLower(kind)]; ok {
		return n
	}
	return title(kind)
}

func areaOf(href string) string {
	for _, a := range areas {
		if a.href == href {
			return a.name
		}
	}
	return "Other"
}

// coveredIndexers are the Prowlarr indexers whose failure a link that
// needs a person at now already explains: the indexer's own link, or an
// app's link to Prowlarr when Prowlarr's own connection fails. Their rows
// are not listed or counted a second time. A link that has recovered
// (links.Link.Recovered) is not in Needs you, so it explains nothing: its
// indexer's row counts on its own, the same in Needs you, the Overview,
// the badges and the Indexers page.
func coveredIndexers(ls []links.Link, now time.Time) map[int]bool {
	return indexersCovered(ls, func(l links.Link) bool { return !l.Recovered(now) })
}

// trackedIndexers are the indexers the journal tracks through a link
// instead of on their own. The journal keeps every link's key, a recovered
// link's too (its warning stays until it is fine), so there such a link
// still covers its indexer: one cause stays one journal item.
func trackedIndexers(ls []links.Link) map[int]bool {
	return indexersCovered(ls, func(links.Link) bool { return true })
}

// indexersCovered are the indexers covered by the links that are warn,
// fail or unknown and that keep holds.
func indexersCovered(ls []links.Link, keep func(links.Link) bool) map[int]bool {
	out := map[int]bool{}
	for _, l := range ls {
		if l.Status != links.Warn && l.Status != links.Fail && l.Status != links.Unknown || !keep(l) {
			continue
		}
		if l.IndexerID != 0 {
			out[l.IndexerID] = true
		}
		for _, id := range l.Covers {
			out[id] = true
		}
	}
	return out
}

// linkKey is a link's key in Needs you and the journal. An indexer's link
// is keyed by Prowlarr's ID for the indexer, so the key, and its alert,
// stay the same whatever the link is named after (its site, the host a
// failure was seen at, or its name), which depends on what Queue Goblin can read.
func linkKey(l links.Link) string {
	if l.IndexerID != 0 {
		return "link:prowlarr>indexer:" + strconv.Itoa(l.IndexerID)
	}
	return "link:" + l.From + ">" + l.To
}

// Groups puts the items under their pages, worst page first and otherwise
// in the order of the line, keeping at most perGroup items in each. Two
// items that read the same are shown once.
func Groups(items []Attention, perGroup int) []AreaGroup {
	var gs []AreaGroup
	at := map[string]int{}
	seen := map[string]bool{}
	for _, a := range items {
		if k := a.Area + "\x00" + a.Who + "\x00" + a.Brief(); seen[k] {
			continue
		} else {
			seen[k] = true
		}
		i, ok := at[a.Area]
		if !ok {
			i = len(gs)
			at[a.Area] = i
			gs = append(gs, AreaGroup{Name: a.Area, Href: a.Href, Status: a.Status})
		}
		g := &gs[i]
		g.Status = worse(g.Status, a.Status)
		if len(g.Items) < perGroup {
			g.Items = append(g.Items, a)
		} else {
			g.More++
		}
	}
	rank := map[string]int{}
	for i, a := range areas {
		rank[a.name] = i
	}
	sort.SliceStable(gs, func(i, j int) bool {
		if order[gs[i].Status] != order[gs[j].Status] {
			return order[gs[i].Status] > order[gs[j].Status]
		}
		return rank[gs[i].Name] < rank[gs[j].Name]
	})
	return gs
}

// Overview is the overview page's list: what needs a person (Needs, and
// Groups by page), the notes, and the counts behind the headline.
type Overview struct {
	Needs []Attention
	// All is Groups without a cap, every item under its page; Groups keeps
	// four of each.
	All, Groups         []AreaGroup
	Notes               []Attention
	Fail, Warn, Unknown int
	// Counts are what each page's badge counts (placeCounts), with the
	// items of a page without a badge, Queue Goblin's own, under "overview".
	Counts map[string]placeCount
	// Status is the headline's status: Snapshot.Overall, worsened by the
	// access warnings Overview was given. queue_goblin_overall_status leaves
	// those out (see Overall).
	Status string
	// ComingUp is Coming up's warning while an item in the next seven
	// days is at risk (decision D15): shown apart from the counted list,
	// so it is in no count, no badge and not in Status; nil otherwise.
	ComingUp *Attention
}

// Verdict is the headline, by the tool-wide status: how many things are
// broken, need a look or could not be checked, counted as the badges and
// the Overview's sections count them. With none of those it is "All good":
// never Snapshot.Headline, which weighs every link, the recovered ones too,
// so it could say "Some links need attention" over a page where nothing
// does (one count rule).
func (o Overview) Verdict(*Snapshot) string {
	switch o.Status {
	case "fail":
		return plural(o.Fail, "thing is broken", "things are broken")
	case "warn":
		return plural(o.Warn, "thing needs a look", "things need a look")
	case "unknown":
		return plural(o.Unknown, "check could not run", "checks could not run")
	}
	return allGood
}

// allGood is the verdict when nothing needs a person.
const allGood = "All good"

// comingUpWho is Who on Attention's note about upcoming items at risk.
const comingUpWho = "Coming up"

// Overview builds the overview's list from Attention, plus access: the
// warnings about Queue Goblin's own settings that open more to readers or send
// more out (readTokenAttention, labelsAttention, alertsAttention), and the
// fix-it warnings. They are not part of the snapshot, and they count in the
// headline's Status but never in Overall or queue_goblin_overall_status. Coming
// up's note about items at risk becomes ComingUp, a warning shown apart
// from the counted list (decision D15: a warning on the Overview and the
// Library, counted in no headline, badge or queue_goblin_overall_status). Fail,
// Warn and Unknown count as the badges do (placeCounts: a stuck cause
// counts its downloads), plus the items of a page without a badge.
func (s *Snapshot) Overview(now time.Time, since map[string]time.Time, access ...Attention) Overview {
	return s.overview(now, since, nil, access...)
}

func (s *Snapshot) overview(now time.Time, since map[string]time.Time, hidden map[string]struct{}, access ...Attention) Overview {
	needs, all := s.Attention(now)
	needs = withoutSnoozes(needs, hidden)
	var o Overview
	var notes []Attention
	for _, a := range all {
		if a.Who == comingUpWho && a.Key == "" && o.ComingUp == nil {
			a.Status = "warn"
			o.ComingUp = &a
			continue
		}
		notes = append(notes, a)
	}
	for _, a := range access {
		if a.Status == "info" {
			notes = append(notes, a)
		} else {
			needs = append(needs, a)
		}
	}
	for i := range needs {
		if t, ok := since[needs[i].Key]; ok && needs[i].Key != "" {
			needs[i].Since = t
		}
	}
	o.All, o.Counts = overviewCounts(needs, s)
	var c placeCount
	for _, n := range o.Counts {
		c = c.plus(n)
	}
	o.Fail, o.Warn, o.Unknown = c.Fail, c.Warn, c.Unknown
	o.Groups = make([]AreaGroup, len(o.All))
	for i, g := range o.All { // as Groups(needs, 4) keeps them
		g.Items = g.Items[:min(4, len(g.Items))]
		g.More = len(o.All[i].Items) - len(g.Items)
		o.Groups[i] = g
	}
	o.Needs, o.Notes, o.Status = needs, notes, overallOf(needs, notes)
	return o
}

// overviewCounts groups needs by page once (Groups, a repeat said once)
// and counts them as the badges do (placeCounts: a stuck cause counts its
// downloads); an item on a page without a badge counts by itself under
// "overview", so no item is ever lost.
func overviewCounts(needs []Attention, s *Snapshot) ([]AreaGroup, map[string]placeCount) {
	all, counts := Groups(needs, math.MaxInt), placeCounts(needs, s)
	for _, g := range all {
		if _, counted := areaPage[g.Name]; !counted {
			c := counts["overview"]
			for _, a := range g.Items {
				c.add(a.Status, 1)
			}
			counts["overview"] = c
		}
	}
	return all, counts
}

// readTokenAttention is the overview's warning while QUEUE_GOBLIN_READ_TOKEN_SCOPE
// lets the read token open more than /metrics. It is a warning, not a note,
// because notes sit folded under "nothing urgent" and this one should be
// seen while it is on; it lives only on the overview (it is not in the
// snapshot), so it never reaches the API, the journal, alerts or metrics.
// The first sentence, which the overview shows, carries the fix.
func readTokenAttention(paths []string) Attention {
	these := "These carry"
	if len(paths) == 1 {
		these = "It carries"
	}
	return Attention{Status: "warn", Who: "Read token", Href: accessHref, Area: areaOf(accessHref),
		Text: "Opens " + strings.Join(paths, " and ") + " too until QUEUE_GOBLIN_READ_TOKEN_SCOPE=metrics is set. " +
			these + " release titles, paths and indexer names, which anyone with the token can read."}
}

// labelsAttention is the overview's warning while QUEUE_GOBLIN_METRICS_LABELS=full
// lets /metrics show names in place of IDs, built like readTokenAttention
// and for the same reasons (decision D7: visible while it is on).
func labelsAttention() Attention {
	return Attention{Status: "warn", Who: "Metrics", Href: accessHref, Area: areaOf(accessHref),
		Text: "Labels are full until QUEUE_GOBLIN_METRICS_LABELS=minimal is set. " +
			"/metrics shows root folders, mounts, indexer names and host names to anyone with the read token."}
}

// alertsAttention is the overview's warning while full alert messages go
// to a destination outside the LAN, built like readTokenAttention (decision
// D7: brief outside the LAN is the default, and switching it off stays
// visible).
func alertsAttention() Attention {
	return Attention{Status: "warn", Who: "Alerts", Href: accessHref, Area: areaOf(accessHref),
		Text: "Full messages leave the LAN until QUEUE_GOBLIN_NOTIFY_BRIEF=1 is set. " +
			"They carry release titles, paths and links, which the alert service can read."}
}

// actionsHref is where the Overview's fix-it warnings link: History, where
// the fix-it actions that ran are listed.
const actionsHref = "/history"

// actionsLockedAttention is the Overview's warning while QUEUE_GOBLIN_ACTIONS is
// set but QUEUE_GOBLIN_UI_LOCKDOWN keeps every fix-it button from working (S3).
// Like the access warnings it lives only on the Overview, counted in the
// headline and never in the snapshot, the API, the journal, alerts or
// metrics; it sits with Queue Goblin's own items.
func actionsLockedAttention() Attention {
	return Attention{Status: "warn", Who: "Fix-it buttons", Href: actionsHref, Area: "Queue Goblin",
		Text: "Fix-it buttons are set (QUEUE_GOBLIN_ACTIONS) but locked by QUEUE_GOBLIN_UI_LOCKDOWN: none can run."}
}

// actionsHTTPSAttention is the same warning for a page served over plain
// HTTP to another machine, where fix-it actions are refused (S20). It
// links to Account's Connection section, which says how to add HTTPS.
func actionsHTTPSAttention() Attention {
	return Attention{Status: "warn", Who: "Fix-it buttons", Href: "/account#https", Area: "Queue Goblin", Text: fixitHTTPSLine}
}

// staleAttention is the item that says the snapshot is stale: what the
// overview shows may be out of date, so it counts as unknown. It never
// hides a warning or failure the last look found, and it turns an all-clear
// into unknown. The first clause, which the overview shows, says how old
// the look is.
func staleAttention(age time.Duration) Attention {
	return Attention{Status: "unknown", Href: "/", Area: "Queue Goblin",
		Text: "The last look at the stack is " + ago(age) + " old, so this page may be out of date. " +
			"Press Check now; if it stays old, Queue Goblin's log says why."}
}

// Attention lists what needs a person (warn, fail and unknown) and, apart,
// the notes that are only worth knowing. A stale snapshot (Stale) comes
// first, as unknown.
func (s *Snapshot) Attention(now time.Time) (needs, notes []Attention) {
	key, short := "", ""
	add := func(status, who, text, href string) {
		a := Attention{Status: status, Who: who, Text: text, Href: href, Area: areaOf(href), Key: key, Short: short}
		short = ""
		if status == "info" {
			notes = append(notes, a)
		} else if status != "ok" {
			needs = append(needs, a)
		}
	}
	if s.Stale(now) {
		needs = append(needs, staleAttention(now.Sub(s.Taken)))
	}
	for _, x := range s.Services {
		if !x.Up {
			key, short = "service:"+x.Name, "Not reachable"
			add("fail", title(x.Name), fmt.Sprintf("%s is not reachable from Queue Goblin.", title(x.Name)), "/links")
		}
		if !x.CertNotAfter.IsZero() {
			name := title(x.Name)
			text := certSentence(name, x.CertNotAfter, now)
			key = "cert:" + x.Name
			status := ""
			switch d, expired := certLeft(x.CertNotAfter, now); {
			case expired || d < 7:
				status = "fail"
			case d < 21:
				status = "warn"
			}
			if status != "" {
				short = title(strings.TrimSuffix(strings.TrimPrefix(text, name+"'s "), "."))
				add(status, name, text, certHref)
			}
		}
	}
	for _, g := range s.Stuck.Groups {
		key = "stuck:" + g.Code
		add(string(g.Severity), g.Title, library.Plural(len(g.Items), "download", "downloads")+".", "/stuck")
	}
	for _, l := range s.Links {
		if l.Kind == paths.FoldersKind || l.Recovered(now) {
			// the downloads findings below say folders better; a recovered
			// link is folded on Links, so it needs no one (its own status,
			// metric, alerts and journal stay as they are)
			continue
		}
		key, short = linkKey(l), l.Cause()
		if short == "" {
			short = linkBrief(l.Summary)
		}
		add(string(l.Status), links.Display(l.From)+" → "+links.Display(l.To), l.Summary, "/links")
	}
	if s.Indexers != nil {
		if none, _ := indexersNone(s.Indexers); none {
			// B3: no indexer is no search at all, the Indexers page's
			// Failing card; a list not read is that page's Unknown card.
			key, short = noIndexersKey, "No indexers"
			add("fail", "Prowlarr", "Prowlarr has no indexers, so Sonarr and Radarr cannot find anything.", "/indexers")
		}
		covered := coveredIndexers(s.Links, now)
		for _, r := range s.Indexers.Rows {
			if (r.Status == "warn" || r.Status == "fail") && !covered[r.ID] {
				key = "indexer:" + r.Name
				add(string(r.Status), r.Name, strings.Join(r.Notes, "; "), "/indexers")
			}
		}
	}
	if s.Downloads != nil {
		for _, c := range s.Downloads.Clients {
			if c.Status != paths.OK {
				key = "client:" + c.Kind
				if !c.Up {
					short = "Not reachable"
				}
				add(c.Status, c.Name, c.Summary, "/downloads")
			}
		}
		for _, r := range s.Downloads.Rows {
			if r.Status != paths.OK && r.Status != paths.Unknown {
				key = "folder:" + r.Service + ":" + r.Client
				text := r.Summary
				if r.Fix != "" {
					text += " " + r.Fix
				}
				// As the Downloads page names the hand-off and its effect.
				short = folderEffect(r)
				if r.Category != "" {
					short = r.Category + " · " + short
				}
				add(r.Status, r.Client+" → "+title(r.Service), text, "/downloads")
			}
		}
	}
	for _, a := range s.Apps {
		if a.Status == "warn" || a.Status == "fail" {
			key = "app:" + string(a.Kind)
			add(a.Status, a.Name, a.Summary, "/apps")
		}
	}
	// R1 updates-backups: begin
	// A backup that is not recent needs a look (journal key backup:<app>);
	// an update waiting is a note, never a warning or a journal key.
	if u := s.Updates; u != nil {
		for _, r := range u.Rows {
			if r.Backups.Status == "warn" {
				needs = append(needs, Attention{Status: "warn", Who: r.Name, Text: r.Backups.Text, Href: "/apps#updates",
					Area: areaOf("/apps"), Key: "backup:" + r.Service})
			}
			if r.Update.IsWaiting() {
				text := r.Name + " has an update waiting."
				if r.Update.Newest != "" {
					text = r.Name + " has an update waiting: " + r.Update.Newest + "."
				}
				notes = append(notes, Attention{Status: "info", Who: r.Name, Text: text, Href: "/apps#updates", Area: areaOf("/apps")})
			}
		}
	}
	// R1 updates-backups: end
	if h := s.Hosts; h != nil {
		for _, src := range []struct {
			name string
			s    *hosts.Source
		}{{"Proxmox", h.Proxmox}, {"Docker", h.Docker}} {
			if src.s != nil && src.s.Error != "" {
				key = "hostsource:" + strings.ToLower(src.name)
				add("warn", src.name, fmt.Sprintf("Queue Goblin cannot read %s: %s.", src.name, src.s.Error), hostsHref)
			}
		}
		for _, f := range h.Findings() {
			key = f.Key
			add(f.Status, kindName(f.Service), f.Summary, hostsHref)
		}
	}
	if s.Setup != nil {
		for _, c := range s.Setup.Checks {
			if c.Status == "warn" || c.Status == "fail" {
				key = c.Key
				add(c.Status, title(c.App)+": "+c.Name, c.Why, "/config")
			}
		}
	}
	if s.Requests != nil {
		for _, f := range s.Requests.Findings {
			key = f.Key
			href := "/requests"
			if journey.ServerKey(f.Key) {
				href = "/library"
			}
			add(f.Status, title(f.Service), f.Summary, href)
		}
	}
	for _, w := range s.Filling() {
		// The disk by the name the Library page gives it, and the
		// Library's forecast words.
		key, short = w.Key, "Full in about "+DaysText(w.Days)
		if w.Days < 1 {
			short = "Full within a day"
		}
		add(w.Status, diskName(s.Library.Storage, w), w.Text(), "/library")
	}
	if s.Library != nil {
		for _, f := range s.Library.Findings {
			key = f.Key
			if parts := strings.SplitN(f.Key, ":", 3); parts[0] == "rootfolder" && len(parts) == 3 && parts[2] != "" {
				short = parts[2] + " · Not reachable" // the folder first, in the Library page's word
			}
			add(f.Status, title(f.Service), f.Summary, "/library")
		}
	}
	// R2 coming-up: begin. One note while an item in the next seven days
	// is at risk: info here, so never in Overall, a badge or the journal;
	// the Overview shows it as a warning apart from its counted list
	// (Overview, decision D15). The Library's Coming up has the causes.
	if n := s.Library.AtRiskSoon(); n > 0 {
		notes = append(notes, Attention{Status: "info", Who: comingUpWho, Href: "/library#coming-up", Area: areaOf("/library"),
			Text:  library.Plural(n, "upcoming item is", "upcoming items are") + " at risk. See Library.",
			Short: library.Plural(n, "upcoming item", "upcoming items") + " at risk"})
	}
	// R2 coming-up: end
	sort.SliceStable(needs, func(i, j int) bool { return order[needs[i].Status] > order[needs[j].Status] })
	return needs, notes
}

// Day is one day of upcoming items on the library page.
type Day struct {
	Label string
	Items []library.Soon
}

// Days groups the upcoming list by local day: Today, Tomorrow, then dates.
func Days(items []library.Soon, now time.Time) []Day {
	var out []Day
	today := now.Local().Format("2006-01-02")
	tomorrow := now.Local().AddDate(0, 0, 1).Format("2006-01-02") // not +24h: days are 23 or 25 hours at DST changes
	for _, it := range items {
		key := it.When.Local().Format("2006-01-02")
		label := it.When.Local().Format("Monday 2 January")
		switch key {
		case today:
			label = "Today"
		case tomorrow:
			label = "Tomorrow"
		}
		if len(out) == 0 || out[len(out)-1].Label != label {
			out = append(out, Day{Label: label})
		}
		out[len(out)-1].Items = append(out[len(out)-1].Items, it)
	}
	return out
}

// plural is library.Plural with thousands separators.
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return num(n) + " " + many
}

// num formats an integer with thousands separators.
func num(n int) string {
	s := fmt.Sprint(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

const (
	journeyNotSent = journey.StageNotSent
	journeyMissing = journey.StageMissing
)

// AppRows is one app's download-folder rows, for the downloads page.
type AppRows struct {
	Service string
	Rows    []paths.Row
}

// byApp groups the rows by app, keeping their order.
func byApp(rows []paths.Row) []AppRows {
	var out []AppRows
	for _, r := range rows {
		if len(out) == 0 || out[len(out)-1].Service != r.Service {
			out = append(out, AppRows{Service: r.Service})
		}
		out[len(out)-1].Rows = append(out[len(out)-1].Rows, r)
	}
	return out
}
