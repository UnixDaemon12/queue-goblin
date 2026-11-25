package media

// Live Seerr reads for Queue Goblin's fix-it actions (docs/actions.md): the
// Requests-page searches and the retry of a failed request. Each one is a
// GET through web.get, with the key in X-Api-Key, never X-API-User, and
// never a path under /settings, /user or /auth. Nothing calls them yet: no
// action can run. The callers will make them only while the verb is on and
// Queue Goblin is not under lockdown, and what they return will live in memory
// for one preview or run. No requester detail (e-mail,
// names, tags) is ever decoded.
//
// Seerr's answers are checked, not trusted (S26, S27): a read by id must
// answer for that id, the failed list must hold only failed requests, and
// the server list must name each server once.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Errors of the live reads. Each says what is wrong and nothing Seerr sent.
var (
	// ErrLiveMismatch: the answer is not exactly what was asked for.
	ErrLiveMismatch = errors.New("the answer is not for what Queue Goblin asked")
	// ErrNoDefaultServer: Seerr's list for the kind holds no server that is
	// default and not 4K, so a retry would be approved and sent nowhere.
	ErrNoDefaultServer = errors.New("there is no default non-4K server of this kind")
	// ErrTwoDefaultServers: the list holds more than one, so Queue Goblin cannot
	// tell where a retry would go.
	ErrTwoDefaultServers = errors.New("there is more than one default non-4K server of this kind")
)

const (
	maxSeerrID = 1<<31 - 1
	// MaxFailedRows is how many failed requests the Requests page lists
	// while the requests action is on (Seerr's newest first).
	MaxFailedRows = 20
	maxSeason     = 9999
	maxEpisodes   = 10000 // in one season; more is not a count
)

func seerrID(id int) bool { return id > 0 && id <= maxSeerrID }

func (s *Seerr) liveMismatch(p string) error {
	return fmt.Errorf("%s: GET %s: %w", s.w.name, p, ErrLiveMismatch)
}

// present keeps only whether a JSON value is set: anything but null, false,
// 0 or "". The value itself is never kept.
type present bool

func (p *present) UnmarshalJSON(b []byte) error {
	switch strings.TrimSpace(string(b)) {
	case "null", "false", "0", `""`:
		*p = false
	default:
		*p = true
	}
	return nil
}

// LiveRequestMedia is what a request is for and where Seerr sent it, for
// the non-4K server (4K requests are refused, so their ids are not needed).
type LiveRequestMedia struct {
	TmdbID              int // always 1 or more
	TvdbID              int // the TVDB id Seerr stored; 0 when none (or below 1)
	Status              int // media status (MediaAvailable and so on)
	ServiceID           *int
	ExternalServiceID   *int // the Radarr movie or Sonarr series id
	ExternalServiceID4K *int
}

// LiveRequest is one Seerr request read live (3.5 read 2).
type LiveRequest struct {
	ID     int
	Status int    // request status (RequestFailed and so on)
	Type   string // "movie" or "tv"
	Is4K   bool
	// ServerID is the request's own server override: nil when the request
	// has none (JSON null or no field). Seerr numbers servers from 0, so 0
	// is a real override.
	ServerID *int
	// HasProfile and HasRootFolder say whether the request names its own
	// quality profile or folder. The values are never kept.
	HasProfile    bool
	HasRootFolder bool
	Seasons       []int // each once, 0 to 9999
	Media         LiveRequestMedia
}

