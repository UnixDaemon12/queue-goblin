package main

// Queue-removal safety and the torrent-only action (actions spec 3.1).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/audit"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

// queueRemovalEligible re-derives the verdict, never trusting a posted or
// cached verdict. Explicit state refusals precede the diagnostic classifier:
// a warning must not make a paused or unavailable download removable.
func queueRemovalEligible(e arr.QueueEntry) bool {
	switch strings.ToLower(e.TrackedState) {
	case "importing", "imported", "failedpending", "failed":
		return false
	}
	switch strings.ToLower(e.Status) {
	case "paused", "downloadclientunavailable":
		return false
	}
	switch trace.QueueVerdict(e).Code {
	case "download_failed", "download_stalled", "download_warning", "import_sample", "import_not_upgrade":
		return true
	}
	return false
}

// queueRemovalFacts validates every member, not merely the clicked entry,
// and binds the complete set to the run. Folder evidence is mandatory for
// usenet. A nil list means unread, not an empty successful read.
func queueRemovalFacts(q arr.LiveQueue, clicked arr.QueueEntry, roots, clientFolders []string) ([]action.Fact, *action.Refusal) {
	refuse := func(s string) ([]action.Fact, *action.Refusal) { return nil, action.Refuse(http.StatusConflict, s) }
	entries, err := q.Download(clicked.ID)
	if err != nil {
		return refuse("Queue Goblin cannot check every part of this download. Remove it in the app's queue.")
	}
	var facts []action.Fact
	matched := false
	client, protocol := entries[0].Entry.Client, entries[0].Entry.Protocol
	if client == "" || (protocol != "torrent" && protocol != "usenet") {
		return refuse("Queue Goblin cannot check this download's client. Nothing was sent.")
	}
	for _, live := range entries {
		e := live.Entry
		if !queueRemovalEligible(e) {
			return refuse("The app is handling this download or it is not safe to remove. Nothing was sent.")
		}
		if e.Client != client || e.Protocol != protocol {
			return refuse("This release has inconsistent download clients. Remove it in the app.")
		}
		if e.ID == clicked.ID {
			matched = true
			if e.Title != clicked.Title || e.Status != clicked.Status || e.TrackedState != clicked.TrackedState || e.TrackedStatus != clicked.TrackedStatus {
				return refuse("The app's view of this download changed since you looked. Nothing was sent.")
			}
		}
		if protocol == "usenet" && !queuePrivateFolder(live.OutputPath.Value(), roots, clientFolders) {
			return refuse("The app would delete a folder that may hold other files. Remove it in the app.")
		}
		prefix := "queue." + strconv.Itoa(e.ID) + "."
		values := []struct{ name, value string }{
			{"download", live.DownloadID.Value()}, {"title", e.Title}, {"state", e.TrackedState},
			{"tracked", e.TrackedStatus}, {"status", e.Status}, {"client", e.Client},
			{"protocol", e.Protocol}, {"output", live.OutputPath.Value()},
			{"verdict", trace.QueueVerdict(e).Code}, {"reason", evidenceDigest(e.StatusMessages, e.ErrorMessage)},
			{"episode", strconv.Itoa(live.EpisodeID)}, {"episode-label", e.Episode},
			{"movie", strconv.Itoa(live.MovieID)}, {"series", strconv.Itoa(live.SeriesID)},
		}
		for _, v := range values {
			facts = append(facts, action.Fact{Name: prefix + v.name, Value: action.Hide(v.value)})
		}
	}
	if !matched {
		return refuse(goneText)
	}
	return facts, nil
}

