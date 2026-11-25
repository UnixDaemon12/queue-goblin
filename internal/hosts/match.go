package hosts

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Service is one app Queue Goblin watches.
type Service struct {
	Kind string // "sonarr", "qbittorrent", "seerr": the key in maps, placements and findings
	Name string // what people see: "Sonarr"
	Host string // the host part of its URL; it picks between equal candidates
}

func (s Service) title() string {
	if s.Name != "" {
		return s.Name
	}
	return s.Kind
}

// aliases are the other names an app goes by, in container and image
// names. Any kind not listed goes by its own name only.
var aliases = map[string][]string{
	"plex":        {"plex", "pms", "pms-docker", "plexmediaserver"},
	"seerr":       {"seerr", "overseerr", "jellyseerr"},
	"qbittorrent": {"qbittorrent", "qbittorrent-nox", "qbittorrentvpn"},
	"sabnzbd":     {"sabnzbd", "sabnzbdvpn"},
	"deluge":      {"deluge", "delugevpn"},
	"emby":        {"emby", "embyserver"},
}

// sidecars are words that mark a helper next to an app, not the app:
// "sonarr-exporter", "radarr-db", "plex-meta-manager". A name with one of
// them matches nothing on its words alone.
var sidecars = map[string]bool{"exporter": true, "exportarr": true, "metrics": true, "db": true, "database": true,
	"postgres": true, "postgresql": true, "mariadb": true, "mysql": true, "redis": true, "valkey": true,
	"backup": true, "proxy": true, "cache": true, "meta": true, "manager": true}

func aliasesOf(kind string) []string {
	if a, ok := aliases[kind]; ok {
		return a
	}
	return []string{kind}
}

