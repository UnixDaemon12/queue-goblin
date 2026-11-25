package apps

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Gluetun: GET /v1/vpn/status and GET /v1/portforward (/v1/openvpn/
// portforwarded before 3.40), with an API key whose role allows just those
// two routes. Never /v1/vpn/settings (the VPN account's credentials),
// /v1/publicip/ip (the public address and where it is) or any PUT (they
// stop and start the VPN).
func (c *Client) gluetun(ctx context.Context, s *Status) error {
	var vpn struct {
		Status string `json:"status"`
	}
	if err := c.w.get(ctx, "/v1/vpn/status", nil, &vpn); err != nil {
		return err
	}
	state := clip(strings.ToLower(vpn.Status), 40)
	if state == "" {
		state = "unknown"
	}
	s.Facts = append(s.Facts, Fact{"VPN", state})
	if state != "running" {
		s.note(Fail, fmt.Sprintf("Gluetun's VPN is %s, so whatever runs through it, such as a torrent client, has no connection.", state))
	}
	var pf struct {
		Port int `json:"port"`
	}
	err := c.w.get(ctx, "/v1/portforward", nil, &pf)
	if statusCode(err) == http.StatusNotFound {
		err = c.w.get(ctx, "/v1/openvpn/portforwarded", nil, &pf)
	}
	switch code := statusCode(err); {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		s.portUnknown = true
		s.note(Info, "Queue Goblin's key cannot read the forwarded port: add \"GET /v1/portforward\" to its role.")
	case err != nil:
		s.portUnknown = true
		s.note(Info, "Queue Goblin could not read the forwarded port: "+strings.TrimPrefix(redact.Error(err), s.Name+": ")+".")
	case pf.Port > 0 && pf.Port < 65536:
		s.ForwardedPort = pf.Port
		s.Facts = append(s.Facts, Fact{"Forwarded port", strconv.Itoa(pf.Port)})
	default:
		s.Facts = append(s.Facts, Fact{"Forwarded port", "none"})
	}
	return nil
}

// Peer is a torrent client as Queue Goblin read it, for the Gluetun check.
type Peer struct {
	Kind       string // "qbittorrent", "transmission", "deluge"
	Name       string
	Up         bool
	Standby    bool
	Port       int  // the port it listens on for peers; 0 when unknown
	Firewalled bool // the client says peers cannot reach it
}

// CheckVPN compares Gluetun's forwarded port with each torrent client's
// listening port. Queue Goblin cannot see which client runs behind Gluetun (its
// address says nothing when everything is reached through one host), so
// behind names it (QUEUE_GOBLIN_GLUETUN_CLIENT): then only that client is
// checked, and a different port is a problem. With none named, a client on
// another port is only a note, since it may not use the VPN at all. When
// Gluetun's forwarded port could not be read, nothing is compared.
func CheckVPN(statuses []Status, peers []Peer, behind string) {
	for i := range statuses {
		s := &statuses[i]
		if s.Kind != Gluetun || !s.Up || s.portUnknown {
			continue
		}
		for _, p := range peers {
			named := strings.EqualFold(behind, p.Kind)
			if !p.Up || p.Standby || (behind != "" && !named) {
				continue
			}
			fwd := s.ForwardedPort
			switch {
			case fwd == 0:
				if named && p.Firewalled {
					s.note(Info, fmt.Sprintf("%s reports it is firewalled and Gluetun forwards no port, so peers cannot connect to it; it still downloads, more slowly.", p.Name))
				}
			case p.Port == fwd:
				s.Facts = append(s.Facts, Fact{p.Name, fmt.Sprintf("listens on port %d", fwd)})
			case p.Port > 0 && named:
				s.note(Warn, fmt.Sprintf("Gluetun forwards port %d, but %s listens on %d, so peers cannot reach it: set %s's listening port to %d.", fwd, p.Name, p.Port, p.Name, fwd))
			case p.Port > 0:
				s.note(Info, fmt.Sprintf("%s listens on port %d, not Gluetun's forwarded port %d. If it runs behind Gluetun, peers cannot reach it; set QUEUE_GOBLIN_GLUETUN_CLIENT to %s to have Queue Goblin treat this as a problem.", p.Name, p.Port, fwd, p.Kind))
			case p.Firewalled && named:
				s.note(Warn, fmt.Sprintf("%s reports it is firewalled although Gluetun forwards port %d: set its listening port to %d.", p.Name, fwd, fwd))
			case p.Firewalled:
				s.note(Info, fmt.Sprintf("%s reports it is firewalled. If it runs behind Gluetun, set its listening port to Gluetun's forwarded port %d.", p.Name, fwd))
			case named:
				// A port Queue Goblin could not read. qBittorrent never reports
				// one: only its full settings, which hold passwords, do.
				s.note(Info, fmt.Sprintf("Queue Goblin cannot read %s's listening port, so it cannot check it against Gluetun's forwarded port %d.", p.Name, fwd))
			}
		}
		s.summarise()
	}
}

// Jackett: the torznab "indexers" list of its configured indexers
// (/api/v2.0/indexers/all/results/torznab/api?t=indexers&configured=true).
// Only each indexer's id, title and type are decoded. (Jackett's
// status:failing filter does not answer this list, so Queue Goblin cannot tell
// which indexers fail.) Its key goes in the query, the
// only place Jackett reads it. Never the admin API under /api/v2.0/server or
// /api/v2.0/indexers/<id>/config (tracker logins and cookies), and never a
// search.
func (c *Client) jackett(ctx context.Context, s *Status) error {
	configured, err := c.jackettList(ctx, "all")
	if err != nil {
		return err
	}
	s.indexes = map[string]bool{}
	for _, ix := range configured {
		s.indexes[strings.ToLower(ix.ID)] = true
	}
	s.Facts = append(s.Facts, Fact{"Indexers set up", strconv.Itoa(len(configured))})
	if len(configured) == 0 {
		s.note(Info, "Jackett has no indexers set up.")
	}
	return nil
}

type jackettIndexer struct {
	ID    string `xml:"id,attr"`
	Title string `xml:"title"`
	Type  string `xml:"type"`
}

func (c *Client) jackettList(ctx context.Context, filter string) ([]jackettIndexer, error) {
	// Only the "all" list is read, so every path is a fixed one
	// (the tested read list holds each).
	if filter != "all" {
		return nil, fmt.Errorf("%s: Queue Goblin reads only the list of all indexers", Jackett.Title())
	}
	var raw string
	p := "/api/v2.0/indexers/" + filter + "/results/torznab/api"
	if err := c.w.get(ctx, p, url.Values{"t": {"indexers"}, "configured": {"true"}}, &raw); err != nil {
		return nil, err
	}
	var doc struct {
		XMLName  xml.Name         `xml:"indexers"`
		Indexers []jackettIndexer `xml:"indexer"`
	}
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		var e struct {
			XMLName     xml.Name `xml:"error"`
			Description string   `xml:"description,attr"`
		}
		if xml.Unmarshal([]byte(raw), &e) == nil {
			return nil, fmt.Errorf("%s: %s", Jackett.Title(), clip(e.Description, 200))
		}
		return nil, fmt.Errorf("%s: the indexer list is not the expected XML", Jackett.Title())
	}
	return doc.Indexers, nil
}

