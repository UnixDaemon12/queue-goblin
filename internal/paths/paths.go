// Package paths checks the hand-off between download clients and Sonarr or
// Radarr: where each client puts finished downloads, whether the app can see
// that folder (after its remote path mappings), what mapping would fix it if
// not, and whether finished torrents can be hardlinked into the library.
//
// It also turns direct reads of the clients (package dl) into findings:
// unreachable, paused, nearly full, failed jobs, torrents in error.
package paths

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/dl"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Status values, shared with the rest of Queue Goblin.
const (
	OK      = "ok"
	Info    = "info"
	Warn    = "warn"
	Fail    = "fail"
	Unknown = "unknown"
)

var rank = map[string]int{OK: 0, Info: 1, Unknown: 2, Warn: 3, Fail: 4}

// Backend is what the check needs from Sonarr or Radarr.
type Backend interface {
	Flavor() arr.Flavor
	DownloadClients(ctx context.Context) ([]arr.DownloadClient, error)
	PathMappings(ctx context.Context) ([]arr.PathMapping, error)
	Hardlinks(ctx context.Context) (bool, error)
	DiskSpace(ctx context.Context) ([]arr.Disk, error)
	RootFolders(ctx context.Context) ([]arr.RootFolder, error)
	Health(ctx context.Context) ([]arr.HealthIssue, error)
	FolderExists(ctx context.Context, p string) (bool, error)
}

// Direct is one download client Queue Goblin reads itself.
type Direct struct {
	Kind     dl.Kind
	Endpoint string // configured client URL, used only to identify its app entry
	Host     string // the host Queue Goblin reads it at, lower case
	Status   dl.Status
	Err      error
}

