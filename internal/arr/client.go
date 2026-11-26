// Package arr is a small, read-only client for the Sonarr and Radarr v3 APIs
// and the Prowlarr v1 API.
//
// Security properties (see SECURITY.md):
//   - only GET requests are ever issued;
//   - the API key travels in a header, never in a URL, and never appears in errors;
//   - redirects are not followed (a redirect cannot move the key to another host);
//   - no proxy from the environment is used, so the key goes only to the
//     configured host;
//   - responses are size-limited and requests time out;
//   - error text never echoes the response body or the request URL;
//   - log and health text is redacted here, so secrets never reach callers;
//   - provider settings are decoded field by field: a value is decoded only
//     for the setting names Queue Goblin uses, so secret fields (which the
//     applications return masked anyway) are never decoded.
package arr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Flavor selects which *arr application a Client talks to.
type Flavor string

const (
	Sonarr   Flavor = "sonarr"
	Radarr   Flavor = "radarr"
	Prowlarr Flavor = "prowlarr"
)

// ErrUnsupported is returned when a call does not exist for this flavor.
var ErrUnsupported = errors.New("not supported by this application")

const (
	maxBody  = 16 << 20 // 16 MiB per buffered response
	maxPages = 25
	pageSize = 200
	// maxHealthText bounds one health message, in bytes. It fits a folder
	// path of MaxPath characters (up to 4 bytes each) and the words around it.
	maxHealthText = 4*MaxPath + 1024
)

// timeout bounds one ordinary call. listTimeout bounds streaming a whole
// library listing, which takes longer on a large library. Variables so
// tests can lower them.
var (
	timeout     = 15 * time.Second
	listTimeout = 60 * time.Second
)

// MaxQueueEntries is the most queue entries QueueAll reads (25 pages of 200).
const MaxQueueEntries = maxPages * pageSize

// idleConnsPerHost is how many connections to one address (scheme, host
// and port) are kept open for the next call. A look sends 10 to 15 calls to
// each app at once; with Go's default of 2 kept, most of them opened a new
// connection (with https, a TLS handshake for Queue Goblin and the app). Open
// connections are not bounded (decision D2): with a bound of 8, a slow
// app's calls queued for a free connection, the wait counted against their
// time limit and 7 of 15 timed out, and apps behind the same address (a
// reverse proxy with a path per app) waited on the slow one.
const idleConnsPerHost = 8

// transport is Go's default transport without a proxy: HTTP_PROXY and the
// like are ignored, so the API key goes only to the configured host, as in
// the link probe. It keeps idleConnsPerHost connections per address for
// reuse and, as Go does, opens as many as the calls need; timeouts and
// HTTP/2 stay as Go sets them. Every Client shares it.
var transport = directTransport()

// directTransport is the package's one use of http.DefaultTransport: a
// clone whose Proxy is cleared at once (the read scan refuses any other
// use).
func directTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.MaxIdleConnsPerHost = idleConnsPerHost
	return t
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// maxListBody bounds a library listing (all series or all movies). Listings
// are decoded one element at a time, so memory stays small however large the
// library is. Real data (2026-11-10): about 14 KB per series and 6 KB per
// movie, so 16 MiB would have failed at roughly 1,150 series or 2,700 movies.
// A variable so tests can lower it.
var maxListBody int64 = 256 << 20

// Client is a read-only API client for one Sonarr or Radarr instance. It
// prints as "arr.Client(sonarr)": its app only, never the address or the
// key, for every fmt verb and in log/slog (String, GoString, Format,
// LogValue). The key sits behind a pointer to text, which fmt prints as an
// address even where it prints the fields instead of calling Format (%w
// with a format that is not a constant, a value copy, an unexported
// field); there the address can show (SECURITY.md, Known limits).
type Client struct {
	flavor Flavor
	base   *url.URL
	key    *string
	hc     *http.Client
	list   *http.Client // for streamed library listings (listTimeout)
}

