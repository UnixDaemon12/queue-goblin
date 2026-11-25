package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Plex reads one Plex Media Server.
//
// A Plex token can do everything its account can; there is no read-only
// kind. Queue Goblin makes only these GET calls: /identity (the version),
// /library/sections (names, types, folders, scan state) and, per movie or
// show library, a count of its items with a page size of zero, so no item
// is listed. It never calls the ones that return people, devices or
// settings (/status/sessions, /accounts, /myplex, /:/prefs, /security,
// /system, plex.tv), and it decodes only the fields it uses.
type Plex struct{ w web }

// NewPlex checks the address and token.
func NewPlex(rawURL, token, version string) (*Plex, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("Plex: token is empty")
	}
	if strings.ContainsAny(token, "\"\r\n ") || len(token) > 200 {
		return nil, errors.New("Plex: token has characters a Plex token cannot have")
	}
	if version == "" {
		version = "dev"
	}
	version = strings.Map(func(r rune) rune {
		if r < 0x21 || r > 0x7e {
			return -1
		}
		return r
	}, version)
	w, err := newWeb("Plex", rawURL, func(r *http.Request) {
		r.Header.Set("X-Plex-Token", token)
		r.Header.Set("X-Plex-Product", "Queue Goblin")
		r.Header.Set("X-Plex-Version", version)
		r.Header.Set("X-Plex-Client-Identifier", "queue-goblin")
	})
	if err != nil {
		return nil, err
	}
	return &Plex{w: w}, nil
}

// URL is the configured address.
func (p *Plex) URL() string { return p.w.base.String() }

// Read asks Plex for its version, its libraries with their folders and
// scan state, and how many movies, shows and episodes they hold.
func (p *Plex) Read(ctx context.Context) (ServerStatus, error) {
	st := ServerStatus{Name: "Plex"}
	var id struct {
		MediaContainer struct {
			Version string `json:"version"`
		} `json:"MediaContainer"`
	}
	if err := p.w.get(ctx, "/identity", nil, &id); err != nil {
		return st, err
	}
	st.Version = clip(plexVersion(id.MediaContainer.Version), 40)
	var secs struct {
		MediaContainer struct {
			Directory []struct {
				Key        string `json:"key"`
				Type       string `json:"type"` // movie, show, artist, photo
				Title      string `json:"title"`
				Refreshing bool   `json:"refreshing"`
				ScannedAt  int64  `json:"scannedAt"`
				Location   []struct {
					Path string `json:"path"`
				} `json:"Location"`
			} `json:"Directory"`
		} `json:"MediaContainer"`
	}
	if err := p.w.get(ctx, "/library/sections", nil, &secs); err != nil {
		return st, err
	}
	st.Scan.Never = true
	for i, d := range secs.MediaContainer.Directory {
		if i == maxLibraries {
			break
		}
		lib := Library{Name: clip(d.Title, 200), Type: d.Type}
		for j, l := range d.Location {
			if j == maxLocations {
				break
			}
			lib.Locations = append(lib.Locations, clip(l.Path, 1024))
		}
		st.Libraries = append(st.Libraries, lib)
		st.Scan.Running = st.Scan.Running || d.Refreshing
		if d.ScannedAt > 0 {
			st.Scan.Never = false
			if t := time.Unix(d.ScannedAt, 0).UTC(); t.After(st.Scan.Ended) {
				st.Scan.Ended = t
			}
		}
		// Counted with a page of zero items: only the total comes back.
		type countOf struct {
			kind string // Plex's item type: 1 movie, 2 show, 4 episode
			into *int
		}
		var counts []countOf
		switch d.Type {
		case "movie":
			counts = []countOf{{"1", &st.Movies}}
		case "show":
			counts = []countOf{{"2", &st.Series}, {"4", &st.Episodes}}
		}
		for _, c := range counts {
			n, err := p.count(ctx, d.Key, c.kind)
			if err != nil {
				return st, err
			}
			*c.into += n
		}
	}
	if len(st.Libraries) == 0 {
		st.Scan.Never = false // nothing to scan is not "never scanned"
	}
	return st, nil
}

// count is the number of items of one type (1 movie, 2 show, 4 episode) in
// a library, without listing any of them.
func (p *Plex) count(ctx context.Context, section, kind string) (int, error) {
	if section == "" || strings.ContainsAny(section, "/?#.") {
		return 0, fmt.Errorf("Plex: a library has an id Queue Goblin does not accept")
	}
	var c struct {
		MediaContainer struct {
			TotalSize *int `json:"totalSize"`
		} `json:"MediaContainer"`
	}
	// includeCollections=0: a movie library's collections are not movies.
	q := url.Values{"type": {kind}, "includeCollections": {"0"}, "X-Plex-Container-Start": {"0"}, "X-Plex-Container-Size": {"0"}}
	if err := p.w.get(ctx, "/library/sections/"+url.PathEscape(section)+"/all", q, &c); err != nil {
		return 0, err
	}
	if c.MediaContainer.TotalSize == nil {
		return 0, fmt.Errorf("Plex: GET /library/sections/%s/all: no item count in the answer", section)
	}
	return *c.MediaContainer.TotalSize, nil
}

// plexVersion keeps the release number of "1.41.3.9314-a0bfb8370".
func plexVersion(v string) string {
	if i := strings.IndexByte(v, '-'); i > 0 {
		return v[:i]
	}
	return v
}
