package server

import (
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/apps"
)

// SetupHint is an app Queue Goblin can watch but is not set up for, with where
// its key is and the settings that add it.
type SetupHint struct {
	ID       string // the Settings page's id for it, when it has one
	Name     string
	Where    string // where the app keeps its key; empty when it needs none
	Settings string
}

// dockerWhere is how to give Queue Goblin Docker, on the Settings page and in the
// setup hints: an exact-path socket proxy, never the socket itself.
const dockerWhere = "a socket proxy that allows only GET /containers/json and /version (see docs/install.md)"

type hintSpec struct {
	name, where, settings string
}

var coreHints = map[string]hintSpec{
	"sonarr":   {"Sonarr", "Settings → General → API Key", "QUEUE_GOBLIN_SONARR_URL, QUEUE_GOBLIN_SONARR_API_KEY_FILE"},
	"radarr":   {"Radarr", "Settings → General → API Key", "QUEUE_GOBLIN_RADARR_URL, QUEUE_GOBLIN_RADARR_API_KEY_FILE"},
	"prowlarr": {"Prowlarr", "Settings → General → API Key", "QUEUE_GOBLIN_PROWLARR_URL, QUEUE_GOBLIN_PROWLARR_API_KEY_FILE"},
}

var clientHints = []struct {
	kind string
	hintSpec
}{
	{"sabnzbd", hintSpec{"SABnzbd", "Config → General → API Key", "QUEUE_GOBLIN_SABNZBD_URL, QUEUE_GOBLIN_SABNZBD_API_KEY_FILE"}},
	{"nzbget", hintSpec{"NZBGet", "Settings → Security → restricted user", "QUEUE_GOBLIN_NZBGET_URL, _USER, _PASSWORD_FILE"}},
	{"qbittorrent", hintSpec{"qBittorrent", "Tools → Options → Web UI", "QUEUE_GOBLIN_QBITTORRENT_URL, _USER, _PASSWORD_FILE"}},
	{"transmission", hintSpec{"Transmission", "its RPC user and password", "QUEUE_GOBLIN_TRANSMISSION_URL, _USER, _PASSWORD_FILE"}},
	{"deluge", hintSpec{"Deluge", "its web UI password", "QUEUE_GOBLIN_DELUGE_URL, QUEUE_GOBLIN_DELUGE_PASSWORD_FILE"}},
}

var appWhere = map[apps.Kind]string{
	apps.Bazarr:    "Settings → General → API Key",
	apps.Lidarr:    "Settings → General → API Key",
	apps.Jackett:   "the API key on its dashboard",
	apps.Gluetun:   "a control-server role that only reads",
	apps.Autobrr:   "Settings → API Keys",
	apps.Tautulli:  "Settings → Web Interface → API key",
	apps.Unpackerr: "a key whose role only reads metrics",
	apps.Tdarr:     "Tools → API Keys",
	// Optional: no Maintainerr release checks it yet (through 3.32.0).
	apps.Maintainerr: "Settings → API key, optional",
}

// NotSetUp lists every app Queue Goblin can watch that this snapshot shows no
// sign of, so the Apps page can say how to add it.
func (s *Snapshot) NotSetUp() []SetupHint {
	if s == nil {
		return nil
	}
	var out []SetupHint
	have := map[string]bool{}
	for _, x := range s.Services {
		have[strings.ToLower(x.Name)] = true
	}
	for _, k := range []string{"sonarr", "radarr", "prowlarr"} {
		if !have[k] {
			h := coreHints[k]
			out = append(out, SetupHint{k, h.name, h.where, h.settings})
		}
	}
	clients := map[string]bool{}
	if s.Downloads != nil {
		for _, c := range s.Downloads.Clients {
			clients[strings.ToLower(c.Kind)] = true
		}
	}
	for _, c := range clientHints {
		if !clients[c.kind] {
			out = append(out, SetupHint{c.kind, c.name, c.where, c.settings})
		}
	}
	if s.Requests == nil || !s.Requests.Seerr {
		out = append(out, SetupHint{"seerr", "Seerr", "Settings → General → API Key", "QUEUE_GOBLIN_SEERR_URL, QUEUE_GOBLIN_SEERR_API_KEY_FILE"})
	}
	if s.Requests == nil || s.Requests.Server == nil {
		out = append(out, SetupHint{"plex", "Plex, Jellyfin or Emby", "Plex: the X-Plex-Token; Jellyfin or Emby: API Keys", "QUEUE_GOBLIN_PLEX_URL, QUEUE_GOBLIN_PLEX_TOKEN_FILE (or _JELLYFIN_, _EMBY_)"})
	}
	seen := map[apps.Kind]bool{}
	for _, a := range s.Apps {
		seen[a.Kind] = true
	}
	for _, k := range apps.Kinds {
		if seen[k] {
			continue
		}
		up := strings.ToUpper(string(k))
		settings := "QUEUE_GOBLIN_" + up + "_URL"
		if k.NeedsKey() || k == apps.Tdarr || k == apps.Maintainerr {
			settings += ", QUEUE_GOBLIN_" + up + "_API_KEY_FILE"
		}
		out = append(out, SetupHint{string(k), k.Title(), appWhere[k], settings})
	}
	if s.Hosts == nil || s.Hosts.Proxmox == nil {
		out = append(out, SetupHint{"proxmox", "Proxmox", "a token with the PVEAuditor role", "QUEUE_GOBLIN_PROXMOX_URL, _TOKEN_ID, _TOKEN_FILE, _FINGERPRINT"})
	}
	if s.Hosts == nil || s.Hosts.Docker == nil {
		out = append(out, SetupHint{"docker", "Docker", dockerWhere, "QUEUE_GOBLIN_DOCKER_URL"})
	}
	return out
}
