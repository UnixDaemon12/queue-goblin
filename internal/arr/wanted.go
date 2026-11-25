package arr

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"time"
)

// WantedItem is a page-only candidate, not permission to search. A preview
// must revalidate its identity, monitoring, availability and live queue.
// Every field is excluded from JSON to keep the snapshot API totals-only.
type WantedItem struct {
	ID         int       `json:"-"`
	SeriesID   int       `json:"-"`
	Season     int       `json:"-"`
	Episode    int       `json:"-"`
	Title      string    `json:"-"`
	Year       int       `json:"-"`
	Release    time.Time `json:"-"`
	LastSearch time.Time `json:"-"`
}

// WantedList keeps at most twenty candidates and a sort-fallback warning.
// It is in-memory only; callers must enable search and reject lockdown
// before calling WantedItems. No normal look calls it yet.
type WantedList struct {
	Items       []WantedItem `json:"-"`
	SortWarning bool         `json:"-"`
}

type wantedRecord struct {
	ID         int        `json:"id"`
	SeriesID   int        `json:"seriesId"`
	Season     int        `json:"seasonNumber"`
	Episode    int        `json:"episodeNumber"`
	AirDate    *time.Time `json:"airDateUtc"`
	LastSearch *time.Time `json:"lastSearchTime"`
	Title      string     `json:"title"`
	Year       int        `json:"year"`
	Available  bool       `json:"isAvailable"`
	Digital    *time.Time `json:"digitalRelease"`
	Physical   *time.Time `json:"physicalRelease"`
	Cinemas    *time.Time `json:"inCinemas"`
	Series     struct {
		Title string `json:"title"`
		Year  int    `json:"year"`
	} `json:"series"`
}

// WantedItems reads bounded missing/cutoff candidates (actions spec 3.2).
// queued holds item IDs from the same app's snapshot, never download IDs.
// Radarr reads at most three hundred rows, checks year order across pages,
// then sorts the available candidates by their newest release date.
func (c *Client) WantedItems(ctx context.Context, kind string, queued map[int]bool) (WantedList, error) {
	if kind != "missing" && kind != "cutoff" {
		return WantedList{}, errors.New("unknown wanted list")
	}
	if c.flavor != Sonarr && c.flavor != Radarr {
		return WantedList{}, ErrUnsupported
	}
	out := WantedList{}
	pages, size := 1, 20
	q := url.Values{"page": {"1"}, "pageSize": {"20"}, "monitored": {"true"}, "includeSeries": {"true"}, "sortKey": {"episodes.airDateUtc"}, "sortDirection": {"descending"}}
	if c.flavor == Radarr {
		pages, size = 3, 100
		q.Del("includeSeries")
		q.Set("pageSize", "100")
		q.Set("sortKey", "movieMetadata.year")
	}
	seen := make(map[int]bool)
	previousYear, haveYear := 0, false
	for page := 1; page <= pages; page++ {
		q.Set("page", strconv.Itoa(page))
		var raw struct {
			Records liveList[wantedRecord] `json:"records"`
		}
		if err := c.get(ctx, c.api("/wanted/"+kind), q, &raw); err != nil {
			return WantedList{}, err
		}
		if raw.Records == nil || len(raw.Records) > size {
			return WantedList{}, ErrLiveMismatch
		}
		for _, r := range raw.Records {
			if !liveID(r.ID) || seen[r.ID] {
				return WantedList{}, ErrLiveMismatch
			}
			seen[r.ID] = true
			if c.flavor == Radarr {
				if haveYear && r.Year > previousYear {
					out.SortWarning = true
				}
				previousYear, haveYear = r.Year, true
			}
			if queued[r.ID] || (c.flavor == Radarr && !r.Available) {
				continue
			}
			item := WantedItem{ID: r.ID, Title: liveText(r.Title), Year: r.Year}
			if r.LastSearch != nil {
				item.LastSearch = *r.LastSearch
			}
			if c.flavor == Sonarr {
				if !liveID(r.SeriesID) || r.Season < 0 || r.Season > maxSeason || r.Episode < 0 {
					return WantedList{}, ErrLiveMismatch
				}
				item.SeriesID, item.Season, item.Episode = r.SeriesID, r.Season, r.Episode
				item.Title, item.Year = liveText(r.Series.Title), r.Series.Year
				if r.AirDate != nil {
					item.Release = *r.AirDate
				}
			} else {
				for _, d := range []*time.Time{r.Digital, r.Physical, r.Cinemas} {
					if d != nil && d.After(item.Release) {
						item.Release = *d
					}
				}
			}
			out.Items = append(out.Items, item)
		}
		if len(out.Items) >= 20 || len(raw.Records) < size {
			break
		}
	}
	if c.flavor == Radarr {
		slices.SortStableFunc(out.Items, func(a, b WantedItem) int { return b.Release.Compare(a.Release) })
	}
	if len(out.Items) > 20 {
		out.Items = out.Items[:20]
	}
	return out, nil
}
