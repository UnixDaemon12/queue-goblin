package arr

// Live reads for Queue Goblin's fix-it actions (docs/actions.md).
// Each one is a GET through the package's one request builder (open, by
// way of get or each), with the key in the X-Api-Key header. These reads
// serve only the actions, and nothing calls them yet: no action can run.
// The callers will make them only while the action's verb is on and
// Queue Goblin is not under lockdown, and what they return will live in memory
// for one preview or run. Download ids, output paths and history data
// never reach the snapshot, the action log, a log line or a page.
//
// Ids read from an app are checked before use (S26). A download id is used
// only when it fits downloadIDPattern, and goes into a query only through
// url.Values.Set. Every record an app returns is compared with what was
// asked for, because the apps drop a filter they cannot apply and return
// everything instead: history with an empty or odd downloadId is every grab
// in the library, and /movie without tmdbId is the whole library. A record
// that does not match is ignored where a list may hold others (history,
// lookups), and fails the read where the answer must be exactly what was
// asked for (reads by id): ErrLiveMismatch, and the action sends nothing.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Errors of the live reads. Each says what is wrong and nothing the app
// sent, so it can be shown and logged as it is.
var (
	// ErrBadDownloadID: the download id is empty or does not fit the
	// pattern, so Queue Goblin cannot ask the app about it.
	ErrBadDownloadID = errors.New("the download id is empty or not one Queue Goblin can check")
	// ErrNotInQueue: the live queue no longer holds the entry.
	ErrNotInQueue = errors.New("the app no longer lists it in its queue")
	// ErrQueueCut: the queue holds more than MaxQueueEntries, so the whole
	// download cannot be checked.
	ErrQueueCut = errors.New("the queue is longer than Queue Goblin reads")
	// ErrLiveMismatch: the answer is not exactly what was asked for.
	ErrLiveMismatch = errors.New("the app answered with records Queue Goblin did not ask for")
	// ErrNoTvdbID: a series lookup without a positive TVDB id (3.5 read 4).
	// Seerr deletes such a request on retry, and a TMDB id alone misses the
	// series Sonarr stored before it kept TMDB ids.
	ErrNoTvdbID = errors.New("there is no TVDB id for this show, so Queue Goblin cannot check Sonarr")
)

// downloadIDPattern is what a download id must look like before Queue Goblin uses
// it (S26): torrent hashes, SABnzbd's nzo ids and NZBGet's numbers fit.
var downloadIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// ValidDownloadID reports whether id fits the download id pattern.
func ValidDownloadID(id string) bool { return downloadIDPattern.MatchString(id) }

const (
	maxLiveID      = 1<<31 - 1 // the apps' ids are 32-bit
	maxSearchIDs   = 10        // most episodes one live episode read asks for
	maxSeason      = 999
	grabPages      = 4   // pages of a download's grab history read at most
	grabPageSize   = 250 // records per grab history page
	eventPageSize  = 10  // records per follow-up history read
	maxLiveText    = 200 // characters of a name or message kept
	historyPath    = "/api/v3/history"
	queuePath      = "/api/v3/queue"
	settingsPath   = "/api/v3/config/downloadclient"
	episodePath    = "/api/v3/episode"
	movieListPath  = "/api/v3/movie"
	seriesListPath = "/api/v3/series"
)

func liveID(id int) bool { return id > 0 && id <= maxLiveID }

// externalID keeps a TVDB or TMDB id an app sent only when it is a real
// one (1 to 2^31-1); 0, "none", otherwise, so two missing ids never match
// by way of a negative number (S26, S27).
func externalID(id int) int {
	if liveID(id) {
		return id
	}
	return 0
}

// errNotList is how liveList refuses an answer that is not a JSON list.
var errNotList = errors.New("not a JSON list")

// liveList is a list in an action read's answer. The apps answer [] for
// none, so anything else (null, an object, a string) fails to decode and
// fails the read: a broken app or proxy never reads as "not in the app",
// "no grab" or "an empty queue" (S26). A liveList left nil after decoding
// was absent, or the whole answer was null; the readers refuse that too.
type liveList[T any] []T

func (l *liveList[T]) UnmarshalJSON(b []byte) error {
	if b = bytes.TrimSpace(b); len(b) == 0 || b[0] != '[' {
		return errNotList
	}
	var v []T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v == nil {
		v = []T{}
	}
	*l = v
	return nil
}

func (c *Client) liveMismatch(path string) error {
	return fmt.Errorf("%s: GET %s: %w", c.flavor, path, ErrLiveMismatch)
}

// notList is the error of an answer whose list is absent or null.
func (c *Client) notList(path string) error {
	return fmt.Errorf("%s: GET %s: response is not the expected JSON", c.flavor, path)
}

// needs refuses a read this application does not have.
func (c *Client) needs(flavors ...Flavor) error {
	if !slices.Contains(flavors, c.flavor) {
		return ErrUnsupported
	}
	return nil
}

// liveTime parses an app's time stamp; zero when absent or not a time.
func liveTime(t text) time.Time {
	v, _ := time.Parse(time.RFC3339Nano, string(t))
	return v
}

func dropControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// liveText is a name read live (a title), cleaned for a page or a record:
// no control characters, trimmed, at most maxLiveText characters (S16).
func liveText(s string) string {
	return clipRunes(strings.TrimSpace(dropControl(s)), maxLiveText)
}

// hiddenText is how a Hidden value prints.
const hiddenText = "[hidden]"

// Hidden is a value read live that Queue Goblin uses for matching only and never
// shows, stores or logs: a download id or an output path (S24, S26). Every
// fmt verb prints "[hidden]" where fmt can call Format: alone, or inside a
// struct, a slice or a pointer through exported fields, so log/slog's text
// handler does too. Through an unexported field fmt cannot call Format and
// prints the fields instead; the value sits behind a pointer, which fmt
// prints below the top level as an address only. encoding/json sees no
// exported field. Only Value gives the value. The zero Hidden holds "".
// Hidden cannot be compared with ==: compare Value.
type Hidden struct {
	v *string
	_ [0]func() // not comparable: == would compare the pointers
}

func hide(s string) Hidden { return Hidden{v: &s} }

// Value is the value itself, for an exact comparison or a query parameter
// set with url.Values.Set; never for text.
func (h Hidden) Value() string {
	if h.v == nil {
		return ""
	}
	return *h.v
}

// String prints the placeholder.
func (Hidden) String() string { return hiddenText }

// Format prints the placeholder for every verb, %#v included.
func (Hidden) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, hiddenText) }

// GoString gives "[hidden]" for %#v.
func (Hidden) GoString() string { return hiddenText }

// LogValue prints the placeholder in log/slog, its JSON handler included.
func (Hidden) LogValue() slog.Value { return slog.StringValue(hiddenText) }

// LiveEntry is one queue entry as an action reads it live. Entry is the view
// the snapshot keeps, decoded the same way, so a verdict re-derived from it
// is the snapshot's verdict. The other fields are for matching only and
// never leave memory (S26, 3.1).
type LiveEntry struct {
	Entry QueueEntry
	// DownloadID is the app's id for the download, kept only when it fits
	// the pattern; "" when it is absent or does not fit.
	DownloadID Hidden `json:"-"`
	SeriesID   int    // Sonarr
	EpisodeID  int    // Sonarr
	MovieID    int    // Radarr
	// OutputPath is where the download sits, as the app reports it, for the
	// usenet folder check; "" when absent, longer than MaxPath or holding a
	// control character.
	OutputPath Hidden `json:"-"`
}

// String gives "arr.LiveEntry": a live entry holds Hidden values, so it
// prints its name only, for every fmt verb and in log/slog (GoString,
// Format, LogValue), as the module's credential rule asks of every holder
// of a hidden value.
func (LiveEntry) String() string { return "arr.LiveEntry" }

// GoString gives the same as String.
func (e LiveEntry) GoString() string { return e.String() }

// Format gives the same as String for every verb and flag.
func (e LiveEntry) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, e.String()) }

// LogValue gives the same as String in log/slog.
func (e LiveEntry) LogValue() slog.Value { return slog.StringValue(e.String()) }

// LiveQueue is the whole queue read live. Cut is set when it held more
// than MaxQueueEntries entries, so some were not read.
type LiveQueue struct {
	Entries []LiveEntry
	Cut     bool
}

// rawLiveQueue decodes what QueueAll decodes, plus the live fields.
type rawLiveQueue struct {
	TotalRecords int `json:"totalRecords"`
	Records      liveList[struct {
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
		Series   *struct {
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
		// Live only.
		EpisodeID  int  `json:"episodeId"`
		DownloadID text `json:"downloadId"`
		OutputPath text `json:"outputPath"`
	}] `json:"records"`
}

// livePath keeps an output path only when Queue Goblin can compare it.
func livePath(p string) string {
	if p == "" || !utf8.ValidString(p) || utf8.RuneCountInString(p) > MaxPath || strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return ""
	}
	return p
}

