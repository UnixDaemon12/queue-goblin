package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/apps"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// hostsConfig is where Queue Goblin reads Proxmox and Docker, if at all.
type hostsConfig struct {
	pve    *hosts.ProxmoxClient
	docker *hosts.DockerClient
	maps   hosts.Maps
}

func (h hostsConfig) set() bool { return h.pve != nil || h.docker != nil }

// loadHosts reads the Proxmox and Docker settings. Neither is required.
func loadHosts(getenv func(string) string) (hostsConfig, error) {
	var hc hostsConfig
	if u := getenv("QUEUE_GOBLIN_PROXMOX_URL"); u != "" {
		id := strings.TrimSpace(getenv("QUEUE_GOBLIN_PROXMOX_TOKEN_ID"))
		sec, err := secret(getenv, "QUEUE_GOBLIN_PROXMOX_TOKEN")
		if err != nil {
			return hc, err
		}
		if id == "" || sec == "" {
			return hc, fmt.Errorf("QUEUE_GOBLIN_PROXMOX_URL needs QUEUE_GOBLIN_PROXMOX_TOKEN_ID and QUEUE_GOBLIN_PROXMOX_TOKEN_FILE")
		}
		hc.pve, err = hosts.NewProxmox(hosts.ProxmoxConfig{URL: u, TokenID: id, TokenSecret: hidden.New(sec),
			TLS: hosts.TLS{CAFile: getenv("QUEUE_GOBLIN_PROXMOX_CA_FILE"), Fingerprint: getenv("QUEUE_GOBLIN_PROXMOX_FINGERPRINT")}})
		if err != nil {
			return hc, fmt.Errorf("QUEUE_GOBLIN_PROXMOX_URL: %w", err)
		}
	}
	if u := getenv("QUEUE_GOBLIN_DOCKER_URL"); u != "" {
		var err error
		hc.docker, err = hosts.NewDocker(hosts.DockerConfig{Endpoint: u, Project: getenv("QUEUE_GOBLIN_DOCKER_PROJECT"),
			TLS: hosts.TLS{CAFile: getenv("QUEUE_GOBLIN_DOCKER_CA_FILE"), Fingerprint: getenv("QUEUE_GOBLIN_DOCKER_FINGERPRINT")}})
		if err != nil {
			return hc, fmt.Errorf("QUEUE_GOBLIN_DOCKER_URL: %w", err)
		}
	}
	var err error
	if hc.maps.Guests, err = hosts.ParseGuestMap(getenv("QUEUE_GOBLIN_PROXMOX_GUESTS")); err != nil {
		return hc, fmt.Errorf("QUEUE_GOBLIN_PROXMOX_GUESTS: %w", err)
	}
	if hc.maps.Containers, err = hosts.ParseContainerMap(getenv("QUEUE_GOBLIN_DOCKER_CONTAINERS")); err != nil {
		return hc, fmt.Errorf("QUEUE_GOBLIN_DOCKER_CONTAINERS: %w", err)
	}
	return hc, nil
}

// hostKinds are the apps whose settings name a URL, in the order shown.
var hostKinds = []struct{ kind, name, env string }{
	{"sonarr", "Sonarr", "SONARR"}, {"radarr", "Radarr", "RADARR"}, {"prowlarr", "Prowlarr", "PROWLARR"},
	{"sabnzbd", "SABnzbd", "SABNZBD"}, {"nzbget", "NZBGet", "NZBGET"}, {"qbittorrent", "qBittorrent", "QBITTORRENT"},
	{"transmission", "Transmission", "TRANSMISSION"}, {"deluge", "Deluge", "DELUGE"}, {"seerr", "Seerr", "SEERR"},
	{"plex", "Plex", "PLEX"}, {"jellyfin", "Jellyfin", "JELLYFIN"}, {"emby", "Emby", "EMBY"},
}

// hostServices lists every app Queue Goblin is set up to watch, with the host
// in its URL, for matching to a VM or container.
func hostServices(getenv func(string) string) []hosts.Service {
	var out []hosts.Service
	add := func(kind, name, raw string) {
		if raw == "" {
			return
		}
		host := ""
		if u, err := url.Parse(raw); err == nil {
			host = u.Hostname()
		}
		out = append(out, hosts.Service{Kind: kind, Name: name, Host: host})
	}
	for _, k := range hostKinds {
		add(k.kind, k.name, getenv("QUEUE_GOBLIN_"+k.env+"_URL"))
	}
	for _, k := range apps.Kinds {
		add(string(k), k.Title(), getenv("QUEUE_GOBLIN_"+strings.ToUpper(string(k))+"_URL"))
	}
	return out
}

// readHosts places every watched app; nil when neither source is set.
func readHosts(ctx context.Context, hc hostsConfig, services []hosts.Service) *hosts.Report {
	if !hc.set() {
		return nil
	}
	r := hosts.Collect(ctx, hc.pve, hc.docker, services, hc.maps)
	return &r
}

func runHosts(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue-goblin hosts", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin hosts [-json]")
		return 2
	}
	hc, err := loadHosts(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if !hc.set() {
		fmt.Fprintln(stderr, "queue-goblin: set QUEUE_GOBLIN_PROXMOX_URL or QUEUE_GOBLIN_DOCKER_URL (see docs/install.md)")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := readHosts(ctx, hc, hostServices(getenv))
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r); err != nil {
			return 1
		}
	} else {
		renderHosts(stdout, *r)
	}
	worst := 0
	for _, f := range r.Findings() {
		switch f.Status {
		case hosts.Fail:
			worst = 4
		case hosts.Warn, hosts.Unknown:
			worst = max(worst, 3)
		}
	}
	for _, src := range []*hosts.Source{r.Proxmox, r.Docker} {
		if src != nil && src.Error != "" {
			worst = max(worst, 3)
		}
	}
	return worst
}

func renderHosts(w io.Writer, r hosts.Report) {
	c := trace.Clean
	for _, src := range []struct {
		name string
		s    *hosts.Source
	}{{"Proxmox", r.Proxmox}, {"Docker", r.Docker}} {
		switch {
		case src.s == nil:
		case src.s.Error != "":
			fmt.Fprintf(w, "%s: cannot read it: %s\n", src.name, c(src.s.Error))
		default:
			fmt.Fprintf(w, "%s %s: %d seen\n", src.name, c(src.s.Version), src.s.Seen)
			if p := src.s.Proxy; p != nil && p.Status != hosts.OK {
				fmt.Fprintf(w, "%-5s %s\n", strings.ToUpper(p.Status), c(p.Summary))
			}
		}
	}
	if len(r.Placements) == 0 {
		fmt.Fprintln(w, "No VM or container matched an app. Name them after the app, or map them with QUEUE_GOBLIN_PROXMOX_GUESTS or QUEUE_GOBLIN_DOCKER_CONTAINERS.")
	}
	for _, p := range r.Placements {
		fmt.Fprintf(w, "%-5s %s\n", strings.ToUpper(p.Status), c(p.Summary))
	}
	for _, e := range r.Errors {
		fmt.Fprintln(w, "note:", c(e))
	}
}
