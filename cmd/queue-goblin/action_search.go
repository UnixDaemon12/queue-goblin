package main

// Pure live-selection checks for A5. This file deliberately does not register
// a verb: S13, S27, trusted missing/cutoff provenance, the page wiring and
// result-history checks must all be complete before search can be activated.

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/media"
)

func searchRefusal(text string) *action.Refusal {
	return action.Refuse(http.StatusConflict, text+" Nothing was sent.")
}

func searchRecently(t, now time.Time) bool {
	// A future timestamp is not evidence that the cooldown elapsed.
	return !t.IsZero() && t.After(now.Add(-action.SameItemGap))
}

func searchSeasonMonitored(series arr.LiveSeries, season int) bool {
	found := false
	for _, s := range series.Seasons {
		if s.Number == season {
			if found || !s.Monitored {
				return false
			}
			found = true
		}
	}
	return series.Monitored && found
}

// searchSeasonCandidates selects explicit EpisodeSearch IDs, never a
// SeasonSearch. The caller still proves request identity (S27) and indexer
// reachability (S13), then stores these IDs as run-revalidated plan facts.
func searchSeasonCandidates(series arr.LiveSeries, season int, episodes []arr.LiveEpisode, queue arr.LiveQueue, limits *action.Limiter, now time.Time) ([]int, *action.Refusal) {
	if season < 1 || season > 999 || series.ID < 1 || !searchSeasonMonitored(series, season) {
		return nil, searchRefusal("This season is not a monitored season Queue Goblin can search.")
	}
	if queue.Cut {
		return nil, searchRefusal("Sonarr's queue could not be checked completely.")
	}
	queued := make(map[int]bool)
	for _, q := range queue.Entries {
		if q.EpisodeID > 0 {
			queued[q.EpisodeID] = true
		}
	}
	seen := make(map[int]bool)
	ids := make([]int, 0)
	for _, ep := range episodes {
		if ep.ID < 1 || ep.ID > 1<<31-1 || ep.SeriesID != series.ID || ep.Season != season || seen[ep.ID] {
			return nil, searchRefusal("Sonarr answered with episodes outside this season.")
		}
		seen[ep.ID] = true
		if !ep.Monitored || ep.HasFile || ep.AirDate.IsZero() || !ep.AirDate.Before(now) || searchRecently(ep.LastSearch, now) || queued[ep.ID] {
			continue
		}
		key := action.ItemKey{App: action.Sonarr, Kind: action.Episode, ID: ep.ID}
		if limits != nil {
			if _, recent := limits.Recent(key); recent {
				continue
			}
		}
		ids = append(ids, ep.ID)
	}
	if len(ids) == 0 {
		return nil, searchRefusal(fmt.Sprintf("Nothing in season %d needs a search now: every missing episode is downloading or was searched in the last 15 minutes.", season))
	}
	if len(ids) > action.MaxPerClick {
		return nil, searchRefusal(fmt.Sprintf("That would search %d episodes; Queue Goblin searches at most 10 at once. Search the season in Sonarr.", len(ids)))
	}
	slices.Sort(ids)
	return ids, nil
}

// searchMovieReady rechecks the Library's trusted list classification.
// Requests-page movies also require the separate S27 identity check.
func searchMovieReady(movie arr.LiveMovie, missing bool, now time.Time) *action.Refusal {
	if movie.ID < 1 || movie.ID > 1<<31-1 || !movie.Monitored {
		return searchRefusal("This movie is not monitored, so Queue Goblin does not search for it.")
	}
	if !movie.Available {
		return searchRefusal("Radarr does not consider this movie out yet, so a search now could grab an early copy.")
	}
	if searchRecently(movie.LastSearch, now) {
		return searchRefusal("Radarr searched this movie in the last 15 minutes. Try again later.")
	}
	if missing && movie.HasFile {
		return searchRefusal("This movie now has a file.")
	}
	if !missing && !movie.CutoffNotMet {
		return searchRefusal("This movie no longer needs a cutoff upgrade.")
	}
	return nil
}

