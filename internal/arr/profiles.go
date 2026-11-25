package arr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Quality is one quality as the applications name it, such as "WEBDL-1080p".
type Quality struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Source     string `json:"source,omitempty"`
	Resolution int    `json:"resolution,omitempty"`
}

// Revision tells propers and repacks of the same quality apart.
type Revision struct {
	Version  int  `json:"version"`
	Real     int  `json:"real"`
	IsRepack bool `json:"isRepack"`
}

// Compare returns -1, 0 or 1 as r is older than, equal to or newer than o.
// Like the apps, a REAL release outranks any number of propers or repacks.
func (r Revision) Compare(o Revision) int {
	switch {
	case r.Real != o.Real:
		return sign(r.Real - o.Real)
	case r.Version != o.Version:
		return sign(r.Version - o.Version)
	}
	return 0
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// QualityModel is a quality with its revision.
type QualityModel struct {
	Quality  Quality  `json:"quality"`
	Revision Revision `json:"revision"`
}

// Language is one language as the applications name it.
type Language struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Format is a custom format. The dry run uses the application's own verdict
// on which formats a release matches; the conditions are read only to
// compare a format with the TRaSH Guides' version of it.
type Format struct {
	ID       int          `json:"id"`
	Name     string       `json:"name"`
	Renaming bool         `json:"includeCustomFormatWhenRenaming,omitempty"`
	Specs    []FormatSpec `json:"specifications,omitempty"`
}

// FormatSpec is one condition of a custom format: its kind, negate,
// required, and its field values by name (a regex, a source id, a size).
type FormatSpec struct {
	Implementation string                     `json:"implementation"`
	Negate         bool                       `json:"negate"`
	Required       bool                       `json:"required"`
	Fields         map[string]json.RawMessage `json:"fields"`
}

// UnmarshalJSON reads the apps' list of {name, value} fields into a map.
func (s *FormatSpec) UnmarshalJSON(b []byte) error {
	var raw struct {
		Implementation string `json:"implementation"`
		Negate         bool   `json:"negate"`
		Required       bool   `json:"required"`
		Fields         []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*s = FormatSpec{Implementation: raw.Implementation, Negate: raw.Negate, Required: raw.Required, Fields: map[string]json.RawMessage{}}
	for i, f := range raw.Fields {
		if i == 20 {
			break
		}
		if len(f.Value) <= 4096 {
			s.Fields[f.Name] = f.Value
		}
	}
	return nil
}

// ProfileItem is one allowed-or-not quality, or a group of qualities that
// rank the same.
type ProfileItem struct {
	ID      int           `json:"id,omitempty"` // a group's id; 0 for a single quality
	Name    string        `json:"name,omitempty"`
	Quality *Quality      `json:"quality,omitempty"`
	Items   []ProfileItem `json:"items,omitempty"`
	Allowed bool          `json:"allowed"`
	// Sonarr 5 keeps size limits here (megabytes per minute); older Sonarr
	// and Radarr keep them in the quality definitions.
	MinSize       *float64 `json:"minSize,omitempty"`
	MaxSize       *float64 `json:"maxSize,omitempty"`
	PreferredSize *float64 `json:"preferredSize,omitempty"`
}

// SizeFor finds the size limits the profile itself sets for a quality, if
// any (Sonarr 5).
func (p QualityProfile) SizeFor(qualityID int) (SizeLimit, bool) {
	var walk func(items []ProfileItem) (SizeLimit, bool)
	walk = func(items []ProfileItem) (SizeLimit, bool) {
		for _, it := range items {
			if it.Quality != nil && it.Quality.ID == qualityID && (it.MinSize != nil || it.MaxSize != nil) {
				return SizeLimit{Min: deref(it.MinSize), Max: deref(it.MaxSize), Preferred: deref(it.PreferredSize)}, true
			}
			if l, ok := walk(it.Items); ok {
				return l, true
			}
		}
		return SizeLimit{}, false
	}
	return walk(p.Items)
}

// FormatScore is a custom format's score in one profile.
type FormatScore struct {
	Format int    `json:"format"`
	Name   string `json:"name"`
	Score  int    `json:"score"`
}

// QualityProfile is the part of a quality profile the dry run needs.
// Items are ordered from the lowest-ranked quality to the highest.
type QualityProfile struct {
	ID                    int           `json:"id"`
	Name                  string        `json:"name"`
	UpgradeAllowed        bool          `json:"upgradeAllowed"`
	Cutoff                int           `json:"cutoff"`
	MinFormatScore        int           `json:"minFormatScore"`
	CutoffFormatScore     int           `json:"cutoffFormatScore"`
	MinUpgradeFormatScore int           `json:"minUpgradeFormatScore"`
	Items                 []ProfileItem `json:"items"`
	FormatItems           []FormatScore `json:"formatItems"`
	Language              *Language     `json:"language,omitempty"` // Radarr only
}

// MediaFile is an episode or movie file already in the library.
type MediaFile struct {
	ID                  int          `json:"id"`
	Quality             QualityModel `json:"quality"`
	CustomFormats       []Format     `json:"customFormats"`
	CustomFormatScore   *int         `json:"customFormatScore"`
	QualityCutoffNotMet *bool        `json:"qualityCutoffNotMet"`
	Languages           []Language   `json:"languages"`
	// ReleaseGroup is the group the file came from; "" when the app has
	// none for it (a repack from any group is then refused).
	ReleaseGroup string `json:"releaseGroup"`
}

// ParsedEpisode is one episode a release covers, with its file state.
type ParsedEpisode struct {
	Season    int  `json:"season"`
	Number    int  `json:"number"`
	HasFile   bool `json:"hasFile"`
	FileID    int  `json:"fileId,omitempty"`
	Monitored bool `json:"monitored"`
}

// Parsed is the application's own reading of a release name: the quality
// and custom formats it sees, the score it gives, and the library item the
// name matches (if any).
type Parsed struct {
	Release   string       `json:"release"`
	Quality   QualityModel `json:"quality"`
	Group     string       `json:"group,omitempty"`
	Languages []Language   `json:"languages"`
	Formats   []Format     `json:"formats"`
	Score     int          `json:"score"` // against the matched item's profile

	// NameTitle, NameSeason and NameEpisodes are what the release name says,
	// whether or not it matched anything.
	NameTitle    string `json:"nameTitle,omitempty"`
	NameYear     int    `json:"nameYear,omitempty"`
	NameSeason   int    `json:"nameSeason"`
	NameEpisodes []int  `json:"nameEpisodes,omitempty"`

	Matched          bool            `json:"matched"`
	ItemTitle        string          `json:"itemTitle,omitempty"`
	ItemYear         int             `json:"itemYear,omitempty"`
	ItemMonitored    bool            `json:"itemMonitored"`
	ProfileID        int             `json:"profileId,omitempty"`
	OriginalLanguage *Language       `json:"originalLanguage,omitempty"` // Radarr
	Episodes         []ParsedEpisode `json:"episodes,omitempty"`         // Sonarr
	MovieFileID      int             `json:"movieFileId,omitempty"`      // Radarr; 0 when there is no file
	ItemID           int             `json:"itemId,omitempty"`           // the series or movie id
	ItemTags         []int           `json:"itemTags,omitempty"`
	Runtime          int             `json:"runtime,omitempty"` // minutes per episode, or the movie's
	FullSeason       bool            `json:"fullSeason,omitempty"`
}

// MaxReleaseName bounds a release name sent to the parse call.
const MaxReleaseName = 300

// ErrBadRelease is returned for an empty, overlong or control-character
// release name; nothing is sent.
var ErrBadRelease = errors.New("a release name must be 1 to 300 characters with no control characters")

// CheckRelease validates a release name before it is sent anywhere. The
// length is counted in characters.
func CheckRelease(name string) error {
	if name == "" || utf8.RuneCountInString(name) > MaxReleaseName {
		return ErrBadRelease
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 {
			return ErrBadRelease
		}
	}
	return nil
}

type rawParse struct {
	Title             string     `json:"title"`
	Languages         []Language `json:"languages"`
	CustomFormats     []Format   `json:"customFormats"`
	CustomFormatScore int        `json:"customFormatScore"`
	ParsedEpisodeInfo *struct {
		Quality        QualityModel `json:"quality"`
		ReleaseGroup   string       `json:"releaseGroup"`
		SeriesTitle    string       `json:"seriesTitle"`
		SeasonNumber   int          `json:"seasonNumber"`
		EpisodeNumbers []int        `json:"episodeNumbers"`
		FullSeason     bool         `json:"fullSeason"`
	} `json:"parsedEpisodeInfo"`
	ParsedMovieInfo *struct {
		Quality           QualityModel `json:"quality"`
		ReleaseGroup      string       `json:"releaseGroup"`
		PrimaryMovieTitle string       `json:"primaryMovieTitle"`
		Year              int          `json:"year"`
	} `json:"parsedMovieInfo"`
	Series *struct {
		ID               int    `json:"id"`
		Title            string `json:"title"`
		Year             int    `json:"year"`
		Monitored        bool   `json:"monitored"`
		QualityProfileID int    `json:"qualityProfileId"`
		Tags             []int  `json:"tags"`
		Runtime          int    `json:"runtime"`
	} `json:"series"`
	Episodes []struct {
		SeasonNumber  int  `json:"seasonNumber"`
		EpisodeNumber int  `json:"episodeNumber"`
		HasFile       bool `json:"hasFile"`
		EpisodeFileID int  `json:"episodeFileId"`
		Monitored     bool `json:"monitored"`
	} `json:"episodes"`
	Movie *struct {
		ID               int       `json:"id"`
		Title            string    `json:"title"`
		Year             int       `json:"year"`
		Monitored        bool      `json:"monitored"`
		QualityProfileID int       `json:"qualityProfileId"`
		MovieFileID      int       `json:"movieFileId"`
		OriginalLanguage *Language `json:"originalLanguage"`
		Tags             []int     `json:"tags"`
		Runtime          int       `json:"runtime"`
	} `json:"movie"`
}

// Parse asks the application how it reads a release name: GET
// /parse?title=. The call only parses and matches; it changes nothing and
// contacts no indexer. Sonarr and Radarr only.
func (c *Client) Parse(ctx context.Context, release string) (Parsed, error) {
	if c.flavor == Prowlarr {
		return Parsed{}, ErrUnsupported
	}
	if err := CheckRelease(release); err != nil {
		return Parsed{}, err
	}
	var raw rawParse
	if err := c.get(ctx, c.api("/parse"), url.Values{"title": {release}}, &raw); err != nil {
		return Parsed{}, err
	}
	p := Parsed{Release: release, Languages: raw.Languages, Formats: raw.CustomFormats,
		Score: raw.CustomFormatScore, NameSeason: -1}
	if e := raw.ParsedEpisodeInfo; e != nil {
		p.Quality, p.Group, p.NameTitle = e.Quality, e.ReleaseGroup, e.SeriesTitle
		p.NameSeason, p.NameEpisodes, p.FullSeason = e.SeasonNumber, e.EpisodeNumbers, e.FullSeason
	}
	if m := raw.ParsedMovieInfo; m != nil {
		p.Quality, p.Group, p.NameTitle, p.NameYear = m.Quality, m.ReleaseGroup, m.PrimaryMovieTitle, m.Year
	}
	if s := raw.Series; s != nil && c.flavor == Sonarr {
		p.Matched, p.ItemTitle, p.ItemYear = true, s.Title, s.Year
		p.ItemMonitored, p.ProfileID = s.Monitored, s.QualityProfileID
		p.ItemID, p.ItemTags, p.Runtime = s.ID, s.Tags, s.Runtime
		for _, e := range raw.Episodes {
			p.Episodes = append(p.Episodes, ParsedEpisode{Season: e.SeasonNumber, Number: e.EpisodeNumber,
				HasFile: e.HasFile, FileID: e.EpisodeFileID, Monitored: e.Monitored})
		}
	}
	if m := raw.Movie; m != nil && c.flavor == Radarr {
		p.Matched, p.ItemTitle, p.ItemYear = true, m.Title, m.Year
		p.ItemMonitored, p.ProfileID = m.Monitored, m.QualityProfileID
		p.MovieFileID, p.OriginalLanguage = m.MovieFileID, m.OriginalLanguage
		p.ItemID, p.ItemTags, p.Runtime = m.ID, m.Tags, m.Runtime
	}
	return p, nil
}

// QualityProfiles lists the quality profiles.
func (c *Client) QualityProfiles(ctx context.Context) ([]QualityProfile, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var out []QualityProfile
	err := c.get(ctx, c.api("/qualityprofile"), nil, &out)
	return out, err
}

// CustomFormats lists the custom formats (names only; rules are not read).
func (c *Client) CustomFormats(ctx context.Context) ([]Format, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var out []Format
	err := c.get(ctx, c.api("/customformat"), nil, &out)
	return out, err
}

// File reads one existing file: /episodefile/{id} (Sonarr) or
// /moviefile/{id} (Radarr). The id comes from the application's own parse
// response and is checked to be a positive number.
func (c *Client) File(ctx context.Context, id int) (MediaFile, error) {
	kind := "/episodefile/"
	switch c.flavor {
	case Sonarr:
	case Radarr:
		kind = "/moviefile/"
	default:
		return MediaFile{}, ErrUnsupported
	}
	if id <= 0 {
		return MediaFile{}, fmt.Errorf("%s: no such file", c.flavor)
	}
	var f MediaFile
	err := c.get(ctx, c.api(kind+strconv.Itoa(id)), nil, &f)
	return f, err
}

// Rank returns the position of quality id in the profile (equal for every
// quality in one group), whether that item is allowed, and false if the
// profile does not list the quality at all.
func (p QualityProfile) Rank(qualityID int) (rank int, allowed, found bool) {
	for i, it := range p.Items {
		if it.Quality != nil && it.Quality.ID == qualityID && len(it.Items) == 0 {
			return i, it.Allowed, true
		}
		for _, sub := range it.Items {
			if sub.Quality != nil && sub.Quality.ID == qualityID {
				// Only the group's own flag counts, as in the apps.
				return i, it.Allowed, true
			}
		}
	}
	return -1, false, false
}

// CutoffRank returns the rank of the profile's cutoff, which names either a
// single quality or a group, and its display name.
func (p QualityProfile) CutoffRank() (int, string, bool) {
	for i, it := range p.Items {
		if len(it.Items) > 0 && it.ID == p.Cutoff {
			return i, it.Name, true
		}
		if len(it.Items) == 0 && it.Quality != nil && it.Quality.ID == p.Cutoff {
			return i, it.Quality.Name, true
		}
	}
	return -1, "", false
}

// ScoreOf adds up the profile's scores for the given formats.
func (p QualityProfile) ScoreOf(formats []Format) int {
	total := 0
	for _, f := range formats {
		for _, fi := range p.FormatItems {
			if fi.Format == f.ID {
				total += fi.Score
			}
		}
	}
	return total
}

// FormatScore returns one format's score in the profile (0 if unscored).
func (p QualityProfile) FormatScore(id int) int {
	for _, fi := range p.FormatItems {
		if fi.Format == id {
			return fi.Score
		}
	}
	return 0
}

// FindProfile returns the profile with this id, or by name (any case).
func FindProfile(profiles []QualityProfile, id int, name string) (QualityProfile, bool) {
	for _, p := range profiles {
		if (name == "" && p.ID == id) || (name != "" && strings.EqualFold(strings.TrimSpace(name), p.Name)) {
			return p, true
		}
	}
	return QualityProfile{}, false
}