// String gives "arr.Client(sonarr)": the app only.
func (c *Client) String() string {
	if c == nil {
		return "arr.Client(nil)"
	}
	return "arr.Client(" + string(c.flavor) + ")"
}

// GoString gives the same as String.
func (c *Client) GoString() string { return c.String() }

// Format gives the same as String for every verb and flag.
func (c *Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives the same as String in log/slog.
func (c *Client) LogValue() slog.Value { return slog.StringValue(c.String()) }

// New validates the base URL and API key and returns a Client.
// Errors deliberately never include the URL or the key.
func New(flavor Flavor, rawURL, apiKey string) (*Client, error) {
	if flavor != Sonarr && flavor != Radarr && flavor != Prowlarr {
		return nil, fmt.Errorf("unknown flavor %q", string(flavor))
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("%s: API key is empty", flavor)
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%s: URL must be http(s) with a host", flavor)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%s: URL must not contain credentials", flavor)
	}
	u.RawQuery, u.Fragment = "", ""
	key := strings.TrimSpace(apiKey)
	return &Client{
		flavor: flavor,
		base:   u,
		key:    &key,
		hc:     &http.Client{Timeout: timeout, Transport: transport, CheckRedirect: noRedirect},
		list:   &http.Client{Timeout: listTimeout, Transport: transport, CheckRedirect: noRedirect},
	}, nil
}

// Flavor reports which application this client talks to.
func (c *Client) Flavor() Flavor { return c.flavor }

// URL returns the configured base URL (it never contains credentials).
func (c *Client) URL() string { return c.base.String() }

// api prefixes a path with the flavor's API version.
func (c *Client) api(p string) string {
	if c.flavor == Prowlarr {
		return "/api/v1" + p
	}
	return "/api/v3" + p
}

// StatusPath is the unauthenticated-probe path for this flavor.
func (c *Client) StatusPath() string { return c.api("/system/status") }

// open issues a GET through hc and returns the response only if it is
// HTTP 200. The caller must close the body.
func (c *Client) open(ctx context.Context, hc *http.Client, path string, q url.Values) (*http.Response, error) {
	u := c.base.JoinPath(path)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot build request for %s", c.flavor, path)
	}
	req.Header.Set("X-Api-Key", *c.key)
	req.Header.Set("Accept", "application/json")

	req = req.WithContext(calllog.Trace(req.Context(), string(c.flavor))) // counts a new connection (F12)
	start := time.Now()
	recordReadAttempt(ctx, c.flavor)
	resp, err := hc.Do(req)
	// The API path Queue Goblin chose, never the configured base path, which can
	// hold a secret (as every other connector logs it).
	// Always: the call is counted by app kind even with trace lines off.
	calllog.Call(string(c.flavor), &http.Request{Method: req.Method, URL: &url.URL{Host: req.URL.Host, Path: path}}, resp, err, start)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drops the URL from the message
		}
		return nil, fmt.Errorf("%s: GET %s failed: %w", c.flavor, path, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: GET %s: HTTP %d", c.flavor, path, resp.StatusCode)
	}
	return resp, nil
}