// LiveRequest reads one request by id. The answer also carries the
// requester's and the modifier's e-mail and names, and the request's tags;
// none of them is decoded. The answer must be for that request, of a known
// type (S27).
func (s *Seerr) LiveRequest(ctx context.Context, id int) (LiveRequest, error) {
	if !seerrID(id) {
		return LiveRequest{}, fmt.Errorf("%s: request id %d is not one Queue Goblin asks about", s.w.name, id)
	}
	p := "/api/v1/request/" + strconv.Itoa(id)
	var raw struct {
		ID         int     `json:"id"`
		Status     int     `json:"status"`
		Type       string  `json:"type"`
		Is4K       bool    `json:"is4k"`
		ServerID   *int    `json:"serverId"`
		ProfileID  present `json:"profileId"`
		RootFolder present `json:"rootFolder"`
		Seasons    []struct {
			SeasonNumber *int `json:"seasonNumber"` // nil: a null element or none given
		} `json:"seasons"`
		Media *struct {
			TmdbID              int  `json:"tmdbId"`
			TvdbID              *int `json:"tvdbId"`
			Status              int  `json:"status"`
			ServiceID           *int `json:"serviceId"`
			ExternalServiceID   *int `json:"externalServiceId"`
			ExternalServiceID4K *int `json:"externalServiceId4k"`
		} `json:"media"`
	}
	if err := s.w.get(ctx, p, nil, &raw); err != nil {
		return LiveRequest{}, err
	}
	// Every Seerr media row has a TMDB id; a season is named once, 0 or
	// more; a TV request always has its seasons list, [] when empty (S26).
	if raw.ID != id || (raw.Type != "movie" && raw.Type != "tv") || raw.Media == nil || !seerrID(raw.Media.TmdbID) ||
		(raw.Type == "tv" && raw.Seasons == nil) {
		return LiveRequest{}, s.liveMismatch(p)
	}
	r := LiveRequest{ID: raw.ID, Status: raw.Status, Type: raw.Type, Is4K: raw.Is4K, ServerID: raw.ServerID,
		HasProfile: bool(raw.ProfileID), HasRootFolder: bool(raw.RootFolder)}
	for _, se := range raw.Seasons {
		if se.SeasonNumber == nil || *se.SeasonNumber < 0 || *se.SeasonNumber > maxSeason || slices.Contains(r.Seasons, *se.SeasonNumber) {
			return LiveRequest{}, s.liveMismatch(p)
		}
		r.Seasons = append(r.Seasons, *se.SeasonNumber)
	}
	m := raw.Media
	r.Media = LiveRequestMedia{TmdbID: m.TmdbID, Status: m.Status, ServiceID: m.ServiceID,
		ExternalServiceID: m.ExternalServiceID, ExternalServiceID4K: m.ExternalServiceID4K}
	if m.TvdbID != nil && seerrID(*m.TvdbID) {
		r.Media.TvdbID = *m.TvdbID
	}
	return r, nil
}

// LiveServer is one of Seerr's Radarr or Sonarr servers, as the actions
// need it: its id and two flags. Names, folders, profiles and tags are
// never decoded here.
type LiveServer struct {
	ID      int
	Is4K    bool
	Default bool
}

// LiveServers reads Seerr's server list for one kind, "radarr" or
// "sonarr" (S27). It never reads /service/{kind}/{id}, which makes Seerr
// call the app. Each server must have its own id, 0 or more (a null
// element or one without an id fails, rather than read as server 0), and
// an answer of JSON null fails the read rather than read as no server.
func (s *Seerr) LiveServers(ctx context.Context, kind string) ([]LiveServer, error) {
	switch kind {
	case "radarr", "sonarr":
	default:
		return nil, fmt.Errorf("%s: no server list for that kind", s.w.name)
	}
	p := "/api/v1/service/" + kind
	var raw []struct {
		ID        *int `json:"id"` // nil: a null element or none given
		Is4K      bool `json:"is4k"`
		IsDefault bool `json:"isDefault"`
	}
	if err := s.w.get(ctx, p, nil, &raw); err != nil {
		return nil, err
	}
	if raw == nil { // JSON null: Seerr answers [] for none (S26)
		return nil, s.liveMismatch(p)
	}
	seen := map[int]bool{}
	out := make([]LiveServer, 0, len(raw))
	for _, r := range raw {
		if r.ID == nil || *r.ID < 0 || *r.ID > maxSeerrID || seen[*r.ID] {
			return nil, s.liveMismatch(p)
		}
		seen[*r.ID] = true
		out = append(out, LiveServer{ID: *r.ID, Is4K: r.Is4K, Default: r.IsDefault})
	}
	return out, nil
}

