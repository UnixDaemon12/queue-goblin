package arr

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

// SeasonSummary is one season's files against its episodes.
type SeasonSummary struct {
	Monitored bool `json:"monitored"`
	Files     int  `json:"files"`
	Episodes  int  `json:"episodes"` // aired, monitored episodes the app counts
}

// ItemSummary is one series or movie, just enough to follow a request.
type ItemSummary struct {
	ID        int                   `json:"id"`
	Title     string                `json:"title"`
	Year      int                   `json:"year,omitempty"`
	Monitored bool                  `json:"monitored"`
	HasFile   bool                  `json:"hasFile"` // a movie's file, or every counted episode of a series
	Files     int                   `json:"files"`
	Episodes  int                   `json:"episodes,omitempty"`
	Seasons   map[int]SeasonSummary `json:"seasons,omitempty"`
	Added     time.Time             `json:"added,omitzero"`
	// Available is Radarr's own "is it out yet" (its minimum availability
	// reached); nil when the app does not say. Sonarr's counts above only
	// include episodes that have aired.
	Available *bool `json:"available,omitempty"`
	// Expected is when it should come out: Radarr's digital or physical
	// release, whichever is first, or Sonarr's next airing.
	Expected time.Time `json:"expected,omitzero"`
	// TmdbID and TvdbID are the item's external ids (Radarr: tmdbId;
	// Sonarr: tvdbId and tmdbId), kept in memory to match Seerr's requests
	// to the item (the server proof planned fix-it actions will need).
	// Never in the snapshot. 0 when the app does not say, or sends one
	// below 1.
	TmdbID int `json:"-"`
	TvdbID int `json:"-"`
}

// ErrNotFound is returned when the app has no item with that id.
var ErrNotFound = errors.New("not in the library")

type rawSummary struct {
	ID        int    `json:"id"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	Monitored bool   `json:"monitored"`
	HasFile   bool   `json:"hasFile"`
	Added     string `json:"added"`
	// External ids, for the server proof (never in the snapshot).
	TmdbID int `json:"tmdbId"`
	TvdbID int `json:"tvdbId"`
	// Radarr: out yet, and when; Sonarr: the next episode.
	IsAvailable     *bool  `json:"isAvailable"`
	DigitalRelease  string `json:"digitalRelease"`
	PhysicalRelease string `json:"physicalRelease"`
	NextAiring      string `json:"nextAiring"`
	Statistics      *struct {
		MovieFileCount   int `json:"movieFileCount"`
		EpisodeFileCount int `json:"episodeFileCount"`
		EpisodeCount     int `json:"episodeCount"`
	} `json:"statistics"`
	Seasons []struct {
		SeasonNumber int  `json:"seasonNumber"`
		Monitored    bool `json:"monitored"`
		Statistics   *struct {
			EpisodeFileCount int `json:"episodeFileCount"`
			EpisodeCount     int `json:"episodeCount"`
		} `json:"statistics"`
	} `json:"seasons"`
}

func (c *Client) summary(r rawSummary) ItemSummary {
	s := ItemSummary{ID: r.ID, Title: r.Title, Year: r.Year, Monitored: r.Monitored, TmdbID: externalID(r.TmdbID), TvdbID: externalID(r.TvdbID)}
	s.Added, _ = time.Parse(time.RFC3339, r.Added)
	if c.flavor == Radarr {
		s.HasFile = r.HasFile
		if r.HasFile {
			s.Files = 1
		}
		s.Available = r.IsAvailable
		for _, d := range []string{r.DigitalRelease, r.PhysicalRelease} {
			if t, err := time.Parse(time.RFC3339, d); err == nil && (s.Expected.IsZero() || t.Before(s.Expected)) {
				s.Expected = t
			}
		}
		return s
	}
	s.Expected, _ = time.Parse(time.RFC3339, r.NextAiring)
	if r.Statistics != nil {
		s.Files, s.Episodes = r.Statistics.EpisodeFileCount, r.Statistics.EpisodeCount
		s.HasFile = s.Episodes > 0 && s.Files >= s.Episodes
	}
	s.Seasons = map[int]SeasonSummary{}
	for _, se := range r.Seasons {
		ss := SeasonSummary{Monitored: se.Monitored}
		if se.Statistics != nil {
			ss.Files, ss.Episodes = se.Statistics.EpisodeFileCount, se.Statistics.EpisodeCount
		}
		s.Seasons[se.SeasonNumber] = ss
	}
	return s
}

// Item reads one series (Sonarr) or movie (Radarr) by id.
func (c *Client) Item(ctx context.Context, id int) (ItemSummary, error) {
	if c.flavor == Prowlarr {
		return ItemSummary{}, ErrUnsupported
	}
	if id <= 0 {
		return ItemSummary{}, ErrNotFound
	}
	path := "/series/"
	if c.flavor == Radarr {
		path = "/movie/"
	}
	var raw rawSummary
	if err := c.get(ctx, c.api(path+strconv.Itoa(id)), nil, &raw); err != nil {
		if strings.HasSuffix(err.Error(), ": HTTP 404") {
			return ItemSummary{}, ErrNotFound
		}
		return ItemSummary{}, err
	}
	return c.summary(raw), nil
}

// Totals are counts across the whole library.
type Totals struct {
	Items     int `json:"items"`     // series or movies
	WithFiles int `json:"withFiles"` // with at least one file
	Files     int `json:"files"`     // episode files, or movie files
}

// Totals counts the library, reading it one item at a time.
func (c *Client) Totals(ctx context.Context) (Totals, error) {
	if c.flavor == Prowlarr {
		return Totals{}, ErrUnsupported
	}
	path := "/series"
	if c.flavor == Radarr {
		path = "/movie"
	}
	var t Totals
	err := each(ctx, c, c.api(path), func(r rawSummary) {
		s := c.summary(r)
		t.Items++
		t.Files += s.Files
		if s.Files > 0 {
			t.WithFiles++
		}
	})
	return t, err
}
