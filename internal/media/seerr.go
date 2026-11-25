package media

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Seerr reads one Seerr (or Jellyseerr/Overseerr) server.
type Seerr struct{ w web }

// NewSeerr checks the address and key.
func NewSeerr(rawURL, key string) (*Seerr, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("Seerr: API key is empty")
	}
	w, err := newWeb("Seerr", rawURL, func(r *http.Request) { r.Header.Set("X-Api-Key", key) })
	if err != nil {
		return nil, err
	}
	return &Seerr{w: w}, nil
}

// URL is the configured address.
func (s *Seerr) URL() string { return s.w.base.String() }

// Request status values (request.status). Media status values differ.
const (
	RequestPending   = 1
	RequestApproved  = 2
	RequestDeclined  = 3
	RequestFailed    = 4
	RequestCompleted = 5
)

// Media status values (media.status).
const (
	MediaUnknown     = 1
	MediaPending     = 2
	MediaProcessing  = 3
	MediaPartial     = 4
	MediaAvailable   = 5
	MediaBlocklisted = 6
	MediaDeleted     = 7
)

// Request is one Seerr request, without the requester's details.
type Request struct {
	ID        int       `json:"id"`
	Status    int       `json:"status"`
	Type      string    `json:"type"` // "movie" or "tv"
	Is4K      bool      `json:"is4k"`
	Created   time.Time `json:"created"`
	Updated   time.Time `json:"updated"`
	Seasons   []int     `json:"seasons,omitempty"`
	Media     Media     `json:"media"`
	Requester int       `json:"requester"` // Seerr user id only
}

// Media is what a request is for, and where it went.
type Media struct {
	Status      int  `json:"status"`
	TmdbID      int  `json:"tmdbId"`
	TvdbID      int  `json:"tvdbId,omitempty"`
	ServiceID   *int `json:"serviceId,omitempty"`   // Seerr's Radarr/Sonarr server; 0 is a real id
	ExternalID  *int `json:"externalId,omitempty"`  // the Radarr movie or Sonarr series id
	Downloading int  `json:"downloading,omitempty"` // entries Seerr sees in the *arr queue
}

// Server is one of Seerr's Radarr or Sonarr servers, from the call that
// carries no keys or host names.
type Server struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Is4K      bool   `json:"is4k"`
	Default   bool   `json:"default"`
	Directory string `json:"directory"`
	ProfileID int    `json:"profileId"`
}

// Counts are Seerr's request totals.
type Counts struct {
	Total      int `json:"total"`
	Pending    int `json:"pending"`
	Approved   int `json:"approved"`
	Declined   int `json:"declined"`
	Processing int `json:"processing"`
	Available  int `json:"available"`
	Completed  int `json:"completed"`
	Failed     int `json:"failed"`
	// FailedUnknown is set when Seerr's failed requests could not be
	// counted; Failed is then 0 and means nothing.
	FailedUnknown bool `json:"failedUnknown,omitempty"`
}

// SeerrStatus is one read of Seerr.
type SeerrStatus struct {
	Version string              `json:"version"`
	Counts  Counts              `json:"counts"`
	Recent  []Request           `json:"recent"`
	Servers map[string][]Server `json:"servers"` // "radarr", "sonarr"
	// ServersFailed names each server list ("radarr", "sonarr") that could
	// not be read, with the reason. Servers then lacks that kind, and a
	// request cannot be matched to its server.
	ServersFailed map[string]string `json:"serversFailed,omitempty"`
	// Failed contains the validated filtered page, when requested and available.
	Failed *FailedList `json:"-"`

	// UpdateAvailable is nil while Seerr's own version check is off: Seerr
	// then leaves the field out. RestartRequired: a saved setting waits
	// for a restart.
	UpdateAvailable *bool `json:"updateAvailable,omitempty"`
	RestartRequired bool  `json:"restartRequired,omitempty"`
}

// MaxRecent is how many of the newest requests are read.
const MaxRecent = 50

// slowCall is the deadline for listing requests.
const slowCall = 60 * time.Second

