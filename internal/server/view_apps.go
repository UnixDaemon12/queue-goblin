package server

import (
	"fmt"
	"html/template"
	"maps"
	"math"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"weak"

	"github.com/UnixDaemon12/queue-goblin/internal/apps"
	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
	"github.com/UnixDaemon12/queue-goblin/internal/updates"
)

// The Apps page (roadmap 2.6): every app Queue Goblin watches,
// in sections (Core, Download clients, Requests and media, Supporting,
// Hosts), one cell each with its version and where it runs. The page's own
// problems come first: the items its Apps tab badge counts (placeCounts,
// so the header, the badge and the Overview say the same numbers), that is
// certificates, the apps' own problems, backups and the hosts, as problem
// cards, and the containers that are not running in their own section. A
// cell whose problem lives on another page (a client's on Downloads, the
// media server's on Library, an app that does not answer on Links) says
// where in a neutral tag instead of a chip, and leads there. The table of
// where each app runs is folded.

func init() {
	registerView("apps", func(s *Server) template.FuncMap {
		c := &pageNeeds{}
		return template.FuncMap{
			"appsBoard": func(p page) appsBoard {
				raw, needs := c.get(s, p)
				return buildAppsBoard(p.Snapshot, s.deps.Settings != nil, s.deps.Now(), raw, needs)
			},
			"updateStatus": updateStatus,
			"appsScanTiming": func(sn *Snapshot) scanTiming {
				return buildScanTiming(sn, s.deps.Now())
			},
			"appsCalls":  buildAppCalls, // metrics_calls.go
			"appsMemory": appsMemory,    // metrics_calls.go
		}
	})
}

// scanTiming reports only the measured elapsed time of a completed look.
// It does not label any app slow or say that the scan was successful.
type scanTiming struct {
	Duration string
	Previous string
	Stale    bool
}

func buildScanTiming(sn *Snapshot, now time.Time) scanTiming {
	if sn == nil || sn.Taken.IsZero() || sn.Taken.After(now) || sn.Duration <= 0 {
		return scanTiming{}
	}
	timing := scanTiming{Duration: formatScanDuration(sn.Duration), Stale: sn.Stale(now)}
	if sn.priorScanDuration > 0 {
		timing.Previous = formatScanDuration(sn.priorScanDuration)
	}
	return timing
}

func formatScanDuration(d time.Duration) string {
	if d < time.Millisecond {
		return "Under 1 ms"
	}
	return d.Round(time.Millisecond).String()
}

// pageNeeds keeps the items the shell's badges count (shellNeeds) for one
// snapshot, as the shell's own cache does, so a page's header counts the
// same items without walking the snapshot again on every view. It reads
// them again when the snapshot, the setup state or the access warnings
// change, and once a minute, since a certificate's days left and a stale
// look depend on the time. It knows the snapshot by a weak pointer, so it
// never keeps an old one alive.
type pageNeeds struct {
	mu     sync.Mutex
	ok     bool
	snap   weak.Pointer[Snapshot]
	minute int64
	setup  bool
	access []Attention
	raw    []Attention
	needs  []Attention
	hidden map[string]struct{}
}

// get gives the actual diagnostic items and the subset the badge counts.
func (c *pageNeeds) get(s *Server, p page) (raw, visible []Attention) {
	now, access, setup := s.deps.Now(), s.accessAttention(), s.needsSetup()
	c.mu.Lock()
	defer c.mu.Unlock()
	if ws := weak.Make(p.Snapshot); !c.ok || ws != c.snap || now.Unix()/60 != c.minute || setup != c.setup ||
		!slices.Equal(access, c.access) || !maps.Equal(p.snoozed, c.hidden) {
		c.ok, c.snap, c.minute, c.setup, c.access = true, ws, now.Unix()/60, setup, access
		c.hidden = p.snoozed
		c.raw = shellNeeds(p.Snapshot, setup, now, access)
		c.needs = c.raw
		if len(c.hidden) > 0 {
			c.needs = withoutSnoozes(slices.Clone(c.raw), c.hidden)
		}
	}
	return c.raw, c.needs
}

// appCell is one app in its section.
type appCell struct {
	Name, Icon string
	Status     string // the worst of the app's own and where it runs
	Sub        string // the facts line: version, where it runs
	Tag        string // "Standby"
	Settings   string // its settings page, "" when there is none
	Away, Page string // the page its problem lives on and that page's name, when not this one
	// Elsewhere: its only problem lives on Away, so the cell says where
	// in a neutral tag ("On Downloads") and shows no chip, and the chips
	// on the page add up to the header.
	Elsewhere bool
	Facts     []apps.Fact
	Detail    []string // notes, for the fold
}

