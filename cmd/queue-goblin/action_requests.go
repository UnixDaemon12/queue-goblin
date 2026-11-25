package main

// Request retry policy, actions spec 3.5 (S12, S26, S27). This foundation
// deliberately does not register a verb: the live read, snapshot binding,
// ticket facts, send/follow-up and page integration must all land together.

import (
	"net/http"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/media"
)

func retryRefuse(text string) *action.Refusal {
	return action.Refuse(http.StatusConflict, text+" Nothing was sent.")
}

// requestRetryRouting checks live request state against its offered identity
// and the proof for the same services generation. A successful result is not
// permission to send: the app case, version, limits and ticket still gate it.
func requestRetryRouting(q media.LiveRequest, id int, kind string, externalID int, servers []media.LiveServer, proof journey.ServerProof) *action.Refusal {
	if id <= 0 || q.ID != id || (kind != "movie" && kind != "tv") || q.Type != kind || externalID <= 0 || q.Media.TmdbID != externalID {
		return retryRefuse("The request's identity changed. Reload Requests.")
	}
	if q.Status != media.RequestFailed {
		return retryRefuse("Seerr no longer marks this request failed.")
	}
	if q.Media.Status == media.MediaAvailable {
		return retryRefuse("Seerr already has this as available; a retry would only mark it completed.")
	}
	if q.Media.Status == media.MediaBlocklisted || q.Media.Status == media.MediaDeleted {
		return retryRefuse("Seerr now marks this item blocked or removed. Reload Requests.")
	}
	if q.Is4K {
		return retryRefuse("This request goes to a 4K server Queue Goblin does not read. Retry it in Seerr.")
	}
	def, err := media.DefaultServer(servers)
	if err != nil {
		return retryRefuse("Seerr has no single default server for this request. Fix Seerr's server settings first.")
	}
	if (q.ServerID != nil && *q.ServerID != def) || (q.Media.ServiceID != nil && *q.Media.ServiceID != def) {
		return retryRefuse("This request goes to another server. Retry it in Seerr.")
	}
	if !proof.Proven() || proof.ServerID != def {
		return retryRefuse("Queue Goblin cannot confirm that Seerr's default server is the one it reads. Retry it in Seerr.")
	}
	return nil
}

// requestRetryMovieWeight handles the three permitted movie cases. The
// caller must have completed the live queue read when the movie needs search.
func requestRetryMovieWeight(q media.LiveRequest, movie arr.LiveMovie, found, queued bool) (int, *action.Refusal) {
	if q.Type != "movie" || q.Media.TmdbID <= 0 {
		return 0, retryRefuse("The request's movie identity is missing.")
	}
	if !found {
		return 1, nil
	}
	if movie.ID <= 0 || movie.TmdbID != q.Media.TmdbID {
		return 0, retryRefuse("Radarr returned a different film. Reload Requests.")
	}
	if movie.HasFile {
		return 0, nil
	}
	if !movie.Monitored {
		return 0, retryRefuse("Radarr does not monitor this film; a retry could replace its settings. Monitor it in Radarr, then use Search now.")
	}
	if !movie.Available {
		return 0, retryRefuse("Radarr does not consider this film out yet. Retry it in Seerr when it is out.")
	}
	if queued {
		return 0, retryRefuse("Radarr is already downloading this film; a retry would search again.")
	}
	return 1, nil
}

// requestRetryTVWeight refuses every existing-series identity and charges an
// overflow-safe upper bound: episodes plus one per requested season (S12).
func requestRetryTVWeight(q media.LiveRequest, tv media.LiveTV, series []arr.LiveSeriesIDs) (int, *action.Refusal) {
	if q.Type != "tv" || q.Media.TmdbID <= 0 {
		return 0, retryRefuse("The request's show identity is missing.")
	}
	if q.Media.TvdbID <= 0 && tv.TvdbID <= 0 {
		return 0, retryRefuse("Seerr has no TVDB id for this show, so Queue Goblin cannot check Sonarr. Retry it in Seerr.")
	}
	for _, s := range series {
		if (q.Media.TvdbID > 0 && s.TvdbID == q.Media.TvdbID) || (tv.TvdbID > 0 && s.TvdbID == tv.TvdbID) || s.TmdbID == q.Media.TmdbID {
			return 0, retryRefuse("Sonarr already has this show; a retry could change its monitoring and search the whole series. Search for a season instead.")
		}
	}
	if len(q.Seasons) == 0 {
		return 0, retryRefuse("This request has no seasons to retry.")
	}
	seen := map[int]bool{}
	weight := 0
	for _, season := range q.Seasons {
		n, ok := tv.Seasons[season]
		if !ok || n < 0 || season < 0 || seen[season] {
			return 0, retryRefuse("Seerr's season list no longer matches this request. Reload Requests.")
		}
		seen[season] = true
		if n >= action.MaxPerClick || weight > action.MaxPerClick-(n+1) {
			return 0, retryRefuse("These seasons could require more than 10 searches. Retry them in Seerr.")
		}
		weight += n + 1
	}
	return weight, nil
}

// requestRetryOwnItem checks the request's own app id independently of the
// server proof. A removed item is no evidence; an extant item with a different
// identity is a refusal, even when two other items proved the default server.
func requestRetryOwnItem(q media.LiveRequest, currentTVDB int, item *arr.ItemSummary) *action.Refusal {
	if q.Media.ExternalServiceID == nil || item == nil {
		return nil
	}
	if *q.Media.ExternalServiceID <= 0 || item.ID != *q.Media.ExternalServiceID {
		return retryRefuse("The app returned a different item for this request. Retry it in Seerr.")
	}
	switch q.Type {
	case "movie":
		if q.Media.TmdbID > 0 && item.TmdbID == q.Media.TmdbID {
			return nil
		}
	case "tv":
		expected := q.Media.TvdbID
		if expected <= 0 {
			expected = currentTVDB
		}
		if expected > 0 && item.TvdbID == expected {
			return nil
		}
	}
	return retryRefuse("The app has a different film or show under this request's id. Check Seerr's server settings.")
}
