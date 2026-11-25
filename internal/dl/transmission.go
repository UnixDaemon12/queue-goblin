package dl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// --- Transmission ----------------------------------------------------------
//
// Transmission's RPC takes one POST per call, with HTTP Basic auth (one user,
// no read-only role). The first call is answered 409 with a session id that
// every later call must carry; it changes now and then, and each 409 hands
// out the new one. Queue Goblin uses the long-standing request form
// {"method","arguments","tag"}, which 3.x and 4.x both speak, and always
// names the fields it wants: Transmission's full settings include script
// paths, the blocklist URL and default trackers.

const trSessionHeader = "X-Transmission-Session-Id"

// The only fields Queue Goblin asks Transmission for.
var (
	trSessionFields = []string{"version", "rpc-version", "download-dir", "peer-port"}
	trTorrentFields = []string{"status", "error", "downloadDir", "labels", "percentDone", "leftUntilDone"}
)

// transmissionBase is the RPC's URL base for a URL path: Transmission's
// default (/transmission) when the URL has none, else the URL's own path
// (without a trailing /rpc). Calls go to the base plus /rpc, as Sonarr and
// Radarr do with their URL base setting.
func transmissionBase(p string) string {
	p = strings.TrimSuffix(strings.TrimRight(p, "/"), "/rpc")
	if p == "" {
		return "/transmission"
	}
	return p
}

// sessionID keeps a session id only if it looks like one: short, printable,
// no spaces. Anything else is dropped, and the next call fails with 409.
func sessionID(v string) string {
	if v == "" || len(v) > 256 || strings.IndexFunc(v, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
		return ""
	}
	return v
}

// tr makes one Transmission call, fetching a new session id when asked.
func (c *Client) tr(ctx context.Context, method string, args any, limit int64, out any) error {
	body, _ := json.Marshal(map[string]any{"method": method, "arguments": args, "tag": 1})
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; attempt < 3; attempt++ {
		var env struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		code, err := c.do(ctx, http.MethodPost, "/rpc", nil, bytes.NewReader(body), "application/json", limit, &env)
		switch code {
		case http.StatusConflict:
			continue // do kept the new session id
		case http.StatusUnauthorized:
			return fmt.Errorf("%s: the username or password was refused", Transmission.Title())
		case http.StatusForbidden:
			return fmt.Errorf("%s: it refused Queue Goblin's address (its rpc-whitelist)", Transmission.Title())
		case http.StatusMisdirectedRequest:
			return fmt.Errorf("%s: it refused the host name in the URL (add it to rpc-host-whitelist, or use its IP address)", Transmission.Title())
		}
		if err != nil {
			return err
		}
		if env.Result != "success" {
			return fmt.Errorf("%s: %s failed", Transmission.Title(), method)
		}
		if out != nil && json.Unmarshal(env.Arguments, out) != nil {
			return fmt.Errorf("%s: %s: answer is not the expected JSON", Transmission.Title(), method)
		}
		return nil
	}
	return fmt.Errorf("%s: it kept asking for a new session id", Transmission.Title())
}

// Transmission's torrent status codes, and its error code for a local
// error (disk, files). Tracker warnings and errors (1 and 2) are left out,
// as qBittorrent's and Deluge's tracker trouble is: the torrent itself is
// fine.
const (
	trStopped      = 0
	trDownloadWait = 3
	trDownloading  = 4
	trLocalError   = 3
)

func (c *Client) readTransmission(ctx context.Context) (Status, error) {
	st := Status{Kind: Transmission, Free: -1, Folders: map[string]string{}}
	var sess struct {
		Version     string `json:"version"`
		DownloadDir string `json:"download-dir"`
		PeerPort    int    `json:"peer-port"`
	}
	if err := c.tr(ctx, "session-get", map[string]any{"fields": trSessionFields}, maxBody, &sess); err != nil {
		return st, err
	}
	if sess.PeerPort > 0 && sess.PeerPort < 65536 {
		st.ListenPort = sess.PeerPort
	}
	// "4.1.4 (a6d907d9ea)": the build in brackets is not part of the version.
	if f := strings.Fields(sess.Version); len(f) > 0 {
		st.Version = f[0]
	}
	var stats struct {
		Speed int64 `json:"downloadSpeed"`
	}
	if err := c.tr(ctx, "session-stats", map[string]any{}, maxBody, &stats); err != nil {
		return st, err
	}
	st.Speed = stats.Speed
	var list struct {
		Torrents []struct {
			Status        int      `json:"status"`
			Error         int      `json:"error"`
			DownloadDir   string   `json:"downloadDir"`
			Labels        []string `json:"labels"`
			PercentDone   float64  `json:"percentDone"`
			LeftUntilDone int64    `json:"leftUntilDone"`
		} `json:"torrents"`
	}
	if err := c.tr(ctx, "torrent-get", map[string]any{"fields": trTorrentFields}, maxListBody, &list); err != nil {
		return st, err
	}
	// Where each label's torrents really go. Sonarr and Radarr label their
	// torrents with the category (Transmission 3 and later), so the
	// torrents say which folder the apps chose.
	seen := map[string]map[string]int{}
	unusable := map[string]bool{}
	for _, t := range list.Torrents {
		for _, l := range t.Labels {
			if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
				if !usableObservedFolder(t.DownloadDir) {
					unusable[l] = true
				}
				count(seen, l, t.DownloadDir)
			}
		}
		switch {
		case t.Error == trLocalError:
			st.Errored++
		case t.Status == trDownloadWait || t.Status == trDownloading || t.LeftUntilDone > 0 ||
			(t.Status == trStopped && t.PercentDone < 1):
			// Downloading, waiting to, or stopped before the end (a magnet
			// link still fetching its metadata has nothing left "until done").
			st.Queued++
		}
	}
	for l, folders := range seen {
		st.Folders[l] = mostUsed(folders)
		if len(folders) == 1 && !unusable[l] {
			st.recordKnownFolder(l, st.Folders[l])
		}
	}
	def := strings.TrimSpace(sess.DownloadDir)
	if !absolute(def) {
		st.Note = "Transmission did not say where it saves downloads."
		return st, nil
	}
	st.Default, st.CategorySubfolder = def, true
	var free struct {
		Size *int64 `json:"size-bytes"`
	}
	// A folder that does not exist yet is an error here, not a verdict:
	// free space stays unknown.
	if err := c.tr(ctx, "free-space", map[string]any{"path": def}, maxBody, &free); err == nil && free.Size != nil && *free.Size >= 0 {
		st.Free = *free.Size
	}
	return st, nil
}