// LiveQueue reads the whole queue, as QueueAll does (the same calls), and
// keeps each entry's live fields for an action (3.1, 3.3). An entry repeated
// on a later page counts once, as in the snapshot. The queue is cut (and
// Download refuses, S26) when a page's count is absent or below the
// records it holds, when a page brings no record not seen before (the
// app's paging cannot be trusted), or when the entries read at the end are
// fewer than the largest count the app gave. A record without a real id
// (null, {}, 0, negative or past 2^31-1) fails the read.
func (c *Client) LiveQueue(ctx context.Context) (LiveQueue, error) {
	if err := c.needs(Sonarr, Radarr); err != nil {
		return LiveQueue{}, err
	}
	var out LiveQueue
	seen := map[int]bool{}
	read, total := 0, 0
	for page := 1; page <= maxPages; page++ {
		var raw rawLiveQueue
		q := url.Values{
			"page":          {strconv.Itoa(page)},
			"pageSize":      {strconv.Itoa(pageSize)},
			"sortKey":       {"added"},
			"sortDirection": {"ascending"},
		}
		if c.flavor == Sonarr {
			q.Set("includeSeries", "true")
			q.Set("includeEpisode", "true")
			q.Set("includeUnknownSeriesItems", "true")
		} else {
			q.Set("includeMovie", "true")
			q.Set("includeUnknownMovieItems", "true")
		}
		if err := c.get(ctx, queuePath, q, &raw); err != nil {
			return LiveQueue{}, err
		}
		if raw.Records == nil {
			return LiveQueue{}, c.notList(queuePath)
		}
		fresh := 0
		for _, r := range raw.Records {
			// Every queue record has a real id: a null, {} or id-less record
			// would pad the count in place of a record never read, or join a
			// download's set as entry 0 (S26).
			if !liveID(r.ID) {
				return LiveQueue{}, c.liveMismatch(queuePath)
			}
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			fresh++
			// The snapshot's view, exactly as QueueAll builds it.
			e := QueueEntry{
				ID: r.ID, ItemID: r.SeriesID, Title: r.Title, Status: r.Status,
				TrackedStatus: r.TrackedDownloadStatus, TrackedState: r.TrackedDownloadState,
				ErrorMessage: r.ErrorMessage, Client: r.DownloadClient, Indexer: r.Indexer,
				Size: r.Size, SizeLeft: r.SizeLeft,
			}
			e.Added, e.Protocol = r.Added, r.Protocol
			live := LiveEntry{OutputPath: hide(livePath(string(r.OutputPath)))}
			if id := string(r.DownloadID); ValidDownloadID(id) {
				live.DownloadID = hide(id)
			}
			if c.flavor == Radarr {
				e.ItemID = r.MovieID
				live.MovieID = r.MovieID
				if r.Movie != nil {
					e.ItemTitle, e.ItemYear = r.Movie.Title, r.Movie.Year
					has := (r.Movie.MovieFile != nil && r.Movie.MovieFile.ID > 0) || r.Movie.MovieFileID > 0 ||
						(r.Movie.HasFile != nil && *r.Movie.HasFile)
					e.HasFile = &has
				}
			} else {
				live.SeriesID, live.EpisodeID = r.SeriesID, r.EpisodeID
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
					file = ""
				}
				e.StatusMessages = append(e.StatusMessages, StatusMessage{File: file, Messages: sm.Messages})
			}
			live.Entry = e
			out.Entries = append(out.Entries, live)
		}
		read += len(raw.Records)
		total = max(total, raw.TotalRecords)
		if len(raw.Records) == 0 {
			// An empty page ends the queue; it is whole only if the app
			// served every record it counted.
			out.Cut = len(out.Entries) < total
			return out, nil
		}
		if raw.TotalRecords < len(raw.Records) || fresh == 0 {
			// The app counts fewer records than this page holds (no
			// count, or a negative one), or the page only repeats records
			// already read: the whole set cannot be known, so it is cut
			// and Download refuses (S26).
			out.Cut = true
			return out, nil
		}
		if read >= raw.TotalRecords {
			out.Cut = len(out.Entries) < total
			return out, nil
		}
	}
	out.Cut = true
	return out, nil
}

// Download returns every entry of the download that queue entry queueID
// belongs to: the entries whose download id is exactly equal, lowest queue
// id first. A cut queue (ErrQueueCut), a gone entry (ErrNotInQueue) and a
// download id that is empty or does not fit (ErrBadDownloadID) refuse.
func (q LiveQueue) Download(queueID int) ([]LiveEntry, error) {
	if q.Cut {
		return nil, ErrQueueCut
	}
	i := slices.IndexFunc(q.Entries, func(e LiveEntry) bool { return queueID > 0 && e.Entry.ID == queueID })
	if i < 0 {
		return nil, ErrNotInQueue
	}
	id := q.Entries[i].DownloadID.Value()
	if !ValidDownloadID(id) {
		return nil, ErrBadDownloadID
	}
	var set []LiveEntry
	for _, e := range q.Entries {
		if e.DownloadID.Value() == id {
			set = append(set, e)
		}
	}
	slices.SortStableFunc(set, func(a, b LiveEntry) int { return a.Entry.ID - b.Entry.ID })
	return set, nil
}

// History event names as the apps send them, and the numbers the history
// filter takes (the same in Sonarr and Radarr).
const (
	eventGrabbed  = "grabbed"
	eventImported = "downloadFolderImported"
	eventFailed   = "downloadFailed"
)

// LiveGrab is one "grabbed" history record of a download.
type LiveGrab struct {
	ItemID int // the episode (Sonarr) or movie (Radarr); 0 when the record had none
	Date   time.Time
	// ReleaseSource is data.releaseSource, the only part of a record's data
	// Queue Goblin decodes: a plain word such as "Rss" or "InteractiveSearch", or
	// "" when absent or anything else.
	ReleaseSource string
}

// Interactive reports whether the release came from an interactive search,
// as the app decides it (its own enum parse of the stored word).
func (g LiveGrab) Interactive() bool { return g.ReleaseSource == "InteractiveSearch" }

// LiveGrabs is a download's grab history: the records whose decoded event
// type is "grabbed" and whose download id is exactly the one asked for.
// Complete is false when Queue Goblin could not read it all (a fourth full page),
// or a record held no item id: the re-search set is then unknown.
type LiveGrabs struct {
	Records  []LiveGrab
	Complete bool
}