// DefaultServer returns the id of the one server in list that is default
// and not 4K, which is where Seerr sends a non-4K request without its own
// server (S27). No such server is ErrNoDefaultServer, and two or more are
// ErrTwoDefaultServers. The only non-4K server, when not marked default,
// does not count: Seerr does not send requests there.
func DefaultServer(list []LiveServer) (int, error) {
	id, n := 0, 0
	for _, sv := range list {
		if sv.Default && !sv.Is4K {
			id, n = sv.ID, n+1
		}
	}
	switch n {
	case 0:
		return 0, ErrNoDefaultServer
	case 1:
		return id, nil
	}
	return 0, ErrTwoDefaultServers
}

// LiveTV is what Seerr knows of a show from TMDB, as the TV retry needs it.
type LiveTV struct {
	TvdbID  int         // Seerr's current externalIds.tvdbId; 0 when none
	Seasons map[int]int // season number to episode count
}

// LiveTV reads Seerr's details of one show by TMDB id (3.5 read 4): the
// path the title lookup uses, but read fresh, never from the title cache.
// It decodes season numbers, episode counts and the TVDB id only, never
// mediaInfo, which holds requests and requesters. The answer must be for
// that show, with a seasons list, each season once with its number and a
// sane count (a null element, or one without either, fails rather than read
// as season 0 or as no episodes).
func (s *Seerr) LiveTV(ctx context.Context, tmdbID int) (LiveTV, error) {
	if !seerrID(tmdbID) {
		return LiveTV{}, fmt.Errorf("%s: tmdbId %d is not one Queue Goblin asks about", s.w.name, tmdbID)
	}
	p := "/api/v1/tv/" + strconv.Itoa(tmdbID)
	var raw struct {
		ID      int `json:"id"`
		Seasons []struct {
			SeasonNumber *int `json:"seasonNumber"` // nil: a null element or none given
			EpisodeCount *int `json:"episodeCount"`
		} `json:"seasons"`
		ExternalIDs *struct {
			TvdbID *int `json:"tvdbId"`
		} `json:"externalIds"`
	}
	if err := s.w.get(ctx, p, nil, &raw); err != nil {
		return LiveTV{}, err
	}
	if raw.ID != tmdbID || raw.Seasons == nil { // seasons null or absent: Seerr sends [] for none (S26)
		return LiveTV{}, s.liveMismatch(p)
	}
	tv := LiveTV{Seasons: map[int]int{}}
	for _, se := range raw.Seasons {
		if se.SeasonNumber == nil || se.EpisodeCount == nil {
			return LiveTV{}, s.liveMismatch(p)
		}
		n, count := *se.SeasonNumber, *se.EpisodeCount
		if _, twice := tv.Seasons[n]; twice || n < 0 || n > maxSeason || count < 0 || count > maxEpisodes {
			return LiveTV{}, s.liveMismatch(p)
		}
		tv.Seasons[n] = count
	}
	if raw.ExternalIDs != nil && raw.ExternalIDs.TvdbID != nil && seerrID(*raw.ExternalIDs.TvdbID) {
		tv.TvdbID = *raw.ExternalIDs.TvdbID
	}
	return tv, nil
}

// FailedList is Seerr's newest failed requests.
type FailedList struct {
	Requests []Request // at most MaxFailedRows, newest first
	Total    int       // every failed request Seerr has, listed or not
}

