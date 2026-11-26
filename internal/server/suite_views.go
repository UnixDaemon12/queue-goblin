package server

import (
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/homelab"
	hviews "github.com/UnixDaemon12/queue-goblin/internal/suite/views"
)

// The homelab/1 views' input (internal/suite/views): built from a
// published snapshot and the configured addresses only, so serving the
// views adds no call to any app. Only fixed values and host:port claims
// leave here: never a title, path, key, indexer, tracker or free text.

// The configured endpoint kinds.
const (
	EndpointArr    = "arr"    // Sonarr, Radarr, Prowlarr
	EndpointClient = "client" // a download client Queue Goblin watches
	EndpointApp    = "app"    // a supporting app (Bazarr, Gluetun, ...)
)

// SuiteEndpoint is one configured app or client: its kind, its name (the
// flavor or kind, a vocabulary app value) and the host and port of its
// configured address. Nothing else of the address is kept.
type SuiteEndpoint struct {
	Kind, Name string
	Host       string
	Port       int
}

// SuiteEndpointOf keeps only the host and port of a configured address
// (the scheme's port when it names none): never its user info, path or
// query, which may hold a key.
func SuiteEndpointOf(kind, name, raw string) SuiteEndpoint {
	e := SuiteEndpoint{Kind: kind, Name: strings.ToLower(name)}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return e
	}
	port := 0
	switch p := u.Port(); {
	case p != "":
		port, _ = strconv.Atoi(p)
	case u.Scheme == "https":
		port = 443
	case u.Scheme == "http":
		port = 80
	}
	if port >= 1 && port <= 65535 {
		e.Host, e.Port = u.Hostname(), port
	}
	return e
}

// suiteStatus reads one of Queue Goblin's status words as a homelab/1
// status ("" and anything else unknown).
func suiteStatus(s string) homelab.Status {
	st, _ := homelab.ReadStatus(strings.ToLower(s))
	return st
}

// SuiteViewInput is the views' input for one published look. now decides
// whether the snapshot is stale (then the look counts as incomplete).
func SuiteViewInput(snap *Snapshot, conf []SuiteEndpoint, now time.Time) hviews.Input {
	in := hviews.Input{Read: map[string]bool{}}
	if snap == nil {
		in.Taken = now
		return in
	}
	in.Taken = snap.Taken
	up := map[string]*ServiceSummary{}
	for i := range snap.Services {
		up[strings.ToLower(snap.Services[i].Name)] = &snap.Services[i]
	}
	clientStatus := map[string]homelab.Status{}
	clientDown := map[string]bool{}
	clientStandby := map[string]bool{}
	if snap.Downloads != nil {
		for _, c := range snap.Downloads.Clients {
			k := strings.ToLower(c.Kind)
			clientStatus[k] = suiteStatus(c.Status)
			clientDown[k] = !c.Up
			clientStandby[k] = c.Standby
		}
	}
	appStatus := map[string]homelab.Status{}
	appDown := map[string]bool{}
	for _, a := range snap.Apps {
		k := strings.ToLower(string(a.Kind))
		appStatus[k] = suiteStatus(a.Status)
		appDown[k] = !a.Up
	}
	address := func(e SuiteEndpoint) string {
		if e.Host == "" {
			return ""
		}
		return "http://" + joinHostPort(e.Host, e.Port)
	}
	complete := !snap.Stale(now) && snap.Downloads != nil
	configured := map[string]bool{}
	for _, e := range conf {
		configured[e.Kind+"/"+e.Name] = true
	}
	for _, e := range conf {
		switch e.Kind {
		case EndpointArr:
			a := homelab.AppSetting{Ref: e.Name, App: e.Name, BaseURL: address(e)}
			if s := up[e.Name]; s != nil {
				a.StatusSet, a.Status = true, homelab.StatusFail
				if s.Up {
					a.Status = homelab.StatusOK
					in.Read[e.Name] = true
				}
			}
			if e.Name == "sonarr" || e.Name == "radarr" {
				if !in.Read[e.Name] || snap.Downloads == nil || snap.Downloads.HasUnreadEvidence(e.Name) {
					complete = false // its download clients were not read
				}
				a.Clients = clientsOf(snap, e.Name)
			}
			in.Apps = append(in.Apps, a)
		case EndpointApp:
			a := homelab.AppSetting{Ref: e.Name, App: e.Name, BaseURL: address(e)}
			if st, ok := appStatus[e.Name]; ok {
				a.Status, a.StatusSet = st, true
			}
			in.Apps = append(in.Apps, a)
		case EndpointClient:
			c := homelab.ClientSetting{Ref: e.Name, App: e.Name, Host: e.Host, Port: e.Port}
			if st, ok := clientStatus[e.Name]; ok {
				c.Status, c.StatusSet = st, true
			}
			in.Clients = append(in.Clients, c)
		}
	}
	in.Complete = complete
	in.Read["library"] = snap.Library != nil
	in.Problems = suiteProblems(snap, configured, clientDown, clientStandby, appDown)
	return in
}