// ItemIDs is the re-search set: the distinct episode (or movie) ids of the
// records, in order.
func (h LiveGrabs) ItemIDs() []int {
	var ids []int
	for _, r := range h.Records {
		if r.ItemID > 0 && !slices.Contains(ids, r.ItemID) {
			ids = append(ids, r.ItemID)
		}
	}
	slices.Sort(ids)
	return ids
}

// Newest is the latest record by date (the first of equals).
func (h LiveGrabs) Newest() (LiveGrab, bool) {
	if len(h.Records) == 0 {
		return LiveGrab{}, false
	}
	n := h.Records[0]
	for _, r := range h.Records[1:] {
		if r.Date.After(n.Date) {
			n = r
		}
	}
	return n, true
}

var releaseWord = regexp.MustCompile(`^[A-Za-z]{1,40}$`)

// rawGrab is a grab record: the named fields and data.releaseSource. A grab's
// data also holds the download URL, the NZB info URL, the guid and the info
// hash, any of which can carry an indexer key; the decoder skips them.
type rawGrab struct {
	EventType  text `json:"eventType"`
	DownloadID text `json:"downloadId"`
	EpisodeID  int  `json:"episodeId"`
	MovieID    int  `json:"movieId"`
	Date       text `json:"date"`
	Data       struct {
		ReleaseSource text `json:"releaseSource"`
	} `json:"data"`
}

// rawDownloadEvent is a follow-up record: no data at all.
type rawDownloadEvent struct {
	EventType  text `json:"eventType"`
	DownloadID text `json:"downloadId"`
	EpisodeID  int  `json:"episodeId"`
	MovieID    int  `json:"movieId"`
	Date       text `json:"date"`
}

// rawItemEvent is a record read by item: no download id and no data.
type rawItemEvent struct {
	EventType text `json:"eventType"`
	EpisodeID int  `json:"episodeId"`
	MovieID   int  `json:"movieId"`
	Date      text `json:"date"`
}

func (c *Client) itemOf(episode, movie int) int {
	if c.flavor == Radarr {
		return movie
	}
	return episode
}

// LiveGrabs reads the grab history of one download (3.1 read 3): pages 1 to
// 4 of 250 records, newest first, filtered by the app on downloadId and
// "grabbed" (eventType 1), and matched again here record by record.
func (c *Client) LiveGrabs(ctx context.Context, downloadID string) (LiveGrabs, error) {
	if err := c.needs(Sonarr, Radarr); err != nil {
		return LiveGrabs{}, err
	}
	if !ValidDownloadID(downloadID) {
		return LiveGrabs{}, fmt.Errorf("%s: %w", c.flavor, ErrBadDownloadID)
	}
	var out LiveGrabs
	incomplete := false
	for page := 1; page <= grabPages; page++ {
		q := url.Values{"page": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(grabPageSize)}, "eventType": {"1"}}
		q.Set("downloadId", downloadID)
		var raw struct {
			Records liveList[rawGrab] `json:"records"`
		}
		if err := c.get(ctx, historyPath, q, &raw); err != nil {
			return LiveGrabs{}, err
		}
		if raw.Records == nil {
			return LiveGrabs{}, c.notList(historyPath)
		}
		if len(raw.Records) > grabPageSize {
			return LiveGrabs{}, c.liveMismatch(historyPath) // the app did not page as asked
		}
		for _, r := range raw.Records {
			if string(r.EventType) != eventGrabbed || string(r.DownloadID) != downloadID {
				continue
			}
			g := LiveGrab{ItemID: c.itemOf(r.EpisodeID, r.MovieID), Date: liveTime(r.Date)}
			if g.ItemID <= 0 {
				g.ItemID, incomplete = 0, true
			}
			if w := string(r.Data.ReleaseSource); releaseWord.MatchString(w) {
				g.ReleaseSource = w
			}
			out.Records = append(out.Records, g)
		}
		if len(raw.Records) < grabPageSize {
			out.Complete = !incomplete
			return out, nil
		}
	}
	return out, nil // a full fourth page: there may be more
}

// LiveEventKind is a follow-up history record kind, by its filter number.
type LiveEventKind int

// The two kinds a follow-up reads.
const (
	LiveEventImported LiveEventKind = 3 // downloadFolderImported, after an import retry
	LiveEventFailed   LiveEventKind = 4 // downloadFailed, written by a blocklisting removal
)

// LiveEvent is one matched history record of an item.
type LiveEvent struct {
	ItemID int // the episode (Sonarr) or movie (Radarr)
	Date   time.Time
}

