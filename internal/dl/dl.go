// Package dl reads download clients directly: SABnzbd, NZBGet, qBittorrent,
// Transmission and Deluge. It only reads. It asks for status, counts and
// category folders, never for job or torrent names to keep, and it avoids
// the calls that return secrets or the network's public address (SABnzbd's
// full status and full settings, qBittorrent's transfer info and summary,
// Transmission's full settings, Deluge's full settings and its external
// address).
package dl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
)

// Kind names a download client Queue Goblin can read.
type Kind string

const (
	SABnzbd      Kind = "sabnzbd"
	NZBGet       Kind = "nzbget"
	QBittorrent  Kind = "qbittorrent"
	Transmission Kind = "transmission"
	Deluge       Kind = "deluge"
)

// Kinds lists every supported client, in display order. Each name is the
// client's implementation name in Sonarr and Radarr, in lower case.
var Kinds = []Kind{SABnzbd, NZBGet, QBittorrent, Transmission, Deluge}

// Title is the client's own name for itself.
func (k Kind) Title() string {
	return map[Kind]string{SABnzbd: "SABnzbd", NZBGet: "NZBGet", QBittorrent: "qBittorrent",
		Transmission: "Transmission", Deluge: "Deluge"}[k]
}

const (
	maxBody = 16 << 20
	// The calls that list every torrent (Transmission's and Deluge's
	// torrent lists) get more room.
	maxListBody = 48 << 20
	// Lists decoded one entry at a time (NZBGet's queue, history and
	// settings, qBittorrent's torrent lists) are never held whole, so only
	// the time limit really bounds them.
	maxStreamBody = 256 << 20
	timeout       = 15 * time.Second
)

// idleConnsPerApp is how many connections to one download client are kept
// open for the next call (Go keeps 2 by default). Each client has its own
// transport. Open connections are not bounded (decision D2): a bound made
// calls to a slow client queue for a free connection, and the wait counted
// against their own time limit.
const idleConnsPerApp = 8

// directTransport is Go's default transport without a proxy: a proxy set in
// the environment (HTTP_PROXY) would see every key and password.
// Connections are kept for reuse (idleConnsPerApp).
func directTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.MaxIdleConnsPerHost = idleConnsPerApp
	return t
}

// Config is how to reach one client. SABnzbd needs APIKey; NZBGet,
// qBittorrent and Transmission take User and Password (NZBGet's restricted
// user is enough); Deluge's web UI takes only Password. It prints as
// "dl.Config(sabnzbd)": its kind only, for every fmt verb and in log/slog
// (String, GoString, Format, LogValue); where fmt prints the fields
// instead, the key and password are hidden.Text.
type Config struct {
	Kind     Kind
	URL      string
	APIKey   hidden.Text
	User     string
	Password hidden.Text
}

// String gives "dl.Config(sabnzbd)": the kind only.
func (c Config) String() string { return "dl.Config(" + string(c.Kind) + ")" }

// GoString gives the same as String.
func (c Config) GoString() string { return c.String() }

// Format gives the same as String for every verb and flag.
func (c Config) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives the same as String in log/slog.
func (c Config) LogValue() slog.Value { return slog.StringValue(c.String()) }

// Client reads one download client. It prints as "dl.Client(sabnzbd)":
// its kind only, for every fmt verb and in log/slog (String, GoString,
// Format, LogValue). Its key, password and session id sit behind pointers
// to text, which fmt prints as addresses even where it prints the fields
// instead of calling Format (%w with a format that is not a constant, a
// value copy, an unexported field).
type Client struct {
	kind Kind
	base *url.URL
	key  *string
	user string
	pass *string
	hc   *http.Client

	mu       sync.Mutex
	loggedIn bool
	// Transmission: the session id it last handed out.
	trSession *string
}

// String gives "dl.Client(sabnzbd)": the kind only.
func (c *Client) String() string {
	if c == nil {
		return "dl.Client(nil)"
	}
	return "dl.Client(" + string(c.kind) + ")"
}

// GoString gives the same as String.
func (c *Client) GoString() string { return c.String() }