// Fold reports whether the cell opens: it has facts or notes to show.
func (c appCell) Fold() bool { return len(c.Facts) > 0 || len(c.Detail) > 0 }

// Link is where the cell leads: the page its problem lives on, else its
// settings.
func (c appCell) Link() string {
	if c.Away != "" {
		return c.Away
	}
	return c.Settings
}

// appSection is one section of cells.
type appSection struct {
	ID, Name string
	Cells    []appCell
}

// appProblem is one problem card.
type appProblem struct {
	Name, Status string
	Line         string   // 12 words at most, without the app's name in front
	More         []string // the whole text, when the line leaves some out
	Home, Page   string   // where it is fixed on this page or another, and its name
}

// appHosts is the Hosts section: Proxmox and Docker, and the folded table
// of where each app runs.
type appHosts struct {
	Sources    []appCell
	Placements []hosts.Placement
	Fold       string   // "3 containers, all running"
	Notes      []string // a map that names an app Queue Goblin does not watch
}

// appsBoard is the whole page.
type appsBoard struct {
	Count      int        // the apps in the sections
	Need       placeCount // the page's own problems, as its tab's badge counts them
	Calm       bool       // nothing on the page needs a person: "All good"
	Problems   []appProblem
	NotRunning []appCell
	Sections   []appSection
	Hosts      *appHosts
	Add        []SetupHint
}

// Sections' icons, by section: the kind of app at a glance.
const (
	iconCore    = "i-stack"
	iconClients = "i-download"
	iconMedia   = "i-library"
	iconSupport = "i-tools"
	iconHosts   = "i-home"
)