// LiveEvents reads the newest 10 history records of one kind for a download
// (the follow-ups of 3.1 and 3.3) and keeps those whose decoded event type
// is that kind and whose download id is exactly equal.
func (c *Client) LiveEvents(ctx context.Context, downloadID string, kind LiveEventKind) ([]LiveEvent, error) {
	if err := c.needs(Sonarr, Radarr); err != nil {
		return nil, err
	}
	var name string
	switch kind {
	case LiveEventImported:
		name = eventImported
	case LiveEventFailed:
		name = eventFailed
	default:
		return nil, fmt.Errorf("%s: history kind %d is not one Queue Goblin reads", c.flavor, int(kind))
	}
	if !ValidDownloadID(downloadID) {
		return nil, fmt.Errorf("%s: %w", c.flavor, ErrBadDownloadID)
	}
	q := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(eventPageSize)}, "eventType": {strconv.Itoa(int(kind))}}
	q.Set("downloadId", downloadID)
	var raw struct {
		Records liveList[rawDownloadEvent] `json:"records"`
	}
	if err := c.get(ctx, historyPath, q, &raw); err != nil {
		return nil, err
	}
	if raw.Records == nil {
		return nil, c.notList(historyPath)
	}
	if len(raw.Records) > eventPageSize {
		return nil, c.liveMismatch(historyPath)
	}
	var out []LiveEvent
	for _, r := range raw.Records {
		if string(r.EventType) == name && string(r.DownloadID) == downloadID {
			out = append(out, LiveEvent{ItemID: c.itemOf(r.EpisodeID, r.MovieID), Date: liveTime(r.Date)})
		}
	}
	return out, nil
}

// LiveItemGrabs reads the newest 10 grab records of one episode (Sonarr) or
// movie (Radarr), to tell whether a search grabbed something (3.2), and
// keeps those whose decoded event type is "grabbed" and whose item is that
// one. The caller compares the dates with the command's start.
func (c *Client) LiveItemGrabs(ctx context.Context, itemID int) ([]LiveEvent, error) {
	if err := c.needs(Sonarr, Radarr); err != nil {
		return nil, err
	}
	if !liveID(itemID) {
		return nil, fmt.Errorf("%s: item id %d is not one Queue Goblin asks about", c.flavor, itemID)
	}
	q := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(eventPageSize)}, "eventType": {"1"}}
	if c.flavor == Radarr {
		q.Set("movieIds", strconv.Itoa(itemID))
	} else {
		q.Set("episodeId", strconv.Itoa(itemID))
	}
	var raw struct {
		Records liveList[rawItemEvent] `json:"records"`
	}
	if err := c.get(ctx, historyPath, q, &raw); err != nil {
		return nil, err
	}
	if raw.Records == nil {
		return nil, c.notList(historyPath)
	}
	if len(raw.Records) > eventPageSize {
		return nil, c.liveMismatch(historyPath)
	}
	var out []LiveEvent
	for _, r := range raw.Records {
		if id := c.itemOf(r.EpisodeID, r.MovieID); string(r.EventType) == eventGrabbed && id == itemID {
			out = append(out, LiveEvent{ItemID: id, Date: liveTime(r.Date)})
		}
	}
	return out, nil
}

// LiveSettings are the download handling settings the actions depend on.
type LiveSettings struct {
	RedownloadFailed            bool // autoRedownloadFailed
	RedownloadFailedInteractive bool // autoRedownloadFailedFromInteractiveSearch
	CompletedHandling           bool // enableCompletedDownloadHandling
}

// LiveSettings reads /config/downloadclient. A setting the app did not send
// fails the read: an absent setting must not read as "off".
func (c *Client) LiveSettings(ctx context.Context) (LiveSettings, error) {
	if err := c.needs(Sonarr, Radarr); err != nil {
		return LiveSettings{}, err
	}
	var raw struct {
		Completed   *bool `json:"enableCompletedDownloadHandling"`
		Redownload  *bool `json:"autoRedownloadFailed"`
		Interactive *bool `json:"autoRedownloadFailedFromInteractiveSearch"`
	}
	if err := c.get(ctx, settingsPath, nil, &raw); err != nil {
		return LiveSettings{}, err
	}
	if raw.Completed == nil || raw.Redownload == nil || raw.Interactive == nil {
		return LiveSettings{}, fmt.Errorf("%s: GET %s: the answer lacks a setting Queue Goblin needs", c.flavor, settingsPath)
	}
	return LiveSettings{RedownloadFailed: *raw.Redownload, RedownloadFailedInteractive: *raw.Interactive, CompletedHandling: *raw.Completed}, nil
}

// LiveEpisode is one Sonarr episode read live.
type LiveEpisode struct {
	ID, SeriesID   int
	Season, Number int
	Monitored      bool
	AirDate        time.Time // airDateUtc; zero when the app has none
	HasFile        bool
	LastSearch     time.Time // lastSearchTime; zero when never searched
	// CutoffNotMet is episodeFile.qualityCutoffNotMet (the read by ids only).
	CutoffNotMet bool
	// SceneSeason is sceneSeasonNumber (the season read only); nil when the
	// app sends none.
	SceneSeason *int
}

type rawEpisodeByID struct {
	ID             int  `json:"id"`
	SeriesID       int  `json:"seriesId"`
	SeasonNumber   int  `json:"seasonNumber"`
	EpisodeNumber  int  `json:"episodeNumber"`
	Monitored      bool `json:"monitored"`
	AirDateUtc     text `json:"airDateUtc"`
	HasFile        bool `json:"hasFile"`
	LastSearchTime text `json:"lastSearchTime"`
	EpisodeFile    *struct {
		QualityCutoffNotMet bool `json:"qualityCutoffNotMet"`
	} `json:"episodeFile"`
}