// each streams a JSON array, decoding one element at a time into a fresh
// value of type T and passing it to fn. The whole listing has listTimeout,
// not the shorter limit of one ordinary call.
func each[T any](ctx context.Context, c *Client, path string, fn func(T)) error {
	resp, err := c.open(ctx, c.list, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	lr := &io.LimitedReader{R: resp.Body, N: maxListBody + 1}
	dec := json.NewDecoder(lr)
	fail := func(err error) error {
		if lr.N <= 0 {
			return fmt.Errorf("%s: GET %s: response larger than %d bytes", c.flavor, path, maxListBody)
		}
		if !jsonProblem(err) {
			return c.readFailure(path, err)
		}
		return fmt.Errorf("%s: GET %s: response is not the expected JSON", c.flavor, path)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return fail(err)
	}
	for dec.More() {
		var v T
		if err := dec.Decode(&v); err != nil {
			return fail(err)
		}
		fn(v)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
		return fail(err)
	}
	// Nothing but white space after the list: "[] {}" is not a list.
	if _, err := dec.Token(); err != io.EOF {
		return fail(err)
	}
	return nil
}

// jsonProblem reports whether a decode error is about the JSON itself
// (malformed, the wrong shape, or cut short) rather than about reading it.
func jsonProblem(err error) bool {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	return err == nil || errors.As(err, &se) || errors.As(err, &te) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// readFailure says why a response could not be read, without its text.
func (c *Client) readFailure(path string, err error) error {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return fmt.Errorf("%s: GET %s: timed out while reading the response", c.flavor, path)
	}
	return fmt.Errorf("%s: GET %s: read failed", c.flavor, path)
}

// get reads one answer from the app into out (see decode). It never
// memoizes, whatever ctx holds: each call is one read, so a fix-it action's
// live read sees the app as it is now. Only getOnce reads through a look
// memo (memo.go).
func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	resp, err := c.open(ctx, c.hc, path, q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return c.decode(path, resp.Body, out)
}

// decode reads one JSON answer of at most maxBody bytes into out. The
// result, errors included, is what reading the whole body and calling
// json.Unmarshal gives: an answer over maxBody is an error whatever it
// holds (never a decode of its first part), and so is anything but space
// after the value. On an error, out may hold part of the answer; callers
// never use it.
//
// A list made by listOf is decoded through a json.Decoder over a reader
// bounded at maxBody+1 bytes, one element at a time, so the list's text is
// never held whole. Anything else is read whole first: a json.Decoder
// holds a whole value too, in a buffer that grows by doubling, which
// allocates more than reading the body at once.
func (c *Client) decode(path string, body io.Reader, out any) error {
	rec := &readErr{r: body}
	lr := &io.LimitedReader{R: rec, N: maxBody + 1}
	var err error
	if l, ok := out.(jsonList); ok && l.streamable() {
		err = l.stream(json.NewDecoder(lr))
	} else {
		var b []byte
		if b, err = io.ReadAll(lr); err == nil && lr.N > 0 {
			err = json.Unmarshal(b, target(out))
		}
	}
	if rec.err == nil {
		// Read on to the cap, as reading the whole body first did, so an
		// answer over maxBody is a size error whatever went wrong first.
		_, _ = io.Copy(io.Discard, lr)
	}
	switch {
	case rec.err != nil:
		return c.readFailure(path, rec.err)
	case lr.N <= 0:
		return c.tooLarge(path)
	case err != nil:
		return c.notJSON(path)
	}
	return nil
}

// notJSON says an answer is not the JSON Queue Goblin expects, without its text.
func (c *Client) notJSON(path string) error {
	return fmt.Errorf("%s: GET %s: response is not the expected JSON", c.flavor, path)
}

// tooLarge says an answer is over maxBody.
func (c *Client) tooLarge(path string) error {
	return fmt.Errorf("%s: GET %s: response larger than %d bytes", c.flavor, path, maxBody)
}

// readErr passes reads through and keeps the first error other than the
// end of the body, so a broken connection is a read failure, never bad
// JSON.
type readErr struct {
	r   io.Reader
	err error
}

func (e *readErr) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && e.err == nil {
		e.err = err
	}
	return n, err
}

// jsonList is a slice that decode reads one element at a time.
type jsonList interface {
	// streamable reports whether stream gives json.Unmarshal's result.
	streamable() bool
	// stream decodes the one JSON list (or null) dec holds.
	stream(dec *json.Decoder) error
	// slice is the pointer to the slice, for json.Unmarshal.
	slice() any
}

// listOf has get decode a JSON list into *s one element at a time (see
// decode): for answers that are long lists, such as profiles, formats or
// indexers. T must not be a byte (JSON carries a byte slice as base64
// text).
func listOf[T any](s *[]T) jsonList { return list[T]{s: s} }

type list[T any] struct{ s *[]T }

func (l list[T]) slice() any { return l.s }

// streamable: only into a slice with no capacity, since json.Unmarshal
// would decode into the old elements of one that has it, and never into
// bytes.
func (l list[T]) streamable() bool {
	_, isByte := any(*new(T)).(byte)
	return l.s != nil && cap(*l.s) == 0 && !isByte
}

