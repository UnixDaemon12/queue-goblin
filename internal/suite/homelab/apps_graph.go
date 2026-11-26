package homelab

import (
	"errors"
	"net"
	"net/url"
	"sort"
	"strconv"
)

// AppSetting is one app this tool is configured to watch, as the rest of
// Queue Goblin read it. The graph carries only the app and the download
// clients it names: never an indexer, an indexer's or tracker's site, or
// any host read from their settings.
type AppSetting struct {
	Ref       string // the stable configured reference: framed into the ID, never written
	App       string // the app's name; one the vocabulary does not list is written "other"
	Instance  int    // 1 to 99, unique per app; 0 leaves it out (only when the app, as written, has one service)
	BaseURL   string // the configured base URL: its host and port become claims
	Status    Status
	StatusSet bool
	Since     string // when the status last changed, in the one time form
	Clients   []ClientSetting
	// Read for other features, never graphed (the graph writer's test
	// plants them).
	IndexerURLs  []string
	TrackerHosts []string
}

// ClientSetting is a download client: one an app names in its settings,
// or one this tool watches itself (AppsResultWith's clients).
type ClientSetting struct {
	Ref      string // stable reference, framed into the ID
	App      string // qbittorrent, sabnzbd, ...
	Instance int    // 1 to 99, unique per app value; 0 leaves it out (as AppSetting.Instance)
	Host     string // the host the setting names
	Port     int
	// Status is the client's status as this tool read it; only a client
	// this tool watches itself carries one (StatusSet), a client known
	// only from an app's settings reads unknown.
	Status    Status
	StatusSet bool
	Since     string
}

// The evidence labels this writer publishes for graph (fixed values,
// never built from data).
const (
	ScopeApps            = "queue-goblin.apps"
	ReasonDownloadClient = "queue-goblin.download-client"
)

// ErrInstance is two services of one app value with one instance number,
// an app value with more than one service where any leaves the number
// out, or a number outside 1 to 99. Apps and download clients count
// together per app value as written on the wire (apps the vocabulary does
// not list all count as "other"): a qbittorrent app and a qbittorrent
// client are two services of one app. A client named by several apps is
// one service.
var ErrInstance = errors.New("homelab: an app's instance numbers must be 1 to 99 and unique per app")

// AppsResult builds this tool's own graph result: a service entity per
// configured app and per download client those apps name, and a
// depends-on edge (need soft, declared) from each app to each client.
// seen is the start of the fetch that read them.
func AppsResult(key *IDKey, apps []AppSetting, seen string) (*Result, error) {
	return AppsResultWith(key, apps, nil, seen)
}