// FailedRequests lists the newest MaxFailedRows failed requests, decoded as
// the request list in Read decodes requests. Seerr's filter is not trusted:
// a request that is not failed, more rows than asked for, or a list that is
// null or absent fails the read; so does a row without a real id (null,
// absent, 0, negative or past 2^31-1), a repeated id, a row without media
// or its TMDB id, and a season that is null, has no number, is out of
// range or comes twice.
func (s *Seerr) FailedRequests(ctx context.Context) (FailedList, error) {
	p := "/api/v1/request"
	var page struct {
		PageInfo struct {
			Results int `json:"results"`
		} `json:"pageInfo"`
		Results []rawRequest `json:"results"`
	}
	q := url.Values{"take": {strconv.Itoa(MaxFailedRows)}, "filter": {"failed"}}
	if err := s.w.getWithin(ctx, slowCall, p, q, &page); err != nil {
		return FailedList{}, err
	}
	if page.Results == nil || len(page.Results) > MaxFailedRows { // null or absent: Seerr sends [] for none (S26)
		return FailedList{}, s.liveMismatch(p)
	}
	fl := FailedList{Total: max(page.PageInfo.Results, len(page.Results))}
	ids := map[int]bool{}
	for _, r := range page.Results {
		// Every row a fix-it action may act on has a real id, once, a TMDB
		// id, a known type and only real seasons: a null or id-less element
		// never reads as request 0 or season 0, a TV row has its seasons
		// list ([] when empty) and a movie row none (S26, S27).
		if r.Status != RequestFailed || !seerrID(r.ID) || ids[r.ID] || r.Media == nil || !seerrID(r.Media.TmdbID) || !liveSeasons(r) ||
			!((r.Type == "tv" && r.Seasons != nil) || (r.Type == "movie" && len(r.Seasons) == 0)) {
			return FailedList{}, s.liveMismatch(p)
		}
		ids[r.ID] = true
		fl.Requests = append(fl.Requests, requestFromRaw(r))
	}
	return fl, nil
}

// liveSeasons reports whether every season of a listed request has its
// number, 0 to maxSeason, each once.
func liveSeasons(r rawRequest) bool {
	seen := map[int]bool{}
	for _, se := range r.Seasons {
		if se.SeasonNumber == nil || *se.SeasonNumber < 0 || *se.SeasonNumber > maxSeason || seen[*se.SeasonNumber] {
			return false
		}
		seen[*se.SeasonNumber] = true
	}
	return true
}

// requestFromRaw is the conversion Read applies to each listed request. A
// season without its number is left out of the snapshot (the live failed
// list refuses it).
func requestFromRaw(r rawRequest) Request {
	req := Request{ID: r.ID, Status: r.Status, Type: r.Type, Is4K: r.Is4K, Created: when(r.CreatedAt), Updated: when(r.UpdatedAt)}
	for _, se := range r.Seasons {
		if se.SeasonNumber != nil {
			req.Seasons = append(req.Seasons, *se.SeasonNumber)
		}
	}
	if r.RequestedBy != nil {
		req.Requester = r.RequestedBy.ID
	}
	if m := r.Media; m != nil {
		req.Media = Media{Status: m.Status, TmdbID: m.TmdbID, ServiceID: m.ServiceID, ExternalID: m.ExternalID, Downloading: len(m.DownloadStatus)}
		if r.Is4K {
			req.Media = Media{Status: m.Status4K, TmdbID: m.TmdbID, ServiceID: m.ServiceID4K, ExternalID: m.ExternalID4K, Downloading: len(m.Download4K)}
		}
		if m.TvdbID != nil {
			req.Media.TvdbID = *m.TvdbID
		}
	}
	return req
}

// LiveVersion reads Seerr's version alone, for the version gate at preview
// and run (S23): no control characters, at most 64 characters. An answer
// with no version fails, so the gate never compares against "".
func (s *Seerr) LiveVersion(ctx context.Context) (string, error) {
	p := "/api/v1/status"
	var raw struct {
		Version string `json:"version"`
	}
	if err := s.w.get(ctx, p, nil, &raw); err != nil {
		return "", err
	}
	v := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, raw.Version))
	if v == "" {
		return "", fmt.Errorf("%s: GET %s: the answer has no version", s.w.name, p)
	}
	return clip(v, 64), nil
}
