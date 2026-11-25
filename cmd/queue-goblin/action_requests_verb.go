package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/audit"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
	"github.com/UnixDaemon12/queue-goblin/internal/media"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
)

type requestsVerb struct {
	wait func(context.Context, time.Duration) bool
}

func init() {
	registerVerb(action.Requests, requestsVerb{})
}

func retryApp(kind string) action.App {
	if kind == "tv" {
		return action.Sonarr
	}
	return action.Radarr
}
func retryItemKind(kind string) action.ItemKind {
	if kind == "tv" {
		return action.Series
	}
	return action.Movie
}

// retryContext prevents replaced service credentials from being used by later
// reads or a write after the settings generation ends. A request already sent
// cannot be recalled, but cancellation must prevent subsequent operations.
func retryContext(ctx context.Context, e verbEnv) (context.Context, context.CancelFunc, bool) {
	if e.svc == nil || e.svc.life == nil || e.svc.life.ctx == nil || e.svc.life.ctx.Err() != nil || ctx.Err() != nil {
		return ctx, func() {}, false
	}
	linked, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(e.svc.life.ctx, cancel)
	if e.svc.life.ctx.Err() != nil {
		cancel()
	}
	return linked, func() { stop(); cancel() }, linked.Err() == nil
}

func retryReadRefusal() *action.Refusal {
	return retryRefuse("Queue Goblin could not verify this request just now. Try again in a minute.")
}

func retrySnapshot(e verbEnv, t action.Target) (journey.Journey, journey.ServerProof, bool) {
	s := e.snapshot()
	if t.Item < 1 || t.Item > 1<<31-1 || s == nil || s.Requests == nil || !s.Requests.Up || t.Do != action.Requests || t.App != action.Seerr || t.What != action.WhatRequest {
		return journey.Journey{}, journey.ServerProof{}, false
	}
	for _, j := range s.Requests.Journeys {
		if j.ID != t.Item {
			continue
		}
		proof := s.Requests.ServerProof[string(retryApp(j.Kind))]
		valid := j.RetryCandidate() && j.TmdbID == t.ExternalID && proof.Proven()
		return j, proof, valid
	}
	return journey.Journey{}, journey.ServerProof{}, false
}

func (v requestsVerb) offers(e verbEnv, s *server.Snapshot) []action.Target {
	if s == nil || s != e.snapshot() || s.Requests == nil || e.limits == nil || e.seerrWriter() == nil {
		return nil
	}
	var out []action.Target
	for _, j := range s.Requests.Journeys {
		t := action.Target{Do: action.Requests, App: action.Seerr, What: action.WhatRequest, Item: j.ID, ExternalID: j.TmdbID}
		if _, _, ok := retrySnapshot(e, t); !ok || e.reader(retryApp(j.Kind)) == nil {
			continue
		}
		keys := []action.ItemKey{{App: action.Seerr, Kind: action.Request, ID: j.ID}}
		if j.AppID > 0 {
			keys = append(keys, action.ItemKey{App: retryApp(j.Kind), Kind: retryItemKind(j.Kind), ID: j.AppID})
		}
		if _, recent := e.limits.Recent(keys...); !recent {
			out = append(out, t)
		}
	}
	return out
}

func retryFact(name string, v any) action.Fact {
	b, _ := json.Marshal(v)
	return action.Fact{Name: name, Value: action.Hide(string(b))}
}
func retryExpected(p action.Plan) (media.LiveRequest, int, bool) {
	var q media.LiveRequest
	current := 0
	have := false
	for _, f := range p.Pre {
		if f.Name == "retry-request" {
			if json.Unmarshal([]byte(f.Value.Value()), &q) != nil {
				return q, 0, false
			}
			have = true
		}
		if f.Name == "retry-current-tvdb" {
			if json.Unmarshal([]byte(f.Value.Value()), &current) != nil {
				return q, 0, false
			}
		}
	}
	return q, current, have && q.ID == p.Target.Item && q.Media.TmdbID == p.Target.ExternalID
}

