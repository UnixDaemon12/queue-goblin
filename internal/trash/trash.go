// Package trash holds a snapshot of the TRaSH Guides' recommendations
// (https://trash-guides.info, MIT licence, see LICENSE-TRASH) for Sonarr and
// Radarr: naming formats, quality sizes, custom formats with their scores,
// quality profiles and conflicting formats. The snapshot is built from one
// pinned commit of https://github.com/TRaSH-Guides/Guides by a
// maintainer tool and embedded, so Queue Goblin never fetches anything at run
// time; the commit and its date are shown wherever the data is used.
package trash

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"sync"
)

//go:embed snapshot.json.gz
var packed []byte

// Snapshot is the TRaSH data Queue Goblin compares with.
type Snapshot struct {
	Commit string          `json:"commit"`
	Date   string          `json:"date"` // the commit's date, YYYY-MM-DD
	Apps   map[string]*App `json:"apps"` // "sonarr", "radarr"
}

// App is one application's recommendations.
type App struct {
	Naming    json.RawMessage `json:"naming"`
	Sizes     []SizeSet       `json:"sizes"`
	Formats   []Format        `json:"formats"`
	Profiles  []Profile       `json:"profiles"`
	Conflicts [][]string      `json:"conflicts"` // groups of format names never to score together
}

// SizeSet is one quality-size table ("series", "anime", "movie", ...), in
// megabytes per minute.
type SizeSet struct {
	Type      string        `json:"type"`
	Qualities []QualitySize `json:"qualities"`
}

// QualitySize is one quality's recommended range.
type QualitySize struct {
	Quality   string  `json:"quality"`
	Min       float64 `json:"min"`
	Preferred float64 `json:"preferred"`
	Max       float64 `json:"max"`
}

// Format is one TRaSH custom format.
type Format struct {
	TrashID string         `json:"trash_id"`
	Name    string         `json:"name"`
	Scores  map[string]int `json:"scores,omitempty"` // "default" and named score sets
	Specs   []Spec         `json:"specs"`
}

// Spec is one condition of a custom format.
type Spec struct {
	Implementation string                     `json:"implementation"`
	Negate         bool                       `json:"negate"`
	Required       bool                       `json:"required"`
	Fields         map[string]json.RawMessage `json:"fields"`
}

// Profile is one TRaSH quality profile.
type Profile struct {
	TrashID               string            `json:"trash_id"`
	Name                  string            `json:"name"`
	ScoreSet              string            `json:"score_set,omitempty"`
	UpgradeAllowed        bool              `json:"upgradeAllowed"`
	Cutoff                string            `json:"cutoff"`
	MinFormatScore        int               `json:"minFormatScore"`
	CutoffFormatScore     int               `json:"cutoffFormatScore"`
	MinUpgradeFormatScore int               `json:"minUpgradeFormatScore"`
	FormatItems           map[string]string `json:"formatItems"` // format name -> trash_id: the formats it must have
}

var (
	once sync.Once
	snap *Snapshot
	err  error
)

// Load returns the embedded snapshot (decoded once).
func Load() (*Snapshot, error) {
	once.Do(func() {
		var zr *gzip.Reader
		zr, err = gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			return
		}
		var raw []byte
		raw, err = io.ReadAll(io.LimitReader(zr, 32<<20))
		if err != nil {
			return
		}
		var s Snapshot
		if err = json.Unmarshal(raw, &s); err == nil {
			snap = &s
		}
	})
	return snap, err
}

// FormatByName finds a TRaSH format by its name, ignoring case.
func (a *App) FormatByName(name string) (Format, bool) {
	for _, f := range a.Formats {
		if strings.EqualFold(f.Name, strings.TrimSpace(name)) {
			return f, true
		}
	}
	return Format{}, false
}

// ProfileByName finds a TRaSH profile by its name, ignoring case.
func (a *App) ProfileByName(name string) (Profile, bool) {
	for _, p := range a.Profiles {
		if strings.EqualFold(p.Name, strings.TrimSpace(name)) {
			return p, true
		}
	}
	return Profile{}, false
}

// Score is a format's recommended score in a score set, falling back to
// the default set; ok is false when TRaSH gives none.
func (f Format) Score(set string) (int, bool) {
	if set != "" {
		if s, ok := f.Scores[set]; ok {
			return s, true
		}
	}
	s, ok := f.Scores["default"]
	return s, ok
}

// SameSpecs reports whether two sets of conditions are the same, whatever
// their names and order: same kind, negate, required and field values
// (empty and false values are left out, since the apps add fields with
// default values that TRaSH does not write).
func SameSpecs(a, b []Spec) bool {
	if len(a) != len(b) {
		return false
	}
	ka, kb := specKeys(a), specKeys(b)
	for i := range ka {
		if ka[i] != kb[i] {
			return false
		}
	}
	return true
}

func specKeys(ss []Spec) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		names := make([]string, 0, len(s.Fields))
		for n, v := range s.Fields {
			// An app adds fields TRaSH leaves out (exceptLanguage: false);
			// an empty or false value says nothing either way.
			if c := canonical(v); c != "false" && c != "0" && c != `""` && c != "null" && c != "[]" {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		var b strings.Builder
		b.WriteString(strings.ToLower(s.Implementation))
		if s.Negate {
			b.WriteString("|not")
		}
		if s.Required {
			b.WriteString("|req")
		}
		for _, n := range names {
			b.WriteString("|" + strings.ToLower(n) + "=" + canonical(s.Fields[n]))
		}
		out[i] = b.String()
	}
	sort.Strings(out)
	return out
}

// canonical writes a JSON value in one form, so 7 and 7.0, or key order,
// never make two equal values look different.
func canonical(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}