// buildAppsBoard lays the snapshot out for the page. settings says
// whether the Settings page is there to link to; needs are the items the
// shell's badges count (shellNeeds), so the page counts the same ones.
func buildAppsBoard(sn *Snapshot, settings bool, now time.Time, raw, needs []Attention) appsBoard {
	var b appsBoard
	if sn == nil {
		return b
	}
	settingsOf := func(id string) string {
		if _, ok := specByID(id); !settings || !ok {
			return ""
		}
		return "/settings/app?id=" + url.QueryEscape(id)
	}
	core := appSection{ID: "core", Name: "Core"}
	clients := appSection{ID: "clients", Name: "Download clients"}
	media := appSection{ID: "media", Name: "Requests and media"}
	support := appSection{ID: "supporting", Name: "Supporting"}
	// add puts a cell in its section. A problem that lives on another page
	// (away) makes the cell lead there; a note, or a status no badge
	// counts, is in the cell's own fold.
	add := func(sec *appSection, c appCell, id string, notes []string, away, page string) {
		own := pillClass(c.Status)
		if own == "info" || own == "unknown" {
			for _, n := range notes {
				if n = strings.TrimSpace(trace.Clean(n)); n != "" {
					c.Detail = append(c.Detail, n)
				}
			}
		}
		if own != "ok" && own != "info" && away != "" {
			c.Away, c.Page = away, page
		}
		place, placed := appPlace(sn, id)
		c.Elsewhere = c.Away != "" && placed == "ok"
		c.Status, c.Settings = worse(own, placed), settingsOf(id)
		c.Sub = appFacts(c.Sub, place)
		sec.Cells = append(sec.Cells, c)
	}
	for _, x := range sn.Services {
		c := appCell{Name: kindName(x.Name), Icon: iconCore, Status: "ok", Sub: appFacts(appDown(x.Up), x.Version)}
		away, page := "", ""
		if !x.CertNotAfter.IsZero() {
			if d, expired := certLeft(x.CertNotAfter, now); expired || d < 7 {
				c.Status = "fail"
			} else if d < 21 {
				c.Status = "warn"
			}
		}
		if !x.Up {
			c.Status, away, page = "fail", "/links", "Links"
		}
		add(&core, c, strings.ToLower(x.Name), nil, away, page)
	}
	// supporting reads one kind of supporting app into its section; their
	// problems are this page's.
	supporting := func(sec *appSection, icon string, in func(apps.Kind) bool) {
		for _, a := range sn.Apps {
			if !in(a.Kind) {
				continue
			}
			notes := a.Notes
			if !a.Up || len(notes) == 0 {
				notes = []string{a.Summary}
			}
			add(sec, appCell{Name: a.Name, Icon: icon, Status: a.Status, Sub: appFacts(appDown(a.Up), a.Version), Facts: a.Facts}, string(a.Kind), notes, "", "")
		}
	}
	coreKind := func(k apps.Kind) bool { return k == apps.Bazarr || k == apps.Lidarr }
	mediaKind := func(k apps.Kind) bool { return k == apps.Tautulli || k == apps.Maintainerr }
	supporting(&core, iconCore, coreKind)
	if d := sn.Downloads; d != nil {
		for _, x := range d.Clients {
			c := appCell{Name: x.Name, Icon: iconClients, Status: x.Status, Sub: appFacts(appDown(x.Up), x.Version)}
			if x.Standby {
				c.Tag = "Standby"
			}
			add(&clients, c, strings.ToLower(x.Kind), []string{x.Summary}, "/downloads", "Downloads")
		}
	}
	if r := sn.Requests; r != nil {
		if r.Seerr {
			c := appCell{Name: "Seerr", Icon: iconMedia, Status: "ok", Sub: appFacts(appDown(r.Up), r.Version)}
			if !r.Up {
				c.Status = "fail"
			}
			add(&media, c, "seerr", nil, "/requests", "Requests")
		}
		if srv := r.Server; srv != nil {
			c := appCell{Name: srv.Name, Icon: iconMedia, Status: srv.Status, Sub: appFacts(appDown(srv.Up), srv.Version)}
			if !srv.Up {
				c.Status = worse(pillClass(srv.Status), "fail")
			}
			add(&media, c, strings.ToLower(srv.Name), []string{srv.Summary}, "/library", "Library")
		}
	}
	supporting(&media, iconMedia, mediaKind)
	supporting(&support, iconSupport, func(k apps.Kind) bool { return !coreKind(k) && !mediaKind(k) })
	for _, sec := range []appSection{core, clients, media, support} {
		if len(sec.Cells) > 0 {
			b.Sections = append(b.Sections, sec)
			b.Count += len(sec.Cells)
		}
	}
	if h := sn.Hosts; h != nil {
		b.Hosts = buildAppHosts(h, settingsOf)
	}
	// The page's own problems: the items the Apps tab's badge counts, after
	// the Overview's grouping; a container that is not running has its own
	// section, the rest are cards.
	groups := Groups(needs, math.MaxInt)
	for _, g := range groups {
		if areaPage[g.Name] != "apps" {
			continue
		}
		for _, a := range g.Items {
			b.Need.add(a.Status, 1)
			st := needClass(a.Status)
			if appStopped(sn, a.Key) {
				continue
			}
			b.Problems = append(b.Problems, appCard(sn, a, st))
		}
	}
	if len(raw) != len(needs) {
		groups = Groups(raw, math.MaxInt)
	}
	for _, g := range groups {
		if areaPage[g.Name] != "apps" {
			continue
		}
		for _, a := range g.Items {
			if appStopped(sn, a.Key) {
				line, _ := appProblemText("", []string{a.Text})
				b.NotRunning = append(b.NotRunning, appCell{Name: a.Who, Status: needClass(a.Status), Sub: line})
			}
		}
	}
	sort.SliceStable(b.Problems, func(i, j int) bool { return order[b.Problems[i].Status] > order[b.Problems[j].Status] })
	b.Calm = appsCalm(b, sn.Updates)
	b.Add = sn.NotSetUp()
	return b
}

// needClass is an item's status as its badge counts it: fail, warn, or
// unknown for anything else (placeCount.add).
func needClass(s string) string {
	if s == "fail" || s == "warn" {
		return s
	}
	return "unknown"
}

// appsCalm reports whether nothing on the page needs a person: no item of
// its own, and no cell or Updates row with a chip worse than a note.
func appsCalm(b appsBoard, u *updates.Report) bool {
	if b.Need.Total() > 0 {
		return false
	}
	bad := func(st string) bool { return st == "fail" || st == "warn" || st == "unknown" }
	for _, sec := range b.Sections {
		for _, c := range sec.Cells {
			if bad(c.Status) {
				return false
			}
		}
	}
	if b.Hosts != nil {
		for _, c := range b.Hosts.Sources {
			if bad(c.Status) {
				return false
			}
		}
	}
	if u != nil {
		for _, r := range u.Rows {
			if bad(updateStatus(r)) {
				return false
			}
		}
	}
	return true
}

// updateStatus is an Updates and backups row's status: its backups' when
// they need a look or cannot be read, a note when an update waits, Unknown
// when the update check gave no answer, else calm.
func updateStatus(r updates.Row) string {
	st := "ok"
	if r.Update.IsWaiting() {
		st = "info"
	} else if r.Update.State == "unknown" {
		st = "unknown"
	}
	if b := r.Backups.Status; b != "" {
		// a backup note ("only when asked") stays in the row's fold: an
		// up-to-date row is calm (principle 1)
		if b != "ok" && b != "info" && st != "unknown" {
			st = b
		}
		if b == "warn" {
			st = b
		}
	}
	return pillClass(st)
}

