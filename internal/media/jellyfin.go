// Package media reads the media server (Jellyfin, Emby or Plex) and the
// request app (Seerr), read-only. They hand out only full-administrator API
// keys, so Queue Goblin limits itself to a fixed list of GET calls and decodes
// only the fields it needs. It never calls the endpoints that return keys,
// user details, server addresses or client addresses (Jellyfin and Emby
// /Auth/Keys, /Users, /Sessions, /System/Info; Seerr /settings/*), and it
// drops requesters' e-mail addresses and the apps' internal URLs as it
// decodes.
package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

const (
	maxBody = 8 << 20
	timeout = 15 * time.Second
)

// web is the shared, read-only HTTP side of both clients.
type web struct {
	name string
	base *url.URL
	hc   *http.Client
	auth func(*http.Request)
}

// directTransport is the package's one use of http.DefaultTransport: a
// clone whose Proxy is cleared at once, as no proxy from the environment
// (HTTP_PROXY) may see a key (the read scan refuses any other use).
func directTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}

func newWeb(name, rawURL string, auth func(*http.Request)) (web, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return web{}, fmt.Errorf("%s: URL must be http(s) with a host", name)
	}
	if u.User != nil {
		return web{}, fmt.Errorf("%s: URL must not contain credentials", name)
	}
	u.RawQuery, u.Fragment = "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	// Each call has its own deadline (see get and getWithin), so a slow
	// call can be given longer without slowing the failure of the rest.
	return web{name: name, base: u, auth: auth, hc: &http.Client{Transport: directTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// trace writes the QUEUE_GOBLIN_LOG_LEVEL=trace line for one call (see
// internal/calllog): the app, the host and p, the API path Queue Goblin chose.
// Never the query and never the configured base path, which a user can
// make a secret (a reverse proxy's private prefix). The keys and the Plex
// token travel in headers, which are never logged.
func (w web) trace(req *http.Request, p string, resp *http.Response, err error, start time.Time) {
	// Always: the call is counted by app kind even with trace lines off.
	calllog.Call(strings.ToLower(w.name), &http.Request{Method: req.Method, URL: &url.URL{Host: req.URL.Host, Path: p}}, resp, err, start)
}

func (w web) get(ctx context.Context, p string, q url.Values, out any) error {
	return w.getWithin(ctx, timeout, p, q, out)
}

// getWithin is get with its own deadline, for calls known to be slow.
func (w web) getWithin(ctx context.Context, limit time.Duration, p string, q url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	u := *w.base
	u.Path = w.base.Path + p
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("%s: cannot build request", w.name)
	}
	req.Header.Set("Accept", "application/json")
	w.auth(req)
	req = req.WithContext(calllog.Trace(req.Context(), strings.ToLower(w.name))) // counts a new connection (F12)
	start := time.Now()
	resp, err := w.hc.Do(req)
	w.trace(req, p, resp, err, start)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s: GET %s failed: %w", w.name, p, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%s: GET %s: the API key was refused (HTTP %d)", w.name, p, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: GET %s: HTTP %d", w.name, p, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("%s: GET %s: read failed", w.name, p)
	}
	if len(raw) > maxBody {
		return fmt.Errorf("%s: GET %s: answer larger than %d bytes", w.name, p, maxBody)
	}
	if json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("%s: GET %s: answer is not the expected JSON", w.name, p)
	}
	return nil
}

// Jellyfin reads one Jellyfin server, or one Emby server: Jellyfin began as
// a fork of Emby, and the calls Queue Goblin makes are the same on both.
type Jellyfin struct {
	w       web
	name    string // "Jellyfin" or "Emby"
	maskKey func(string) string
}

// NewJellyfin checks the address and key. Jellyfin 10.11+ accepts the key
// only in the Authorization header (not X-Emby-Token or ?api_key=).
func NewJellyfin(rawURL, key, version string) (*Jellyfin, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("Jellyfin: API key is empty")
	}
	if strings.ContainsAny(key, "\"\r\n") {
		return nil, errors.New("Jellyfin: API key has characters an API key cannot have")
	}
	if version == "" {
		version = "dev"
	}
	hdr := fmt.Sprintf(`MediaBrowser Client="Queue Goblin", Device="Queue Goblin", DeviceId="queue-goblin", Version="%s", Token="%s"`,
		strings.Map(func(r rune) rune {
			if r == '"' || r < 0x20 {
				return -1
			}
			return r
		}, version), key)
	w, err := newWeb("Jellyfin", rawURL, func(r *http.Request) { r.Header.Set("Authorization", hdr) })
	if err != nil {
		return nil, err
	}
	return &Jellyfin{w: w, name: "Jellyfin", maskKey: mediaKeyMasker(key)}, nil
}

// NewEmby checks the address and key of an Emby server, which takes the
// key in its X-Emby-Token header. Emby's API keys are full-administrator
// keys too, so the same limits apply: never /Auth/Keys, /Users, /Sessions,
// and its version comes from /System/Info/Public, since /System/Info also
// holds the server's outside address.
func NewEmby(rawURL, key string) (*Jellyfin, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, fmt.Errorf("%s: API key is empty", embyName)
	}
	if strings.ContainsAny(key, "\"\r\n") {
		return nil, fmt.Errorf("%s: API key has characters an API key cannot have", embyName)
	}
	w, err := newWeb(embyName, rawURL, func(r *http.Request) { r.Header.Set("X-Emby-Token", key) })
	if err != nil {
		return nil, err
	}
	return &Jellyfin{w: w, name: embyName, maskKey: mediaKeyMasker(key)}, nil
}