// Format gives the same as String for every verb and flag.
func (c *Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives the same as String in log/slog.
func (c *Client) LogValue() slog.Value { return slog.StringValue(c.String()) }

// New checks a Config and builds a client.
func New(cfg Config) (*Client, error) {
	name := cfg.Kind.Title()
	if name == "" {
		return nil, fmt.Errorf("unknown download client %q", string(cfg.Kind))
	}
	u, err := url.Parse(strings.TrimSpace(cfg.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%s: URL must be http(s) with a host", name)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%s: URL must not contain credentials", name)
	}
	if cfg.Kind == SABnzbd && strings.TrimSpace(cfg.APIKey.Value()) == "" {
		return nil, fmt.Errorf("%s: API key is empty", name)
	}
	u.RawQuery, u.Fragment = "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	key, pass := strings.TrimSpace(cfg.APIKey.Value()), cfg.Password.Value()
	c := &Client{kind: cfg.Kind, base: u, key: &key, user: cfg.User, pass: &pass, trSession: new(string),
		hc: &http.Client{Timeout: timeout, Transport: directTransport(), CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}}
	if cfg.Kind == QBittorrent || cfg.Kind == Deluge {
		jar, _ := cookiejar.New(nil)
		c.hc.Jar = jar
	}
	if cfg.Kind == Transmission {
		u.Path = transmissionBase(u.Path)
	}
	return c, nil
}

// Kind reports which client this is.
func (c *Client) Kind() Kind { return c.kind }

// URL returns the configured address (never with credentials).
func (c *Client) URL() string { return c.base.String() }

// Status is what Queue Goblin learns from one read of a client.
type Status struct {
	Kind     Kind   `json:"kind"`
	Version  string `json:"version"`
	Paused   bool   `json:"paused"`
	Speed    int64  `json:"speed"`    // bytes per second, now
	Queued   int    `json:"queued"`   // jobs or torrents still downloading
	Failed   int    `json:"failed"`   // failed jobs in the client's history
	Errored  int    `json:"errored"`  // torrents in an error state
	Warnings int    `json:"warnings"` // warnings the client is showing
	Free     int64  `json:"free"`     // bytes free where downloads finish; -1 if unknown
	// Offline and Firewalled are a client's own word that it has no
	// network connection, or that peers cannot reach it. No reader sets
	// them now: qBittorrent reports its connection state only in calls
	// Queue Goblin does not make (see readQbit).
	Offline bool `json:"offline,omitempty"`
	// ListenPort is the port a torrent client listens on for peers
	// (Transmission, Deluge), 0 when unknown.
	ListenPort int  `json:"listenPort,omitempty"`
	Firewalled bool `json:"firewalled,omitempty"`
	// Folders maps a category (lower case) to where its finished downloads
	// go, as the client sees it. Default is the folder for anything else.
	Folders map[string]string `json:"folders"`
	// KnownFolders contains only observed, unambiguous category folders from
	// complete reads. Folder still returns the traditional display estimate.
	KnownFolders map[string]string `json:"-"`
	Default      string            `json:"default"`
	// CategorySubfolder is set when a category Folders does not know goes
	// to a subfolder named after it, under Default. Sonarr and Radarr place
	// Transmission downloads that way.
	CategorySubfolder bool `json:"categorySubfolder,omitempty"`
	// Note explains a folder Queue Goblin could not work out.
	Note string `json:"note,omitempty"`
}

// Folder is where finished downloads in a category go, as the client sees
// it, or "" if Queue Goblin could not tell.
func (s Status) Folder(category string) string {
	if f, ok := s.Folders[strings.ToLower(category)]; ok {
		return f
	}
	if cat := strings.TrimSpace(category); s.CategorySubfolder && s.Default != "" && cat != "" {
		// The apps join the two as text: the download folder without its
		// trailing slash, a slash, the category.
		return strings.TrimRight(s.Default, "/") + "/" + cat
	}
	return s.Default
}

// Read asks the client for its status.
func (c *Client) Read(ctx context.Context) (Status, error) {
	switch c.kind {
	case SABnzbd:
		return c.readSAB(ctx)
	case NZBGet:
		return c.readNZBGet(ctx)
	case Transmission:
		return c.readTransmission(ctx)
	case Deluge:
		return c.readDeluge(ctx)
	default:
		return c.readQbit(ctx)
	}
}

// open sends one request and returns the answer when it is 200 or 204,
// with the status code either way. Errors never carry the URL, which can
// hold a key.
func (c *Client) open(ctx context.Context, method, p string, q url.Values, body io.Reader, ctype string) (*http.Response, int, error) {
	u := *c.base
	u.Path = c.base.Path + p
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: cannot build request", c.kind.Title())
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if (c.kind == NZBGet || c.kind == Transmission) && (c.user != "" || *c.pass != "") {
		req.SetBasicAuth(c.user, *c.pass)
	}
	if c.kind == Transmission && *c.trSession != "" {
		req.Header.Set(trSessionHeader, *c.trSession)
	}
	req = req.WithContext(calllog.Trace(req.Context(), string(c.kind))) // counts a new connection (F12)
	start := time.Now()
	resp, err := c.hc.Do(req)
	c.trace(req, p, resp, err, start)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, fmt.Errorf("%s: %s %s failed: %w", c.kind.Title(), method, p, err)
	}
	if c.kind == Transmission && resp.StatusCode == http.StatusConflict {
		*c.trSession = sessionID(resp.Header.Get(trSessionHeader))
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		var why string
		if c.kind == SABnzbd && resp.StatusCode == http.StatusForbidden {
			why = sabRefusedBeforeKey(resp.Body)
		}
		resp.Body.Close()
		return nil, resp.StatusCode, fmt.Errorf("%s: %s %s: HTTP %d%s", c.kind.Title(), method, p, resp.StatusCode, why)
	}
	return resp, resp.StatusCode, nil
}