// Match places each service in a guest and a container. A nil cluster or
// engine was not read; that source is skipped. The rules, strongest first:
//
//   - an explicit map ("none" says the app is not there);
//   - containers: the compose service label is the app, then the image is
//     the app (linuxserver/sonarr, ghcr.io/hotio/sonarr), then the name is
//     the app ("sonarr", "sonarr-1"), then both the name and the image have
//     the app as a word ("media_sonarr" running "my-sonarr-build") and
//     neither looks like a helper (exporter, db, …);
//   - guests: the name is the app or a tag is the app, then the name has the
//     app as a word.
//
// Only the strongest rule that matches counts. If it matches several, the
// one named like the service's host wins; if that does not settle it, the
// placement is unknown rather than a guess. No match is no placement.
func Match(services []Service, cluster *Cluster, engine *Engine, m Maps) []Placement {
	out := []Placement{}
	for _, s := range services {
		s.Kind = strings.ToLower(strings.TrimSpace(s.Kind))
		if s.Kind == "" {
			continue
		}
		if cluster != nil {
			if p, ok := placeGuest(s, cluster.Guests, m.Guests); ok {
				out = append(out, p)
			}
		}
		if engine != nil {
			if p, ok := placeContainer(s, engine.Containers, m.Containers); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

// candidate is one guest or container that matches a service.
type candidate struct {
	i     int      // its index in the list
	tier  int      // how strong the match is; higher wins
	how   string   // "compose", "image", "name" or "tag"
	names []string // names the service's host may equal
	label string   // how it is named when several match
}

func placeGuest(s Service, guests []Guest, explicit map[string]string) (Placement, bool) {
	if v, ok := explicit[s.Kind]; ok {
		v = clean(v, 64)
		if v == None {
			return Placement{}, false
		}
		for _, g := range guests {
			if strconv.Itoa(g.VMID) == v {
				return guestPlacement(s, g, "map"), true
			}
		}
		return Placement{Service: s.Kind, Source: SourceProxmox, ID: v, Match: "map", Status: Unknown,
			Summary: fmt.Sprintf("%s is mapped to guest %s, which Proxmox does not list.", s.title(), v)}, true
	}
	var cands []candidate
	for i, g := range guests {
		tier, how := guestTier(g, aliasesOf(s.Kind))
		if tier > 0 {
			cands = append(cands, candidate{i: i, tier: tier, how: how, names: []string{g.Name}, label: g.label()})
		}
	}
	best := choose(cands, s.Host)
	switch len(best) {
	case 0:
		return Placement{}, false
	case 1:
		return guestPlacement(s, guests[best[0].i], best[0].how), true
	}
	return several(s, SourceProxmox, "guests", best), true
}

func guestTier(g Guest, names []string) (int, string) {
	tier, how := 0, ""
	for _, a := range names {
		switch {
		case sameWords(g.Name, a):
			return 2, "name"
		case hasTag(g.Tags, a):
			tier, how = 2, "tag"
		case tier < 1 && hasWords(g.Name, a) && !sidecar(g.Name):
			tier, how = 1, "name"
		}
	}
	return tier, how
}

func placeContainer(s Service, containers []Container, explicit map[string]string) (Placement, bool) {
	if v, ok := explicit[s.Kind]; ok {
		v = clean(v, 64)
		if v == None {
			return Placement{}, false
		}
		for _, c := range containers {
			if strings.EqualFold(c.Name, v) || (len(v) >= 12 && strings.EqualFold(c.ID, v[:12])) {
				return containerPlacement(s, c, "map"), true
			}
		}
		return Placement{Service: s.Kind, Source: SourceDocker, Name: v, Match: "map", Status: Unknown,
			Summary: fmt.Sprintf("%s is mapped to container %s, which Docker does not list.", s.title(), v)}, true
	}
	var cands []candidate
	for i, c := range containers {
		tier, how := containerTier(c, aliasesOf(s.Kind))
		if tier > 0 {
			cands = append(cands, candidate{i: i, tier: tier, how: how, names: []string{c.Name, c.Service}, label: c.Name})
		}
	}
	best := choose(cands, s.Host)
	switch len(best) {
	case 0:
		return Placement{}, false
	case 1:
		return containerPlacement(s, containers[best[0].i], best[0].how), true
	}
	return several(s, SourceDocker, "containers", best), true
}

func containerTier(c Container, names []string) (int, string) {
	image := imageName(c.Image)
	tier, how := 0, ""
	set := func(t int, h string) {
		if t > tier {
			tier, how = t, h
		}
	}
	for _, a := range names {
		if c.Service != "" && sameWords(c.Service, a) {
			set(4, "compose")
		}
		if image == a || image == "arch-"+a { // binhex/arch-sonarr
			set(3, "image")
		}
		if sameWords(c.Name, a) {
			set(2, "name")
		}
		if hasWords(c.Name, a) && hasWords(image, a) && !sidecar(c.Name) && !sidecar(image) {
			set(1, "name")
		}
	}
	return tier, how
}

// choose keeps the strongest candidates. When several tie, the ones named
// like the service's host are kept, if any are.
func choose(cands []candidate, host string) []candidate {
	var best []candidate
	top := 0
	for _, c := range cands {
		switch {
		case c.tier > top:
			top, best = c.tier, []candidate{c}
		case c.tier == top:
			best = append(best, c)
		}
	}
	if len(best) < 2 {
		return best
	}
	full, first := hostNames(host)
	if full == "" {
		return best
	}
	var byHost []candidate
	for _, c := range best {
		for _, n := range c.names {
			if n != "" && (strings.EqualFold(n, full) || strings.EqualFold(n, first)) {
				byHost = append(byHost, c)
				break
			}
		}
	}
	if len(byHost) > 0 {
		return byHost
	}
	return best
}

func several(s Service, source, noun string, cands []candidate) Placement {
	labels := make([]string, 0, len(cands))
	for _, c := range cands {
		labels = append(labels, c.label)
	}
	sort.Strings(labels)
	if len(labels) > 5 {
		labels = append(labels[:5], "…")
	}
	return Placement{Service: s.Kind, Source: source, Match: "several", Status: Unknown,
		Summary: fmt.Sprintf("%s matches several %s: %s.", s.title(), noun, strings.Join(labels, ", "))}
}

// hostNames returns a URL host and its first label ("sonarr.lan",
// "sonarr"), or nothing for an address or localhost.
func hostNames(host string) (string, string) {
	h := strings.ToLower(strings.TrimSpace(host))
	if hp, _, err := net.SplitHostPort(h); err == nil {
		h = hp
	}
	h = strings.TrimSuffix(strings.Trim(h, "[]"), ".")
	if h == "" || h == "localhost" || net.ParseIP(h) != nil {
		return "", ""
	}
	first, _, _ := strings.Cut(h, ".")
	return h, first
}

// imageName is an image's last path segment without tag or digest:
// "ghcr.io/hotio/sonarr:release" is "sonarr".
func imageName(image string) string {
	s := strings.ToLower(strings.TrimSpace(image))
	if strings.HasPrefix(s, "sha256:") {
		return ""
	}
	s, _, _ = strings.Cut(s, "@")
	s = s[strings.LastIndex(s, "/")+1:]
	s, _, _ = strings.Cut(s, ":")
	return s
}

// words splits a name on everything that is not a letter: "media_sonarr-1"
// is media, sonarr.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) })
}

func sameWords(a, b string) bool {
	wa, wb := words(a), words(b)
	return len(wa) > 0 && strings.Join(wa, " ") == strings.Join(wb, " ")
}

// hasWords reports whether the words of b appear, in a row, in a.
func hasWords(a, b string) bool {
	wa, wb := words(a), words(b)
	if len(wb) == 0 {
		return false
	}
	for i := 0; i+len(wb) <= len(wa); i++ {
		if strings.Join(wa[i:i+len(wb)], " ") == strings.Join(wb, " ") {
			return true
		}
	}
	return false
}

func sidecar(s string) bool {
	for _, w := range words(s) {
		if sidecars[w] {
			return true
		}
	}
	return false
}

func hasTag(tags []string, name string) bool {
	for _, t := range tags {
		if t == name {
			return true
		}
	}
	return false
}