// IndexerRef is one of Sonarr's or Radarr's indexers, for the Jackett check.
type IndexerRef struct {
	App     string // "Sonarr", "Radarr"
	Name    string
	BaseURL string
	Enabled bool
}

// jackettID reads the Jackett indexer id out of a torznab URL
// (.../api/v2.0/indexers/<id>/results/torznab/), or "".
func jackettID(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+3 < len(parts); i++ {
		if strings.EqualFold(parts[i], "indexers") && strings.EqualFold(parts[i+2], "results") && strings.EqualFold(parts[i+3], "torznab") &&
			i > 0 && strings.EqualFold(parts[i-1], "v2.0") {
			return strings.ToLower(parts[i+1])
		}
	}
	return ""
}

// CheckJackett compares Sonarr's and Radarr's indexers that point at
// Jackett with what Jackett has set up. known is false when the apps'
// indexers could not be read, and then nothing is said. Only indexers at
// the configured Jackett's host and port are judged; one at another
// address may be another Jackett, or this one under another name, so an
// indexer missing there is only a note.
func CheckJackett(statuses []Status, refs []IndexerRef, known bool) {
	if !known {
		return
	}
	for i := range statuses {
		s := &statuses[i]
		if s.Kind != Jackett || !s.Up || s.indexes == nil {
			continue
		}
		used := map[string]int{}
		var gone, elsewhere []string
		for _, r := range refs {
			id := jackettID(r.BaseURL)
			if id == "" {
				continue
			}
			u, _ := url.Parse(strings.TrimSpace(r.BaseURL))
			at := hostPort(u)
			here := at != "" && at == s.jackettAt
			// "all" and filters such as "tag:hd" are Jackett's own sets.
			present := id == "all" || strings.Contains(id, ":") || s.indexes[id]
			if here || present {
				used[r.App]++
			}
			if present || !r.Enabled {
				continue
			}
			what := fmt.Sprintf("%s's %q (Jackett indexer %s)", r.App, clip(r.Name, 60), clip(id, 60))
			if here {
				gone = append(gone, what)
			} else {
				elsewhere = append(elsewhere, fmt.Sprintf("%s's %q (Jackett indexer %s at %s)", r.App, clip(r.Name, 60), clip(id, 60), clip(at, 100)))
			}
		}
		var users []string
		for app, n := range used {
			users = append(users, fmt.Sprintf("%s (%d)", app, n))
		}
		sort.Strings(users)
		if len(users) > 0 {
			s.Facts = append(s.Facts, Fact{"Used by", strings.Join(users, ", ")})
		}
		if len(gone) > 0 {
			sort.Strings(gone)
			what := "1 indexer points at a Jackett indexer that is no longer set up, so its searches fail"
			if len(gone) > 1 {
				what = fmt.Sprintf("%d indexers point at Jackett indexers that are no longer set up, so their searches fail", len(gone))
			}
			s.note(Warn, what+": "+strings.Join(gone, "; ")+".")
		}
		if len(elsewhere) > 0 {
			sort.Strings(elsewhere)
			what, its := "1 indexer uses a Jackett indexer that this Jackett does not have, at another address", "its"
			if len(elsewhere) > 1 {
				what, its = fmt.Sprintf("%d indexers use Jackett indexers that this Jackett does not have, at another address", len(elsewhere)), "their"
			}
			s.note(Info, fmt.Sprintf("%s: %s. If that address is this Jackett, %s searches fail.", what, strings.Join(elsewhere, "; "), its))
		}
		s.summarise()
	}
}
