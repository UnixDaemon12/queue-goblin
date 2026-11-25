package server

import (
	"net/http"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/supportreport"
)

const supportPreviewMaxServices = 64

// supportObservations returns a fixed, fail-closed projection of one cached
// scan. Only the two primary service checks have defined semantics here.
func supportObservations(snap *Snapshot, now time.Time, maxAge time.Duration) []supportreport.Observation {
	if snap == nil || len(snap.Services) > supportPreviewMaxServices {
		return nil
	}
	fresh := snapshotFresh(snap, now, maxAge)

	var state [supportreport.Radarr + 1]supportreport.ConnectionCheck
	var seen [supportreport.Radarr + 1]bool
	for _, service := range snap.Services {
		var kind supportreport.Kind
		switch service.Name {
		case "sonarr":
			kind = supportreport.Sonarr
		case "radarr":
			kind = supportreport.Radarr
		default:
			continue
		}
		switch {
		case seen[kind] || !fresh:
			state[kind] = supportreport.Unknown
		case service.Up:
			state[kind] = supportreport.Passed
		default:
			state[kind] = supportreport.Failed
		}
		seen[kind] = true
	}
	out := make([]supportreport.Observation, 0, 2)
	for kind := supportreport.Sonarr; kind <= supportreport.Radarr; kind++ {
		if seen[kind] {
			out = append(out, supportreport.Observation{Kind: kind, Check: state[kind]})
		}
	}
	return out
}

func (s *Server) supportPreviewPage(w http.ResponseWriter, r *http.Request, v viewer) {
	var observations []supportreport.Observation
	if refresh := s.deps.Refresher; refresh != nil {
		observations = supportObservations(refresh.Latest(), s.deps.Now(), refresh.FreshFor())
	}
	body, err := supportreport.Render(observations)
	if err != nil {
		http.Error(w, "Support summary unavailable", http.StatusInternalServerError)
		return
	}
	s.render(w, r, "support_preview", http.StatusOK, page{
		Title: "Support summary preview", Nav: "settings", CSRF: v.sess.CSRF,
		Data: string(body),
	})
}