// stream decodes the list element by element and checks that nothing but
// space follows it. As with json.Unmarshal, null leaves the slice nil, an
// empty list makes it empty but not nil, and any other value is an error.
// The slice is set only when all of it decoded.
func (l list[T]) stream(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	var out []T // null
	switch tok {
	case nil:
	case json.Delim('['):
		out = []T{}
		for dec.More() {
			var v T
			if err := dec.Decode(&v); err != nil {
				return err
			}
			out = append(out, v)
		}
		if _, err := dec.Token(); err != nil { // the closing ]
			return err
		}
	default:
		return errNotJSONList
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errNotJSONList
	}
	*l.s = out
	return nil
}

// errNotJSONList says an answer is not one JSON list (or null).
var errNotJSONList = errors.New("not one JSON list")

// target is what json.Unmarshal decodes out into.
func target(out any) any {
	if l, ok := out.(jsonList); ok {
		return l.slice()
	}
	return out
}

// Item is a series (Sonarr) or movie (Radarr), normalised.
type Item struct {
	ID        int    `json:"id"`
	Title     string `json:"title"`
	Year      int    `json:"year,omitempty"`
	Path      string `json:"path,omitempty"`
	Monitored bool   `json:"monitored"`
	// Available is Radarr's isAvailable: the movie has reached its minimum
	// availability, so Radarr searches for it. Nil for Sonarr.
	Available *bool `json:"available,omitempty"`
	Have      int   `json:"have"`    // files present
	Total     int   `json:"total"`   // files expected (episodes or 1)
	Counted   bool  `json:"counted"` // Have and Total are known (Sonarr may send no statistics)
}

// QueueEntry is one download the application is tracking.
type QueueEntry struct {
	ID            int    `json:"id"`
	ItemID        int    `json:"itemId"`
	Title         string `json:"title"`
	Status        string `json:"status"`
	TrackedStatus string `json:"trackedStatus"`
	TrackedState  string `json:"trackedState"`
	// StatusMessages are the application's own reasons for the state.
	StatusMessages []StatusMessage `json:"statusMessages,omitempty"`
	// ErrorMessage is the download client's status text, relayed by the
	// application. NZBGet puts a "PAR Status: ... Unpack Status: ..." summary
	// here even when every step succeeded, so it is not necessarily an error.
	ErrorMessage string  `json:"errorMessage,omitempty"`
	Client       string  `json:"client,omitempty"`
	Indexer      string  `json:"indexer,omitempty"`
	Size         float64 `json:"size"`
	SizeLeft     float64 `json:"sizeLeft"`
	// HasFile reports whether the episode (Sonarr) or movie (Radarr) already
	// has a file, which makes this download an upgrade. Nil when unknown.
	HasFile *bool `json:"hasFile,omitempty"`
	// Item context embedded by the application (includeSeries/includeMovie),
	// so a queue can be shown without loading the whole library.
	ItemTitle string    `json:"itemTitle,omitempty"`
	ItemYear  int       `json:"itemYear,omitempty"`
	Episode   string    `json:"episode,omitempty"` // "S01E07" (Sonarr)
	Added     time.Time `json:"added,omitzero"`
	Protocol  string    `json:"protocol,omitempty"`
	// TimeLeft is the app's estimate of the time left (its timeleft), and
	// EstimatedCompletion when it expects the download done (its
	// estimatedCompletionTime). Each is zero when the app sent none or an
	// odd value. Neither holds a title or a path. They are decoded only:
	// out of the JSON, so out of the snapshot API, until a page shows them.
	TimeLeft            time.Duration `json:"-"`
	EstimatedCompletion time.Time     `json:"-"`
}

// StatusMessage is one group of reasons. File names the file or release the
// reasons refer to; it is empty when that is just the queue entry's own
// release name. File is a name, never a reason, and is never classified.
type StatusMessage struct {
	File     string   `json:"file,omitempty"`
	Messages []string `json:"messages"`
}