func (v requestsVerb) plan(ctx context.Context, e verbEnv, t action.Target) (action.Plan, *action.Refusal) {
	ctx, cancel, live := retryContext(ctx, e)
	defer cancel()
	if !live {
		return action.Plan{}, retryReadRefusal()
	}
	j, proof, ok := retrySnapshot(e, t)
	if !ok || e.seerr() == nil || e.limits == nil {
		return action.Plan{}, retryRefuse("This request is no longer safely offered. Reload Requests.")
	}
	seerr := e.seerr()
	app := retryApp(j.Kind)
	reader := e.reader(app)
	if reader == nil {
		return action.Plan{}, retryReadRefusal()
	}
	q, err := seerr.LiveRequest(ctx, t.Item)
	if err != nil {
		return action.Plan{}, retryReadRefusal()
	}
	servers, err := seerr.LiveServers(ctx, string(app))
	if err != nil {
		return action.Plan{}, retryReadRefusal()
	}
	if ref := requestRetryRouting(q, t.Item, j.Kind, t.ExternalID, servers, proof); ref != nil {
		return action.Plan{}, ref
	}
	call, err := media.RetryCall(t.Item)
	if err != nil {
		return action.Plan{}, retryReadRefusal()
	}
	p := action.Plan{Target: t, Heading: "Send this request through Seerr again", Item: fmt.Sprintf("%s request %d (TMDB %d)", q.Type, q.ID, q.Media.TmdbID), RunLabel: "Retry in Seerr", Call: action.Call{Method: call.Method, Path: call.Path, Query: call.Query, Body: call.Body}, Items: []action.ItemKey{{App: action.Seerr, Kind: action.Request, ID: q.ID}}}
	currentTVDB := 0
	caseName := "add"
	movieID := 0
	if q.Type == "movie" {
		m, found, err := reader.LiveMovieByTmdbID(ctx, q.Media.TmdbID)
		if err != nil {
			return action.Plan{}, retryReadRefusal()
		}
		queued := false
		if found && m.Monitored && m.Available && !m.HasFile {
			queue, err := reader.LiveQueue(ctx)
			if err != nil || queue.Cut {
				return action.Plan{}, retryReadRefusal()
			}
			for _, entry := range queue.Entries {
				if entry.MovieID == m.ID {
					queued = true
				}
			}
		}
		weight, ref := requestRetryMovieWeight(q, m, found, queued)
		if ref != nil {
			return action.Plan{}, ref
		}
		p.Weight = weight
		if found {
			movieID = m.ID
			p.Item = m.Title
			p.Items = append(p.Items, action.ItemKey{App: app, Kind: action.Movie, ID: m.ID})
			caseName = "search"
			if m.HasFile {
				caseName = "has-file"
			}
		}
		switch caseName {
		case "add":
			p.Effects = []string{"Radarr does not have this film. Seerr adds it and Radarr searches once."}
		case "search":
			p.Effects = []string{"Radarr monitors this film. Seerr leaves its settings unchanged and asks Radarr to search once."}
		case "has-file":
			p.Effects = []string{"Radarr already has a file. Seerr adds and searches nothing; the request should become available."}
		}
	} else {
		tv, err := seerr.LiveTV(ctx, q.Media.TmdbID)
		if err != nil {
			return action.Plan{}, retryReadRefusal()
		}
		currentTVDB = tv.TvdbID
		if q.Media.TvdbID <= 0 && tv.TvdbID <= 0 {
			return action.Plan{}, retryRefuse("Seerr has no TVDB id for this show. Retry it in Seerr.")
		}
		series, err := reader.LiveSeriesByExternalIDs(ctx, []int{q.Media.TvdbID, tv.TvdbID}, q.Media.TmdbID)
		if err != nil {
			return action.Plan{}, retryReadRefusal()
		}
		weight, ref := requestRetryTVWeight(q, tv, series)
		if ref != nil {
			return action.Plan{}, ref
		}
		p.Weight = weight
		p.Effects = []string{fmt.Sprintf("Sonarr does not have this show. Seerr adds it monitoring seasons %v (%d episodes). Queue Goblin counts up to %d searches because anime and daily shows may search each episode.", q.Seasons, weight-len(q.Seasons), weight)}
	}
	if q.Media.ExternalServiceID != nil {
		it, err := reader.LiveItem(ctx, *q.Media.ExternalServiceID)
		if err != nil && !errors.Is(err, arr.ErrNotFound) {
			return action.Plan{}, retryReadRefusal()
		}
		if err == nil {
			if ref := requestRetryOwnItem(q, currentTVDB, &it); ref != nil {
				return action.Plan{}, ref
			}
			if q.Type == "tv" || caseName == "add" || it.ID != movieID {
				return action.Plan{}, retryRefuse("The app changed while Queue Goblin checked this request. Reload Requests.")
			}
		}
	}
	p.Effects = append(p.Effects, "Seerr uses its default "+app.Name()+" server, matched to the app Queue Goblin reads.")
	p.Undo = []string{"Seerr may add the requester's tag in the app. It sends Request Approved and, if it fails again, Request Failed notices."}
	if q.HasProfile || q.HasRootFolder || q.ServerID != nil {
		p.Warnings = append(p.Warnings, "This request has its own profile, folder or server. If that caused the failure, delete it and request it again in Seerr.")
	}
	if p.Weight > 0 {
		latest := e.snapshot()
		if latest == nil {
			return action.Plan{}, retryReadRefusal()
		}
		safety := latest.SearchSafety[string(app)]
		switch {
		case !safety.Known:
			p.Warnings = append(p.Warnings, "Queue Goblin has not confirmed that a search indexer can be reached; this retry may find nothing. See Indexers.")
		case safety.Blocked:
			p.Warnings = append(p.Warnings, "No indexer "+app.Name()+" searches with is working now; this retry may find nothing. See Indexers.")
		case safety.Warning:
			p.Warnings = append(p.Warnings, app.Name()+" reports a problem with its search indexers; this search may find nothing.")
		}
	}
	if !q.HasProfile && !q.HasRootFolder && q.ServerID == nil {
		p.Warnings = append(p.Warnings, "If Seerr’s settings caused the failure, fix them in Seerr first.")
	}
	p.Pre = []action.Fact{retryFact("retry-request", q), retryFact("retry-default", proof.ServerID), retryFact("retry-case", caseName), retryFact("retry-weight", p.Weight), retryFact("retry-movie", movieID), retryFact("retry-current-tvdb", currentTVDB)}
	if ref := e.limits.Check(p.Need()); ref != nil {
		return action.Plan{}, ref
	}
	return p, nil
}