// clientsOf lists the download clients an app sends to, by kind, from the
// folder hand-off rows (the app's own client settings): one per kind of
// the vocabulary. A kind the vocabulary does not list is not graphed.
func clientsOf(snap *Snapshot, app string) []homelab.ClientSetting {
	if snap.Downloads == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []homelab.ClientSetting
	for _, r := range snap.Downloads.Rows {
		k := strings.ToLower(r.Kind)
		if !strings.EqualFold(r.Service, app) || seen[k] {
			continue
		}
		if _, known := homelab.ReadApp(k); !known || k == "other" {
			continue
		}
		seen[k] = true
		out = append(out, homelab.ClientSetting{Ref: k, App: k})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// suiteProblems are the look's problems as fixed codes. Link problems to
// an indexer's or tracker's site are never carried (the events bundle
// never returns indexers); neither is any summary, hint or name.
func suiteProblems(snap *Snapshot, configured map[string]bool, clientDown, clientStandby, appDown map[string]bool) []hviews.Problem {
	var out []hviews.Problem
	sev := func(s links.Status) (homelab.Status, bool) {
		switch s {
		case links.Fail:
			return homelab.StatusFail, true
		case links.Warn:
			return homelab.StatusWarn, true
		}
		return 0, false
	}
	arr := func(name string) bool { return configured[EndpointArr+"/"+name] }
	for _, l := range snap.Links {
		severity, bad := sev(l.Status)
		if !bad || l.IndexerID != 0 {
			continue
		}
		from, to := strings.ToLower(l.From), strings.ToLower(l.To)
		auth := l.Kind == links.KindBadKey
		p := hviews.Problem{Type: "problem", Severity: severity}
		switch {
		case from == links.Self && arr(to):
			p.ID, p.Entity, p.App, p.CodeName = "probe:"+to, "app/"+to, to, hviews.CodeUnreachable
			if auth {
				p.CodeName = hviews.CodeBadKey
			}
		case to == "prowlarr" && arr(from) && arr("prowlarr"):
			p.ID, p.Owner, p.Entity, p.App, p.CodeName = "link:"+from+">prowlarr", from, "app/"+from, from, hviews.CodeToProwlarr
			if auth {
				p.CodeName = hviews.CodeProwlarrBadKey
			}
		case from == "prowlarr" && arr(to) && arr("prowlarr"):
			p.ID, p.Owner, p.Entity, p.App, p.CodeName = "link:prowlarr>"+to, "prowlarr", "app/prowlarr", "prowlarr", hviews.CodeAppSync
		case to == "download clients" && arr(from):
			p.ID, p.Owner, p.Entity, p.App, p.CodeName = "link:"+from+">clients", from, "app/"+from, from, hviews.CodeToClients
		default:
			continue
		}
		out = append(out, p)
	}
	for k, down := range clientDown {
		if !down || !configured[EndpointClient+"/"+k] {
			continue
		}
		s := homelab.StatusFail
		if clientStandby[k] {
			s = homelab.StatusWarn
		}
		out = append(out, hviews.Problem{ID: "client:" + k, Type: "problem", CodeName: hviews.CodeUnreachable, Severity: s, Entity: "client/" + k, App: k})
	}
	for k, down := range appDown {
		if down && configured[EndpointApp+"/"+k] {
			out = append(out, hviews.Problem{ID: "app:" + k, Type: "problem", CodeName: hviews.CodeUnreachable, Severity: homelab.StatusFail, Entity: "app/" + k, App: k})
		}
	}
	for svc, n := range snap.Stuck.PerService {
		svc = strings.ToLower(svc)
		if n > 0 && arr(svc) {
			out = append(out, hviews.Problem{ID: "stuck:" + svc, Owner: svc, Type: "problem", CodeName: hviews.CodeStuck, Severity: homelab.StatusWarn,
				Entity: "app/" + svc, App: svc, Items: uint64(n)})
		}
	}
	for _, f := range snap.Filling() {
		s := homelab.StatusWarn
		if f.Status == "fail" {
			s = homelab.StatusFail
		}
		out = append(out, hviews.Problem{ID: "fill:" + f.Key, Owner: "library", Type: "problem", CodeName: hviews.CodeFilling, Severity: s})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func joinHostPort(host string, port int) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]:" + strconv.Itoa(port)
	}
	return host + ":" + strconv.Itoa(port)
}