// Reasons returns every reason the application gave, without file names.
func (q QueueEntry) Reasons() []string {
	var out []string
	for _, sm := range q.StatusMessages {
		out = append(out, sm.Messages...)
	}
	return out
}

// HistoryEvent is one entry from the application's history.
type HistoryEvent struct {
	Type        string    `json:"type"`
	Date        time.Time `json:"date"`
	SourceTitle string    `json:"sourceTitle,omitempty"`
	Indexer     string    `json:"indexer,omitempty"`
	Client      string    `json:"client,omitempty"`
}

// HealthIssue is one entry from /api/v3/health.
type HealthIssue struct {
	Source  string `json:"source"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

type rawItem struct {
	ID        int    `json:"id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	Path      string `json:"path"`
	Monitored bool   `json:"monitored"`
	HasFile   bool   `json:"hasFile"`
	// IsAvailable is Radarr's; Sonarr does not send it.
	IsAvailable *bool `json:"isAvailable"`
	Statistics  *struct {
		EpisodeFileCount int `json:"episodeFileCount"`
		EpisodeCount     int `json:"episodeCount"`
	} `json:"statistics"`
}

// Find returns library items whose title contains query (case-insensitive).
func (c *Client) Find(ctx context.Context, query string) ([]Item, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	path := "/api/v3/movie"
	if c.flavor == Sonarr {
		path = "/api/v3/series"
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	var out []Item
	err := each(ctx, c, path, func(r rawItem) {
		if needle != "" && !strings.Contains(strings.ToLower(r.Title), needle) {
			return
		}
		it := Item{ID: r.ID, Title: r.Title, Year: r.Year, Path: r.Path, Monitored: r.Monitored}
		if c.flavor == Radarr {
			it.Available = r.IsAvailable
		}
		if c.flavor == Radarr {
			it.Total, it.Counted = 1, true
			if r.HasFile {
				it.Have = 1
			}
		} else if r.Statistics != nil {
			it.Have, it.Total, it.Counted = r.Statistics.EpisodeFileCount, r.Statistics.EpisodeCount, true
		}
		out = append(out, it)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type rawQueue struct {
	TotalRecords int `json:"totalRecords"`
	Records      []struct {
		ID                    int     `json:"id"`
		SeriesID              int     `json:"seriesId"`
		MovieID               int     `json:"movieId"`
		Title                 string  `json:"title"`
		Status                string  `json:"status"`
		TrackedDownloadStatus string  `json:"trackedDownloadStatus"`
		TrackedDownloadState  string  `json:"trackedDownloadState"`
		ErrorMessage          string  `json:"errorMessage"`
		DownloadClient        string  `json:"downloadClient"`
		Indexer               string  `json:"indexer"`
		Size                  float64 `json:"size"`
		SizeLeft              float64 `json:"sizeleft"`
		EpisodeHasFile        *bool   `json:"episodeHasFile"`
		StatusMessages        []struct {
			Title    string   `json:"title"`
			Messages []string `json:"messages"`
		} `json:"statusMessages"`
		Added    time.Time `json:"added"`
		Protocol string    `json:"protocol"`
		// Tolerant types: an odd value is zero, never a failed queue.
		Timeleft                text  `json:"timeleft"`
		EstimatedCompletionTime stamp `json:"estimatedCompletionTime"`
		Series                  *struct {
			Title string `json:"title"`
			Year  int    `json:"year"`
		} `json:"series"`
		Episode *struct {
			SeasonNumber  int   `json:"seasonNumber"`
			EpisodeNumber int   `json:"episodeNumber"`
			HasFile       *bool `json:"hasFile"`
		} `json:"episode"`
		Movie *struct {
			Title       string `json:"title"`
			Year        int    `json:"year"`
			HasFile     *bool  `json:"hasFile"`
			MovieFileID int    `json:"movieFileId"`
			MovieFile   *struct {
				ID int `json:"id"`
			} `json:"movieFile"`
		} `json:"movie"`
	} `json:"records"`
}

// Queue returns the queue's entries, at most MaxQueueEntries; see QueueAll.
func (c *Client) Queue(ctx context.Context) ([]QueueEntry, error) {
	out, _, err := c.QueueAll(ctx)
	return out, err
}

// QueueAll returns the queue's entries, each once, asking the app for the
// oldest first. It reads at most MaxQueueEntries; cut is true when the
// queue held more, so some entries were not read.
func (c *Client) QueueAll(ctx context.Context) (entries []QueueEntry, cut bool, err error) {
	if c.flavor == Prowlarr {
		return nil, false, ErrUnsupported
	}
	var out []QueueEntry
	seen := map[int]bool{}
	read := 0
	for page := 1; page <= maxPages; page++ {
		var raw rawQueue
		// A fixed order keeps the pages from shifting while downloads
		// progress (the default order is time left); an entry that moves
		// to another page anyway is kept once.
		q := url.Values{
			"page":          {strconv.Itoa(page)},
			"pageSize":      {strconv.Itoa(pageSize)},
			"sortKey":       {"added"},
			"sortDirection": {"ascending"},
		}
		// Downloads the app could not match to a series or movie are left
		// out unless asked for, and they are the classic stuck ones.
		if c.flavor == Sonarr {
			q.Set("includeSeries", "true")
			q.Set("includeEpisode", "true")
			q.Set("includeUnknownSeriesItems", "true")
		} else {
			q.Set("includeMovie", "true")
			q.Set("includeUnknownMovieItems", "true")
		}
		if err := c.get(ctx, "/api/v3/queue", q, &raw); err != nil {
			return nil, false, err
		}
		for _, r := range raw.Records {
			if r.ID != 0 {
				if seen[r.ID] {
					continue
				}
				seen[r.ID] = true
			}
			e := QueueEntry{
				ID: r.ID, ItemID: r.SeriesID, Title: r.Title, Status: r.Status,
				TrackedStatus: r.TrackedDownloadStatus, TrackedState: r.TrackedDownloadState,
				ErrorMessage: r.ErrorMessage, Client: r.DownloadClient, Indexer: r.Indexer,
				Size: r.Size, SizeLeft: r.SizeLeft,
			}
			e.Added, e.Protocol = r.Added, r.Protocol
			e.TimeLeft, _ = timeSpan(string(r.Timeleft))
			e.EstimatedCompletion = time.Time(r.EstimatedCompletionTime)
			if c.flavor == Radarr {
				e.ItemID = r.MovieID
				if r.Movie != nil {
					e.ItemTitle, e.ItemYear = r.Movie.Title, r.Movie.Year
					// Versions differ in which of these they send.
					has := (r.Movie.MovieFile != nil && r.Movie.MovieFile.ID > 0) || r.Movie.MovieFileID > 0 ||
						(r.Movie.HasFile != nil && *r.Movie.HasFile)
					e.HasFile = &has
				}
			} else {
				e.HasFile = r.EpisodeHasFile
				if r.Series != nil {
					e.ItemTitle, e.ItemYear = r.Series.Title, r.Series.Year
				}
				if r.Episode != nil {
					e.Episode = fmt.Sprintf("S%02dE%02d", r.Episode.SeasonNumber, r.Episode.EpisodeNumber)
					if e.HasFile == nil {
						e.HasFile = r.Episode.HasFile
					}
				}
			}
			for _, sm := range r.StatusMessages {
				file := sm.Title
				if file == r.Title {
					file = "" // the release name again; it is already in Title
				}
				e.StatusMessages = append(e.StatusMessages, StatusMessage{File: file, Messages: sm.Messages})
			}
			out = append(out, e)
		}
		read += len(raw.Records)
		if len(raw.Records) == 0 || read >= raw.TotalRecords {
			return out, false, nil
		}
	}
	return out, true, nil
}

// rawHistory decodes only the history fields Queue Goblin uses. An event's data
// holds more, such as a grab's download URL, which can carry Prowlarr's or
// an indexer's API key: those values are skipped by the decoder, never
// copied.
type rawHistory struct {
	EventType   string    `json:"eventType"`
	Date        time.Time `json:"date"`
	SourceTitle string    `json:"sourceTitle"`
	Data        struct {
		Indexer            text `json:"indexer"`
		DownloadClientName text `json:"downloadClientName"`
	} `json:"data"`
}

// text is a string that reads as "" from any other JSON value.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		s = ""
	}
	*t = text(s)
	return nil
}

// stamp is a time that reads as zero from null or any value that is not an
// RFC 3339 time, so an odd value never fails a whole answer.
type stamp time.Time

func (s *stamp) UnmarshalJSON(b []byte) error {
	var t time.Time
	if json.Unmarshal(b, &t) != nil {
		t = time.Time{}
	}
	*s = stamp(t)
	return nil
}

// maxSpanDays bounds a time span Queue Goblin keeps (about 274 years), well
// within a time.Duration.
const maxSpanDays = 99999

// timeSpan reads a .NET TimeSpan in its constant format,
// [d.]hh:mm:ss[.fffffff], as the apps send timeleft. A negative, odd or
// longer value is refused (0, false).
func timeSpan(s string) (time.Duration, bool) {
	parts := strings.Split(s, ":")
	if len(s) > 32 || len(parts) != 3 {
		return 0, false
	}
	days := 0
	if d, h, found := strings.Cut(parts[0], "."); found {
		n, ok := digits(d, 5)
		if !ok || n > maxSpanDays {
			return 0, false
		}
		days, parts[0] = n, h
	}
	hours, okH := digits(parts[0], 2)
	minutes, okM := digits(parts[1], 2)
	secs, frac, hasFrac := strings.Cut(parts[2], ".")
	seconds, okS := digits(secs, 2)
	if !okH || !okM || !okS || hours > 23 || minutes > 59 || seconds > 59 {
		return 0, false
	}
	var nanos int
	if hasFrac {
		f, okF := digits(frac, 7) // ticks of 100 ns
		if !okF {
			return 0, false
		}
		nanos = f
		for range 9 - len(frac) {
			nanos *= 10
		}
	}
	return time.Duration(days)*24*time.Hour + time.Duration(hours)*time.Hour +
		time.Duration(minutes)*time.Minute + time.Duration(seconds)*time.Second + time.Duration(nanos), true
}

// digits reads 1 to max decimal digits, and nothing else.
func digits(s string, max int) (int, bool) {
	if s == "" || len(s) > max {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

func (r rawHistory) event() HistoryEvent {
	return HistoryEvent{Type: r.EventType, Date: r.Date, SourceTitle: r.SourceTitle,
		Indexer: string(r.Data.Indexer), Client: string(r.Data.DownloadClientName)}
}

// History returns the history for one item, newest first.
func (c *Client) History(ctx context.Context, itemID int) ([]HistoryEvent, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	path, param := "/api/v3/history/movie", "movieId"
	if c.flavor == Sonarr {
		path, param = "/api/v3/history/series", "seriesId"
	}
	var raw []rawHistory
	if err := c.get(ctx, path, url.Values{param: {strconv.Itoa(itemID)}}, listOf(&raw)); err != nil {
		return nil, err
	}
	out := make([]HistoryEvent, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.event())
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date.After(out[j].Date) })
	return out, nil
}

// Health returns the application's own health warnings. Messages are
// redacted and shortened here, like log lines: an exception's text in a
// message can hold a URL with a key.
func (c *Client) Health(ctx context.Context) ([]HealthIssue, error) {
	var out []HealthIssue
	if err := c.getOnce(ctx, c.api("/health"), nil, listOf(&out)); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Source = clipName(out[i].Source)
		out[i].Type = clipName(out[i].Type)
		out[i].Message = redact.FirstLine(redact.Text(oneLine(out[i].Message)), maxHealthText)
	}
	return out, nil
}

// oneLine joins the lines of a message with spaces, keeping other spacing
// (a folder path in it must stay as it is).
var oneLine = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace
