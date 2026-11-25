package arr

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SystemStatus is the part of /system/status Queue Goblin uses.
type SystemStatus struct {
	AppName      string `json:"appName"`
	Version      string `json:"version"`
	InstanceName string `json:"instanceName,omitempty"`
}

// Status returns the application's name and version. It is the first call
// that sends the API key, so a 401 here means the key is wrong.
func (c *Client) Status(ctx context.Context) (SystemStatus, error) {
	var s SystemStatus
	err := c.get(ctx, c.api("/system/status"), nil, &s)
	return s, err
}

// rawField is one provider or connection setting, {name, value}. The value
// is decoded only when the name is in keptFields; any other value (keys,
// passwords, tokens, a chat service's webhook URL) is skipped by the decoder
// and never copied.
type rawField struct {
	Name  string
	Value json.RawMessage
}

// keptFields are the setting names Queue Goblin reads anywhere. Each read uses
// only its own names from this list.
var keptFields = map[string]bool{
	// download clients
	"host": true, "port": true, "useSsl": true, "urlBase": true, "tvCategory": true, "movieCategory": true,
	"tvDirectory": true, "movieDirectory": true, "completedDirectory": true, "downloadDirectory": true,
	// connections: a media server's switch, and a Webhook's address
	"updateLibrary": true, "url": true,
	// indexers and Prowlarr's apps
	"baseUrl": true, "prowlarrUrl": true, "syncCategories": true, "animeSyncCategories": true,
}

func (f *rawField) UnmarshalJSON(b []byte) error {
	var head struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return err
	}
	*f = rawField{Name: head.Name}
	if !keptFields[head.Name] {
		return nil
	}
	var v struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	f.Value = v.Value
	return nil
}

// urlField reads a URL setting without its user name, password, query or
// fragment: a feed URL can carry a passkey there. "" when it does not parse.
func urlField(fields []rawField, name string) string {
	raw := strings.TrimSpace(field(fields, name))
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

// intsField reads a list of numbers (at most 200).
func intsField(fields []rawField, name string) []int {
	for _, f := range fields {
		if f.Name == name {
			var v []int
			if json.Unmarshal(f.Value, &v) == nil {
				if len(v) > 200 {
					v = v[:200]
				}
				return v
			}
		}
	}
	return nil
}

func field(fields []rawField, name string) string {
	for _, f := range fields {
		if f.Name == name {
			var s string
			if json.Unmarshal(f.Value, &s) == nil {
				return s
			}
		}
	}
	return ""
}

// Indexer is one configured indexer.
type Indexer struct {
	ID             int    `json:"id"`
	Name           string `json:"name"`
	Implementation string `json:"implementation"`
	Protocol       string `json:"protocol"`
	Enabled        bool   `json:"enabled"`
	// BaseURL is where the application sends indexer requests. It is remote
	// data: Queue Goblin compares its host, and never fetches it.
	BaseURL string `json:"baseUrl,omitempty"`
	// Sonarr and Radarr: what the indexer is used for, and its priority
	// (1 is first, 50 last).
	RSS         bool  `json:"rss"`
	Automatic   bool  `json:"automatic"`
	Interactive bool  `json:"interactive"`
	Priority    int   `json:"priority,omitempty"`
	Tags        []int `json:"tags,omitempty"`
	// DownloadClientID is the one download client the app sends this
	// indexer's releases to; 0 for any (Sonarr and Radarr only).
	DownloadClientID int `json:"downloadClientId,omitempty"`
}

// FromProwlarr reports whether Prowlarr manages this indexer: Prowlarr names
// the indexers it syncs "<name> (Prowlarr)".
func (i Indexer) FromProwlarr() bool { return strings.HasSuffix(i.Name, "(Prowlarr)") }

// Host is the lower-case host of BaseURL, or "".
func (i Indexer) Host() string { return hostOf(i.BaseURL) }

type rawIndexer struct {
	ID                      int        `json:"id"`
	Name                    string     `json:"name"`
	Implementation          string     `json:"implementation"`
	Protocol                string     `json:"protocol"`
	Enable                  *bool      `json:"enable"`
	EnableRss               bool       `json:"enableRss"`
	EnableAutomaticSearch   bool       `json:"enableAutomaticSearch"`
	EnableInteractiveSearch bool       `json:"enableInteractiveSearch"`
	Priority                int        `json:"priority"`
	Tags                    []int      `json:"tags"`
	DownloadClientID        int        `json:"downloadClientId"`
	Fields                  []rawField `json:"fields"`
}

// Indexers lists configured indexers.
func (c *Client) Indexers(ctx context.Context) ([]Indexer, error) {
	var raw []rawIndexer
	if err := c.getOnce(ctx, c.api("/indexer"), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]Indexer, 0, len(raw))
	for _, r := range raw {
		on := r.EnableRss || r.EnableAutomaticSearch || r.EnableInteractiveSearch
		if r.Enable != nil { // Prowlarr
			on = *r.Enable
		}
		out = append(out, Indexer{ID: r.ID, Name: r.Name, Implementation: r.Implementation,
			Protocol: r.Protocol, Enabled: on, BaseURL: urlField(r.Fields, "baseUrl"),
			RSS: r.EnableRss, Automatic: r.EnableAutomaticSearch, Interactive: r.EnableInteractiveSearch, Priority: r.Priority, Tags: r.Tags,
			DownloadClientID: r.DownloadClientID})
	}
	return out, nil
}