type rawSeasonEpisode struct {
	ID                int  `json:"id"`
	SeriesID          int  `json:"seriesId"`
	SeasonNumber      int  `json:"seasonNumber"`
	EpisodeNumber     int  `json:"episodeNumber"`
	Monitored         bool `json:"monitored"`
	AirDateUtc        text `json:"airDateUtc"`
	HasFile           bool `json:"hasFile"`
	LastSearchTime    text `json:"lastSearchTime"`
	SceneSeasonNumber *int `json:"sceneSeasonNumber"`
}

// LiveEpisodes reads 1 to 10 episodes by id, with their files' cutoff state
// (3.2). The answer must hold exactly the ids asked for, each once (S26).
// The episodes come back in id order.
func (c *Client) LiveEpisodes(ctx context.Context, ids []int) ([]LiveEpisode, error) {
	if err := c.needs(Sonarr); err != nil {
		return nil, err
	}
	if len(ids) == 0 || len(ids) > maxSearchIDs {
		return nil, fmt.Errorf("%s: an episode read asks for 1 to %d episodes", c.flavor, maxSearchIDs)
	}
	asked := map[int]bool{}
	q := url.Values{"includeEpisodeFile": {"true"}}
	for _, id := range ids {
		if !liveID(id) || asked[id] {
			return nil, fmt.Errorf("%s: episode id %d is not one Queue Goblin asks about", c.flavor, id)
		}
		asked[id] = true
		q.Add("episodeIds", strconv.Itoa(id))
	}
	var raw liveList[rawEpisodeByID]
	if err := c.get(ctx, episodePath, q, &raw); err != nil {
		return nil, err
	}
	if len(raw) != len(ids) {
		return nil, c.liveMismatch(episodePath)
	}
	out := make([]LiveEpisode, 0, len(raw))
	for _, r := range raw {
		if !asked[r.ID] {
			return nil, c.liveMismatch(episodePath) // another id, or one twice
		}
		delete(asked, r.ID)
		e := LiveEpisode{ID: r.ID, SeriesID: r.SeriesID, Season: r.SeasonNumber, Number: r.EpisodeNumber, Monitored: r.Monitored,
			AirDate: liveTime(r.AirDateUtc), HasFile: r.HasFile, LastSearch: liveTime(r.LastSearchTime)}
		if r.EpisodeFile != nil {
			e.CutoffNotMet = r.EpisodeFile.QualityCutoffNotMet
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b LiveEpisode) int { return a.ID - b.ID })
	return out, nil
}

// LiveSeasonEpisodes reads every episode of one season of a series (3.1
// read 5, 3.2). Each record must belong to that series and season, with a
// distinct id (S26). Season 0 (specials) is never read: actions never
// search it. The episodes come back in episode number order.
func (c *Client) LiveSeasonEpisodes(ctx context.Context, seriesID, season int) ([]LiveEpisode, error) {
	if err := c.needs(Sonarr); err != nil {
		return nil, err
	}
	if !liveID(seriesID) || season < 1 || season > maxSeason {
		return nil, fmt.Errorf("%s: series %d season %d is not one Queue Goblin asks about", c.flavor, seriesID, season)
	}
	q := url.Values{"seriesId": {strconv.Itoa(seriesID)}, "seasonNumber": {strconv.Itoa(season)}}
	var raw liveList[rawSeasonEpisode]
	if err := c.get(ctx, episodePath, q, &raw); err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	out := make([]LiveEpisode, 0, len(raw))
	for _, r := range raw {
		if !liveID(r.ID) || seen[r.ID] || r.SeriesID != seriesID || r.SeasonNumber != season {
			return nil, c.liveMismatch(episodePath)
		}
		seen[r.ID] = true
		out = append(out, LiveEpisode{ID: r.ID, SeriesID: r.SeriesID, Season: r.SeasonNumber, Number: r.EpisodeNumber, Monitored: r.Monitored,
			AirDate: liveTime(r.AirDateUtc), HasFile: r.HasFile, LastSearch: liveTime(r.LastSearchTime), SceneSeason: r.SceneSeasonNumber})
	}
	slices.SortStableFunc(out, func(a, b LiveEpisode) int {
		if a.Number != b.Number {
			return a.Number - b.Number
		}
		return a.ID - b.ID
	})
	return out, nil
}

// LiveSeason is one season of a series, with the app's counts.
type LiveSeason struct {
	Number    int
	Monitored bool
	Counted   bool // the app sent statistics; the counts below are known
	Files     int  // episodeFileCount
	Episodes  int  // episodeCount: aired, monitored episodes
	Total     int  // totalEpisodeCount
}

// LiveSeries is one Sonarr series read live.
type LiveSeries struct {
	ID        int
	Title     string // cleaned, at most 200 characters
	TvdbID    int
	Type      string // "standard", "daily" or "anime"; "" for anything else
	Monitored bool
	Seasons   []LiveSeason
}