type rawRequest struct {
	ID        int    `json:"id"`
	Status    int    `json:"status"`
	Type      string `json:"type"`
	Is4K      bool   `json:"is4k"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	Seasons   []struct {
		SeasonNumber *int `json:"seasonNumber"` // nil: a null element or none given
	} `json:"seasons"`
	Media *struct {
		Status         int   `json:"status"`
		Status4K       int   `json:"status4k"`
		TmdbID         int   `json:"tmdbId"`
		TvdbID         *int  `json:"tvdbId"`
		ServiceID      *int  `json:"serviceId"`
		ServiceID4K    *int  `json:"serviceId4k"`
		ExternalID     *int  `json:"externalServiceId"`
		ExternalID4K   *int  `json:"externalServiceId4k"`
		DownloadStatus []any `json:"downloadStatus"`
		Download4K     []any `json:"downloadStatus4k"`
	} `json:"media"`
	// Only the id: e-mail addresses and names are not decoded at all.
	RequestedBy *struct {
		ID int `json:"id"`
	} `json:"requestedBy"`
}

func when(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// Read asks Seerr for its version, request totals, the newest requests and
// its Radarr and Sonarr servers.
func (s *Seerr) Read(ctx context.Context) (SeerrStatus, error) {
	return s.read(ctx, false)
}

// ReadWithFailed replaces the failed-count read with the bounded list used by
// the opt-in retry action. A failure leaves the ordinary request page usable.
func (s *Seerr) ReadWithFailed(ctx context.Context) (SeerrStatus, error) {
	return s.read(ctx, true)
}

func (s *Seerr) read(ctx context.Context, includeFailed bool) (SeerrStatus, error) {
	st := SeerrStatus{Servers: map[string][]Server{}}
	// Never with checkUpdateAvailable: any value turns Seerr's version
	// check on. Without it Seerr's own versionCheck setting decides (on by
	// default), and while it is on Seerr asks GitHub, through its cache.
	var status struct {
		Version         string `json:"version"`
		UpdateAvailable *bool  `json:"updateAvailable"`
		RestartRequired bool   `json:"restartRequired"`
	}
	if err := s.w.get(ctx, "/api/v1/status", nil, &status); err != nil {
		return st, err
	}
	st.Version, st.UpdateAvailable, st.RestartRequired = status.Version, status.UpdateAvailable, status.RestartRequired
	// A version that counts failed requests itself says so here.
	var count struct {
		Counts
		Failed *int `json:"failed"`
	}
	if err := s.w.get(ctx, "/api/v1/request/count", nil, &count); err != nil {
		return st, err
	}
	st.Counts = count.Counts
	st.Counts.FailedUnknown = false // Queue Goblin's own mark, never Seerr's
	// Listing requests can be slow (one real Overseerr took 20 s for any
	// page size), so the two list calls get longer and run side by side.
	var failed struct {
		PageInfo struct {
			Results int `json:"results"`
		} `json:"pageInfo"`
	}
	var page struct {
		Results []rawRequest `json:"results"`
	}
	var failedErr, pageErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if includeFailed {
			var list FailedList
			list, failedErr = s.FailedRequests(ctx)
			if failedErr == nil {
				st.Failed = &list
				failed.PageInfo.Results = list.Total
			}
			return
		}
		failedErr = s.w.getWithin(ctx, slowCall, "/api/v1/request", url.Values{"take": {"1"}, "filter": {"failed"}}, &failed)
	}()
	go func() {
		defer wg.Done()
		q := url.Values{"take": {strconv.Itoa(MaxRecent)}, "skip": {"0"}, "filter": {"all"}, "sort": {"added"}, "sortDirection": {"desc"}}
		pageErr = s.w.getWithin(ctx, slowCall, "/api/v1/request", q, &page)
	}()
	wg.Wait()
	switch {
	case failedErr == nil:
		st.Counts.Failed = failed.PageInfo.Results
	case count.Failed != nil:
		st.Counts.Failed = *count.Failed
	default:
		st.Counts.Failed, st.Counts.FailedUnknown = 0, true // unknown, not none
	}
	if pageErr != nil {
		return st, pageErr
	}
	for _, r := range page.Results {
		st.Recent = append(st.Recent, requestFromRaw(r))
	}
	for _, kind := range []string{"radarr", "sonarr"} {
		var servers []struct {
			ID        int    `json:"id"`
			Name      string `json:"name"`
			Is4K      bool   `json:"is4k"`
			IsDefault bool   `json:"isDefault"`
			Directory string `json:"activeDirectory"`
			ProfileID int    `json:"activeProfileId"`
		}
		if err := s.w.get(ctx, "/api/v1/service/"+kind, nil, &servers); err != nil {
			// The request view is still useful without them, but a request
			// must not be matched to the wrong server.
			if st.ServersFailed == nil {
				st.ServersFailed = map[string]string{}
			}
			st.ServersFailed[kind] = redact.Error(err)
			continue
		}
		for _, sv := range servers {
			st.Servers[kind] = append(st.Servers[kind], Server{ID: sv.ID, Name: sv.Name, Is4K: sv.Is4K, Default: sv.IsDefault,
				Directory: sv.Directory, ProfileID: sv.ProfileID})
		}
	}
	return st, nil
}

// titles caches names looked up through Seerr, by "movie:123" or "tv:456".
var titleCache = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

const maxTitles = 1000

// Title names a requested item that is not in Radarr or Sonarr yet, through
// Seerr's own metadata (it asks TMDB). Names are cached, so each item is
// looked up once.
func (s *Seerr) Title(ctx context.Context, kind string, tmdbID int) (string, error) {
	if (kind != "movie" && kind != "tv") || tmdbID <= 0 {
		return "", errors.New("Seerr: no such item")
	}
	key := kind + ":" + strconv.Itoa(tmdbID)
	titleCache.Lock()
	t, ok := titleCache.m[key]
	titleCache.Unlock()
	if ok {
		return t, nil
	}
	var raw struct {
		Title        string `json:"title"`
		Name         string `json:"name"`
		ReleaseDate  string `json:"releaseDate"`
		FirstAirDate string `json:"firstAirDate"`
	}
	if err := s.w.get(ctx, "/api/v1/"+kind+"/"+strconv.Itoa(tmdbID), nil, &raw); err != nil {
		return "", err
	}
	t, date := raw.Title, raw.ReleaseDate
	if kind == "tv" {
		t, date = raw.Name, raw.FirstAirDate
	}
	t = clip(t, 200)
	if len(date) >= 4 && t != "" {
		t += " (" + date[:4] + ")"
	}
	titleCache.Lock()
	if len(titleCache.m) < maxTitles {
		titleCache.m[key] = t
	}
	titleCache.Unlock()
	return t, nil
}