// Application is one app Prowlarr syncs indexers to.
type Application struct {
	ID             int    `json:"id"`
	Name           string `json:"name"`
	Implementation string `json:"implementation"` // Sonarr, Radarr, ...
	SyncLevel      string `json:"syncLevel"`      // disabled, addOnly, fullSync
	// BaseURL is how Prowlarr reaches the app; ProwlarrURL is the address
	// Prowlarr tells the app to use for it. Remote data: compared, never fetched.
	BaseURL     string `json:"baseUrl,omitempty"`
	ProwlarrURL string `json:"prowlarrUrl,omitempty"`
	// The Newznab categories Prowlarr syncs to the app (5000s are TV,
	// 2000s movies, 5070 anime).
	Categories      []int `json:"categories,omitempty"`
	AnimeCategories []int `json:"animeCategories,omitempty"`
}

// Applications lists Prowlarr's apps. Prowlarr only.
func (c *Client) Applications(ctx context.Context) ([]Application, error) {
	if c.flavor != Prowlarr {
		return nil, ErrUnsupported
	}
	var raw []struct {
		ID             int        `json:"id"`
		Name           string     `json:"name"`
		Implementation string     `json:"implementation"`
		SyncLevel      string     `json:"syncLevel"`
		Fields         []rawField `json:"fields"`
	}
	if err := c.getOnce(ctx, c.api("/applications"), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]Application, 0, len(raw))
	for _, r := range raw {
		out = append(out, Application{ID: r.ID, Name: r.Name, Implementation: r.Implementation,
			SyncLevel: r.SyncLevel, BaseURL: urlField(r.Fields, "baseUrl"), ProwlarrURL: urlField(r.Fields, "prowlarrUrl"),
			Categories: intsField(r.Fields, "syncCategories"), AnimeCategories: intsField(r.Fields, "animeSyncCategories")})
	}
	return out, nil
}

// IndexerProxy is one of Prowlarr's indexer proxies. Prowlarr uses a proxy
// only for indexers that share one of its tags. The host is kept only for
// FlareSolverr; other kinds carry a user name and password, never decoded.
type IndexerProxy struct {
	ID             int    `json:"id"`
	Name           string `json:"name"`
	Implementation string `json:"implementation"` // FlareSolverr, Http, Socks5, ...
	Tags           []int  `json:"tags,omitempty"`
	Host           string `json:"host,omitempty"`
}

// IndexerProxies lists Prowlarr's indexer proxies. Prowlarr only.
func (c *Client) IndexerProxies(ctx context.Context) ([]IndexerProxy, error) {
	if c.flavor != Prowlarr {
		return nil, ErrUnsupported
	}
	var raw []struct {
		ID             int        `json:"id"`
		Name           string     `json:"name"`
		Implementation string     `json:"implementation"`
		Tags           []int      `json:"tags"`
		Fields         []rawField `json:"fields"`
	}
	if err := c.get(ctx, c.api("/indexerproxy"), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]IndexerProxy, 0, len(raw))
	for _, r := range raw {
		p := IndexerProxy{ID: r.ID, Name: r.Name, Implementation: r.Implementation, Tags: r.Tags}
		if strings.EqualFold(r.Implementation, "FlareSolverr") {
			p.Host = field(r.Fields, "host")
		}
		out = append(out, p)
	}
	return out, nil
}

// IndexerStatus is Prowlarr's back-off record for a failing indexer.
type IndexerStatus struct {
	IndexerID         int       `json:"indexerId"`
	DisabledTill      time.Time `json:"disabledTill,omitzero"`
	MostRecentFailure time.Time `json:"mostRecentFailure,omitzero"`
	InitialFailure    time.Time `json:"initialFailure,omitzero"`
}

// IndexerStatuses lists indexers in back-off. Prowlarr only: Sonarr 5 and
// Radarr 6 answer 404 here (seen 2026-11-10), so they report it via health.
func (c *Client) IndexerStatuses(ctx context.Context) ([]IndexerStatus, error) {
	if c.flavor != Prowlarr {
		return nil, ErrUnsupported
	}
	var out []IndexerStatus
	err := c.getOnce(ctx, c.api("/indexerstatus"), nil, &out)
	return out, err
}

// IndexerQuery is one entry of Prowlarr's history: which indexer, what kind
// of request (indexerRss, indexerQuery, releaseGrabbed, ...), whether it
// worked, and when. Prowlarr keeps these after an indexer's back-off ends.
type IndexerQuery struct {
	IndexerID  int       `json:"indexerId"`
	EventType  string    `json:"eventType"`
	Successful bool      `json:"successful"`
	Date       time.Time `json:"date"`
}

// rawQuery decodes only those four fields. An entry's data holds the search
// terms, release titles, the caller's host and URLs (which can carry an
// indexer's key): it is skipped by the decoder, never copied. An odd value
// in one of the four reads as empty instead of failing the read.
type rawQuery struct {
	IndexerID  number `json:"indexerId"`
	EventType  text   `json:"eventType"`
	Successful flag   `json:"successful"`
	Date       when   `json:"date"`
}

// maxIndexerHistory is how many of Prowlarr's newest failed RSS and search
// queries are read, and how many of its newest answered ones: one page each.
const maxIndexerHistory = 250

// IndexerHistory returns Prowlarr's newest RSS and search queries, newest
// first: one page of at most maxIndexerHistory failed ones and one of
// answered ones, so a long run of one indexer's failures is not pushed out
// of the read by other indexers' answers on a busy Prowlarr. eventType 2 is
// indexerQuery and 3 indexerRss; Prowlarr 2.7.0 honoured eventType,
// successful, page, pageSize and the sort in the lab on 2026-11-12. Each
// page keeps only what it was asked for, should a Prowlarr ignore the
// filters. If either read fails, none is returned. Prowlarr only.
func (c *Client) IndexerHistory(ctx context.Context) ([]IndexerQuery, error) {
	if c.flavor != Prowlarr {
		return nil, ErrUnsupported
	}
	var out []IndexerQuery
	for _, ok := range []bool{false, true} {
		q := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(maxIndexerHistory)},
			"sortKey": {"date"}, "sortDirection": {"descending"},
			"eventType": {"2", "3"}, "successful": {strconv.FormatBool(ok)}}
		var raw struct {
			Records []rawQuery `json:"records"`
		}
		if err := c.get(ctx, c.api("/history"), q, &raw); err != nil {
			return nil, err
		}
		if len(raw.Records) > maxIndexerHistory {
			raw.Records = raw.Records[:maxIndexerHistory]
		}
		for _, r := range raw.Records {
			if bool(r.Successful) != ok {
				continue
			}
			out = append(out, IndexerQuery{IndexerID: int(r.IndexerID), EventType: string(r.EventType),
				Successful: bool(r.Successful), Date: time.Time(r.Date)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date.After(out[j].Date) })
	return out, nil
}

// number is an int that reads as 0 from any other JSON value.
type number int

func (n *number) UnmarshalJSON(b []byte) error {
	var v int
	if json.Unmarshal(b, &v) != nil {
		v = 0
	}
	*n = number(v)
	return nil
}

// flag is a bool that reads as false from any other JSON value.
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	var v bool
	if json.Unmarshal(b, &v) != nil {
		v = false
	}
	*f = flag(v)
	return nil
}

// when is a time that reads as zero from any other JSON value.
type when time.Time

func (w *when) UnmarshalJSON(b []byte) error {
	var v time.Time
	if json.Unmarshal(b, &v) != nil {
		v = time.Time{}
	}
	*w = when(v)
	return nil
}

// RecentGrabs returns the newest grab events across the whole library,
// newest first. A grab through an indexer proves the app could reach that
// indexer at that moment. Sonarr and Radarr only; eventType 1 is "grabbed".
func (c *Client) RecentGrabs(ctx context.Context, n int) ([]HistoryEvent, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	if n < 1 || n > maxLogEntries {
		n = 50
	}
	q := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(n)},
		"sortKey": {"date"}, "sortDirection": {"descending"}, "eventType": {"1"}}
	var raw struct {
		Records []rawHistory `json:"records"`
	}
	if err := c.get(ctx, c.api("/history"), q, &raw); err != nil {
		return nil, err
	}
	out := make([]HistoryEvent, 0, len(raw.Records))
	for _, r := range raw.Records {
		out = append(out, r.event())
	}
	return out, nil
}

// IndexerStat is Prowlarr's per-indexer activity over a period.
type IndexerStat struct {
	IndexerID         int     `json:"indexerId"`
	Name              string  `json:"indexerName"`
	Queries           int     `json:"numberOfQueries"`
	RSSQueries        int     `json:"numberOfRssQueries"`
	AuthQueries       int     `json:"numberOfAuthQueries"`
	Grabs             int     `json:"numberOfGrabs"`
	FailedQueries     int     `json:"numberOfFailedQueries"`
	FailedRSSQueries  int     `json:"numberOfFailedRssQueries"`
	FailedAuthQueries int     `json:"numberOfFailedAuthQueries"`
	FailedGrabs       int     `json:"numberOfFailedGrabs"`
	AvgResponseMs     float64 `json:"averageResponseTime"`
}

// IndexerStats returns Prowlarr's statistics between start and end.
// Prowlarr only. (Checked live 2026-11-10: the date range is honoured.)
func (c *Client) IndexerStats(ctx context.Context, start, end time.Time) ([]IndexerStat, error) {
	if c.flavor != Prowlarr {
		return nil, ErrUnsupported
	}
	q := url.Values{"startDate": {start.UTC().Format(time.RFC3339)}, "endDate": {end.UTC().Format(time.RFC3339)}}
	var raw struct {
		Indexers []IndexerStat `json:"indexers"`
	}
	if err := c.get(ctx, c.api("/indexerstats"), q, &raw); err != nil {
		return nil, err
	}
	return raw.Indexers, nil
}

// LogEntry is one application log line, already redacted.
type LogEntry struct {
	Time      time.Time `json:"time"`
	Level     string    `json:"level"`
	Logger    string    `json:"logger"`
	Message   string    `json:"message"`
	Exception string    `json:"exception,omitempty"` // type and first line only
}

const (
	maxLogEntries = 200
	maxLogText    = 600
)

// Logs returns the newest log entries at level "error" or "warn" (and above),
// newest first. Messages and exceptions are redacted and shortened here:
// a message is joined into one line, and an exception is cut to its first
// line before it is redacted (the stack trace under it is never shown). A
// record the client's last read returned with the same text keeps its
// redacted text (logcache.go).
func (c *Client) Logs(ctx context.Context, level string, n int) ([]LogEntry, error) {
	if level != "error" && level != "warn" {
		level = "error"
	}
	if n < 1 || n > maxLogEntries {
		n = maxLogEntries
	}
	q := url.Values{
		"page": {"1"}, "pageSize": {strconv.Itoa(n)},
		"sortKey": {"time"}, "sortDirection": {"descending"}, "level": {level},
	}
	var raw struct {
		Records []rawLog `json:"records"`
	}
	if err := c.get(ctx, c.api("/log"), q, &raw); err != nil {
		return nil, err
	}
	return logCacheOf(c).shown(raw.Records), nil
}

// flatten joins a multi-line log message into one line: Radarr puts the
// useful part ("UNIQUE constraint failed: ...") on the second line.
func flatten(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// Host is the lower-case host of the configured base URL.
func (c *Client) Host() string { return strings.ToLower(c.base.Hostname()) }