// LiveSeries reads one series by id (3.1 read 5, 3.2). The answer must be
// that series, with a seasons list (S26).
func (c *Client) LiveSeries(ctx context.Context, id int) (LiveSeries, error) {
	if err := c.needs(Sonarr); err != nil {
		return LiveSeries{}, err
	}
	if !liveID(id) {
		return LiveSeries{}, fmt.Errorf("%s: series id %d is not one Queue Goblin asks about", c.flavor, id)
	}
	path := c.api("/series/" + strconv.Itoa(id))
	var raw struct {
		ID         int  `json:"id"`
		Title      text `json:"title"`
		TvdbID     int  `json:"tvdbId"`
		SeriesType text `json:"seriesType"`
		Monitored  bool `json:"monitored"`
		Seasons    []struct {
			SeasonNumber int  `json:"seasonNumber"`
			Monitored    bool `json:"monitored"`
			Statistics   *struct {
				EpisodeFileCount  int `json:"episodeFileCount"`
				EpisodeCount      int `json:"episodeCount"`
				TotalEpisodeCount int `json:"totalEpisodeCount"`
			} `json:"statistics"`
		} `json:"seasons"`
	}
	if err := c.get(ctx, path, nil, &raw); err != nil {
		return LiveSeries{}, err
	}
	if raw.ID != id {
		return LiveSeries{}, c.liveMismatch(path)
	}
	if raw.Seasons == nil { // null or absent: Sonarr sends [] for none (S26)
		return LiveSeries{}, c.notList(path)
	}
	s := LiveSeries{ID: raw.ID, Title: liveText(string(raw.Title)), TvdbID: externalID(raw.TvdbID), Monitored: raw.Monitored}
	switch t := string(raw.SeriesType); t {
	case "standard", "daily", "anime":
		s.Type = t
	}
	seen := map[int]bool{}
	for _, se := range raw.Seasons {
		if se.SeasonNumber < 0 || seen[se.SeasonNumber] {
			return LiveSeries{}, c.liveMismatch(path)
		}
		seen[se.SeasonNumber] = true
		ls := LiveSeason{Number: se.SeasonNumber, Monitored: se.Monitored}
		if st := se.Statistics; st != nil {
			ls.Counted, ls.Files, ls.Episodes, ls.Total = true, st.EpisodeFileCount, st.EpisodeCount, st.TotalEpisodeCount
		}
		s.Seasons = append(s.Seasons, ls)
	}
	return s, nil
}

// LiveMovie is one Radarr movie read live.
type LiveMovie struct {
	ID        int
	Title     string // cleaned, at most 200 characters
	Year      int
	TmdbID    int
	Monitored bool
	Available bool // isAvailable: Radarr considers it out
	HasFile   bool
	// LastSearch is lastSearchTime (zero when never searched) and
	// CutoffNotMet is movieFile.qualityCutoffNotMet: the read by id only.
	LastSearch   time.Time
	CutoffNotMet bool
}

// LiveMovie reads one movie by id (3.2). The answer must be that movie
// (S26). Radarr 6 may send hasFile as null; a movie file then still counts.
func (c *Client) LiveMovie(ctx context.Context, id int) (LiveMovie, error) {
	if err := c.needs(Radarr); err != nil {
		return LiveMovie{}, err
	}
	if !liveID(id) {
		return LiveMovie{}, fmt.Errorf("%s: movie id %d is not one Queue Goblin asks about", c.flavor, id)
	}
	path := c.api("/movie/" + strconv.Itoa(id))
	var raw struct {
		ID             int   `json:"id"`
		Title          text  `json:"title"`
		Year           int   `json:"year"`
		TmdbID         int   `json:"tmdbId"`
		Monitored      bool  `json:"monitored"`
		IsAvailable    bool  `json:"isAvailable"`
		HasFile        *bool `json:"hasFile"`
		LastSearchTime text  `json:"lastSearchTime"`
		MovieFile      *struct {
			QualityCutoffNotMet bool `json:"qualityCutoffNotMet"`
		} `json:"movieFile"`
	}
	if err := c.get(ctx, path, nil, &raw); err != nil {
		return LiveMovie{}, err
	}
	if raw.ID != id {
		return LiveMovie{}, c.liveMismatch(path)
	}
	m := LiveMovie{ID: raw.ID, Title: liveText(string(raw.Title)), Year: raw.Year, TmdbID: externalID(raw.TmdbID), Monitored: raw.Monitored,
		Available: raw.IsAvailable, LastSearch: liveTime(raw.LastSearchTime)}
	m.HasFile = (raw.HasFile != nil && *raw.HasFile) || raw.MovieFile != nil
	if raw.MovieFile != nil {
		m.CutoffNotMet = raw.MovieFile.QualityCutoffNotMet
	}
	return m, nil
}

