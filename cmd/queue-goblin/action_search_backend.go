package main

// A5's complete verb boundary is deliberately unregistered. Collection, UI,
// upstream version validation and release review must land before activation.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/audit"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
)

type searchVerb struct{}

var _ verbCode = searchVerb{}

func (searchVerb) offers(e verbEnv, snap *server.Snapshot) []action.Target {
	if snap == nil || snap != e.snapshot() || e.limits == nil {
		return nil
	}
	var out []action.Target
	seen := map[action.Target]bool{}
	add := func(t action.Target, weight int) {
		if len(out) >= maxOffers || seen[t] || t.Item < 1 || t.Item > 1<<31-1 || !snap.SearchSafety[string(t.App)].CanSearch() {
			return
		}
		key := action.ItemKey{App: t.App, ID: t.Item, Kind: action.Movie}
		if t.What == action.WhatEpisode {
			key.Kind = action.Episode
		}
		if t.What != action.WhatSeason {
			if e.limits.Check(action.Need{Verb: action.Search, App: t.App, Weight: weight, Items: []action.ItemKey{key}}) != nil {
				return
			}
		} else if weight < 1 || weight > action.MaxPerClick || weight > e.limits.SearchesLeft() {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	if snap.Library != nil {
		for _, app := range snap.Library.Wanted {
			a, ok := action.ParseApp(app.Service)
			if !ok || (a != action.Sonarr && a != action.Radarr) {
				continue
			}
			for _, list := range []struct {
				kind  action.WantedKind
				known bool
				list  arr.WantedList
			}{{action.WantedMissing, app.MissingKnown, app.Missing}, {action.WantedCutoff, app.CutoffKnown, app.Cutoff}} {
				if !list.known {
					continue
				}
				for _, item := range list.list.Items {
					if searchRecently(item.LastSearch, e.now()) {
						continue
					}
					t := action.Target{Do: action.Search, App: a, What: action.WhatMovie, Item: item.ID, Wanted: list.kind}
					weight := 1
					if a == action.Sonarr {
						t.What = action.WhatEpisode
						if item.Season == 0 {
							weight = 2
						}
					}
					// A tuple listed twice has one trusted provenance: missing wins.
					duplicate := false
					for _, prior := range out {
						if prior.SameTuple(t) {
							duplicate = true
							break
						}
					}
					if !duplicate {
						add(t, weight)
					}
				}
			}
		}
	}
	if snap.Requests != nil {
		for _, j := range snap.Requests.Journeys {
			if j.Note != "" || !j.SearchServerMatched || j.Is4K || !j.ServersKnown || j.OtherServer || j.AppID <= 0 || j.ID <= 0 || !((j.Stage == journey.StageSearching && j.Status == journey.Warn) || j.Stage == journey.StagePartly) {
				continue
			}
			t := action.Target{Do: action.Search, App: action.Radarr, What: action.WhatMovie, Item: j.AppID, Req: j.ID, ExternalID: j.TmdbID}
			if j.Kind == "movie" && j.TmdbID > 0 {
				add(t, 1)
			} else if j.Kind == "tv" && j.TvdbID > 0 {
				t.App, t.What, t.ExternalID = action.Sonarr, action.WhatSeason, j.TvdbID
				offered := 0
				seasonSeen := map[int]bool{}
				for _, season := range j.Seasons {
					if offered >= 3 {
						break
					}
					if seasonSeen[season] || season < 1 || season > 999 {
						continue
					}
					seasonSeen[season] = true
					s, known := j.SearchSeasons[season]
					missing := s.Episodes - s.Files
					if !known || !s.Monitored || s.Files < 0 || missing < 1 || missing > 10 {
						continue
					}
					t.Season = season
					before := len(out)
					add(t, missing)
					if len(out) > before {
						offered++
					}
				}
			}
		}
	}
	return out
}

func searchReadRefusal() *action.Refusal {
	return searchRefusal("Queue Goblin could not verify the live search target. Reload the page and try again.")
}
func searchFact(name string, value any) action.Fact {
	b, err := json.Marshal(value)
	if err != nil {
		panic("search fact could not be encoded")
	}
	return action.Fact{Name: name, Value: action.Hide(string(b))}
}

func (v searchVerb) plan(ctx context.Context, e verbEnv, t action.Target) (action.Plan, *action.Refusal) {
	ctx, cancel := searchReadContext(ctx, e)
	defer cancel()
	if ctx.Err() != nil {
		return action.Plan{}, searchReadRefusal()
	}
	snap := e.snapshot()
	if snap == nil || e.limits == nil || !snap.SearchSafety[string(t.App)].CanSearch() {
		return action.Plan{}, searchRefusal("Queue Goblin cannot confirm a working search indexer for this app. See Indexers.")
	}
	offered, ok := (action.Offers{Targets: v.offers(e, snap)}).Find(t)
	if !ok || t.Wanted != offered.Wanted || t.ExternalID != offered.ExternalID {
		return action.Plan{}, action.Refuse(409, goneText)
	}
	t = offered
	c := e.reader(t.App)
	if c == nil {
		return action.Plan{}, searchReadRefusal()
	}
	p := action.Plan{Target: t, Heading: "Search now", RunLabel: "Search now", Pre: []action.Fact{searchFact("target", struct {
		Wanted   action.WantedKind
		External int
	}{t.Wanted, t.ExternalID})}, Effects: []string{"Ask the app to search its automatic-search indexers now and grab the best release that fits the quality profile."}, Warnings: []string{"This search skips the app's delay profile instead of waiting for a better release."}}
	if snap.SearchSafety[string(t.App)].Warning {
		p.Warnings = append(p.Warnings, t.App.Name()+" reports a problem with its search indexers; this search may find nothing.")
	}
	var requestCheck func(int) *action.Refusal
	if t.Req > 0 {
		seerr := e.seerr()
		if seerr == nil {
			return action.Plan{}, searchReadRefusal()
		}
		version, err := seerr.LiveVersion(ctx)
		if err != nil || !gateOK(action.Seerr, version) {
			return action.Plan{}, searchReadRefusal()
		}
		req, err := seerr.LiveRequest(ctx, t.Req)
		if err != nil {
			return action.Plan{}, searchReadRefusal()
		}
		servers, err := seerr.LiveServers(ctx, string(t.App))
		if err != nil {
			return action.Plan{}, searchReadRefusal()
		}
		p.Pre = append(p.Pre, searchFact("seerr-version", version), searchFact("request", req), searchFact("servers", servers))
		requestCheck = func(id int) *action.Refusal { return searchRequestIdentity(t, req, servers, id) }
	} else if !t.Wanted.Valid() {
		return action.Plan{}, searchReadRefusal()
	}
	var ids []int
	kind := action.Movie
	switch t.What {
	case action.WhatMovie:
		movie, err := c.LiveMovie(ctx, t.Item)
		if err != nil {
			return action.Plan{}, searchReadRefusal()
		}
		if requestCheck != nil {
			if ref := requestCheck(movie.TmdbID); ref != nil {
				return action.Plan{}, ref
			}
		}
		if ref := searchMovieReady(movie, t.Req > 0 || t.Wanted == action.WantedMissing, e.now()); ref != nil {
			return action.Plan{}, ref
		}
		p.Item = fmt.Sprintf("%s (%d)", movie.Title, movie.Year)
		ids = []int{movie.ID}
		p.Weight = 1
		p.Pre = append(p.Pre, searchFact("movie", movie))
	case action.WhatEpisode:
		episodes, err := c.LiveEpisodes(ctx, []int{t.Item})
		if err != nil || len(episodes) != 1 {
			return action.Plan{}, searchReadRefusal()
		}
		ep := episodes[0]
		series, err := c.LiveSeries(ctx, ep.SeriesID)
		if err != nil {
			return action.Plan{}, searchReadRefusal()
		}
		weight, ref := searchEpisodeReady(ep, series, t.Wanted == action.WantedMissing, e.now())
		if ref != nil {
			return action.Plan{}, ref
		}
		p.Item = fmt.Sprintf("%s S%02dE%02d", series.Title, ep.Season, ep.Number)
		ids = []int{ep.ID}
		kind = action.Episode
		p.Weight = weight
		p.Pre = append(p.Pre, searchFact("episode", ep), searchFact("series", series))
	case action.WhatSeason:
		if requestCheck == nil {
			return action.Plan{}, searchReadRefusal()
		}
		series, err := c.LiveSeries(ctx, t.Item)
		if err != nil {
			return action.Plan{}, searchReadRefusal()
		}
		if ref := requestCheck(series.TvdbID); ref != nil {
			return action.Plan{}, ref
		}
		episodes, err := c.LiveSeasonEpisodes(ctx, t.Item, t.Season)
		if err != nil {
			return action.Plan{}, searchReadRefusal()
		}
		queue, err := c.LiveQueue(ctx)
		if err != nil {
			return action.Plan{}, searchReadRefusal()
		}
		var ref *action.Refusal
		ids, ref = searchSeasonCandidates(series, t.Season, episodes, queue, e.limits, e.now())
		if ref != nil {
			return action.Plan{}, ref
		}
		p.Item = fmt.Sprintf("%s season %d", series.Title, t.Season)
		kind = action.Episode
		p.Weight = len(ids)
		p.Pre = append(p.Pre, searchFact("series", series))
	default:
		return action.Plan{}, searchReadRefusal()
	}
	// A queued single target is stale too. The explicit-id command does not
	// skip queued items; an incomplete queue cannot justify sending it.
	if t.What != action.WhatSeason {
		queue, err := c.LiveQueue(ctx)
		if err != nil || queue.Cut {
			return action.Plan{}, searchReadRefusal()
		}
		for _, q := range queue.Entries {
			if (kind == action.Movie && q.MovieID == t.Item) || (kind == action.Episode && q.EpisodeID == t.Item) {
				return action.Plan{}, searchRefusal("This item is already downloading.")
			}
		}
	}
	for _, id := range ids {
		p.Items = append(p.Items, action.ItemKey{App: t.App, Kind: kind, ID: id})
	}
	if ref := e.limits.Check(p.Need()); ref != nil {
		return action.Plan{}, ref
	}
	p.Pre = append(p.Pre, searchFact("ids", ids), searchFact("weight", p.Weight))
	cmd, err := searchCommand(t.App, ids)
	if err != nil {
		return action.Plan{}, searchReadRefusal()
	}
	call, err := arr.CommandCall(cmd)
	if err != nil {
		return action.Plan{}, searchReadRefusal()
	}
	p.Call = action.Call{Method: call.Method, Path: call.Path, Query: call.Query, Body: call.Body}
	p.Item = redact.Text(p.Item)
	if name := []rune(p.Item); len(name) > 200 {
		p.Item = string(name[:200])
	}
	p.Heading = "Search now for " + p.Item
	if t.Wanted == action.WantedCutoff {
		p.Undo = []string{"If the app finds a better copy, it replaces the file you have."}
	}
	return p, nil
}

func (v searchVerb) recheck(ctx context.Context, e verbEnv, p action.Plan) ([]action.Fact, *action.Refusal) {
	current, ref := v.plan(ctx, e, p.Target)
	if ref != nil {
		return nil, ref
	}
	if current.Call != p.Call || current.Weight != p.Weight || !slices.Equal(current.Items, p.Items) {
		return nil, searchRefusal("The search target changed since you looked. Start again.")
	}
	return current.Pre, nil
}

// evidence is what the snapshot e holds offers t on: the app's search
// safety, which plan warns from, and the offered target (its wanted list
// or request, the external id and the season).
func (v searchVerb) evidence(e verbEnv, t action.Target) (string, bool) {
	snap := e.snapshot()
	if snap == nil {
		return "", false
	}
	safety := snap.SearchSafety[string(t.App)]
	if !safety.CanSearch() {
		return "", false
	}
	offered, ok := (action.Offers{Targets: v.offers(e, snap)}).Find(t)
	if !ok || t.Wanted != offered.Wanted || t.ExternalID != offered.ExternalID {
		return "", false
	}
	return evidenceDigest("search", t.App, safety.Known, safety.Blocked, safety.Warning,
		offered.What, offered.Item, offered.Wanted, offered.ExternalID, offered.Req, offered.Season), true
}

func searchCommand(app action.App, ids []int) (arr.WriteCommand, error) {
	if app == action.Sonarr {
		return arr.EpisodeSearch(ids)
	}
	if app == action.Radarr && len(ids) == 1 {
		return arr.MoviesSearch(ids)
	}
	return arr.WriteCommand{}, errors.New("invalid search app or count")
}

func (searchVerb) send(ctx context.Context, e verbEnv, p action.Plan) sent {
	// failed is a stop before the write call: nothing was sent.
	failed := func(text string) sent {
		return sent{NotSent: true, Result: action.Result{Outcome: action.Failed, Text: text}}
	}

	if ctx.Err() != nil {
		return failed("The search was canceled before sending.")
	}
	snap := e.snapshot()
	if p.Target.Do != action.Search || snap == nil || !snap.SearchSafety[string(p.Target.App)].CanSearch() || (p.Generation != 0 && p.Generation != e.svc.life.n) {
		return failed("The search evidence is no longer current.")
	}
	var ids []int
	for _, item := range p.Items {
		if item.App != p.Target.App || (item.App == action.Sonarr && item.Kind != action.Episode) || (item.App == action.Radarr && item.Kind != action.Movie) {
			return failed("Queue Goblin refused an invalid search plan.")
		}
		ids = append(ids, item.ID)
	}
	cmd, err := searchCommand(p.Target.App, ids)
	if err != nil {
		return failed("Queue Goblin refused an invalid search plan.")
	}
	call, err := arr.CommandCall(cmd)
	if err != nil || p.Call != (action.Call{Method: call.Method, Path: call.Path, Query: call.Query, Body: call.Body}) {
		return failed("Queue Goblin refused a changed search call.")
	}
	writer := e.writer(p.Target.App)
	reader := e.reader(p.Target.App)
	if writer == nil || reader == nil {
		return failed("The search app is no longer available.")
	}
	sentAt := e.now()
	writeCtx, done := e.writeContext(ctx)
	id, err := writer.Command(writeCtx, cmd)
	done()
	if err != nil {
		outcome := action.Failed
		text := "The app refused the search. Check its log."
		status := 0
		var we *arr.WriteError
		if errors.As(err, &we) {
			status = we.Status
			if we.Kind == arr.WriteUnknown {
				outcome = action.Unknown
				text = "The search may have reached the app, but Queue Goblin could not confirm it. Check its history."
			} else if status != 0 {
				text = "The app refused the search (HTTP " + strconv.Itoa(status) + ")."
			}
		}
		return sent{Result: action.Result{Outcome: outcome, Text: text, HTTP: status}}
	}
	return sent{Command: id, Check: searchFollowupCheck(e, p.Target.App, id, ids, sentAt.Add(30*time.Second)), Timeout: audit.NoteResultNotConfirmed, Result: action.Result{Outcome: action.Done, Pending: true, Text: p.Target.App.Name() + " accepted the search."}, Finished: func(progress arr.CommandProgress) action.Result {
		if progress.Status != "completed" || progress.Result != "successful" {
			return action.Result{Outcome: action.Failed, Text: p.Target.App.Name() + "'s search did not finish successfully. Check its log."}
		}
		unknown := action.Result{Outcome: action.Unknown, Text: "The search finished, but Queue Goblin could not verify what it grabbed. Check the app's history."}
		if progress.Started.IsZero() {
			return unknown
		}
		readCtx, stop := searchReadContext(ctx, e)
		defer stop()
		var events []arr.LiveEvent
		for _, item := range ids {
			if e.svc.life.ctx.Err() != nil {
				return unknown
			}
			got, err := reader.LiveItemGrabs(readCtx, item)
			if err != nil {
				return unknown
			}
			events = append(events, got...)
		}
		grabbed := searchGrabCount(ids, events, progress.Started)
		text := p.Target.App.Name() + " searched for " + p.Item + " and grabbed nothing. If no indexer answered, see Indexers."
		if grabbed > 0 {
			text = fmt.Sprintf("%s searched for %s and found releases for %d of %d items.", p.Target.App.Name(), p.Item, grabbed, len(ids))
		}
		return action.Result{Outcome: action.Done, Text: text}
	}}
}

// Tie each request to both the HTTP action lifetime and its services generation.
// No canceled-generation key remains usable by a late history callback.
func searchReadContext(ctx context.Context, e verbEnv) (context.Context, context.CancelFunc) {
	child, cancel := context.WithCancel(ctx)
	if e.svc == nil || e.svc.life == nil {
		cancel()
		return child, cancel
	}
	stop := context.AfterFunc(e.svc.life.ctx, cancel)
	if e.svc.life.ctx.Err() != nil {
		cancel()
	}
	return child, func() { stop(); cancel() }
}

// searchFollowupCheck shares the bounded command poller; no timer or goroutine
// is created here. The earliest delayed observation is 20s foreground +10s.
// Re-read the exact command to obtain its upstream start time: send time is not
// sufficient provenance when an app queues or merges commands.
func searchFollowupCheck(e verbEnv, app action.App, command int, targets []int, earliest time.Time) followCheck {
	ids := slices.Clone(targets)
	var once sync.Once
	var memo audit.Followup
	return func(ctx context.Context) (audit.Followup, bool) {
		if e.now == nil || e.now().Before(earliest) {
			return audit.Followup{}, false
		}
		once.Do(func() {
			memo = audit.Followup{App: app, Note: audit.NoteResultNotConfirmed}
			if e.svc == nil || e.svc.life == nil || e.svc.life.ctx.Err() != nil {
				memo.Note = audit.NoteNotChecked
				return
			}
			if command <= 0 || len(ids) < 1 || len(ids) > 10 || e.writer(app) == nil || e.reader(app) == nil {
				return
			}
			seen := map[int]bool{}
			for _, id := range ids {
				if id <= 0 || seen[id] {
					return
				}
				seen[id] = true
			}
			readCtx, cancel := searchReadContext(ctx, e)
			defer cancel()
			progress, err := e.writer(app).CommandStatus(readCtx, command)
			if err != nil || !commandWentWell(progress) || progress.Started.IsZero() {
				return
			}
			var events []arr.LiveEvent
			for _, id := range ids {
				got, err := e.reader(app).LiveItemGrabs(readCtx, id)
				if err != nil {
					return
				}
				events = append(events, got...)
			}
			if readCtx.Err() != nil {
				return
			}
			memo.Note = audit.NoteSearchVerified
			memo.Search = &audit.SearchCounts{Grabbed: searchGrabCount(ids, events, progress.Started), Total: len(ids)}
		})
		result := memo
		if memo.Search != nil {
			counts := *memo.Search
			result.Search = &counts
		}
		return result, true
	}
}
