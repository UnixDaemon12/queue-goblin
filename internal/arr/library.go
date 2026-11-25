package arr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

// RootFolder is a library folder Sonarr or Radarr manages.
type RootFolder struct {
	ID         int    `json:"id"`
	Path       string `json:"path"`
	Accessible bool   `json:"accessible"`
	FreeSpace  int64  `json:"freeSpace"`
	TotalSpace int64  `json:"totalSpace,omitempty"` // 0 when the app does not report it (Radarr)
	// Unmapped counts folders on disk inside the root folder that are not
	// in the library; UnmappedNames keeps the first few names.
	Unmapped      int      `json:"unmapped"`
	UnmappedNames []string `json:"unmappedNames,omitempty"`
}

// Disk is one mount as the application sees it.
type Disk struct {
	Path       string `json:"path"`
	Label      string `json:"label,omitempty"`
	FreeSpace  int64  `json:"freeSpace"`
	TotalSpace int64  `json:"totalSpace"`
}

// Upcoming is one episode airing or one movie release date in a window.
type Upcoming struct {
	When      time.Time `json:"when"`
	Title     string    `json:"title"`
	Year      int       `json:"year,omitempty"`
	Episode   string    `json:"episode,omitempty"` // "S09E06" (Sonarr)
	Kind      string    `json:"kind"`              // airing, cinemas, digital, physical
	Monitored bool      `json:"monitored"`
	HasFile   bool      `json:"hasFile"`

	// What the Coming up rules need, in memory only (never in the
	// snapshot's JSON, a page or a log): the episode or movie id and the
	// series id, the series' or movie's tags (which pick its indexers and
	// download clients), its folder (to find its root folder), and for
	// Radarr the date it treats as the release under the movie's minimum
	// availability, that minimum, and whether it is available now (with
	// the availability delay applied by Radarr).
	ID                  int        `json:"-"`
	SeriesID            int        `json:"-"`
	Tags                []int      `json:"-"`
	Path                string     `json:"-"`
	ReleaseDate         *time.Time `json:"-"`
	MinimumAvailability string     `json:"-"`
	IsAvailable         bool       `json:"-"`
}

// maxUnmappedNames bounds the folder names kept per root folder.
const maxUnmappedNames = 5

type rawRoot struct {
	ID              int    `json:"id"`
	Path            string `json:"path"`
	Accessible      bool   `json:"accessible"`
	FreeSpace       int64  `json:"freeSpace"`
	TotalSpace      *int64 `json:"totalSpace"`
	UnmappedFolders []struct {
		Name string `json:"name"`
	} `json:"unmappedFolders"`
}

// RootFolders lists the root folders with free space and unmapped folders.
func (c *Client) RootFolders(ctx context.Context) ([]RootFolder, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var raw []rawRoot
	if err := c.getOnce(ctx, c.api("/rootfolder"), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]RootFolder, 0, len(raw))
	for _, r := range raw {
		rf := RootFolder{ID: r.ID, Path: r.Path, Accessible: r.Accessible, FreeSpace: r.FreeSpace, Unmapped: len(r.UnmappedFolders)}
		if r.TotalSpace != nil {
			rf.TotalSpace = *r.TotalSpace
		}
		for i, u := range r.UnmappedFolders {
			if i == maxUnmappedNames {
				break
			}
			rf.UnmappedNames = append(rf.UnmappedNames, u.Name)
		}
		out = append(out, rf)
	}
	return out, nil
}

// DiskSpace lists the mounts the application can see.
func (c *Client) DiskSpace(ctx context.Context) ([]Disk, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var out []Disk
	err := c.getOnce(ctx, c.api("/diskspace"), nil, &out)
	return out, err
}

// WantedCount returns how many monitored items are missing ("missing") or
// below their profile's cutoff ("cutoff"). It reads one record and the
// total, never the whole list.
func (c *Client) WantedCount(ctx context.Context, kind string) (int, error) {
	if c.flavor == Prowlarr {
		return 0, ErrUnsupported
	}
	if kind != "missing" && kind != "cutoff" {
		return 0, fmt.Errorf("unknown wanted list %q", kind)
	}
	var raw struct {
		TotalRecords int `json:"totalRecords"`
	}
	q := url.Values{"page": {"1"}, "pageSize": {"1"}, "monitored": {"true"}}
	if err := c.get(ctx, c.api("/wanted/"+kind), q, &raw); err != nil {
		return 0, err
	}
	return raw.TotalRecords, nil
}