// Client is one download client's own health, as read directly.
type Client struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Version  string `json:"version,omitempty"`
	Up       bool   `json:"up"`
	Error    string `json:"error,omitempty"`
	Paused   bool   `json:"paused"`
	Speed    int64  `json:"speed"`
	Queued   int    `json:"queued"`
	Failed   int    `json:"failed"`
	Errored  int    `json:"errored"`
	Warnings int    `json:"warnings"`
	Free     int64  `json:"free"`
	// ListenPort and Firewalled are a torrent client's peer port and
	// qBittorrent's "firewalled" state, for the Gluetun check.
	ListenPort int  `json:"listenPort,omitempty"`
	Firewalled bool `json:"firewalled,omitempty"`
	// Standby is true when Sonarr and Radarr were both read and neither has
	// this client switched on, so nothing is sent to it: a paused standby
	// client is a note, and an unreachable one a warning, not a failure.
	Standby bool   `json:"standby,omitempty"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

// Row is one app and one of its download clients.
type Row struct {
	Service  string `json:"service"`
	Client   string `json:"client"`
	Kind     string `json:"kind"`
	Protocol string `json:"protocol"`
	Category string `json:"category,omitempty"`
	// Remote is where the client puts this category's finished downloads,
	// as the client sees it; Source says how Queue Goblin learned it ("client",
	// "app" for a folder set in the app's client settings, or "health").
	// Local is the same folder as the app sees it.
	Remote  string `json:"remote,omitempty"`
	Source  string `json:"source,omitempty"`
	Local   string `json:"local,omitempty"`
	Mapping string `json:"mapping,omitempty"`
	// Visible and SameDisk are "yes", "no" or "unknown".
	Visible  string `json:"visible"`
	SameDisk string `json:"sameDisk"`
	Status   string `json:"status"`
	Summary  string `json:"summary"`
	Fix      string `json:"fix,omitempty"`

	DockerMounts     string `json:"dockerMounts,omitempty"` // same, split or unknown reported Docker source paths
	dockerEligible   bool
	hardlinksOff     bool
	ambiguousMapping bool // runtime evidence only, never persisted or serialized
	// evidenceUnread: Unknown because the app's path mappings (or, with no
	// folder known, its health checks) could not be read. Runtime only,
	// like ambiguousMapping.
	evidenceUnread bool
}

// HasAmbiguousMapping reports whether a current row for service has
// conflicting remote mappings or contradictory Docker finished-folder locations.
func (r *Report) HasAmbiguousMapping(service string) bool {
	if r == nil || service == "" {
		return false
	}
	for _, row := range r.Rows {
		if row.ambiguousMapping && strings.EqualFold(row.Service, service) {
			return true
		}
	}
	return false
}

// HasUnreadEvidence reports whether a current row for service is Unknown
// because Queue Goblin could not read that app's path mappings or health
// checks, so nothing is known about its folders.
func (r *Report) HasUnreadEvidence(service string) bool {
	if r == nil || service == "" {
		return false
	}
	for _, row := range r.Rows {
		if row.evidenceUnread && strings.EqualFold(row.Service, service) {
			return true
		}
	}
	return false
}

// Report is the whole download picture.
type Report struct {
	dockerRoots map[string][]string
	Clients     []Client          `json:"clients"`
	Rows        []Row             `json:"rows"`
	Findings    []library.Finding `json:"findings"`
	Errors      []string          `json:"errors"`
}

// Worst is the worst status among the clients and rows.
func (r Report) Worst() string {
	w := OK
	for _, c := range r.Clients {
		w = worse(w, c.Status)
	}
	for _, x := range r.Rows {
		if x.Status != Unknown {
			w = worse(w, x.Status)
		}
	}
	return w
}

func worse(a, b string) string {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// maxProbes bounds the folder checks Queue Goblin makes for one row while it
// looks for a fix.
const maxProbes = 8

type view struct {
	service  string
	b        Backend
	clients  []arr.DownloadClient
	maps     []arr.PathMapping
	mapsErr  error
	hard     bool
	hardErr  error
	disks    []arr.Disk
	roots    []arr.RootFolder
	rootsErr error
	health   []arr.HealthIssue
	hlthErr  error
	err      error
}

// Check reads every app's download set-up and builds the report.
func Check(ctx context.Context, backends []Backend, direct []Direct) Report {
	views := make([]*view, len(backends))
	var wg sync.WaitGroup
	for i, b := range backends {
		v := &view{service: string(b.Flavor()), b: b}
		views[i] = v
		wg.Add(1)
		go func() {
			defer wg.Done()
			var inner sync.WaitGroup
			inner.Add(6)
			go func() { defer inner.Done(); v.clients, v.err = b.DownloadClients(ctx) }()
			go func() { defer inner.Done(); v.maps, v.mapsErr = b.PathMappings(ctx) }()
			go func() { defer inner.Done(); v.hard, v.hardErr = b.Hardlinks(ctx) }()
			go func() { defer inner.Done(); v.disks, _ = b.DiskSpace(ctx) }()
			go func() { defer inner.Done(); v.roots, v.rootsErr = b.RootFolders(ctx) }()
			go func() { defer inner.Done(); v.health, v.hlthErr = b.Health(ctx) }()
			inner.Wait()
		}()
	}
	wg.Wait()

	rep := Report{Clients: []Client{}, Rows: []Row{}, Findings: []library.Finding{}, Errors: []string{}}
	byKind := map[string]Direct{}
	for _, d := range direct {
		byKind[string(d.Kind)] = d
		rep.Clients = append(rep.Clients, clientRow(d, standby(views, d.Kind)))
	}
	for _, v := range views {
		if v.err != nil {
			rep.Errors = append(rep.Errors, redact.Error(v.err))
			continue
		}
		for _, err := range []error{v.mapsErr, v.hlthErr} {
			if err != nil {
				rep.Errors = append(rep.Errors, redact.Error(err))
			}
		}
		var rows []Row
		var mu sync.Mutex
		var rwg sync.WaitGroup
		for _, dc := range v.clients {
			if !dc.Enable {
				continue
			}
			rwg.Add(1)
			go func() {
				defer rwg.Done()
				r := checkRow(ctx, v, views, dc, byKind)
				mu.Lock()
				rows = append(rows, r)
				mu.Unlock()
			}()
		}
		rwg.Wait()
		sort.Slice(rows, func(i, j int) bool { return rows[i].Client < rows[j].Client })
		rep.Rows = append(rep.Rows, rows...)
		for _, row := range rows {
			if row.dockerEligible && v.rootsErr == nil && len(v.roots) <= 64 {
				if rep.dockerRoots == nil {
					rep.dockerRoots = map[string][]string{}
				}
				for _, root := range v.roots {
					rep.dockerRoots[v.service] = append(rep.dockerRoots[v.service], root.Path)
				}
				break
			}
		}
	}
	rep.refreshFindings()
	return rep
}

func (r *Report) refreshFindings() {
	r.Findings = r.Findings[:0]
	for _, c := range r.Clients {
		if c.Status != OK {
			r.Findings = append(r.Findings, library.Finding{Service: c.Kind, Status: c.Status, Summary: c.Summary, Key: "client:" + c.Kind})
		}
	}
	for _, row := range r.Rows {
		if row.Status != OK && row.Status != Unknown {
			s := row.Summary
			if row.Fix != "" {
				s += " " + row.Fix
			}
			r.Findings = append(r.Findings, library.Finding{Service: row.Service, Status: row.Status, Summary: s, Key: "folder:" + row.Service + ":" + row.Client})
		}
	}
	sort.SliceStable(r.Findings, func(i, j int) bool { return rank[r.Findings[i].Status] > rank[r.Findings[j].Status] })
}

// FreeWarn and FreeFail are the free-space levels, where downloads finish,
// below which Queue Goblin warns: a download client that runs out of room stops.
const (
	FreeWarn = 50 << 30
	FreeFail = 10 << 30
)

// standby says why a client Queue Goblin reads itself is one no app uses, or ""
// when an app may use it: every app must have been read, and none may have
// a client of this kind switched on (whatever its host, so a second copy
// elsewhere never hides a problem with this one).
func standby(views []*view, kind dl.Kind) string {
	if len(views) == 0 {
		return ""
	}
	name := kind.Title()
	var off, without []string
	for _, v := range views {
		if v.err != nil {
			return ""
		}
		has := false
		for _, dc := range v.clients {
			if !strings.EqualFold(dc.Implementation, string(kind)) {
				continue
			}
			if dc.Enable {
				return ""
			}
			has = true
		}
		if has {
			off = append(off, title(v.service))
		} else {
			without = append(without, title(v.service))
		}
	}
	var parts []string
	if len(off) > 0 {
		parts = append(parts, fmt.Sprintf("%s %s %s switched off", and(off), verb(off, "has", "have"), name))
	}
	if len(without) > 0 {
		it := "it"
		if len(off) == 0 {
			it = name
		}
		parts = append(parts, fmt.Sprintf("%s %s not use %s", and(without), verb(without, "does", "do"), it))
	}
	return strings.Join(parts, " and ") + ", so nothing is sent to it."
}

func and(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func verb(names []string, one, many string) string {
	if len(names) == 1 {
		return one
	}
	return many
}

// clientRow is one client's own health; standby is why no app uses it, or
// "" when one may.
func clientRow(d Direct, standby string) Client {
	name := d.Kind.Title()
	c := Client{Kind: string(d.Kind), Name: name, Free: -1, Status: OK, Standby: standby != ""}
	if d.Err != nil {
		c.Status, c.Error = Fail, redact.Error(d.Err)
		c.Summary = fmt.Sprintf("Queue Goblin cannot read %s: %s.", name, strings.TrimPrefix(redact.Error(d.Err), name+": "))
		if c.Standby {
			// Nothing waits on it now; it matters once an app switches it on.
			c.Status = Warn
			c.Summary += " " + standby
		}
		return c
	}
	s := d.Status
	c.Up, c.Version, c.Paused, c.Speed, c.Queued, c.Failed, c.Errored, c.Warnings, c.Free =
		true, s.Version, s.Paused, s.Speed, s.Queued, s.Failed, s.Errored, s.Warnings, s.Free
	c.ListenPort, c.Firewalled = s.ListenPort, s.Firewalled
	var notes []string
	add := func(status, text string) {
		c.Status = worse(c.Status, status)
		notes = append(notes, text)
	}
	// A paused or offline standby holds nothing up.
	stops := Warn
	if c.Standby {
		add(Info, standby)
		stops = Info
	}
	switch {
	case s.Free >= 0 && s.Free < FreeFail:
		add(Fail, fmt.Sprintf("%s has only %s free where downloads finish; it stops when the disk fills.", name, library.Size(s.Free)))
	case s.Free >= 0 && s.Free < FreeWarn:
		add(Warn, fmt.Sprintf("%s has %s free where downloads finish.", name, library.Size(s.Free)))
	}
	switch {
	case s.Paused && c.Standby:
		add(stops, "It is paused, which matters only once an app switches it on.")
	case s.Paused:
		add(stops, fmt.Sprintf("%s is paused, so nothing downloads until it resumes.", name))
	}
	if s.Offline {
		add(stops, fmt.Sprintf("%s reports no network connection.", name))
	}
	if s.Errored > 0 {
		add(Warn, fmt.Sprintf("%s has %s in an error state.", name, library.Plural(s.Errored, "torrent", "torrents")))
	}
	if s.Failed > 0 {
		add(Info, fmt.Sprintf("%s lists %s in its history.", name, library.Plural(s.Failed, "failed download", "failed downloads")))
	}
	if s.Warnings > 0 {
		add(Info, fmt.Sprintf("%s is showing %s.", name, library.Plural(s.Warnings, "warning", "warnings")))
	}
	if len(notes) == 0 {
		c.Summary = fmt.Sprintf("%s is running, with nothing in its queue.", name)
		if s.Queued > 0 {
			c.Summary = fmt.Sprintf("%s is running, with %s in its queue.", name, library.Plural(s.Queued, "download", "downloads"))
		}
	} else {
		c.Summary = strings.Join(notes, " ")
	}
	return c
}

// placed reads the folder out of the apps' own path check, for clients
// Queue Goblin cannot read itself ("... places downloads in X but ...").
var placed = regexp.MustCompile(`places downloads in (.+?) but `)

// pathCheck is the source of the apps' health check for download folders.
const pathCheck = "RemotePathMappingCheck"

func checkRow(ctx context.Context, v *view, views []*view, dc arr.DownloadClient, direct map[string]Direct) Row {
	app := title(v.service)
	r := Row{Service: v.service, Client: dc.Name, Kind: strings.ToLower(dc.Implementation), Protocol: dc.Protocol,
		Category: dc.Category, Visible: Unknown, SameDisk: Unknown, Status: Unknown, evidenceUnread: v.mapsErr != nil}

	var problem string
	for _, h := range v.health {
		if h.Source == pathCheck && strings.EqualFold(namedClient(h.Message, v.clients), dc.Name) {
			problem = h.Message
		}
	}
	d, supported := directFor(v.clients, dc, direct)
	if supported {
		if _, _, err := arr.SplitFolder(dc.Directory); err == nil {
			// A folder set in the app's client settings: the app sends it
			// with every download it adds, so it holds even when the client
			// itself could not be read.
			r.Remote, r.Source = dc.Directory, "app"
		} else if d.Err == nil {
			if f := d.Status.Folder(dc.Category); f != "" {
				r.Remote, r.Source = f, "client"
			}
		}
	}
	if r.Remote == "" && problem != "" {
		if m := placed.FindStringSubmatch(problem); m != nil {
			r.Remote, r.Source = strings.TrimSpace(m[1]), "health"
		}
	}
	if r.Remote == "" {
		if problem != "" {
			r.Status, r.Summary = Warn, fmt.Sprintf("%s reports a problem with %s's download folder: %s", app, dc.Name, problem)
			return r
		}
		if v.hlthErr != nil {
			r.evidenceUnread = true
			r.Summary = fmt.Sprintf("Queue Goblin could not read %s's health checks, so it cannot say whether %s's download folder is right.", app, dc.Name)
			return r
		}
		r.Summary = fmt.Sprintf("%s reports no folder problem with %s. Add %s to Queue Goblin to check the folder and hardlinks too.", app, dc.Name, dc.Name)
		if dd, kindKnown := direct[r.Kind]; kindKnown && !supported {
			r.Summary = fmt.Sprintf("%s reports no folder problem with %s. Queue Goblin reads a different %s, so it cannot check this one's folder.", app, dc.Name, dd.Kind.Title())
		} else if supported {
			r.Summary = fmt.Sprintf("%s reports no folder problem with %s; Queue Goblin could not read the client's folders.", app, dc.Name)
		}
		return r
	}
	if v.mapsErr != nil {
		r.Summary = fmt.Sprintf("Queue Goblin could not read %s's remote path mappings, so it cannot tell which folder %s sees for %s.", app, app, dc.Name)
		return r
	}

	local, mapping, known := apply(v.maps, dc.Host, r.Remote)
	if !known {
		r.ambiguousMapping = true
		r.Summary = fmt.Sprintf("%s reports overlapping mappings to different folders. Queue Goblin could not verify which folder it uses.", app)
		return r
	}
	r.Local, r.Mapping = local, mapping
	probes := 0
	exists := func(p string) (bool, bool) {
		if probes >= maxProbes {
			return false, false
		}
		probes++
		ok, err := v.b.FolderExists(ctx, p)
		return ok, err == nil
	}
	seen, known := exists(r.Local)
	switch {
	case !known:
		r.Summary = fmt.Sprintf("Queue Goblin could not ask %s whether it can see %s.", app, r.Local)
		return r
	case seen:
		r.Visible = Yes
	default:
		r.Visible = No
	}

	if r.Visible == No {
		// A folder that the client has not created yet (no download in that
		// category so far) looks missing to the app too.
		if parent := parentOf(r.Local); parent != "" {
			if ok, k := exists(parent); k && ok {
				r.Status = Info
				which := "for " + labelCategory(dc.Category)
				if r.Source == "app" {
					which = "set in " + app
				}
				r.Summary = fmt.Sprintf("%s's folder %s, %s, does not exist yet; %s creates it with the first download, and %s warns until then.",
					dc.Name, which, r.Local, dc.Name, app)
				return r
			}
		}
		r.Status = Fail
		r.Summary = fmt.Sprintf("%s cannot see %s, where %s puts finished downloads%s, so it cannot import them.",
			app, r.Local, dc.Name, forCategory(dc.Category))
		if r.Mapping != "" {
			r.Summary = fmt.Sprintf("%s cannot see %s (%s's %s, after the mapping %s), so it cannot import from %s.",
				app, r.Local, dc.Name, r.Remote, r.Mapping, dc.Name)
		}
		r.Fix = suggest(ctx, v, views, dc, r.Remote, exists)
		return r
	}

	// Visible: can finished downloads be hardlinked into the library?
	r.Status, r.Summary = OK, fmt.Sprintf("%s can see %s.", app, r.Local)
	// Deluge Web can control a separate storage daemon. Its web address
	// therefore cannot establish which container owns a finished folder.
	category := dc.Category
	if d.Kind == dl.Transmission {
		category = strings.ToLower(category)
	}
	if dc.Protocol == "torrent" && supported && d.Kind != dl.Deluge && d.Err == nil &&
		d.Endpoint != "" && matchesEndpoint(dc, d.Endpoint) &&
		(r.Source == "app" || (r.Source == "client" && d.Status.KnownFolders[category] == r.Remote)) {
		r.dockerEligible = true
		r.hardlinksOff = v.hardErr == nil && !v.hard
	}
	dm, ok := mountFor(v.disks, r.Local)
	if !ok || len(v.roots) == 0 {
		return r
	}
	var apart []string
	missingMount := false
	for _, root := range v.roots {
		rm, known := mountFor(v.disks, root.Path)
		if !known {
			missingMount = true
		} else if rm != dm {
			apart = append(apart, root.Path)
		}
	}
	switch {
	case len(apart) > 0:
		r.SameDisk = No
	case !missingMount:
		r.SameDisk = Yes
	}
	if dc.Protocol != "torrent" {
		return r
	}
	switch {
	case r.SameDisk == No:
		// The reported split is evidence about these paths, not observed imports.
		r.Status = Warn
		r.Summary = fmt.Sprintf("%s reports a mount split between %s and %s (%s and %s). This can prevent hardlinks. Imports and space usage were not measured.",
			app, r.Local, strings.Join(apart, " and "), dm, mountOr(v.disks, apart[0]))
		r.Fix = fmt.Sprintf("Mount one folder that holds both the downloads and the library into %s and %s, at the same path in each, so a hardlink is possible.", dc.Name, app)
		if v.hardErr == nil && !v.hard {
			r.Fix += fmt.Sprintf(" Then turn on \"Use hardlinks instead of copy\" in %s's media management settings.", app)
		}
	case r.SameDisk == Yes && v.hardErr == nil && !v.hard:
		r.Status = Info
		r.Summary = fmt.Sprintf("%s copies finished torrents instead of hardlinking them, although %s and the library are on one mount.", app, r.Local)
		r.Fix = fmt.Sprintf("Turn on \"Use hardlinks instead of copy\" in %s's media management settings.", app)
	case r.SameDisk == Yes:
		r.Summary = fmt.Sprintf("%s can see %s. Reported mounts match; actual hardlinks are not verified.", app, r.Local)
	}
	return r
}

// Yes and No are the values of Row.Visible and Row.SameDisk.
const (
	Yes = "yes"
	No  = "no"
)

// suggest looks for a remote path mapping that would make the folder
// visible, and says what to do.
func suggest(ctx context.Context, v *view, views []*view, dc arr.DownloadClient, remote string, exists func(string) (bool, bool)) string {
	app := title(v.service)
	// 1. Another app already maps this client: the same mapping may work.
	for _, o := range views {
		if o == v || o.mapsErr != nil {
			continue
		}
		// Do not borrow a path from another app when its effective folder is ambiguous.
		if _, _, known := apply(o.maps, dc.Host, remote); !known {
			continue
		}
		for _, m := range o.maps {
			rest, contains := below(remote, m.Remote)
			if !strings.EqualFold(m.Host, dc.Host) || !contains {
				continue
			}
			local := mappedFolder(remote, m, rest)
			if ok, k := exists(local); k && ok {
				return fmt.Sprintf("%s already maps %s's %s to %s, and %s can see %s that way: add the same remote path mapping in %s (host %s, remote path %s, local path %s).",
					title(o.service), dc.Name, m.Remote, m.Local, app, local, app, dc.Host, m.Remote, m.Local)
			}
		}
	}
	// 2. The same folder under one of the app's own mounts.
	if !strings.HasPrefix(remote, "/") {
		return fmt.Sprintf("Mount %s's download folder into %s, or add a remote path mapping in %s for host %s.", dc.Name, app, app, dc.Host)
	}
	parts := strings.Split(strings.Trim(path.Clean(remote), "/"), "/")
	for _, d := range v.disks {
		mount := strings.TrimRight(d.Path, "/")
		if mount == "" || d.Path == "/config" {
			continue
		}
		for k := 1; k < len(parts); k++ {
			cand := mount + "/" + strings.Join(parts[k:], "/")
			if ok, known := exists(cand); known && ok {
				rp := "/" + strings.Join(parts[:k], "/") + "/"
				return fmt.Sprintf("%s can see the same folder at %s: add a remote path mapping in %s (host %s, remote path %s, local path %s/), or mount the folder at %s in %s too, so both use the same path.",
					app, cand, app, dc.Host, rp, mount, mount, dc.Name)
			} else if !known {
				break
			}
		}
	}
	return fmt.Sprintf("Mount %s's download folder into %s at %s, the path %s uses, or add a remote path mapping in %s for host %s.",
		dc.Name, app, remote, dc.Name, app, dc.Host)
}

// apply translates compatible same-host mappings without relying on ordering.
// Identical destinations retain the most specific label. Conflicting
// destinations are unknown; no importer path or mapping is returned.
func apply(maps []arr.PathMapping, host, remote string) (local, used string, known bool) {
	best := -1
	for i, m := range maps {
		if !strings.EqualFold(m.Host, host) {
			continue
		}
		rest, ok := below(remote, m.Remote)
		if !ok {
			continue
		}
		dest := mappedFolder(remote, m, rest)
		if best >= 0 && !foldersAgree(local, dest) {
			return "", "", false
		}
		if best < 0 || len(m.Remote) > len(maps[best].Remote) {
			best, local = i, dest
		}
	}
	if best < 0 {
		return remote, "", true
	}
	m := maps[best]
	return local, fmt.Sprintf("%s → %s", m.Remote, m.Local), true
}

func foldersAgree(a, b string) bool {
	return a == b || (windows(a) && windows(b) && strings.EqualFold(slashes(a), slashes(b)))
}

func mappedFolder(remote string, m arr.PathMapping, rest string) string {
	sep := "/"
	if strings.Contains(m.Local, `\`) && !strings.Contains(m.Local, "/") {
		sep = `\`
	}
	// The rest takes the local side's slashes: D:\Downloads\tv mapped to
	// /data/ is /data/tv.
	switch {
	case sep == `\`:
		rest = strings.ReplaceAll(rest, "/", `\`)
	case windows(remote):
		rest = strings.ReplaceAll(rest, `\`, "/")
	}
	local := strings.TrimRight(m.Local, `/\`)
	if rest != "" {
		local += sep + rest
	}
	return local
}

// below returns what is left of p under the folder prefix, without leading
// slashes, and whether p is the prefix or below it. A Windows prefix
// matches in any case and with either slash, as the apps match it.
func below(p, prefix string) (string, bool) {
	pre := strings.TrimRight(prefix, `/\`)
	switch {
	case pre == "":
		return strings.TrimLeft(p, "/"), strings.HasPrefix(p, "/")
	case windows(pre):
		if len(p) < len(pre) || !strings.EqualFold(slashes(p[:len(pre)]), slashes(pre)) {
			return "", false
		}
	case !strings.HasPrefix(p, pre):
		return "", false
	}
	rest := p[len(pre):]
	if rest != "" && rest[0] != '/' && rest[0] != '\\' {
		return "", false
	}
	return strings.TrimLeft(rest, `/\`), true
}

// windows reports a Windows path: a drive letter or a network share.
func windows(p string) bool {
	return (len(p) >= 2 && p[1] == ':' && (p[0]|0x20) >= 'a' && (p[0]|0x20) <= 'z') || strings.HasPrefix(p, `\\`)
}

func slashes(p string) string { return strings.ReplaceAll(p, "/", `\`) }

// parentOf returns the folder above p, or "" when there is none worth
// asking about: the apps answer yes for a filesystem root without looking,
// so a missing folder right under the root says nothing about whether the
// client has simply not created it yet.
func parentOf(p string) string {
	parent, name, err := arr.SplitFolder(p)
	if err != nil || name == "" {
		return ""
	}
	if _, pname, err := arr.SplitFolder(parent); err != nil || pname == "" {
		return ""
	}
	if parent != "/" {
		parent = strings.TrimRight(parent, `/\`)
	}
	return parent
}

func mountFor(disks []arr.Disk, p string) (string, bool) {
	best, found := "", false
	for _, d := range disks {
		if library.Under(p, d.Path) {
			if !found || len(d.Path) > len(best) {
				best, found = d.Path, true
			}
		}
	}
	return best, found
}

func mountOr(disks []arr.Disk, p string) string {
	m, _ := mountFor(disks, p)
	return m
}

func mentions(message, name string) bool {
	return name != "" && strings.Contains(strings.ToLower(message), strings.ToLower(name))
}

// clientInMessage reads the client name out of the apps' path-check wording
// ("Remote download client NAME places downloads in ...", "Download client
// NAME reported files in ...").
var clientInMessage = regexp.MustCompile(`(?i)\bclient (.+?) (?:places downloads|reported files) in `)

// namedClient says which of the app's clients a health message is about:
// the name the message spells out, or else the longest client name it
// mentions, so "qBit" never takes a message about "qBit VPN".
func namedClient(message string, clients []arr.DownloadClient) string {
	if m := clientInMessage.FindStringSubmatch(message); m != nil {
		for _, c := range clients {
			if strings.EqualFold(c.Name, strings.TrimSpace(m[1])) {
				return c.Name
			}
		}
	}
	best := ""
	for _, c := range clients {
		if mentions(message, c.Name) && len(c.Name) > len(best) {
			best = c.Name
		}
	}
	return best
}

// directFor finds the client Queue Goblin reads itself that is this app's client:
// the one of the same kind, when the app has only one of that kind, or else
// the one at the same host.
func directFor(clients []arr.DownloadClient, dc arr.DownloadClient, direct map[string]Direct) (Direct, bool) {
	d, ok := direct[strings.ToLower(dc.Implementation)]
	if !ok {
		return Direct{}, false
	}
	same := 0
	for _, c := range clients {
		if c.Enable && strings.EqualFold(c.Implementation, dc.Implementation) {
			same++
		}
	}
	if same <= 1 {
		return d, true
	}
	return d, d.Host != "" && strings.EqualFold(d.Host, dc.Host)
}

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func forCategory(cat string) string {
	if cat == "" {
		return ""
	}
	return " in category " + cat
}

func labelCategory(cat string) string {
	if cat == "" {
		return "downloads with no category"
	}
	return "category " + cat
}

// matchesEndpoint requires the specific client instance the app uses, including
// its port and URL base. A single configured client of a kind is insufficient.
func matchesEndpoint(dc arr.DownloadClient, endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || !strings.EqualFold(u.Hostname(), dc.Host) || dc.Host == "" || dc.Port <= 0 || u.RawPath != "" {
		return false
	}
	scheme, port := "http", "80"
	if dc.TLS {
		scheme, port = "https", "443"
	}
	if u.Port() != "" {
		port = u.Port()
	}
	return u.Scheme == scheme && port == strconv.Itoa(dc.Port) && strings.TrimSuffix(u.Path, "/") == strings.TrimSuffix(dc.URLBase, "/")
}

// ApplyDockerMounts reconciles one look after both parallel readers have finished.
func (r *Report) ApplyDockerMounts(compare func(string, string, string, string, []string) string) {
	comparisons := 0
	for i := range r.Rows {
		row := &r.Rows[i]
		if row.Protocol != "torrent" {
			continue
		}
		row.DockerMounts = Unknown
		eligible := row.dockerEligible
		row.dockerEligible = false
		if !eligible || comparisons >= 128 {
			continue
		}
		comparisons++
		v := compare(row.Service, row.Kind, row.Remote, row.Local, r.dockerRoots[row.Service])
		switch {
		case v == "handoff-conflict":
			row.ambiguousMapping = true
			row.SameDisk, row.Status, row.Fix = Unknown, Unknown, ""
			row.Summary = "Docker reports conflicting locations for the finished folder. Check the app’s remote path mapping."
		case v == "conflict" || (v == "same" && row.SameDisk == No) || (v == "split" && row.SameDisk == Yes):
			row.SameDisk, row.Status, row.Fix = Unknown, OK, ""
			row.Summary = "Mount reports disagree. Hardlink feasibility is unknown."
		case v == "same" || v == "split":
			row.DockerMounts = v
			if v == "split" {
				row.Status = Warn
				row.Summary = "Docker reports separate mount sources for downloads and the library. Their underlying filesystems and actual hardlinks are unverified."
			} else if row.hardlinksOff {
				row.Status = Info
				row.Summary = "Docker reports a shared mount source. The app is configured to copy torrents."
				row.Fix = "Turn on the app’s hardlink setting to allow hardlinks."
			} else if row.Status == OK {
				row.Summary = "Docker reports a shared mount source for downloads and the library. Actual hardlinks are unverified."
			}
		}
	}
	r.dockerRoots = nil
	r.refreshFindings()
}