// queuePath canonicalizes absolute POSIX or drive-letter Windows paths.
// SplitFolder rejects relative, control-bearing and ambiguous Windows paths.
// The result is used only for comparisons, never sent to an application.
func queuePath(p string) (string, bool) {
	if _, _, err := arr.SplitFolder(p); err != nil {
		return "", false
	}
	if len(p) > 1 && p[1] == ':' {
		return strings.ToLower(path.Clean(strings.ReplaceAll(p, `\`, "/"))), true
	}
	return path.Clean(p), true
}

func queuePrivateFolder(output string, roots, clientFolders []string) bool {
	p, ok := queuePath(output)
	if !ok || p == "/" || strings.HasSuffix(p, ":") || strings.HasSuffix(p, ":/") || roots == nil || clientFolders == nil {
		return false
	}
	for _, root := range roots {
		r, valid := queuePath(root)
		// Refuse ambiguous evidence as well as the root and its ancestors.
		if !valid || p == r || strings.HasPrefix(r, p+"/") {
			return false
		}
	}
	for _, folder := range clientFolders {
		f, valid := queuePath(folder)
		if !valid || p == f || strings.HasPrefix(f, p+"/") {
			return false
		}
	}
	return true
}

// queueSearchWeight models the app's redownload algorithm, never the queue
// length. seasons must contain complete live reads for every season touched
// by the grab-history set. Unknown/inconsistent evidence disables re-search.
func queueSearchWeight(major int, kind string, ids []int, seasons map[int][]arr.LiveEpisode, now time.Time) (int, bool) {
	if (major != 4 && major != 5) || len(ids) == 0 || len(ids) > 1000 || (kind != "standard" && kind != "daily" && kind != "anime") {
		return 0, false
	}
	selected := make(map[int]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || selected[id] {
			return 0, false
		}
		selected[id] = true
	}
	bySeason := make(map[int]int, len(seasons))
	count := 0
	for _, episodes := range seasons {
		// Bound allocation even when many season slices share backing storage.
		if len(episodes) > 100000-count {
			return 0, false
		}
		count += len(episodes)
	}
	found := make(map[int]bool, count)
	series := 0
	for season, episodes := range seasons {
		if season <= 0 || len(episodes) == 0 {
			return 0, false
		}
		for _, ep := range episodes {
			if ep.ID <= 0 || found[ep.ID] || ep.Season != season || ep.SeriesID <= 0 {
				return 0, false
			}
			if series == 0 {
				series = ep.SeriesID
			}
			if ep.SeriesID != series {
				return 0, false
			}
			found[ep.ID] = true
			if selected[ep.ID] {
				bySeason[season]++
			}
		}
	}
	for id := range selected {
		if !found[id] {
			return 0, false
		}
	}
	if len(ids) == 1 {
		return 1, true
	}
	seasonWeight := func(season int) (int, bool) {
		scenes := map[int]bool{}
		monitored := 0
		for _, ep := range seasons[season] {
			switch kind {
			case "standard":
				s := season
				if ep.SceneSeason != nil {
					s = *ep.SceneSeason
				}
				if s < 0 {
					return 0, false
				}
				scenes[s] = true
			case "daily":
				if ep.Monitored {
					monitored++
				}
			case "anime":
				if ep.Monitored {
					if ep.AirDate.IsZero() {
						return 0, false
					}
					if !ep.AirDate.After(now) {
						monitored++
					}
				}
			}
		}
		switch kind {
		case "standard":
			return len(scenes), true
		case "anime":
			return monitored + 1, true
		default:
			return monitored, true
		}
	}
	if major == 4 {
		// Which season's first grab the app sees is history-order dependent.
		// For a multi-season set, charge the larger possible branch (S12).
		weight := len(ids)
		if len(bySeason) == 1 {
			for season := range bySeason {
				if len(ids) == len(seasons[season]) {
					return seasonWeight(season)
				}
			}
			return weight, true
		}
		for season := range bySeason {
			if len(ids) == len(seasons[season]) {
				w, ok := seasonWeight(season)
				if !ok {
					return 0, false
				}
				if w > weight {
					weight = w
				}
			}
		}
		return weight, true
	}
	weight := 0
	for season, count := range bySeason {
		if count == len(seasons[season]) {
			w, ok := seasonWeight(season)
			if !ok {
				return 0, false
			}
			weight += w
		} else {
			weight += count
		}
	}
	return weight, true
}

func queueRedownloadEnabled(settings arr.LiveSettings, history arr.LiveGrabs) bool {
	latest, ok := history.Newest()
	return ok && settings.RedownloadFailed && (!latest.Interactive() || settings.RedownloadFailedInteractive)
}

// queueVerb removes and blocklists torrents without re-search.
type queueVerb struct{}

func init() {
	registerVerb(action.Queue, queueVerb{})
}

func queueTargets(snap *server.Snapshot) map[action.Target]arr.QueueEntry {
	out := map[action.Target]arr.QueueEntry{}
	if snap == nil {
		return out
	}
	type group struct {
		app           action.App
		client, title string
	}
	grouped := map[group]arr.QueueEntry{}
	for _, g := range snap.Stuck.Groups {
		for _, item := range g.Items {
			app := action.App(strings.ToLower(item.Service))
			q := item.Entry
			if (app != action.Sonarr && app != action.Radarr) || q.ID <= 0 || q.ID > 1<<31-1 || q.Protocol != "torrent" || q.Client == "" || q.Title == "" {
				continue
			}
			key := group{app, q.Client, q.Title}
			if old, ok := grouped[key]; !ok || q.ID < old.ID {
				grouped[key] = q
			}
		}
	}
	for key, q := range grouped {
		if queueRemovalEligible(q) {
			out[action.Target{Do: action.Queue, App: key.app, What: action.WhatQueue, Item: q.ID}] = q
		}
	}
	return out
}
func (queueVerb) offers(e verbEnv, snap *server.Snapshot) []action.Target {
	if snap == nil || e.snapshot() != snap || e.svc.st == nil || e.limits == nil {
		return nil
	}
	var out []action.Target
	for t := range queueTargets(snap) {
		if e.reader(t.App) != nil && e.writer(t.App) != nil && e.limits.Check(action.Need{Verb: action.Queue, App: t.App}) == nil {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b action.Target) int {
		if a.App != b.App {
			return strings.Compare(string(a.App), string(b.App))
		}
		if a.Item < b.Item {
			return -1
		}
		if a.Item > b.Item {
			return 1
		}
		return 0
	})
	return out
}
func (queueVerb) plan(ctx context.Context, e verbEnv, t action.Target) (action.Plan, *action.Refusal) {
	if e.limits == nil {
		return action.Plan{}, action.Refuse(http.StatusConflict, goneText)
	}
	if ref := e.limits.Check(action.Need{Verb: action.Queue, App: t.App}); ref != nil {
		return action.Plan{}, ref
	}
	return queueLivePlan(ctx, e, t)
}

// queueLivePlan checks upstream evidence only. The shared runner reserves the
// budget before send, so repeating a budget check there would reject the last
// allowed slot after consuming its ticket. Reserve remains the write gate.
func queueLivePlan(ctx context.Context, e verbEnv, t action.Target) (action.Plan, *action.Refusal) {
	refuse := func() (action.Plan, *action.Refusal) {
		return action.Plan{}, action.Refuse(http.StatusConflict, "This download cannot be safely removed here. Check the app's queue. Nothing was sent.")
	}
	snap := e.snapshot()
	if snap == nil || e.svc.st == nil || e.limits == nil || e.reader(t.App) == nil || e.writer(t.App) == nil {
		return refuse()
	}
	clicked, ok := queueTargets(snap)[t]
	if !ok {
		return refuse()
	}
	ctx, cancel := importReadContext(ctx, e)
	defer cancel()
	reader := e.reader(t.App)
	q, err := reader.LiveQueue(ctx)
	if err != nil {
		return refuse()
	}
	members, err := q.Download(t.Item)
	if err != nil {
		return refuse()
	}
	// Never infer Usenet folder safety from a partial snapshot or empty lists.
	for _, m := range members {
		if m.Entry.Protocol != "torrent" || m.Entry.Client != clicked.Client {
			return refuse()
		}
	}
	facts, ref := queueRemovalFacts(q, clicked, nil, nil)
	if ref != nil {
		return action.Plan{}, ref
	}
	grabs, err := reader.LiveGrabs(ctx, members[0].DownloadID.Value())
	if err != nil || !grabs.Complete || len(grabs.Records) == 0 {
		return refuse()
	}
	grabIDs := grabs.ItemIDs()
	scope, ok := queueRemovalScope(t.App, members, grabIDs)
	if !ok {
		return refuse()
	}
	hidden := []string{strings.ToLower(members[0].DownloadID.Value())}
	for _, m := range members {
		if p := m.OutputPath.Value(); p != "" {
			hidden = append(hidden, strings.ToLower(strings.TrimSpace(stripActionControls(p))))
		}
	}
	release, client := queuePreviewText(clicked.Title, hidden), queuePreviewText(clicked.Client, hidden)
	if release == "" || client == "" {
		return refuse()
	}
	settings, err := reader.LiveSettings(ctx)
	if err != nil {
		return refuse()
	}
	add := func(k, v string) { facts = append(facts, action.Fact{Name: k, Value: action.Hide(v)}) }
	add("settings.redownload", strconv.FormatBool(settings.RedownloadFailed))
	add("settings.interactive", strconv.FormatBool(settings.RedownloadFailedInteractive))
	add("settings.completed", strconv.FormatBool(settings.CompletedHandling))
	for i, g := range grabs.Records {
		add(fmt.Sprintf("grab.%d", i), fmt.Sprintf("%d|%s|%s", g.ItemID, g.Date.Format(time.RFC3339Nano), g.ReleaseSource))
	}
	call, err := arr.RemoveQueueCall(t.Item, false)
	if err != nil {
		return refuse()
	}
	p := action.Plan{
		Target: t, Call: action.Call{Method: call.Method, Path: call.Path, Query: call.Query, Body: call.Body}, Pre: facts,
		Heading: "Remove this download and request blocklisting", Item: release, RunLabel: "Remove and blocklist",
		Effects: []string{
			"This download in " + client + " affects " + scope + ".",
			"Ask " + t.App.Name() + " to remove the whole download and delete all of its downloaded files.",
			"Ask " + t.App.Name() + " to blocklist the release without searching again.",
			"Existing library files are not changed.",
		},
		Undo:     []string{"Downloaded files may be deleted permanently. Queue Goblin cannot undo this."},
		Warnings: []string{"Removal can interrupt torrent seeding and cross-seeding.", "Nothing searches again. " + action.ManualSearch(t.App)},
	}
	shownReasons := map[string]bool{}
	for _, m := range members {
		p.Also = append(p.Also, action.ItemKey{App: t.App, Kind: action.QueueEntry, ID: m.Entry.ID})
		code := trace.QueueVerdict(m.Entry).Code
		if code == "import_sample" || code == "import_not_upgrade" {
			p.NeedsCheck = true
			if !shownReasons[code] {
				raw, fallback := trace.QueueImportReason(m.Entry, code)
				reason := queuePreviewText(raw, hidden)
				if reason == "" {
					reason = fallback
				}
				p.Warnings = append(p.Warnings, t.App.Name()+" says: "+reason)
				shownReasons[code] = true
			}
		}
	}
	kind := action.Episode
	if t.App == action.Radarr {
		kind = action.Movie
	}
	for _, id := range grabIDs {
		p.Also = append(p.Also, action.ItemKey{App: t.App, Kind: kind, ID: id})
	}
	if p.NeedsCheck {
		p.Warnings = append(p.Warnings, "This download has finished. Removing it may permanently delete the only copy.")
		p.CheckLabel = "I checked: this is the wrong release or a sample."
	}
	return p, nil
}

// queueRemovalScope requires a live label for each Sonarr episode and
// accounts for each distinct grab-history item before describing the delete.
func queueRemovalScope(app action.App, members []arr.LiveEntry, grabs []int) (string, bool) {
	if len(members) == 0 || len(members) != len(grabs) {
		return "", false
	}
	ids := make(map[int]bool, len(members))
	type episode struct{ season, number int }
	labels := make(map[episode]bool, len(members))
	compare := func(a, b episode) int {
		return cmp.Or(cmp.Compare(a.season, b.season), cmp.Compare(a.number, b.number))
	}
	var first, last episode
	for _, m := range members {
		id := m.MovieID
		if app == action.Sonarr {
			id = m.EpisodeID
			var e episode
			label := m.Entry.Episode
			_, err := fmt.Sscanf(label, "S%dE%d", &e.season, &e.number)
			if err != nil || e.season < 0 || e.number <= 0 || label != fmt.Sprintf("S%02dE%02d", e.season, e.number) ||
				labels[e] || m.SeriesID <= 0 || m.SeriesID != members[0].SeriesID {
				return "", false
			}
			if len(labels) == 0 || compare(e, first) < 0 {
				first = e
			}
			if len(labels) == 0 || compare(e, last) > 0 {
				last = e
			}
			labels[e] = true
		}
		if _, ok := slices.BinarySearch(grabs, id); id <= 0 || !ok || ids[id] {
			return "", false
		}
		ids[id] = true
	}
	if app == action.Radarr {
		if len(members) == 1 {
			return "1 movie", true
		}
		return fmt.Sprintf("%d movies", len(members)), true
	}
	if len(members) == 1 {
		return fmt.Sprintf("1 episode (S%02dE%02d)", first.season, first.number), true
	}
	return fmt.Sprintf("%d episodes (S%02dE%02d to S%02dE%02d)", len(members), first.season, first.number, last.season, last.number), true
}

// queuePreviewText applies the shared action cleanup before checking for
// paths and hidden evidence. Checking before clipping also protects a value
// that starts near the preview length limit.
func queuePreviewText(raw string, hidden []string) string {
	s := cleanActionDisplay(raw)
	lower := strings.ToLower(s)
	if strings.ContainsAny(s, `/\`) || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || slices.ContainsFunc(hidden, func(value string) bool {
		return value != "" && strings.Contains(lower, value)
	}) {
		return ""
	}
	return boundActionDisplay(s)
}

func (v queueVerb) recheck(ctx context.Context, e verbEnv, p action.Plan) ([]action.Fact, *action.Refusal) {
	n, ref := queueLivePlan(ctx, e, p.Target)
	if ref != nil {
		return nil, ref
	}
	if p.Call != n.Call || p.Weight != 0 || len(p.Items) != 0 || p.NeedsCheck != n.NeedsCheck || !slices.Equal(p.Effects, n.Effects) || !slices.Equal(p.Warnings, n.Warnings) || !slices.Equal(p.Also, n.Also) || !action.SameFacts(p.Pre, n.Pre) {
		return nil, action.Refuse(http.StatusConflict, "The download changed. Nothing was sent. Preview it again.")
	}
	return n.Pre, nil
}

// evidence is the clicked entry of t in the snapshot e holds: what
// queueTargets offers it on and queueLivePlan matches the live queue to.
// Sizes and time left, which change on every look, are left out.
func (queueVerb) evidence(e verbEnv, t action.Target) (string, bool) {
	snap := e.snapshot()
	if snap == nil {
		return "", false
	}
	q, ok := queueTargets(snap)[t]
	if !ok {
		return "", false
	}
	hasFile := "unknown"
	if q.HasFile != nil {
		hasFile = strconv.FormatBool(*q.HasFile)
	}
	return evidenceDigest("queue", t.App, q.ID, q.Title, q.Client, q.Protocol, q.Status, q.TrackedStatus, q.TrackedState, q.StatusMessages, q.ErrorMessage, hasFile), true
}

// send removes the download, once. The run's recheck and evidence guard
// (actionsBackend.Run) are the live checks; send itself checks in memory
// only that p is this verb's call for a target the snapshot still offers,
// so a direct caller without a run fails closed too. The writer is never
// retried after an uncertain reply.
func (v queueVerb) send(ctx context.Context, e verbEnv, p action.Plan) sent {
	call, err := arr.RemoveQueueCall(p.Target.Item, false)
	snap := e.snapshot()
	_, offered := queueTargets(snap)[p.Target]
	if err != nil || snap == nil || !offered || p.Target.Do != action.Queue || p.Weight != 0 || len(p.Items) != 0 || p.Call != (action.Call{Method: call.Method, Path: call.Path, Query: call.Query, Body: call.Body}) || e.writer(p.Target.App) == nil || e.reader(p.Target.App) == nil {
		return sent{NotSent: true, Result: action.Result{Outcome: action.Failed, Text: "The removal could not be prepared. Nothing was sent."}}
	}
	wctx, done := e.writeContext(ctx)
	err = e.writer(p.Target.App).RemoveQueueItem(wctx, p.Target.Item, false)
	done()
	ctx, cancel := importReadContext(ctx, e)
	defer cancel()
	if err != nil {
		r := action.Result{Outcome: action.Unknown, Text: "The removal result is unknown. Check the app before trying again."}
		var we *arr.WriteError
		if errors.As(err, &we) {
			r.HTTP = we.Status
			if we.Kind == arr.WriteRefused || we.Kind == arr.WriteNotSent {
				r.Outcome = action.Failed
				r.Text = "Queue Goblin could not send the removal. Nothing was sent."
			}
		}
		return sent{Result: r}
	}
	text := p.Target.App.Name() + " accepted the removal request; removal and blocklisting are unconfirmed."
	q, err := e.reader(p.Target.App).LiveQueue(ctx)
	if err == nil && !q.Cut {
		present := false
		for _, m := range q.Entries {
			if m.Entry.ID == p.Target.Item {
				present = true
			}
		}
		if present {
			text += " The queue still lists this ID."
		} else {
			text += " The queue no longer lists this ID; that alone does not prove deletion."
		}
	}
	// The removal never searches again (skipRedownload=true): say where to.
	text += " " + action.ManualSearch(p.Target.App)
	// No event/lifecycle provenance exists yet. Do not convert historical failed
	// records or a vanished queue row into a successful blocklist assertion.
	due := e.now().Add(60 * time.Second)
	check := func(ctx context.Context) (audit.Followup, bool) {
		if e.svc.life.ctx.Err() != nil {
			return audit.Followup{App: p.Target.App, Note: audit.NoteNotChecked}, true
		}
		if e.now().Before(due) {
			return audit.Followup{}, false
		}
		return audit.Followup{App: p.Target.App, Note: audit.NoteResultNotConfirmed}, true
	}
	return sent{Result: action.Result{Outcome: action.Done, Pending: true, Text: text}, Check: check, Timeout: audit.NoteResultNotConfirmed}
}