// appStopped reports whether the item is a placement that is not running
// (its key is hosts.Report.Findings' "host:<service>:<source>"); one that
// runs but is unhealthy is a card.
func appStopped(sn *Snapshot, key string) bool {
	rest, ok := strings.CutPrefix(key, "host:")
	if !ok || sn.Hosts == nil {
		return false
	}
	for _, p := range sn.Hosts.Placements {
		if rest == p.Service+":"+p.Source {
			return !strings.EqualFold(p.State, "running")
		}
	}
	return false
}

// appCard is one of the page's own items as a problem card: a short line
// without the name in front, the whole text in the fold, and where to fix
// it when that is elsewhere.
func appCard(sn *Snapshot, a Attention, st string) appProblem {
	c := appProblem{Name: a.Who, Status: st}
	switch k := a.Key; {
	case k == hosts.ProxyKey && sn.Hosts != nil && sn.Hosts.Docker != nil && sn.Hosts.Docker.Proxy != nil:
		c.Line, c.More = appProxyLine(sn.Hosts.Docker.Proxy), []string{trace.Clean(a.Text)}
	case strings.HasPrefix(k, "hostsource:"):
		c.Line, c.More = "Cannot read it", []string{trace.Clean(a.Text)}
	case strings.HasPrefix(k, "app:"):
		notes := []string{a.Text}
		for _, x := range sn.Apps {
			if string(x.Kind) == strings.TrimPrefix(k, "app:") && x.Up && len(x.Notes) > 0 {
				notes = x.Notes
			}
		}
		c.Line, c.More = appProblemText(a.Who, notes)
	case strings.HasPrefix(k, "backup:"):
		c.Line, c.More = appProblemText(a.Who, []string{a.Text}, ", but ")
		c.Home, c.Page = "#updates", "Updates and backups"
	default:
		c.Line, c.More = appProblemText(a.Who, []string{a.Text})
		if a.Href != "" && a.Href != "/" && !strings.HasPrefix(a.Href, "/apps") {
			c.Home, c.Page = a.Href, a.Area
		}
	}
	return c
}

// buildAppHosts is the Hosts section: each source's cell, the folded table
// of where each app runs, and a map's names that match no app.
func buildAppHosts(h *hosts.Report, settingsOf func(string) string) *appHosts {
	out := &appHosts{Placements: h.Placements}
	for _, src := range []struct {
		id, name, unit, units string
		s                     *hosts.Source
	}{{"proxmox", "Proxmox", "guest", "guests", h.Proxmox}, {"docker", "Docker", "container", "containers", h.Docker}} {
		if src.s == nil {
			continue
		}
		c := appCell{Name: src.name, Icon: iconHosts, Status: "ok", Settings: settingsOf(src.id)}
		switch {
		case src.s.Error != "":
			c.Status, c.Sub = "warn", "Cannot read it"
		default:
			c.Sub = appFacts(src.s.Version, plural(src.s.Seen, src.unit, src.units))
			if p := src.s.Proxy; p != nil && pillClass(p.Status) != "ok" {
				c.Status = pillClass(p.Status)
			}
		}
		out.Sources = append(out.Sources, c)
	}
	// A source Queue Goblin cannot read is its own card; the others (a map that
	// names an app Queue Goblin does not watch) count on no badge, so they are a
	// note here.
	for _, e := range h.Errors {
		if !strings.HasPrefix(e, "Queue Goblin cannot read ") {
			out.Notes = append(out.Notes, trace.Clean(e))
		}
	}
	kinds := map[string]int{}
	stopped := 0
	for _, p := range h.Placements {
		kinds[p.Kind]++
		if pillClass(p.Status) != "ok" {
			stopped++
		}
	}
	var parts []string
	for _, k := range []struct{ kind, one, many string }{{hosts.KindVM, "VM", "VMs"}, {hosts.KindLXC, "LXC", "LXCs"}, {hosts.KindContainer, "container", "containers"}} {
		n := kinds[k.kind]
		switch {
		case n == 0:
		case k.kind == hosts.KindContainer && h.Docker != nil && h.Docker.Seen > n:
			// "9 of 18 containers": the Docker cell above counts them all
			parts = append(parts, fmt.Sprintf("%d of %s", n, plural(h.Docker.Seen, k.one, k.many)))
		default:
			parts = append(parts, plural(n, k.one, k.many))
		}
	}
	switch {
	case len(parts) == 0:
		out.Fold = "none matched"
	case stopped > 0: // Needs you and Not running say which
		out.Fold = strings.Join(parts, ", ")
	default:
		out.Fold = strings.Join(parts, ", ") + ", all running"
	}
	return out
}

