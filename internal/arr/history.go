package arr

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// The kinds of WeekRecord.
const (
	WeekImported = "imported" // a download imported (event 3)
	WeekFailed   = "failed"   // a download failed (event 4)
	WeekDeleted  = "deleted"  // a file deleted (Sonarr event 5, Radarr event 6)
)

// WeekPages is the most history pages WeekHistory reads, of weekPageSize
// records each: 2,000 records.
const WeekPages = 8

const (
	weekPageSize = 250
	// maxWeekMessage bounds a failure's reason, in bytes (S17).
	maxWeekMessage = 200
)

// WeekRecord is one history record the weekly digest counts: a download
// imported, a download that failed, or a file deleted. It holds no path,
// URL, guid, info hash or release name: the decoder never reads them.
type WeekRecord struct {
	ID     int    // the history record's id, to keep each once
	Event  string // WeekImported, WeekFailed or WeekDeleted
	Date   time.Time
	ItemID int // the episode (Sonarr) or movie (Radarr)
	// DownloadID tells the records of one download apart, so a download is
	// counted once. It is never stored or shown.
	DownloadID string `json:"-"`
	// Reason is why a file was deleted ("Upgrade", "Manual", ...); deletions
	// only.
	Reason string
	// Message is a failure's reason from the app: redacted, without control
	// characters, its first line only, at most 200 bytes. Failures only.
	Message string
	Series  string // Sonarr: the series title
	Season  int    // Sonarr
	Episode int    // Sonarr
	Movie   string // Radarr: the movie title
	Year    int    // Radarr
}

// rawWeek decodes only the history fields the digest uses. A record's data
// also holds paths (droppedPath, importedPath) and, for a grab, URLs that
// can carry an indexer's key: those values are skipped by the decoder,
// never copied.
type rawWeek struct {
	TotalRecords int `json:"totalRecords"`
	Records      []struct {
		ID         int       `json:"id"`
		EventType  eventKind `json:"eventType"`
		Date       time.Time `json:"date"`
		EpisodeID  int       `json:"episodeId"`
		MovieID    int       `json:"movieId"`
		DownloadID text      `json:"downloadId"`
		Data       struct {
			Reason  text `json:"reason"`
			Message text `json:"message"`
		} `json:"data"`
		Series *struct {
			Title text `json:"title"`
		} `json:"series"`
		Episode *struct {
			SeasonNumber  int `json:"seasonNumber"`
			EpisodeNumber int `json:"episodeNumber"`
		} `json:"episode"`
		Movie *struct {
			Title text `json:"title"`
			Year  int  `json:"year"`
		} `json:"movie"`
	} `json:"records"`
}

// eventKind is a history record's event type, which the apps write as a
// name ("downloadFailed") and could write as its number.
type eventKind struct {
	name string
	num  int
}

func (e *eventKind) UnmarshalJSON(b []byte) error {
	*e = eventKind{num: -1}
	if json.Unmarshal(b, &e.name) == nil {
		return nil
	}
	if json.Unmarshal(b, &e.num) != nil {
		e.num = -1
	}
	return nil
}

// kind is what the digest calls the event for this flavor, or "" for one it
// does not count. The numbers differ between the apps after 4.
func (e eventKind) kind(f Flavor) string {
	deleted, deletedName := 5, "episodefiledeleted"
	if f == Radarr {
		deleted, deletedName = 6, "moviefiledeleted"
	}
	switch name := strings.ToLower(e.name); {
	case name == "downloadfolderimported" || e.num == 3:
		return WeekImported
	case name == "downloadfailed" || e.num == 4:
		return WeekFailed
	case name == deletedName || e.num == deleted:
		return WeekDeleted
	}
	return ""
}

// WeekHistory reads the history the weekly digest counts (downloads
// imported, downloads failed and files deleted) from the newest back to
// since, through the paged history read: 250 records a page, newest first,
// at most WeekPages pages. It stops at the first record older than since.
// cut is true when the pages ran out first, so there was more: counts made
// from the records are then "at least". Each record is kept once, even when
// it moves to the next page while paging.
func (c *Client) WeekHistory(ctx context.Context, since time.Time) (recs []WeekRecord, cut bool, err error) {
	if c.flavor != Sonarr && c.flavor != Radarr {
		return nil, false, ErrUnsupported
	}
	deleted := "5"
	if c.flavor == Radarr {
		deleted = "6"
	}
	seen := map[int]bool{}
	read := 0
	for page := 1; page <= WeekPages; page++ {
		q := url.Values{
			"page":          {strconv.Itoa(page)},
			"pageSize":      {strconv.Itoa(weekPageSize)},
			"sortKey":       {"date"},
			"sortDirection": {"descending"},
			"eventType":     {"3", "4", deleted},
		}
		if c.flavor == Sonarr {
			q.Set("includeSeries", "true")
			q.Set("includeEpisode", "true")
		} else {
			q.Set("includeMovie", "true")
		}
		var raw rawWeek
		if err := c.get(ctx, "/api/v3/history", q, &raw); err != nil {
			return nil, false, err
		}
		for _, r := range raw.Records {
			if r.Date.Before(since) {
				return recs, false, nil
			}
			if seen[r.ID] && r.ID != 0 {
				continue
			}
			seen[r.ID] = true
			w := WeekRecord{ID: r.ID, Event: r.EventType.kind(c.flavor), Date: r.Date, DownloadID: string(r.DownloadID)}
			if c.flavor == Sonarr {
				w.ItemID = r.EpisodeID
				if r.Series != nil {
					w.Series = string(r.Series.Title)
				}
				if r.Episode != nil {
					w.Season, w.Episode = r.Episode.SeasonNumber, r.Episode.EpisodeNumber
				}
			} else {
				w.ItemID = r.MovieID
				if r.Movie != nil {
					w.Movie, w.Year = string(r.Movie.Title), r.Movie.Year
				}
			}
			if w.Event == "" || w.ItemID <= 0 {
				continue
			}
			switch w.Event {
			case WeekDeleted:
				w.Reason = clipName(string(r.Data.Reason))
			case WeekFailed:
				w.Message = appReason(string(r.Data.Message))
			}
			recs = append(recs, w)
		}
		read += len(raw.Records)
		// All read: an empty page, or as many as the app said it has. An
		// answer without totalRecords says nothing, so a full page may have
		// more after it and only a short one ends the history.
		switch {
		case len(raw.Records) == 0:
			return recs, false, nil
		case raw.TotalRecords > 0 && read >= raw.TotalRecords:
			return recs, false, nil
		case raw.TotalRecords <= 0 && len(raw.Records) < weekPageSize:
			return recs, false, nil
		}
	}
	return recs, true, nil
}

// appReason makes an app's failure reason fit to show (S17): its first
// line, redacted, without control characters, at most 200 bytes.
func appReason(s string) string {
	s = redact.Text(redact.FirstLine(s, 4096))
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
	return redact.FirstLine(strings.Join(strings.Fields(s), " "), maxWeekMessage)
}