func (v requestsVerb) recheck(ctx context.Context, e verbEnv, p action.Plan) ([]action.Fact, *action.Refusal) {
	next, ref := v.plan(ctx, e, p.Target)
	if ref != nil {
		return nil, ref
	}
	return next.Pre, nil
}

// evidence is what the snapshot e holds offers t on: the request's
// journey, the server proof for its app and that app's search safety,
// which plan warns from.
func (v requestsVerb) evidence(e verbEnv, t action.Target) (string, bool) {
	j, proof, ok := retrySnapshot(e, t)
	snap := e.snapshot()
	if !ok || snap == nil {
		return "", false
	}
	app := retryApp(j.Kind)
	safety := snap.SearchSafety[string(app)]
	return evidenceDigest("requests", j.ID, j.Kind, j.Stage, j.Status, j.Note, j.Is4K, j.OtherServer, j.ServersKnown,
		j.TmdbID, j.TvdbID, j.AppID, j.Seasons, proof.ServerID, proof.Matched, proof.Mismatched,
		safety.Known, safety.Blocked, safety.Warning), true
}

func (v requestsVerb) pause(ctx context.Context, d time.Duration) bool {
	if v.wait != nil {
		return v.wait(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// retryObserved distinguishes verified hand-off from Seerr merely approving.
func retryObserved(ctx context.Context, e verbEnv, expected media.LiveRequest, currentTVDB int) (action.Result, []action.ItemKey, audit.Note, bool) {
	ctx, cancel, live := retryContext(ctx, e)
	defer cancel()
	if !live {
		return action.Result{Outcome: action.Unknown, Text: "Not checked: Queue Goblin’s settings changed or the request was canceled."}, nil, 0, false
	}
	app := retryApp(expected.Type)
	seerr := e.seerr()
	reader := e.reader(app)
	unknown := action.Result{Outcome: action.Unknown, Text: "Seerr accepted the retry, but Queue Goblin could not verify where it went. Check Seerr."}
	if seerr == nil || reader == nil {
		return unknown, nil, 0, false
	}
	q, err := seerr.LiveRequest(ctx, expected.ID)
	if err != nil {
		return unknown, nil, 0, false
	}
	if q.Type != expected.Type || q.Is4K || q.Media.TmdbID != expected.Media.TmdbID || (expected.Media.TvdbID > 0 && q.Media.TvdbID > 0 && q.Media.TvdbID != expected.Media.TvdbID) {
		return unknown, nil, audit.NoteSeerrOtherItem, true
	}
	if q.Status == media.RequestCompleted {
		return action.Result{Outcome: action.Done, Text: "Seerr now marks this request completed."}, nil, audit.NoteSeerrAlreadyAvailable, true
	}
	if q.Status == media.RequestFailed {
		return action.Result{Outcome: action.Failed, Text: "Seerr marks this retry failed again. Check Seerr's settings and log."}, nil, audit.NoteSeerrRetryFailed, true
	}
	if q.Status != media.RequestApproved {
		return unknown, nil, 0, false
	}
	if q.Media.ExternalServiceID == nil {
		return action.Result{Outcome: action.Done, Pending: true, Text: "Seerr took it; it has not reached " + app.Name() + " yet. Queue Goblin checks again shortly."}, nil, audit.NoteSeerrNotAdded, false
	}
	it, err := reader.LiveItem(ctx, *q.Media.ExternalServiceID)
	if errors.Is(err, arr.ErrLiveMismatch) {
		return unknown, nil, audit.NoteSeerrOtherItem, true
	}
	if err != nil {
		return unknown, nil, 0, false
	}
	expected.Media.ExternalServiceID = q.Media.ExternalServiceID
	// Seerr adds a new show using the live TMDB-to-TVDB mapping checked
	// before the send, not necessarily its older stored TVDB id.
	if expected.Type == "tv" && currentTVDB > 0 {
		expected.Media.TvdbID = currentTVDB
	}
	if requestRetryOwnItem(expected, currentTVDB, &it) != nil {
		return action.Result{Outcome: action.Unknown, Text: "Seerr says it handed the request to " + app.Name() + ", but that app has a different item under the id. Check Seerr's server settings."}, nil, audit.NoteSeerrOtherItem, true
	}
	keys := []action.ItemKey{{App: app, Kind: retryItemKind(expected.Type), ID: it.ID}}
	return action.Result{Outcome: action.Done, Text: "Seerr handed the request to " + app.Name() + "."}, keys, audit.NoteSeerrAdded, true
}

func (v requestsVerb) send(ctx context.Context, e verbEnv, p action.Plan) sent {
	ctx, cancel, live := retryContext(ctx, e)
	defer cancel()
	expected, currentTVDB, ok := retryExpected(p)
	failed := sent{NotSent: true, Result: action.Result{Outcome: action.Failed, Text: "The retry plan is unavailable. Nothing was sent."}}
	_, _, offered := retrySnapshot(e, p.Target)
	call, err := media.RetryCall(p.Target.Item)
	if !live || !offered || !ok || err != nil || p.Target.Do != action.Requests || p.Target.App != action.Seerr || p.Call != (action.Call{Method: call.Method, Path: call.Path, Query: call.Query, Body: call.Body}) || e.seerrWriter() == nil {
		return failed
	}
	writeCtx, done := e.writeContext(ctx)
	a, err := e.seerrWriter().RetryRequest(writeCtx, p.Target.Item)
	done()
	out := sent{Result: action.Result{Outcome: action.Failed, HTTP: a.HTTP}}
	switch a.Kind {
	case media.RetryAccepted:
		if err != nil {
			out.Result = action.Result{Outcome: action.Unknown, HTTP: a.HTTP, Text: "The retry may have been accepted. Check Seerr before trying again."}
			return out
		}
	case media.RetryConflict:
		out.Result.Text = "Seerr says this request is no longer failed. Nothing was sent."
		return out
	case media.RetryGone:
		out.Result.Text = "Seerr no longer has this request."
		return out
	case media.RetryKeyRefused:
		out.Result.Text = "Seerr refused the key. If CSRF protection is enabled, retry it in Seerr; Queue Goblin does not bypass that protection."
		return out
	case media.RetryUnknown:
		out.Result.Outcome = action.Unknown
		out.Result.Text = "The retry may have reached Seerr. Check it before trying again."
		return out
	case media.RetryNotSent:
		out.Result.Text = "Queue Goblin could not send the retry. Nothing was sent."
		return out
	default:
		out.Result.Text = "Seerr refused the retry (HTTP " + strconv.Itoa(a.HTTP) + ")."
		return out
	}
	out.Result = action.Result{Outcome: action.Unknown, HTTP: a.HTTP, Text: "Seerr accepted the retry, but its result has not been checked yet."}
	if v.pause(ctx, 5*time.Second) {
		result, keys, _, done := retryObserved(ctx, e, expected, currentTVDB)
		result.HTTP = a.HTTP
		out.Result = result
		out.Remember = keys
		if done {
			return out
		}
	}
	out.Timeout = audit.NoteResultNotConfirmed
	out.FollowApp = retryApp(expected.Type)
	out.Check = func(ctx context.Context) (audit.Followup, bool) {
		_, keys, note, done := retryObserved(ctx, e, expected, currentTVDB)
		// The first follow-up is about fifteen seconds after the initial check.
		// Approved but still absent is now actionable bad news, not five minutes
		// of silently treating approval as a successful hand-off.
		if note == audit.NoteSeerrNotAdded {
			done = true
		}
		return audit.Followup{Note: note, App: retryApp(expected.Type), Items: keys}, done
	}
	return out
}
