// Package supportreport renders a deliberately minimal, local support summary.
package supportreport

import (
	"encoding/json"
	"errors"
)

// Kind is a fixed support-report category, not a configured instance.
type Kind uint8

const (
	Sonarr Kind = iota + 1
	Radarr
	QBittorrent
	NZBGet
	kindLimit
)

// ConnectionCheck is the observed result of one connection check, not general app health.
type ConnectionCheck uint8

const (
	Unknown ConnectionCheck = iota
	Passed
	Failed
	connectionCheckLimit
)

// Observation is a caller-selected, per-kind summary. Do not use it to
// identify instances or infer a result from missing observations.
type Observation struct {
	Kind  Kind
	Check ConnectionCheck
}

var errInvalid = errors.New("invalid support summary")

type service struct {
	Kind            string `json:"kind"`
	ConnectionCheck string `json:"connection_check"`
}

type report struct {
	Version  int       `json:"version"`
	Services []service `json:"services"`
}

// Render returns deterministic JSON for at most one observation per kind.
// Omitted kinds are unreported, not failed. Presence and check results
// are still disclosures; the caller must preview before any sharing.
func Render(observations []Observation) ([]byte, error) {
	if len(observations) >= int(kindLimit) {
		return nil, errInvalid
	}
	var statuses [kindLimit]ConnectionCheck
	var seen [kindLimit]bool
	for _, o := range observations {
		if o.Kind < Sonarr || o.Kind >= kindLimit || o.Check >= connectionCheckLimit || seen[o.Kind] {
			return nil, errInvalid
		}
		seen[o.Kind], statuses[o.Kind] = true, o.Check
	}
	kinds := [kindLimit]string{Sonarr: "sonarr", Radarr: "radarr", QBittorrent: "qbittorrent", NZBGet: "nzbget"}
	checks := [connectionCheckLimit]string{Unknown: "unknown", Passed: "passed", Failed: "failed"}
	services := make([]service, 0, len(observations))
	for k := Sonarr; k < kindLimit; k++ {
		if seen[k] {
			services = append(services, service{Kind: kinds[k], ConnectionCheck: checks[statuses[k]]})
		}
	}
	return json.Marshal(report{Version: 1, Services: services})
}