type rawCalendar struct {
	// Sonarr
	AirDateUtc    *time.Time `json:"airDateUtc"`
	SeasonNumber  int        `json:"seasonNumber"`
	EpisodeNumber int        `json:"episodeNumber"`
	SeriesID      int        `json:"seriesId"`
	Series        *struct {
		Title     string `json:"title"`
		Year      int    `json:"year"`
		Monitored bool   `json:"monitored"`
		Path      string `json:"path"`
		Tags      []int  `json:"tags"`
	} `json:"series"`
	// Radarr
	Title               string     `json:"title"`
	Year                int        `json:"year"`
	InCinemas           *time.Time `json:"inCinemas"`
	DigitalRelease      *time.Time `json:"digitalRelease"`
	PhysicalRelease     *time.Time `json:"physicalRelease"`
	ReleaseDate         *time.Time `json:"releaseDate"`
	MinimumAvailability string     `json:"minimumAvailability"`
	IsAvailable         bool       `json:"isAvailable"`
	Path                string     `json:"path"`
	Tags                []int      `json:"tags"`
	// Both: the episode's or the movie's id.
	ID        int             `json:"id"`
	Monitored bool            `json:"monitored"`
	HasFile   json.RawMessage `json:"hasFile"`
}

// Calendar lists what airs (Sonarr) or is released (Radarr) between start
// and end, including unmonitored items, soonest first.
func (c *Client) Calendar(ctx context.Context, start, end time.Time) ([]Upcoming, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	if c.flavor == Radarr {
		// Radarr's release dates are days (midnight UTC), so a film out
		// today is dated before now: its window starts at the day's start.
		u := start.UTC()
		start = time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	}
	q := url.Values{"start": {start.UTC().Format(time.RFC3339)}, "end": {end.UTC().Format(time.RFC3339)}, "unmonitored": {"true"}}
	if c.flavor == Sonarr {
		q.Set("includeSeries", "true")
	}
	var raw []rawCalendar
	if err := c.get(ctx, c.api("/calendar"), q, &raw); err != nil {
		return nil, err
	}
	var out []Upcoming
	for _, r := range raw {
		hasFile := string(r.HasFile) == "true"
		if c.flavor == Sonarr {
			if r.AirDateUtc == nil {
				continue
			}
			u := Upcoming{When: *r.AirDateUtc, Episode: fmt.Sprintf("S%02dE%02d", r.SeasonNumber, r.EpisodeNumber),
				Kind: "airing", Monitored: r.Monitored, HasFile: hasFile, ID: r.ID, SeriesID: r.SeriesID}
			if r.Series != nil {
				u.Title, u.Year = r.Series.Title, r.Series.Year
				u.Monitored = u.Monitored && r.Series.Monitored
				u.Path, u.Tags = r.Series.Path, r.Series.Tags
			}
			out = append(out, u)
			continue
		}
		for _, d := range []struct {
			kind string
			at   *time.Time
		}{{"cinemas", r.InCinemas}, {"digital", r.DigitalRelease}, {"physical", r.PhysicalRelease}} {
			if d.at != nil && !d.at.Before(start) && d.at.Before(end) {
				out = append(out, Upcoming{When: *d.at, Title: r.Title, Year: r.Year, Kind: d.kind, Monitored: r.Monitored, HasFile: hasFile,
					ID: r.ID, Tags: r.Tags, Path: r.Path, ReleaseDate: r.ReleaseDate, MinimumAvailability: r.MinimumAvailability,
					IsAvailable: r.IsAvailable})
			}
		}
	}
	sortUpcoming(out)
	return out, nil
}

// maxAvailabilityDelay bounds the delay Queue Goblin takes from Radarr, in days.
const maxAvailabilityDelay = 3650

// AvailabilityDelay is Radarr's availability delay in days: how long after
// a movie's release date Radarr waits before it looks for it. It is read
// from Radarr's indexer settings (no secrets there), decoding that field
// only. Sonarr and Prowlarr have no such setting and are never asked.
func (c *Client) AvailabilityDelay(ctx context.Context) (int, error) {
	if c.flavor != Radarr {
		return 0, ErrUnsupported
	}
	var raw struct {
		AvailabilityDelay int `json:"availabilityDelay"`
	}
	if err := c.get(ctx, c.api("/config/indexer"), nil, &raw); err != nil {
		return 0, err
	}
	if raw.AvailabilityDelay < -maxAvailabilityDelay || raw.AvailabilityDelay > maxAvailabilityDelay {
		return 0, fmt.Errorf("%s: GET %s: availability delay out of range", c.flavor, c.api("/config/indexer"))
	}
	return raw.AvailabilityDelay, nil
}

func sortUpcoming(u []Upcoming) {
	for i := 1; i < len(u); i++ { // insertion sort: lists are short and mostly ordered
		for j := i; j > 0 && u[j].When.Before(u[j-1].When); j-- {
			u[j], u[j-1] = u[j-1], u[j]
		}
	}
}