// LiveItem is the journey's item read (Item) with the S26 check, for the
// server proof (3.5): the answer must be for that series or movie, else
// ErrLiveMismatch. A 404 stays ErrNotFound, which the proof counts as no
// evidence either way; every other failure is a plain error. An id outside
// 1 to 2^31-1 is refused before a request, and never reads as not found.
func (c *Client) LiveItem(ctx context.Context, id int) (ItemSummary, error) {
	if err := c.needs(Sonarr, Radarr); err != nil {
		return ItemSummary{}, err
	}
	if !liveID(id) {
		return ItemSummary{}, fmt.Errorf("%s: item id %d is not one Queue Goblin asks about", c.flavor, id)
	}
	it, err := c.Item(ctx, id)
	if err != nil {
		return ItemSummary{}, err
	}
	if it.ID != id {
		path := "/series/"
		if c.flavor == Radarr {
			path = "/movie/"
		}
		return ItemSummary{}, c.liveMismatch(c.api(path + strconv.Itoa(id)))
	}
	return it, nil
}

// LiveMovieByTmdbID looks a movie up by its TMDB id (3.5 read 4). The id
// must be positive. Each returned record is matched on its own tmdbId,
// because without the filter /movie returns the whole library (S26): found
// is false when none matches, and two matches fail the read. Any read error,
// an answer that is not a JSON list (null included), and a record without a
// real id (null, {}) fail the lookup, never "not in Radarr".
func (c *Client) LiveMovieByTmdbID(ctx context.Context, tmdbID int) (LiveMovie, bool, error) {
	if err := c.needs(Radarr); err != nil {
		return LiveMovie{}, false, err
	}
	if !liveID(tmdbID) {
		return LiveMovie{}, false, fmt.Errorf("%s: tmdbId %d is not one Queue Goblin asks about", c.flavor, tmdbID)
	}
	var raw liveList[struct {
		ID          int   `json:"id"`
		Title       text  `json:"title"`
		Year        int   `json:"year"`
		TmdbID      int   `json:"tmdbId"`
		Monitored   bool  `json:"monitored"`
		HasFile     *bool `json:"hasFile"`
		IsAvailable bool  `json:"isAvailable"`
	}]
	if err := c.get(ctx, movieListPath, url.Values{"tmdbId": {strconv.Itoa(tmdbID)}}, &raw); err != nil {
		return LiveMovie{}, false, err
	}
	var out LiveMovie
	found := false
	for _, r := range raw {
		if !liveID(r.ID) { // every movie has an id: null or {} is a broken answer
			return LiveMovie{}, false, c.liveMismatch(movieListPath)
		}
		if r.TmdbID != tmdbID {
			continue
		}
		if found {
			return LiveMovie{}, false, c.liveMismatch(movieListPath)
		}
		found = true
		out = LiveMovie{ID: r.ID, Title: liveText(string(r.Title)), Year: r.Year, TmdbID: r.TmdbID, Monitored: r.Monitored,
			HasFile: r.HasFile != nil && *r.HasFile, Available: r.IsAvailable}
	}
	return out, found, nil
}

// LiveSeriesIDs are a series' ids and nothing else; an external id is 0
// when the app has none (or sent one below 1).
type LiveSeriesIDs struct {
	ID     int
	TvdbID int
	TmdbID int
}

// rawSeriesIDs decodes a series of the list: three ids, nothing else.
type rawSeriesIDs struct {
	ID     int `json:"id"`
	TvdbID int `json:"tvdbId"`
	TmdbID int `json:"tmdbId"`
}

// LiveSeriesByExternalIDs streams Sonarr's series list, decoding id, tvdbId
// and tmdbId only, and returns the series whose tvdbId is one of tvdbIDs or
// whose tmdbId is tmdbID (3.5 read 4: is the show already in Sonarr?). Ids
// of 0 or below are ignored on both sides. At least one positive TVDB id is
// needed, else ErrNoTvdbID and no request: Seerr deletes a TV request
// without one on retry, and a TMDB id alone misses series Sonarr stored
// with tmdbId 0. This is the one action read of /series without a filter,
// and it keeps only the matches. Any read error, and a series without a
// real id (null, {}), fails the lookup, never "not in Sonarr".
func (c *Client) LiveSeriesByExternalIDs(ctx context.Context, tvdbIDs []int, tmdbID int) ([]LiveSeriesIDs, error) {
	if err := c.needs(Sonarr); err != nil {
		return nil, err
	}
	tvdb := map[int]bool{}
	for _, id := range tvdbIDs {
		if liveID(id) {
			tvdb[id] = true
		}
	}
	if len(tvdb) == 0 {
		return nil, fmt.Errorf("%s: %w", c.flavor, ErrNoTvdbID)
	}
	if !liveID(tmdbID) {
		tmdbID = 0
	}
	var out []LiveSeriesIDs
	noID := false
	err := each(ctx, c, seriesListPath, func(r rawSeriesIDs) {
		if !liveID(r.ID) { // every series has an id: null or {} is a broken answer
			noID = true
			return
		}
		if (r.TvdbID > 0 && tvdb[r.TvdbID]) || (tmdbID > 0 && r.TmdbID == tmdbID) {
			out = append(out, LiveSeriesIDs{ID: r.ID, TvdbID: externalID(r.TvdbID), TmdbID: externalID(r.TmdbID)})
		}
	})
	if err != nil {
		return nil, err
	}
	if noID {
		return nil, c.liveMismatch(seriesListPath)
	}
	return out, nil
}