// searchEpisodeReady checks one Library target; season-zero episodes cost
// two searches (S12), unlike the season targets which reject season zero.
func searchEpisodeReady(ep arr.LiveEpisode, series arr.LiveSeries, missing bool, now time.Time) (int, *action.Refusal) {
	if ep.ID < 1 || ep.ID > 1<<31-1 || ep.SeriesID != series.ID || ep.Season < 0 || ep.Season > 999 || !ep.Monitored || !searchSeasonMonitored(series, ep.Season) {
		return 0, searchRefusal("This episode, series or season is not monitored.")
	}
	if ep.AirDate.IsZero() || !ep.AirDate.Before(now) {
		return 0, searchRefusal("This episode has not aired yet.")
	}
	if searchRecently(ep.LastSearch, now) {
		return 0, searchRefusal("Sonarr searched this episode in the last 15 minutes. Try again later.")
	}
	if missing && ep.HasFile {
		return 0, searchRefusal("This episode now has a file.")
	}
	if !missing && !ep.CutoffNotMet {
		return 0, searchRefusal("This episode no longer needs a cutoff upgrade.")
	}
	if ep.Season == 0 {
		return 2, nil
	}
	return 1, nil
}

// searchRequestIdentity proves S27 using freshly read request and server data.
// This guard never uses a Seerr title. The app's own title names the plan.
func searchRequestIdentity(t action.Target, req media.LiveRequest, servers []media.LiveServer, appExternalID int) *action.Refusal {
	refuse := func() *action.Refusal {
		return searchRefusal("The app item is not the request's verified non-4K target.")
	}
	if t.Do != action.Search || t.Req <= 0 || req.ID != t.Req || req.Status != media.RequestApproved || req.Media.Status < media.MediaUnknown || req.Media.Status >= media.MediaAvailable || req.Is4K || t.ExternalID <= 0 || appExternalID != t.ExternalID {
		return refuse()
	}
	switch {
	case t.App == action.Radarr && t.What == action.WhatMovie && req.Type == "movie":
		if req.Media.TmdbID != appExternalID || t.Season != 0 {
			return refuse()
		}
	case t.App == action.Sonarr && t.What == action.WhatSeason && req.Type == "tv":
		if req.Media.TvdbID != appExternalID || t.Season < 1 || t.Season > 999 || !slices.Contains(req.Seasons, t.Season) {
			return refuse()
		}
	default:
		return refuse()
	}
	if req.Media.ExternalServiceID == nil || *req.Media.ExternalServiceID != t.Item || t.Item <= 0 {
		return refuse()
	}
	serverID, defaults := -1, 0
	seen := make(map[int]bool)
	for _, s := range servers {
		if s.ID < 0 || seen[s.ID] {
			return refuse()
		}
		seen[s.ID] = true
		if s.Default && !s.Is4K {
			serverID, defaults = s.ID, defaults+1
		}
	}
	if defaults != 1 || req.Media.ServiceID == nil || *req.Media.ServiceID != serverID || (req.ServerID != nil && *req.ServerID != serverID) {
		return refuse()
	}
	return nil
}

// searchGrabCount counts targets with at least one matching grabbed event
// dated at or after the command start. LiveItemGrabs already rejects other
// event types; this second identity check keeps the completion boundary
// explicit. Unknown start time cannot establish that this search grabbed it.
func searchGrabCount(ids []int, events []arr.LiveEvent, started time.Time) int {
	if started.IsZero() {
		return 0
	}
	seen := make(map[int]bool)
	for _, ev := range events {
		if ev.ItemID > 0 && slices.Contains(ids, ev.ItemID) && !ev.Date.IsZero() && !ev.Date.Before(started) {
			seen[ev.ItemID] = true
		}
	}
	return len(seen)
}