// AppsResultWith is AppsResult plus the download clients this tool
// watches itself (clients): each is a service entity whether or not an
// app names it, with the status this tool read. A client an app names and
// this tool watches is one entity (one Ref); the watched copy's status
// and claims win.
func AppsResultWith(key *IDKey, apps []AppSetting, clients []ClientSetting, seen string) (*Result, error) {
	if _, ok := ParseTime(seen); !ok {
		return nil, ErrNoTimeForm
	}
	// Every service entity, by ID, with its wire app value and instance:
	// the instance rule counts services, apps and clients together.
	type svc struct {
		app      string
		instance int
	}
	services := map[string]svc{}
	add := func(id, app string, instance int) error {
		if prev, ok := services[id]; ok {
			if prev.app != app || prev.instance != instance {
				return ErrInstance // one Ref, two readings
			}
			return nil
		}
		if instance != 0 && (instance < 1 || instance > 99) {
			return ErrInstance
		}
		services[id] = svc{app, instance}
		return nil
	}
	for _, a := range apps {
		app, _ := ReadApp(a.App)
		if err := add(key.Entity("service", "app/"+a.Ref), app, a.Instance); err != nil {
			return nil, err
		}
		for _, c := range a.Clients {
			capp, _ := ReadApp(c.App)
			if err := add(key.Entity("service", "client/"+c.Ref), capp, c.Instance); err != nil {
				return nil, err
			}
		}
	}
	for _, c := range clients {
		capp, _ := ReadApp(c.App)
		if err := add(key.Entity("service", "client/"+c.Ref), capp, c.Instance); err != nil {
			return nil, err
		}
	}
	count, unnumbered, used := map[string]int{}, map[string]bool{}, map[string]map[int]bool{}
	for _, s := range services {
		count[s.app]++
		if s.instance == 0 {
			unnumbered[s.app] = true
			continue
		}
		if used[s.app][s.instance] {
			return nil, ErrInstance
		}
		if used[s.app] == nil {
			used[s.app] = map[int]bool{}
		}
		used[s.app][s.instance] = true
	}
	for app, n := range count {
		if n > 1 && unnumbered[app] {
			return nil, ErrInstance
		}
	}
	res := &Result{}
	ents := map[string]Entity{}
	clientEntity := func(c ClientSetting) Entity {
		capp, _ := ReadApp(c.App)
		ce := Entity{ID: key.Entity("service", "client/"+c.Ref), Kind: "service", Seen: seen,
			Status: StatusUnknown, StatusSet: c.StatusSet, Attrs: map[string]string{"app": capp, "proto": "tcp"}}
		if c.StatusSet {
			ce.Status = c.Status
			if _, ok := ParseTime(c.Since); ok {
				ce.Since = c.Since
			}
		}
		if c.Instance != 0 {
			ce.Attrs["instance"] = strconv.Itoa(c.Instance)
		}
		if c.Port >= 1 && c.Port <= 65535 {
			ce.Claims = endpointClaims(c.Host, c.Port)
			ce.Attrs["port"] = strconv.Itoa(c.Port)
		}
		return ce
	}
	for _, c := range clients {
		ce := clientEntity(c)
		ents[ce.ID] = ce
	}
	for _, a := range apps {
		app, _ := ReadApp(a.App)
		e := Entity{ID: key.Entity("service", "app/"+a.Ref), Kind: "service", Seen: seen,
			Status: StatusUnknown, StatusSet: a.StatusSet, Attrs: map[string]string{"app": app, "proto": "tcp"}}
		if a.StatusSet {
			e.Status = a.Status
			if _, ok := ParseTime(a.Since); ok {
				e.Since = a.Since
			}
		}
		if a.Instance != 0 {
			e.Attrs["instance"] = strconv.Itoa(a.Instance)
		}
		if host, port, ok := hostPort(a.BaseURL); ok {
			e.Claims = endpointClaims(host, port)
			e.Attrs["port"] = strconv.Itoa(port)
		}
		ents[e.ID] = e
		for _, c := range a.Clients {
			ce := clientEntity(c)
			if _, dup := ents[ce.ID]; !dup {
				ents[ce.ID] = ce
			}
			res.Edges = append(res.Edges, Edge{From: e.ID, Rel: "depends-on", To: ce.ID, Evidence: []Evidence{{
				Scope: ScopeApps, Confidence: "declared", Reason: ReasonDownloadClient, Need: "soft", Seen: seen}}})
		}
	}
	for _, e := range ents {
		res.Entities = append(res.Entities, e)
	}
	sort.Slice(res.Entities, func(i, j int) bool { return res.Entities[i].ID < res.Entities[j].ID })
	sort.Slice(res.Edges, func(i, j int) bool {
		a, b := res.Edges[i], res.Edges[j]
		if a.From != b.From {
			return a.From < b.From
		}
		return a.To < b.To
	})
	// One edge per (app, client): an app that names one client twice
	// (two categories) declares one dependency.
	out := res.Edges[:0]
	for i, e := range res.Edges {
		if i > 0 && e.From == res.Edges[i-1].From && e.To == res.Edges[i-1].To {
			continue
		}
		out = append(out, e)
	}
	res.Edges = out
	return res, nil
}

// hostPort reads the host and port of a configured base URL (the port
// defaulting by scheme).
func hostPort(raw string) (string, int, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", 0, false
	}
	host := u.Hostname()
	port := 0
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return "", 0, false
		}
		port = n
	} else if u.Scheme == "https" {
		port = 443
	} else if u.Scheme == "http" {
		port = 80
	}
	return host, port, port >= 1 && port <= 65535
}

// endpointClaims gives the claims a host and port support: the endpoint,
// and the host's own claim, each only when it normalises.
func endpointClaims(host string, port int) []Claim {
	var out []Claim
	hp := net.JoinHostPort(host, strconv.Itoa(port))
	if v, _, why := NormaliseClaim("endpoint", hp); why == "" {
		out = append(out, Claim{T: "endpoint", V: v})
	}
	for _, t := range []string{"ip", "fqdn", "hostname"} {
		if v, _, why := NormaliseClaim(t, host); why == "" {
			out = append(out, Claim{T: t, V: v})
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return claimLess(out[i], out[j]) })
	return out
}
