package server

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
)

// Observation turns a snapshot into what the journal tracks: everything
// that is not fine (warn, fail or unknown, by a stable key), and values
// worth watching for changes. Notes (info) are left out, so the journal
// records problems and changes, not every passing remark. Keys never contain
// counts or sizes, so a number moving does not look like a new problem.
func (s *Snapshot) Observation(now time.Time) journal.Observation {
	o := journal.Observation{States: map[string]journal.State{}, Values: map[string]journal.Value{}, Hold: s.held()}
	down := map[string]bool{}
	for _, x := range s.Services {
		if !x.Up {
			down[x.Name] = true
		}
	}
	put := func(key, status, text, href string) {
		if journal.Rank(status) <= journal.Rank(journal.Info) {
			return
		}
		if old, ok := o.States[key]; ok {
			// Two problems under one key (two Prowlarr apps that both sync
			// to Radarr, say): keep the worse status and both texts, worse
			// first, so neither is dropped without a word.
			if journal.Rank(old.Status) >= journal.Rank(status) {
				status, href, text = old.Status, old.Href, joinText(old.Text, text)
			} else {
				text = joinText(text, old.Text)
			}
		}
		o.States[key] = journal.State{Status: status, Text: text, Href: href}
	}
	for _, x := range s.Services {
		name := title(x.Name)
		if !x.Up {
			put("service:"+x.Name, "fail", name+" is not reachable from Queue Goblin.", "/links")
		} else if x.Version != "" {
			o.Values["version:"+x.Name] = journal.Value{Label: name + "'s version", Value: x.Version, Href: "/"}
		}
		if !x.CertNotAfter.IsZero() {
			switch d, expired := certLeft(x.CertNotAfter, now); {
			case expired:
				put("cert:"+x.Name, "fail", fmt.Sprintf("%s's certificate has expired.", name), "/")
			case d < 7:
				put("cert:"+x.Name, "fail", fmt.Sprintf("%s's certificate expires within a week.", name), "/")
			case d < 21:
				put("cert:"+x.Name, "warn", fmt.Sprintf("%s's certificate expires within three weeks.", name), "/")
			}
		}
	}
	for _, l := range s.Links {
		// A down app's own links only say it could not be read: its last
		// verdicts are held instead (see held). An indexer's link named
		// from Prowlarr rests on the apps' evidence too, so it is tracked
		// while Prowlarr is down, under the same key.
		if l.Kind == paths.FoldersKind || (down[l.From] && l.IndexerID == 0) {
			continue
		}
		put(linkKey(l), string(l.Status), fmt.Sprintf("%s → %s: %s", links.Display(l.From), links.Display(l.To), l.Summary), "/links")
	}
	for _, g := range s.Stuck.Groups {
		put("stuck:"+g.Code, string(g.Severity), g.Title+".", "/stuck")
	}
	if s.Indexers != nil {
		var names []string
		covered := trackedIndexers(s.Links)
		for _, r := range s.Indexers.Rows {
			names = append(names, r.Name)
			if covered[r.ID] {
				continue // its link is tracked instead
			}
			put("indexer:"+r.Name, string(r.Status), fmt.Sprintf("Indexer %s: %s", r.Name, strings.Join(r.Notes, "; ")), "/indexers")
		}
		o.Values["indexers"] = journal.Value{Label: "Prowlarr's indexers", Set: nonNil(names), Href: "/indexers"}
		// B3 (decision D14): no indexer is a counted failing item, so
		// History and the alerts say it too.
		if none, _ := indexersNone(s.Indexers); none {
			put(noIndexersKey, "fail", "Prowlarr has no indexers.", "/indexers")
		}
	}
	if lib := s.Library; lib != nil {
		roots := map[string][]string{}
		for _, st := range lib.Storage {
			key := st.Key
			if key == "" {
				key = "storage:" + st.Mount
			}
			put(key, st.Status, storageText(st), "/library")
			for _, f := range st.Folders {
				roots[f.Service] = append(roots[f.Service], f.Path)
				if !f.Accessible {
					put("rootfolder:"+f.Service+":"+f.Path, "fail", fmt.Sprintf("%s cannot reach its root folder %s.", title(f.Service), f.Path), "/library")
				}
			}
		}
		for svc, list := range roots {
			o.Values["rootfolders:"+svc] = journal.Value{Label: title(svc) + "'s root folders", Set: list, Href: "/library"}
		}
	}
	for _, w := range s.Filling() {
		text := fmt.Sprintf("%s fills up within two weeks at the current rate.", w.Mount)
		if w.Status == "fail" {
			text = fmt.Sprintf("%s fills up within three days at the current rate.", w.Mount)
		}
		put(w.Key, w.Status, text, "/library")
	}
	if rq := s.Requests; rq != nil {
		for _, f := range rq.Findings {
			if f.Key != "" {
				href := "/requests"
				if journey.ServerKey(f.Key) {
					href = "/library"
				}
				text := f.Summary
				if sv := rq.Server; sv != nil && journey.ServerKey(f.Key) && sv.Up {
					// Only the scan's own words, not the counts beside it,
					// which move with every import.
					text = sv.Name + " needs a look: " + strings.TrimSuffix(strings.SplitN(f.Summary, ". ", 2)[0], ".") + "."
					if sv.Scan.Result == "Failed" {
						text = sv.Name + " needs a look: its last library scan failed"
						if e := strings.TrimSuffix(strings.TrimSpace(sv.Scan.Error), "."); e != "" {
							text += ": " + e
						}
						text += "."
					}
				}
				put(f.Key, f.Status, text, href)
			}
		}
		if rq.Up && rq.Version != "" {
			o.Values["version:seerr"] = journal.Value{Label: "Seerr's version", Value: rq.Version, Href: "/requests"}
		}
		if sv := rq.Server; sv != nil && sv.Up {
			o.Values["version:"+strings.ToLower(sv.Name)] = journal.Value{Label: sv.Name + "'s version", Value: sv.Version, Href: "/library"}
			var libs []string
			for _, l := range sv.Libraries {
				libs = append(libs, l.Name)
			}
			o.Values[strings.ToLower(sv.Name)+":libraries"] = journal.Value{Label: sv.Name + "'s libraries", Set: nonNil(libs), Href: "/library"}
		}
	}
	if h := s.Hosts; h != nil {
		for _, src := range []struct {
			name string
			s    *hosts.Source
		}{{"Proxmox", h.Proxmox}, {"Docker", h.Docker}} {
			if src.s == nil {
				continue
			}
			status, text := "ok", "Queue Goblin can read "+src.name+"."
			if src.s.Error != "" {
				status, text = "warn", "Queue Goblin cannot read "+src.name+": "+src.s.Error+"."
			}
			put("hostsource:"+strings.ToLower(src.name), status, text, hostsHref)
		}
		// The socket proxy self-test is its own state, so a proxy that
		// opens up (or is fixed) shows in History. Refused is fine and
		// leaves no state; while it did not run it is held (see held).
		if d := h.Docker; d != nil && d.Error == "" && d.Proxy != nil {
			put(hosts.ProxyKey, d.Proxy.Status, d.Proxy.Summary, hostsHref)
		}
		for _, p := range h.Placements {
			put("host:"+p.Service+":"+p.Source, p.Status, kindName(p.Service)+": "+p.Summary, hostsHref)
		}
	}
	for _, a := range s.Apps {
		put("app:"+string(a.Kind), a.Status, a.Summary, "/apps")
		if a.Up && a.Version != "" {
			o.Values["version:"+string(a.Kind)] = journal.Value{Label: a.Name + "'s version", Value: a.Version, Href: "/apps"}
		}
	}
	// A backup that is not recent is a warning under backup:<service>. An
	// update waiting is never a journal key: a pre-release branch would
	// have one most days, and version changes are already values.
	if u := s.Updates; u != nil {
		for _, r := range u.Rows {
			if r.Backups.Status == "warn" {
				put("backup:"+r.Service, "warn", r.Backups.Text, "/apps#updates")
			}
		}
	}
	if su := s.Setup; su != nil {
		for _, c := range su.Checks {
			put(c.Key, c.Status, fmt.Sprintf("%s's %s: %s", title(c.App), c.Name, c.Why), "/config")
		}
	}
	if d := s.Downloads; d != nil {
		for _, c := range d.Clients {
			put("client:"+c.Kind, c.Status, c.Summary, "/downloads")
			if c.Up && c.Version != "" {
				o.Values["version:"+c.Kind] = journal.Value{Label: c.Name + "'s version", Value: c.Version, Href: "/downloads"}
			}
		}
		for _, r := range d.Rows {
			put("folder:"+r.Service+":"+r.Client, r.Status, r.Summary, "/downloads")
			if r.Remote != "" {
				o.Values["folder:"+r.Service+":"+r.Client] = journal.Value{
					Label: fmt.Sprintf("Where %s sees %s's downloads", title(r.Service), r.Client), Value: r.Local, Href: "/downloads"}
			}
		}
	}
	return o
}

// held says which keys this snapshot could not see, so the journal keeps
// their last confirmed state instead of reading them as fixed: everything
// an app that is down reports about itself (its links, download folders,
// root folders, local storage and forecasts, Seerr's folder check for it),
// stuck groups and shared volumes while Sonarr or Radarr is down, indexers
// while Prowlarr is, requests while Seerr is, and the media server's
// library check while it is down. An indexer's link (prowlarr → its site)
// rests on Sonarr's and Radarr's evidence as well as Prowlarr's, so while
// either is down one that is gone from this snapshot is held too.
// Otherwise every problem of an app that goes down would be "resolved",
// and alerted again when it comes back. A request that
// could not be followed (its app is down, say) or that has dropped out of
// the requests Seerr lists is held too, and so are an app's backups while
// its backup list cannot be read.
func (s *Snapshot) held() func(string) bool {
	var prefixes []string
	var requests func(string) bool
	arrDown := false
	for _, x := range s.Services {
		if x.Up {
			continue
		}
		svc := x.Name
		prefixes = append(prefixes, "link:"+svc+">", "folder:"+svc+":", "rootfolder:"+svc+":",
			"storage:"+svc+":", "forecast:"+svc+":", "seerr:folder:"+svc, "setup:"+svc+":")
		switch svc {
		case "prowlarr":
			prefixes = append(prefixes, "indexer:")
		case "sonarr", "radarr":
			arrDown = true
			prefixes = append(prefixes, "stuck:")
		}
	}
	// A backup list Queue Goblin could not read (or did not read, the app being
	// down) says nothing about the backups: their last state stands.
	if u := s.Updates; u != nil {
		for _, r := range u.Rows {
			if r.Backups.Status == "unknown" {
				prefixes = append(prefixes, "backup:"+r.Service)
			}
		}
	}
	if rq := s.Requests; rq != nil {
		if rq.Seerr && !rq.Up {
			prefixes = append(prefixes, "request:", "seerr:folder:")
		}
		if rq.Server != nil && !rq.Server.Up {
			prefixes = append(prefixes, "media:"+strings.ToLower(rq.Server.Name))
		}
		requests = rq.Holds
	}
	// A host source that cannot be read says nothing about the apps in it:
	// their placements are held, not resolved. So is Docker's socket proxy
	// self-test, which runs only once Docker has been read.
	var hostsDown []string
	proxyUnseen := false
	if h := s.Hosts; h != nil {
		if h.Proxmox != nil && h.Proxmox.Error != "" {
			hostsDown = append(hostsDown, ":"+hosts.SourceProxmox)
		}
		if h.Docker != nil && h.Docker.Error != "" {
			hostsDown = append(hostsDown, ":"+hosts.SourceDocker)
		}
		proxyUnseen = h.Docker != nil && (h.Docker.Error != "" || h.Docker.Proxy == nil)
	}
	if len(prefixes) == 0 && requests == nil && len(hostsDown) == 0 && !proxyUnseen {
		return nil
	}
	// Prowlarr's links in this snapshot, ok or not, are judged as usual.
	shown := map[string]bool{}
	for _, l := range s.Links {
		if l.From == "prowlarr" {
			shown[linkKey(l)] = true
		}
	}
	return func(key string) bool {
		if requests != nil && requests(key) {
			return true
		}
		if proxyUnseen && key == hosts.ProxyKey {
			return true
		}
		for _, suffix := range hostsDown {
			if strings.HasPrefix(key, "host:") && strings.HasSuffix(key, suffix) {
				return true
			}
		}
		for _, p := range prefixes {
			if strings.HasPrefix(key, p) {
				return true
			}
		}
		if arrDown && strings.HasPrefix(key, "link:prowlarr>") && !shown[key] {
			return true
		}
		// A shared volume's key names no app: hold it while either is down.
		if arrDown && (strings.HasPrefix(key, "storage:") || strings.HasPrefix(key, "forecast:")) {
			rest := key[strings.IndexByte(key, ':')+1:]
			return !strings.HasPrefix(rest, "sonarr:") && !strings.HasPrefix(rest, "radarr:")
		}
		return false
	}
}

// storageText names the volume without the free-space figure, which moves.
func storageText(st library.Storage) string {
	switch st.Status {
	case "fail":
		return fmt.Sprintf("%s is nearly full.", st.Mount)
	case "warn":
		return fmt.Sprintf("%s is running low on space.", st.Mount)
	}
	return fmt.Sprintf("%s: %s", st.Mount, st.Note)
}

// joinText puts two problem texts under one key together, once each.
func joinText(first, second string) string {
	if first == second || strings.Contains(first, second) {
		return first
	}
	return first + " " + second
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	sort.Strings(s)
	return s
}
