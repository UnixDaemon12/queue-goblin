package dl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// --- Deluge ----------------------------------------------------------------
//
// Queue Goblin reads Deluge through its web UI's JSON-RPC (/json), as Sonarr and
// Radarr do. auth.login takes only a password and sets a session cookie;
// every web session is an administrator. Queue Goblin makes only the calls below,
// with fixed parameters. It never connects the web UI to a daemon, and never
// calls the ones that return secrets or the network's address: the full
// settings (proxy password), the external address, the host list or the
// UI-update call (both carry addresses), magnet links.

// The torrent keys Queue Goblin asks Deluge for; "label" is there only when the
// Label plugin is on, which Sonarr and Radarr need for their categories.
var delugeKeys = []string{"state", "progress", "download_payload_rate", "label", "save_path", "move_completed_path", "move_on_completed"}

// The only settings Queue Goblin reads, one at a time.
var delugeSettings = []string{"download_location", "move_completed", "move_completed_path"}

// Deluge's error code for a call without a valid session.
const delugeNotAuthenticated = 1

var errDelugeSession = fmt.Errorf("%s: not signed in", Deluge.Title())

// delugeCall makes one call; it returns errDelugeSession when the session
// is missing or has expired.
func (c *Client) delugeCall(ctx context.Context, method string, params []any, limit int64, out any) error {
	body, _ := json.Marshal(map[string]any{"method": method, "params": params, "id": 1})
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if _, err := c.do(ctx, http.MethodPost, "/json", nil, bytes.NewReader(body), "application/json", limit, &env); err != nil {
		return err
	}
	if env.Error != nil {
		if env.Error.Code == delugeNotAuthenticated {
			return errDelugeSession
		}
		return fmt.Errorf("%s: %s failed", Deluge.Title(), method)
	}
	if out != nil && json.Unmarshal(env.Result, out) != nil {
		return fmt.Errorf("%s: %s: answer is not the expected JSON", Deluge.Title(), method)
	}
	return nil
}

// deluge makes one call, signing in first and again once if the session
// has expired.
func (c *Client) deluge(ctx context.Context, method string, params []any, limit int64, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if !c.loggedIn {
			var ok bool
			if err := c.delugeCall(ctx, "auth.login", []any{*c.pass}, 4096, &ok); err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%s: the password was refused", Deluge.Title())
			}
			c.loggedIn = true
		}
		err := c.delugeCall(ctx, method, params, limit, out)
		if errors.Is(err, errDelugeSession) && attempt == 0 {
			c.loggedIn = false
			continue
		}
		return err
	}
	return errDelugeSession
}

func (c *Client) readDeluge(ctx context.Context) (Status, error) {
	st := Status{Kind: Deluge, Free: -1, Folders: map[string]string{}}
	var connected bool
	if err := c.deluge(ctx, "web.connected", []any{}, 4096, &connected); err != nil {
		return st, err
	}
	if !connected {
		return st, fmt.Errorf("%s: Deluge's web UI is not connected to its daemon (connect it in the web UI's Connection Manager)", Deluge.Title())
	}
	if err := c.deluge(ctx, "daemon.get_version", []any{}, 4096, &st.Version); err != nil {
		return st, err
	}
	// The port the daemon listens on for peers (a number, nothing else).
	var port int
	if err := c.deluge(ctx, "core.get_listen_port", []any{}, 4096, &port); err == nil && port > 0 && port < 65536 {
		st.ListenPort = port
	}
	var torrents map[string]struct {
		State        string  `json:"state"`
		Progress     float64 `json:"progress"`
		Rate         float64 `json:"download_payload_rate"`
		Label        string  `json:"label"`
		SavePath     string  `json:"save_path"`
		MovePath     string  `json:"move_completed_path"`
		MoveFinished bool    `json:"move_on_completed"`
	}
	if err := c.deluge(ctx, "core.get_torrents_status", []any{map[string]any{}, delugeKeys}, maxListBody, &torrents); err != nil {
		return st, err
	}
	// Where each label's finished torrents go: the folder they move to when
	// they finish, or else the folder they download to. A label's own
	// move-completed folder (a Label plugin option) shows only this way.
	seen := map[string]map[string]int{}
	var speed float64
	for _, t := range torrents {
		speed += t.Rate
		if l := strings.ToLower(strings.TrimSpace(t.Label)); l != "" {
			folder := t.SavePath
			if t.MoveFinished && absolute(strings.TrimSpace(t.MovePath)) {
				folder = t.MovePath
			}
			count(seen, l, folder)
		}
		switch {
		case t.State == "Error":
			st.Errored++
		case t.Progress < 100:
			st.Queued++
		}
	}
	st.Speed = int64(speed)
	for l, folders := range seen {
		st.Folders[l] = mostUsed(folders)
	}
	conf := map[string]json.RawMessage{}
	for _, key := range delugeSettings {
		var v json.RawMessage
		if err := c.deluge(ctx, "core.get_config_value", []any{key}, 4096, &v); err != nil {
			return st, nil // status is still useful without folders
		}
		conf[key] = v
	}
	var location, movePath string
	var move bool
	_ = json.Unmarshal(conf["download_location"], &location)
	_ = json.Unmarshal(conf["move_completed"], &move)
	_ = json.Unmarshal(conf["move_completed_path"], &movePath)
	def := strings.TrimSpace(location)
	if move && absolute(strings.TrimSpace(movePath)) {
		def = strings.TrimSpace(movePath)
	}
	if !absolute(def) {
		st.Note = "Deluge did not say where it saves downloads."
		return st, nil
	}
	st.Default = def
	// Deluge answers -1 for a folder that does not exist.
	var free int64
	if err := c.deluge(ctx, "core.get_free_space", []any{def}, 4096, &free); err == nil && free >= 0 {
		st.Free = free
	}
	return st, nil
}
