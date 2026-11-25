package arr

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

// Connection is one of the app's Settings > Connect entries that tells a
// media server about new files. Only the fields below are kept. Setting
// values are decoded only for the names in keptFields, so the server's
// token or key (masked by the app anyway) and a chat service's webhook URL
// are never decoded.
type Connection struct {
	Name           string `json:"name"`
	Implementation string `json:"implementation"` // PlexServer, MediaBrowser (Jellyfin/Emby), ...
	Server         string `json:"server"`         // "plex", "jellyfin" (also Emby), or Trigger
	Host           string `json:"host,omitempty"`
	Port           int    `json:"port,omitempty"`
	TLS            bool   `json:"tls,omitempty"`
	UpdateLibrary  bool   `json:"updateLibrary"`
	OnImport       bool   `json:"onImport"` // a new file (On Import / On Import Complete)
	OnUpgrade      bool   `json:"onUpgrade"`
	OnRename       bool   `json:"onRename"`
	OnDelete       bool   `json:"onDelete"` // the item or one of its files deleted
	Tagged         bool   `json:"tagged"`   // limited to items with certain tags
}

// mediaServers are the Connect kinds that update a media server's library.
var mediaServers = map[string]string{"plexserver": "plex", "mediabrowser": "jellyfin"}

// Trigger is the Server of a webhook to a scan trigger: Autoscan and
// Autopulse take Sonarr's and Radarr's webhooks at /triggers/<name> and tell
// Plex, Jellyfin or Emby to scan just that folder.
const Trigger = "trigger"

// triggerHost reads a webhook URL: the host (without any user name or
// password) when its path is a scan trigger's, else "".
func triggerHost(raw string) (string, int, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || !strings.Contains(strings.ToLower(u.Path), "/triggers/") {
		return "", 0, false
	}
	port, _ := strconv.Atoi(u.Port())
	return u.Hostname(), port, true
}

// Connections lists the Connect entries that update a media server.
func (c *Client) Connections(ctx context.Context) ([]Connection, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var raw []struct {
		Name                string     `json:"name"`
		Implementation      string     `json:"implementation"`
		OnDownload          bool       `json:"onDownload"`
		OnImportComplete    bool       `json:"onImportComplete"`
		OnUpgrade           bool       `json:"onUpgrade"`
		OnRename            bool       `json:"onRename"`
		OnSeriesDelete      bool       `json:"onSeriesDelete"`
		OnEpisodeFileDelete bool       `json:"onEpisodeFileDelete"`
		OnMovieDelete       bool       `json:"onMovieDelete"`
		OnMovieFileDelete   bool       `json:"onMovieFileDelete"`
		Tags                []int      `json:"tags"`
		Fields              []rawField `json:"fields"`
	}
	if err := c.get(ctx, c.api("/notification"), nil, &raw); err != nil {
		return nil, err
	}
	var out []Connection
	for _, r := range raw {
		server, ok := mediaServers[strings.ToLower(r.Implementation)]
		var hookURL string
		if !ok && strings.EqualFold(r.Implementation, "Webhook") {
			// Only the URL is decoded, and only its host and path are kept;
			// the webhook's user name, password and headers are skipped.
			hookURL = field(r.Fields, "url")
			_, _, ok = triggerHost(hookURL)
			server = Trigger
		}
		if !ok {
			continue
		}
		cn := Connection{Name: clipName(r.Name), Implementation: r.Implementation, Server: server,
			OnImport: r.OnDownload || r.OnImportComplete, OnUpgrade: r.OnUpgrade, OnRename: r.OnRename,
			OnDelete: r.OnSeriesDelete || r.OnEpisodeFileDelete || r.OnMovieDelete || r.OnMovieFileDelete,
			Tagged:   len(r.Tags) > 0}
		if server == Trigger {
			// A webhook has no "update library" switch: sending it is the update.
			cn.Host, cn.Port, _ = triggerHost(hookURL)
			cn.Host = clipName(cn.Host)
			cn.UpdateLibrary = true
			out = append(out, cn)
			continue
		}
		for _, f := range r.Fields {
			switch f.Name {
			case "host":
				_ = json.Unmarshal(f.Value, &cn.Host)
			case "port":
				_ = json.Unmarshal(f.Value, &cn.Port)
			case "useSsl":
				_ = json.Unmarshal(f.Value, &cn.TLS)
			case "updateLibrary":
				_ = json.Unmarshal(f.Value, &cn.UpdateLibrary)
			}
		}
		cn.Host = clipName(cn.Host)
		out = append(out, cn)
	}
	return out, nil
}

func clipName(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 200 {
		return string(r[:200])
	}
	return s
}
