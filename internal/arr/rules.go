package arr

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

// ReleaseProfile is one of the app's release profiles: terms a release must
// contain (Required, any one of them) and must not contain (Ignored). It
// applies to items sharing one of its tags, or to all items without tags,
// and to one indexer or all (IndexerID 0).
type ReleaseProfile struct {
	ID        int      `json:"id"`
	Name      string   `json:"name,omitempty"`
	Enabled   bool     `json:"enabled"`
	Required  []string `json:"required"`
	Ignored   []string `json:"ignored"`
	IndexerID int      `json:"indexerId"`
	Tags      []int    `json:"tags"`
}

// terms reads a term list sent as an array (current versions) or as one
// comma-separated string (older ones).
type terms []string

func (t *terms) UnmarshalJSON(b []byte) error {
	var list []string
	if json.Unmarshal(b, &list) == nil {
		*t = list
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		*t = nil
		return nil // an unexpected shape is treated as no terms
	}
	*t = nil
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			*t = append(*t, p)
		}
	}
	return nil
}

// ReleaseProfiles lists the app's release profiles.
func (c *Client) ReleaseProfiles(ctx context.Context) ([]ReleaseProfile, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var raw []struct {
		ID        int    `json:"id"`
		Name      string `json:"name"`
		Enabled   *bool  `json:"enabled"`
		Required  terms  `json:"required"`
		Ignored   terms  `json:"ignored"`
		IndexerID int    `json:"indexerId"`
		Tags      []int  `json:"tags"`
	}
	if err := c.get(ctx, c.api("/releaseprofile"), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]ReleaseProfile, 0, len(raw))
	for _, r := range raw {
		on := r.Enabled == nil || *r.Enabled
		out = append(out, ReleaseProfile{ID: r.ID, Name: r.Name, Enabled: on, Required: r.Required, Ignored: r.Ignored,
			IndexerID: r.IndexerID, Tags: r.Tags})
	}
	return out, nil
}

// DelayProfile says which protocols the app grabs and how long it waits for
// a better release first, in minutes.
type DelayProfile struct {
	ID                     int    `json:"id"`
	Order                  int    `json:"order"`
	EnableUsenet           bool   `json:"enableUsenet"`
	EnableTorrent          bool   `json:"enableTorrent"`
	PreferredProtocol      string `json:"preferredProtocol"`
	UsenetDelay            int    `json:"usenetDelay"`
	TorrentDelay           int    `json:"torrentDelay"`
	BypassIfHighestQuality bool   `json:"bypassIfHighestQuality"`
	BypassIfAboveScore     bool   `json:"bypassIfAboveCustomFormatScore"`
	MinimumScore           int    `json:"minimumCustomFormatScore"`
	Tags                   []int  `json:"tags"`
}

// DelayProfiles lists the app's delay profiles.
func (c *Client) DelayProfiles(ctx context.Context) ([]DelayProfile, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var out []DelayProfile
	err := c.get(ctx, c.api("/delayprofile"), nil, &out)
	return out, err
}

// SizeLimit is a quality's size range in megabytes per minute of runtime.
// Max 0 means no upper limit.
type SizeLimit struct {
	Min       float64 `json:"min"`
	Max       float64 `json:"max"`
	Preferred float64 `json:"preferred"`
}

// SizeLimits reads the quality definitions' size ranges, by quality id.
// (Sonarr 5 keeps them on the profile items instead; see
// QualityProfile.SizeFor.)
func (c *Client) SizeLimits(ctx context.Context) (map[int]SizeLimit, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var raw []struct {
		Quality   Quality  `json:"quality"`
		MinSize   *float64 `json:"minSize"`
		MaxSize   *float64 `json:"maxSize"`
		Preferred *float64 `json:"preferredSize"`
	}
	if err := c.get(ctx, c.api("/qualitydefinition"), nil, &raw); err != nil {
		return nil, err
	}
	out := map[int]SizeLimit{}
	for _, r := range raw {
		out[r.Quality.ID] = SizeLimit{Min: deref(r.MinSize), Max: deref(r.MaxSize), Preferred: deref(r.Preferred)}
	}
	return out, nil
}

// QualitySize is one quality's size range by name, in megabytes per minute.
type QualitySize struct {
	Quality   string  `json:"quality"`
	Min       float64 `json:"min"`
	Max       float64 `json:"max"` // 0: no maximum
	Preferred float64 `json:"preferred"`
}

// QualitySizes reads the quality definitions' size ranges by quality name.
// It is empty for Sonarr 5, which keeps sizes on the profiles.
func (c *Client) QualitySizes(ctx context.Context) ([]QualitySize, error) {
	if c.flavor == Prowlarr {
		return nil, ErrUnsupported
	}
	var raw []struct {
		Quality   Quality  `json:"quality"`
		MinSize   *float64 `json:"minSize"`
		MaxSize   *float64 `json:"maxSize"`
		Preferred *float64 `json:"preferredSize"`
	}
	if err := c.get(ctx, c.api("/qualitydefinition"), nil, &raw); err != nil {
		return nil, err
	}
	var out []QualitySize
	for _, r := range raw {
		if r.MinSize == nil && r.MaxSize == nil {
			continue
		}
		out = append(out, QualitySize{Quality: r.Quality.Name, Min: deref(r.MinSize), Max: deref(r.MaxSize), Preferred: deref(r.Preferred)})
	}
	return out, nil
}

func deref(f *float64) float64 {
	if f == nil {
		return 0
	}
	return *f
}

// maxBlocklist is how many blocklist entries for one item are read.
const maxBlocklist = 200

// Blocklisted reports whether this exact release name is on the item's
// blocklist (series for Sonarr, movie for Radarr), and when it was added.
func (c *Client) Blocklisted(ctx context.Context, itemID int, release string) (bool, string, error) {
	if c.flavor == Prowlarr {
		return false, "", ErrUnsupported
	}
	if itemID <= 0 {
		return false, "", nil
	}
	q := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(maxBlocklist)}, "sortKey": {"date"}, "sortDirection": {"descending"}}
	if c.flavor == Sonarr {
		q.Set("seriesIds", strconv.Itoa(itemID))
	} else {
		q.Set("movieIds", strconv.Itoa(itemID))
	}
	var raw struct {
		Records []struct {
			SeriesID    int    `json:"seriesId"`
			MovieID     int    `json:"movieId"`
			SourceTitle string `json:"sourceTitle"`
			Date        string `json:"date"`
		} `json:"records"`
	}
	if err := c.get(ctx, c.api("/blocklist"), q, &raw); err != nil {
		return false, "", err
	}
	for _, r := range raw.Records {
		owner := r.SeriesID
		if c.flavor == Radarr {
			owner = r.MovieID
		}
		if owner != itemID { // an app that ignores the filter must not cause a false match
			continue
		}
		if strings.EqualFold(strings.TrimSpace(r.SourceTitle), strings.TrimSpace(release)) {
			return true, r.Date, nil
		}
	}
	return false, "", nil
}