// sabRefusedBeforeKey reads the start of a SABnzbd 403 and names the two
// refusals SABnzbd makes before it looks at the key, so neither is taken
// for a wrong key: the caller's address (or the X-Forwarded-For address a
// reverse proxy adds) is outside its local_ranges ("External internet
// access denied - https://sabnzbd.org/access-denied"), or the host name in
// the URL is not in its host_whitelist ("Access denied - Hostname
// verification failed: https://sabnzbd.org/hostname-check"). A wrong key
// ("API Key Incorrect") and a 403 with no reason (SABnzbd's api_warnings
// off) stay a plain 403. The answer's own text is never passed on.
func sabRefusedBeforeKey(body io.Reader) string {
	head, _ := io.ReadAll(io.LimitReader(body, 512))
	low := strings.ToLower(string(head))
	switch {
	case strings.Contains(low, "external internet access denied"), strings.Contains(low, "sabnzbd.org/access-denied"):
		return ": external internet access denied, address outside local_ranges"
	case strings.Contains(low, "hostname verification failed"), strings.Contains(low, "sabnzbd.org/hostname-check"):
		return ": hostname verification failed, host name not in host_whitelist"
	}
	return ""
}

// trace writes the QUEUE_GOBLIN_LOG_LEVEL=trace line for one call (see
// internal/calllog): the client, the host and p, the API path Queue Goblin chose.
// Never the configured base path, which can be a secret (NZBGet takes a
// user name and password in it: http://host:6789/user:pass/jsonrpc), and
// never the query, which holds SABnzbd's key.
func (c *Client) trace(req *http.Request, p string, resp *http.Response, err error, start time.Time) {
	// Always: the call is counted by app kind even with trace lines off.
	calllog.Call(string(c.kind), &http.Request{Method: req.Method, URL: &url.URL{Host: req.URL.Host, Path: p}}, resp, err, start)
}

// do sends one request and decodes a JSON (or, with out of type *string,
// plain text) answer of at most limit bytes.
func (c *Client) do(ctx context.Context, method, p string, q url.Values, body io.Reader, ctype string, limit int64, out any) (int, error) {
	resp, code, err := c.open(ctx, method, p, q, body, ctype)
	if err != nil {
		return code, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return code, fmt.Errorf("%s: %s %s: read failed", c.kind.Title(), method, p)
	}
	if int64(len(raw)) > limit {
		return code, fmt.Errorf("%s: %s %s: answer larger than %d bytes", c.kind.Title(), method, p, limit)
	}
	if s, ok := out.(*string); ok {
		*s = strings.TrimSpace(string(raw))
		return code, nil
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return code, fmt.Errorf("%s: %s %s: answer is not the expected JSON", c.kind.Title(), method, p)
	}
	return code, nil
}

// reported is an error that read (see stream) found in the answer itself,
// such as a JSON-RPC error; it is passed on as it is.
type reported struct{ error }

// stream sends one request and hands the JSON answer to read as it
// arrives, so a long list is never held whole; at most limit bytes are
// read.
func (c *Client) stream(ctx context.Context, method, p string, q url.Values, body io.Reader, ctype string, limit int64, read func(*json.Decoder) error) (int, error) {
	resp, code, err := c.open(ctx, method, p, q, body, ctype)
	if err != nil {
		return code, err
	}
	defer resp.Body.Close()
	lr := &io.LimitedReader{R: resp.Body, N: limit + 1}
	err = read(json.NewDecoder(lr))
	var r reported
	switch {
	case err == nil:
		return code, nil
	case lr.N <= 0:
		return code, fmt.Errorf("%s: %s %s: answer larger than %d bytes", c.kind.Title(), method, p, limit)
	case errors.As(err, &r):
		return code, r.error
	}
	return code, fmt.Errorf("%s: %s %s: answer is not the expected JSON", c.kind.Title(), method, p)
}

// eachElement walks a JSON array, leaving each element to fn.
func eachElement(dec *json.Decoder, fn func(*json.Decoder) error) error {
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return errors.New("not a list")
	}
	for dec.More() {
		if err := fn(dec); err != nil {
			return err
		}
	}
	_, err := dec.Token() // the closing ]
	return err
}

// --- SABnzbd ---------------------------------------------------------------

// flexInt reads SABnzbd numbers, which arrive as numbers or as strings.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*f = flexInt(n)
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = flexInt(v)
	return nil
}

// flexFloat reads SABnzbd decimals (such as gigabytes free) sent as strings.
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	*f = flexFloat(v)
	return err
}

// freeGiB reads SABnzbd's free space in GiB, a number sent as a string.
// Set is false when SABnzbd sent none (or nothing Queue Goblin can read); a full
// disk is a real 0.
type freeGiB struct {
	GiB float64
	Set bool
}

func (f *freeGiB) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(strings.Trim(string(b), `"`))
	if v, err := strconv.ParseFloat(s, 64); err == nil && v >= 0 {
		f.GiB, f.Set = v, true
	}
	return nil
}

func (c *Client) sab(ctx context.Context, q url.Values, out any) error {
	q.Set("output", "json")
	q.Set("apikey", *c.key)
	_, err := c.do(ctx, http.MethodGet, "/api", q, nil, "", maxBody, out)
	return err
}

func (c *Client) readSAB(ctx context.Context) (Status, error) {
	st := Status{Kind: SABnzbd, Free: -1, Folders: map[string]string{}}
	var ver struct {
		Version string `json:"version"`
	}
	if err := c.sab(ctx, url.Values{"mode": {"version"}}, &ver); err != nil {
		return st, err
	}
	st.Version = ver.Version
	var queue struct {
		Error string `json:"error"`
		Queue struct {
			Paused   bool      `json:"paused"`
			KBPerSec flexFloat `json:"kbpersec"`
			Slots    flexInt   `json:"noofslots_total"`
			Free     freeGiB   `json:"diskspace2"` // the completed folder
			Warnings flexInt   `json:"have_warnings"`
		} `json:"queue"`
	}
	// limit 1, not 0: SABnzbd reads 0 as "everything". The totals come
	// back whatever the limit.
	if err := c.sab(ctx, url.Values{"mode": {"queue"}, "limit": {"1"}}, &queue); err != nil {
		return st, err
	}
	if queue.Error != "" {
		return st, fmt.Errorf("SABnzbd: the API key was refused")
	}
	st.Paused, st.Queued, st.Warnings = queue.Queue.Paused, int(queue.Queue.Slots), int(queue.Queue.Warnings)
	st.Speed = int64(float64(queue.Queue.KBPerSec) * 1024)
	if f := queue.Queue.Free; f.Set {
		st.Free = int64(f.GiB * (1 << 30)) // 0 when the disk is full
	}
	var hist struct {
		History struct {
			Slots flexInt `json:"noofslots"`
		} `json:"history"`
	}
	if err := c.sab(ctx, url.Values{"mode": {"history"}, "limit": {"1"}, "failed_only": {"1"}}, &hist); err == nil {
		st.Failed = int(hist.History.Slots)
	} else {
		st.Failed = -1 // unknown, not none
	}
	// Only the one setting, never the whole misc section (it holds the keys).
	var misc struct {
		Config struct {
			Misc struct {
				CompleteDir string `json:"complete_dir"`
			} `json:"misc"`
		} `json:"config"`
	}
	var cats struct {
		Config struct {
			Categories []struct {
				Name string `json:"name"`
				Dir  string `json:"dir"`
			} `json:"categories"`
		} `json:"config"`
	}
	if err := c.sab(ctx, url.Values{"mode": {"get_config"}, "section": {"misc"}, "keyword": {"complete_dir"}}, &misc); err != nil {
		return st, nil // status is still useful without folders
	}
	if err := c.sab(ctx, url.Values{"mode": {"get_config"}, "section": {"categories"}}, &cats); err != nil {
		return st, nil
	}
	done := misc.Config.Misc.CompleteDir
	if !absolute(done) {
		st.Note = "SABnzbd's completed folder is set relative to its own folder, so Queue Goblin cannot tell where it is."
		return st, nil
	}
	for _, cat := range cats.Config.Categories {
		// A trailing "*" tells SABnzbd not to make a folder per job; it is
		// not part of the folder's name.
		folder := joinFolder(done, strings.TrimSuffix(strings.TrimSpace(cat.Dir), "*"))
		if cat.Name == "*" {
			st.Default = done
			continue
		}
		st.Folders[strings.ToLower(cat.Name)] = folder
	}
	if st.Default == "" {
		st.Default = done
	}
	return st, nil
}

// --- NZBGet ----------------------------------------------------------------

func (c *Client) rpc(ctx context.Context, method string, params []any, out any) error {
	body, _ := json.Marshal(map[string]any{"method": method, "params": params, "id": 1})
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	code, err := c.do(ctx, http.MethodPost, "/jsonrpc", nil, bytes.NewReader(body), "application/json", maxBody, &env)
	if code == http.StatusUnauthorized {
		return fmt.Errorf("NZBGet: the username or password was refused")
	}
	if err != nil {
		return err
	}
	if env.Error != nil {
		return fmt.Errorf("NZBGet: %s failed", method)
	}
	if json.Unmarshal(env.Result, out) != nil {
		return fmt.Errorf("NZBGet: %s: answer is not the expected JSON", method)
	}
	return nil
}

// rpcEach calls one NZBGet method whose result is a list and decodes the
// list one entry at a time with each, so a long history is never held in
// memory whole.
func (c *Client) rpcEach(ctx context.Context, method string, params []any, limit int64, each func(*json.Decoder) error) error {
	body, _ := json.Marshal(map[string]any{"method": method, "params": params, "id": 1})
	code, err := c.stream(ctx, http.MethodPost, "/jsonrpc", nil, bytes.NewReader(body), "application/json", limit,
		func(dec *json.Decoder) error { return rpcList(dec, method, each) })
	if code == http.StatusUnauthorized {
		return fmt.Errorf("NZBGet: the username or password was refused")
	}
	return err
}

// rpcList walks a JSON-RPC answer ({"version", "id", "result": [...]}, or
// "error" instead of a result), leaving each entry of the result to each.
func rpcList(dec *json.Decoder, method string, each func(*json.Decoder) error) error {
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("not an object")
	}
	listed, failed := false, false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		switch key {
		case "result":
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			if tok == nil {
				continue // null, next to an error
			}
			if tok != json.Delim('[') {
				return errors.New("the result is not a list")
			}
			for dec.More() {
				if err := each(dec); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil {
				return err
			}
			listed = true
		case "error":
			var e json.RawMessage
			if err := dec.Decode(&e); err != nil {
				return err
			}
			failed = string(e) != "null"
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return err
			}
		}
	}
	switch {
	case failed:
		return reported{fmt.Errorf("NZBGet: %s failed", method)}
	case !listed:
		return errors.New("no result")
	}
	return nil
}

var nzbVar = regexp.MustCompile(`\$\{([A-Za-z0-9.]+)\}`)

// nzbFolderOption is a setting Queue Goblin keeps from NZBGet: the folders and
// the variables they are built from. Everything else is dropped as it is
// decoded.
func nzbFolderOption(n string) bool {
	return n == "AppDir" || n == "MainDir" || n == "DestDir" || n == "AppendCategoryDir" ||
		(strings.HasPrefix(n, "Category") && (strings.HasSuffix(n, ".Name") || strings.HasSuffix(n, ".DestDir")))
}

func (c *Client) readNZBGet(ctx context.Context) (Status, error) {
	st := Status{Kind: NZBGet, Free: -1, Folders: map[string]string{}}
	if err := c.rpc(ctx, "version", []any{}, &st.Version); err != nil {
		return st, err
	}
	var s struct {
		Paused bool   `json:"DownloadPaused"`
		Rate   int64  `json:"DownloadRate"`
		FreeMB *int64 `json:"FreeDiskSpaceMB"`
	}
	if err := c.rpc(ctx, "status", []any{}, &s); err != nil {
		return st, err
	}
	st.Paused, st.Speed = s.Paused, s.Rate
	if s.FreeMB != nil && *s.FreeMB >= 0 {
		st.Free = *s.FreeMB << 20 // 0 when the disk is full
	}
	// The queue is counted, not kept: an unreadable queue fails the read,
	// as SABnzbd's does, rather than reading as empty.
	if err := c.rpcEach(ctx, "listgroups", []any{0}, maxStreamBody, func(dec *json.Decoder) error {
		var skip struct{}
		st.Queued++
		return dec.Decode(&skip)
	}); err != nil {
		return st, err
	}
	// NZBGet has no call for the failed count alone, so the history is
	// read one entry at a time, and only each entry's status is decoded.
	failed := 0
	if err := c.rpcEach(ctx, "history", []any{false}, maxStreamBody, func(dec *json.Decoder) error {
		var h struct {
			Status string `json:"Status"`
		}
		if err := dec.Decode(&h); err != nil {
			return err
		}
		if strings.HasPrefix(h.Status, "FAILURE") {
			failed++
		}
		return nil
	}); err != nil {
		failed = -1 // unknown, not none
	}
	st.Failed = failed
	// Only the folder settings are kept; passwords (masked for a restricted
	// user) and everything else are dropped as each setting is decoded.
	opts := map[string]string{}
	if err := c.rpcEach(ctx, "config", []any{}, maxBody, func(dec *json.Decoder) error {
		var o struct {
			Name  string `json:"Name"`
			Value string `json:"Value"`
		}
		if err := dec.Decode(&o); err != nil {
			return err
		}
		if nzbFolderOption(o.Name) {
			opts[strings.ToLower(o.Name)] = o.Value
		}
		return nil
	}); err != nil {
		return st, nil // status is still useful without folders
	}
	// A variable Queue Goblin does not know stays in place, so the path reads as
	// unknown instead of turning into a wrong one.
	expand := func(v string) string {
		for i := 0; i < 4 && strings.Contains(v, "${"); i++ {
			v = nzbVar.ReplaceAllStringFunc(v, func(m string) string {
				if val, ok := opts[strings.ToLower(m[2:len(m)-1])]; ok {
					return val
				}
				return m
			})
		}
		return v
	}
	dest := expand(opts["destdir"])
	if strings.Contains(dest, "${") {
		st.Note = "NZBGet's destination folder uses a setting Queue Goblin cannot read, so Queue Goblin cannot tell where it is."
		return st, nil
	}
	if !absolute(dest) {
		st.Note = "NZBGet's destination folder is not an absolute path, so Queue Goblin cannot tell where it is."
		return st, nil
	}
	st.Default = dest
	appendCat := !strings.EqualFold(opts["appendcategorydir"], "no")
	for i := 1; i <= 100; i++ {
		name, ok := opts[fmt.Sprintf("category%d.name", i)]
		if !ok {
			break
		}
		folder := expand(opts[fmt.Sprintf("category%d.destdir", i)])
		if strings.Contains(folder, "${") {
			continue // unknown: no folder rather than a wrong one
		}
		if folder == "" {
			folder = dest
			if appendCat {
				folder = joinFolder(dest, name)
			}
		}
		st.Folders[strings.ToLower(name)] = folder
	}
	return st, nil
}

// --- qBittorrent -----------------------------------------------------------

func (c *Client) login(ctx context.Context) error {
	form := url.Values{"username": {c.user}, "password": {*c.pass}}.Encode()
	var answer string
	code, err := c.do(ctx, http.MethodPost, "/api/v2/auth/login", nil, strings.NewReader(form),
		"application/x-www-form-urlencoded", 4096, &answer)
	if code == http.StatusForbidden {
		return fmt.Errorf("qBittorrent: sign-in refused (too many failed attempts, or this address is banned)")
	}
	if code == http.StatusUnauthorized || (err == nil && code == http.StatusOK && !strings.HasPrefix(answer, "Ok")) {
		return fmt.Errorf("qBittorrent: the username or password was refused (or the Host header does not match qBittorrent's own address)")
	}
	return err
}

// qsession runs one qBittorrent call, signing in first, and again once if
// the session has expired (qBittorrent answers 403, some versions 401).
func (c *Client) qsession(ctx context.Context, call func() (int, error)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if !c.loggedIn && (c.user != "" || *c.pass != "") {
			if err := c.login(ctx); err != nil {
				return err
			}
		}
		c.loggedIn = true
		code, err := call()
		if (code == http.StatusForbidden || code == http.StatusUnauthorized) && attempt == 0 {
			c.loggedIn = false
			continue
		}
		return err
	}
	return fmt.Errorf("qBittorrent: not signed in")
}

// qget reads one qBittorrent call.
func (c *Client) qget(ctx context.Context, p string, q url.Values, limit int64, out any) error {
	return c.qsession(ctx, func() (int, error) { return c.do(ctx, http.MethodGet, p, q, nil, "", limit, out) })
}

// qbitTorrent is all Queue Goblin decodes of a torrent. Its name, magnet link and
// tracker arrive with it but are not decoded.
type qbitTorrent struct {
	State    string `json:"state"`
	Category string `json:"category"`
	SavePath string `json:"save_path"` // the folder only
	DLSpeed  int64  `json:"dlspeed"`
}

// qlist reads one torrent list (torrents/info with q), one torrent at a time.
func (c *Client) qlist(ctx context.Context, q url.Values, each func(qbitTorrent)) error {
	return c.qsession(ctx, func() (int, error) {
		return c.stream(ctx, http.MethodGet, "/api/v2/torrents/info", q, nil, "", maxStreamBody, func(dec *json.Decoder) error {
			return eachElement(dec, func(dec *json.Decoder) error {
				var t qbitTorrent
				if err := dec.Decode(&t); err != nil {
					return err
				}
				each(t)
				return nil
			})
		})
	})
}

var qbitQueued = map[string]bool{"downloading": true, "stalledDL": true, "metaDL": true, "forcedMetaDL": true,
	"queuedDL": true, "forcedDL": true, "checkingDL": true, "allocating": true, "pausedDL": true, "stoppedDL": true}

func qbitErrored(state string) bool { return state == "error" || state == "missingFiles" }

// How many categories are sampled, and how many of each one's newest
// torrents say where it really saves.
const (
	qbitCategories = 25
	qbitSample     = 10
)