// appProxyLine says in a few words what a Docker socket proxy lets through.
func appProxyLine(p *hosts.ProxyCheck) string {
	switch {
	case p.Raw:
		return "Every call reaches Docker"
	case len(p.Open) > 0:
		return appClipWords("Allows "+trace.Clean(strings.Join(p.Open, ", ")), 12)
	case pillClass(p.Status) == "unknown":
		return "Could not check what it allows"
	}
	return "Allows more than Queue Goblin needs"
}

// appDown is the fact a cell starts with when its app does not answer.
func appDown(up bool) string {
	if up {
		return ""
	}
	return "Not answering"
}

// appFacts joins the facts that are there with " · ".
func appFacts(facts ...string) string {
	var parts []string
	for _, f := range facts {
		if f = strings.TrimSpace(trace.Clean(f)); f != "" {
			parts = append(parts, f)
		}
	}
	return strings.Join(parts, " · ")
}

// appPlace is where an app runs, in a few words ("up 25 min" for a
// running container, as most are; "VM 101 · up 3 days", "Container ·
// exited"), and the worst status of its placements.
func appPlace(sn *Snapshot, kind string) (string, string) {
	ps := sn.Placements(kind)
	if len(ps) == 0 {
		return "", "ok"
	}
	st := "ok"
	for _, p := range ps {
		st = worse(st, pillClass(p.Status))
	}
	p := ps[0]
	box := "Container"
	switch p.Kind {
	case hosts.KindVM:
		box = "VM " + p.ID
	case hosts.KindLXC:
		box = "LXC " + p.ID
	}
	switch s := stateText(p); {
	case strings.EqualFold(p.State, "running") && p.Uptime > 0 && pillClass(p.Status) == "ok" && p.Kind == hosts.KindContainer:
		return "up " + appUptime(p.Uptime), st
	case strings.EqualFold(p.State, "running") && p.Uptime > 0 && pillClass(p.Status) == "ok":
		return box + " · up " + appUptime(p.Uptime), st
	case s != "":
		return box + " · " + strings.ToLower(s), st
	}
	return box, st
}

// appUptime says how long something has been up: "25 min", "5 h", "3 days".
func appUptime(sec int64) string {
	switch d := time.Duration(sec) * time.Second; {
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
}

// appProblemText is a problem's line on its card and the whole text for the
// fold when the line leaves some of it out: the first note without the
// app's name in front, cut to its first clause (at ", so ", "; ", ". " and
// any more cuts given) and 12 words.
func appProblemText(name string, notes []string, cuts ...string) (string, []string) {
	var full []string
	for _, n := range notes {
		if n = strings.TrimSpace(trace.Clean(n)); n != "" {
			full = append(full, n)
		}
	}
	if len(full) == 0 {
		return "", nil
	}
	line := appShortLine(name, full[0], append([]string{", so ", "; ", ". "}, cuts...)...)
	if len(full) == 1 && appCapFirst(strings.TrimSuffix(appWithoutName(name, full[0]), ".")) == line {
		return line, nil
	}
	return line, full
}

// appWithoutName drops the app's name from the front of a sentence: "Bazarr
// has lost", "Lidarr's queue", "Lidarr: No indexers".
func appWithoutName(name, s string) string {
	if name == "" {
		return s
	}
	for _, p := range []string{name + ": ", name + "'s ", name + " "} {
		if rest, ok := strings.CutPrefix(s, p); ok && rest != "" {
			return rest
		}
	}
	return s
}

// appShortLine is a sentence as a facts line: without the name in front, up
// to the first of the cuts, without its full stop, at most 12 words.
func appShortLine(name, s string, cuts ...string) string {
	s = strings.TrimSpace(trace.Clean(s))
	if rest, ok := strings.CutPrefix(s, "Queue Goblin cannot read "+name+": "); ok && name != "" {
		s = "Cannot read it: " + rest
	} else {
		s = appWithoutName(name, s)
	}
	for _, c := range cuts {
		if i := strings.Index(s, c); i > 0 {
			s = s[:i]
		}
	}
	return appCapFirst(appClipWords(strings.TrimSuffix(strings.TrimSpace(s), "."), 12))
}

// appClipWords keeps the first n words, marking a cut with "…".
func appClipWords(s string, n int) string {
	if w := strings.Fields(s); len(w) > n {
		return strings.Join(w[:n], " ") + "…"
	}
	return s
}

// appCapFirst capitalises the first letter, whatever its script.
func appCapFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}