// Keep the key in a closure, as the auth header is, so printing a client
// cannot expose it. Mask the exact credential in every decoded text field
// before clipping: clipping first can leave part of a key behind.
func mediaKeyMasker(key string) func(string) string {
	return func(s string) string {
		return strings.ReplaceAll(s, key, "***")
	}
}

// Withhold oversized error text whole: clipping before redaction can leak
// part of a credential, while running the regex redactor over the entire
// response body would waste memory and CPU on an untrusted error.
func (j *Jellyfin) cleanError(s string) string {
	if len(s) > 16<<10 {
		return "Details too long; check the media server."
	}
	return redact.Text(j.maskKey(s))
}

const embyName = "Emby"

// URL is the configured address.
func (j *Jellyfin) URL() string { return j.w.base.String() }

// Library is one Jellyfin library.
type Library struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"` // "movies", "tvshows", ...
	Locations []string `json:"locations"`
}

// Scan is the state of Jellyfin's library scan task.
type Scan struct {
	Running  bool      `json:"running"`
	Progress float64   `json:"progress,omitempty"`
	Never    bool      `json:"never,omitempty"`  // it has never run
	Result   string    `json:"result,omitempty"` // Completed, Failed, Cancelled, Aborted
	Ended    time.Time `json:"ended,omitzero"`
	Error    string    `json:"error,omitempty"`
}

// ServerStatus is one read of the media server, Jellyfin or Plex.
type ServerStatus struct {
	Name      string    `json:"name"` // "Jellyfin" or "Plex"
	Version   string    `json:"version"`
	Libraries []Library `json:"libraries"`
	Movies    int       `json:"movies"`
	Series    int       `json:"series"`
	Episodes  int       `json:"episodes"`
	Scan      Scan      `json:"scan"`
}

// maxLibraries and maxLocations bound what is kept.
const (
	maxLibraries = 50
	maxLocations = 20
)

// Read asks Jellyfin (or Emby) for its version, libraries, item counts and
// the state of the library scan. The version comes from
// /System/Info/Public on both: the full /System/Info also returns the
// server's addresses and its folders on disk.
func (j *Jellyfin) Read(ctx context.Context) (ServerStatus, error) {
	st := ServerStatus{Name: j.name}
	var info struct {
		Version string `json:"Version"`
		Product string `json:"ProductName"`
	}
	if err := j.w.get(ctx, "/System/Info/Public", nil, &info); err != nil {
		return st, err
	}
	// A Jellyfin address that leads to Emby, or the other way round, would
	// mix up two servers' figures. A server that does not name itself is
	// taken at its word.
	if p := strings.ToLower(info.Product); p != "" {
		other := map[string]string{"Jellyfin": "emby", embyName: "jellyfin"}[j.name]
		if strings.Contains(p, other) || !strings.Contains(p, strings.ToLower(j.name)) {
			return st, fmt.Errorf("%s: the server at this address says it is %q, not %s", j.w.name, clip(j.cleanError(info.Product), 40), j.name)
		}
	}
	st.Version = clip(j.maskKey(info.Version), 40)
	var folders []struct {
		Name           string   `json:"Name"`
		CollectionType string   `json:"CollectionType"`
		Locations      []string `json:"Locations"`
	}
	if err := j.w.get(ctx, "/Library/VirtualFolders", nil, &folders); err != nil {
		return st, err
	}
	for i, f := range folders {
		if i == maxLibraries {
			break
		}
		locs := f.Locations
		if len(locs) > maxLocations {
			locs = locs[:maxLocations]
		}
		for k, loc := range locs {
			locs[k] = j.maskKey(loc)
		}
		st.Libraries = append(st.Libraries, Library{Name: j.maskKey(f.Name), Type: j.maskKey(f.CollectionType), Locations: locs})
	}
	var counts struct {
		Movies   int `json:"MovieCount"`
		Series   int `json:"SeriesCount"`
		Episodes int `json:"EpisodeCount"`
	}
	if err := j.w.get(ctx, "/Items/Counts", nil, &counts); err != nil {
		return st, err
	}
	st.Movies, st.Series, st.Episodes = counts.Movies, counts.Series, counts.Episodes
	var tasks []struct {
		Key      string   `json:"Key"`
		State    string   `json:"State"`
		Progress *float64 `json:"CurrentProgressPercentage"`
		Last     *struct {
			Status string `json:"Status"`
			End    string `json:"EndTimeUtc"`
			Error  string `json:"ErrorMessage"`
		} `json:"LastExecutionResult"`
	}
	if err := j.w.get(ctx, "/ScheduledTasks", url.Values{"isHidden": {"false"}}, &tasks); err != nil {
		return st, err
	}
	st.Scan.Never = true
	for _, t := range tasks {
		if t.Key != "RefreshLibrary" {
			continue
		}
		st.Scan.Running = t.State == "Running"
		if t.Progress != nil {
			st.Scan.Progress = *t.Progress
		}
		if t.Last != nil {
			st.Scan.Never = false
			st.Scan.Result, st.Scan.Error = j.maskKey(t.Last.Status), clip(j.cleanError(t.Last.Error), 300)
			if ts, err := time.Parse(time.RFC3339Nano, t.Last.End); err == nil {
				st.Scan.Ended = ts
			}
		}
	}
	return st, nil
}

func clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}