// qBittorrent: its version, the torrents that are downloading or in error,
// its categories, each category's newest few torrents and its default
// folder. Never its summary (sync/maindata) or transfer info: in current
// versions both carry the network's public address, and the summary lists
// every torrent with its magnet link and tracker. Never its preferences
// either (they hold passwords). qBittorrent has no other call that reports
// free space or its connection state, so those stay unknown.
func (c *Client) readQbit(ctx context.Context) (Status, error) {
	st := Status{Kind: QBittorrent, Free: -1, Folders: map[string]string{}}
	if err := c.qget(ctx, "/api/v2/app/version", nil, 256, &st.Version); err != nil {
		return st, err
	}
	st.Version = strings.TrimPrefix(st.Version, "v") // "v5.3.0", unlike the others
	// Where each category's torrents really go. In qBittorrent's default
	// manual mode a category has no folder of its own, so its torrents
	// land in the default folder; the torrents themselves say which.
	seen := map[string]map[string]int{}
	unusable := map[string]bool{}
	complete := map[string]bool{}
	note := func(t qbitTorrent) {
		if t.Category != "" {
			if !usableObservedFolder(t.SavePath) {
				unusable[t.Category] = true
			}
			count(seen, t.Category, t.SavePath)
		}
	}
	// The states are checked again in case a version ignores the filter.
	if err := c.qlist(ctx, url.Values{"filter": {"downloading"}}, func(t qbitTorrent) {
		note(t)
		if qbitQueued[t.State] {
			st.Queued++
			st.Speed += t.DLSpeed
		}
	}); err != nil {
		return st, err
	}
	if err := c.qlist(ctx, url.Values{"filter": {"errored"}}, func(t qbitTorrent) {
		if qbitErrored(t.State) {
			st.Errored++
		}
	}); err != nil {
		return st, err
	}
	var cats map[string]struct {
		SavePath string `json:"savePath"`
	}
	if err := c.qget(ctx, "/api/v2/torrents/categories", nil, maxBody, &cats); err != nil {
		st.Note = "qBittorrent did not list its categories."
		return st, nil
	}
	names := make([]string, 0, len(cats))
	for n := range cats {
		names = append(names, n)
	}
	sort.Strings(names)
	for i, n := range names {
		if i == qbitCategories {
			break
		}
		q := url.Values{"category": {n}, "sort": {"added_on"}, "reverse": {"true"}, "limit": {strconv.Itoa(qbitSample)}}
		samples := 0
		if err := c.qlist(ctx, q, func(t qbitTorrent) {
			samples++
			if t.Category != n {
				unusable[n] = true
			}
			note(t)
		}); err != nil {
			st.Note = "qBittorrent did not list its categories."
			return st, nil
		}
		complete[n] = samples > 0 && samples < qbitSample
	}
	var def string
	if err := c.qget(ctx, "/api/v2/app/defaultSavePath", nil, 4096, &def); err != nil || !absolute(def) {
		st.Note = "qBittorrent did not say where it saves downloads."
		return st, nil
	}
	st.Default = def
	// A category without its own folder saves into a subfolder named after
	// it, under the default folder.
	for _, n := range names {
		folder := cats[n].SavePath
		if folder == "" {
			folder = joinFolder(def, n)
		} else if !absolute(folder) {
			folder = joinFolder(def, folder)
		}
		if used := mostUsed(seen[n]); used != "" {
			folder = used
			if complete[n] && !unusable[n] && len(seen[n]) == 1 {
				st.recordKnownFolder(n, used)
			}
		}
		st.Folders[strings.ToLower(n)] = folder
	}
	return st, nil
}

// count normalizes several spellings for display. A literal Unix backslash
// or surrounding whitespace must never be silently normalized into evidence.
func usableObservedFolder(folder string) bool {
	return strings.HasPrefix(folder, "/") && !strings.Contains(folder, "\\") && strings.TrimSpace(folder) == folder
}

func (s *Status) recordKnownFolder(category, folder string) {
	if s.KnownFolders == nil {
		s.KnownFolders = map[string]string{}
	}
	s.KnownFolders[category] = folder
}

// count notes that one torrent in group (a category or label) goes to
// folder; folders that are not absolute are left out.
func count(seen map[string]map[string]int, group, folder string) {
	p := strings.TrimSpace(folder)
	if !absolute(p) {
		return
	}
	if p != "/" && !(len(p) == 3 && p[1] == ':') {
		p = strings.TrimRight(p, `/\`)
	}
	if seen[group] == nil {
		seen[group] = map[string]int{}
	}
	seen[group][p]++
}

// mostUsed is the folder most torrents use (the first by name on a tie).
func mostUsed(counts map[string]int) string {
	best, n := "", 0
	for p, c := range counts {
		if c > n || (c == n && p < best) {
			best, n = p, c
		}
	}
	return best
}

// --- helpers ---------------------------------------------------------------

func absolute(p string) bool {
	return strings.HasPrefix(p, "/") || (len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/'))
}

// joinFolder puts dir under base unless dir is already absolute.
func joinFolder(base, dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return base
	}
	if absolute(dir) {
		return dir
	}
	if strings.Contains(base, `\`) && !strings.Contains(base, "/") {
		return strings.TrimRight(base, `\`) + `\` + strings.Trim(dir, `\`)
	}
	return path.Join(base, dir)
}
