package main

// Import eligibility is separate from destructive queue-removal eligibility.
// A downloading fallback is not an import, even if its message says "finished".

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/audit"
	"github.com/UnixDaemon12/queue-goblin/internal/library"
	"github.com/UnixDaemon12/queue-goblin/internal/paths"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
)

// importTargets returns at most one target per app. An absent hand-off row is
// not evidence that the app can see a client's files: fail closed. The caller
// still applies the shared version, writer, lockdown and cooldown gates.
func importTargets(snap *server.Snapshot) []action.Target {
	if snap == nil || snap.Downloads == nil {
		return nil
	}
	var out []action.Target
	for _, app := range []action.App{action.Sonarr, action.Radarr} {
		// Re-check is app-wide, so one usable client never overrides
		// conflicting destination evidence for another client in that app.
		// Unread mappings or health checks are no evidence at all.
		if snap.Downloads.HasAmbiguousMapping(string(app)) || snap.Downloads.HasUnreadEvidence(string(app)) {
			continue
		}
		found := false
		for _, group := range snap.Stuck.Groups {
			for _, item := range group.Items {
				if !strings.EqualFold(item.Service, string(app)) || !importWaiting(item.Entry.TrackedState) {
					continue
				}
				if importHandoff(snap.Downloads, app, item.Entry.Client) {
					found = true
					break
				}
			}
			if found {
				break
			}
		}
		if found {
			out = append(out, action.Target{Do: action.Import, App: app, What: action.WhatImports})
		}
	}
	return out
}

func importWaiting(state string) bool { return state == "importPending" || state == "importBlocked" }

func importHandoff(report *paths.Report, app action.App, client string) bool {
	if report == nil || client == "" {
		return false
	}
	found := false
	for _, row := range report.Rows {
		if strings.EqualFold(row.Service, string(app)) && row.Client == client {
			if row.Status == paths.Fail {
				return false
			}
			found = true
		}
	}
	return found
}

// importPlanFor reads all evidence before constructing the least-power call.
// The verb supplies the current snapshot; the live queue and
// settings are never memoized. The backend binds its version and generation.
func importPlanFor(ctx context.Context, reader *arr.Client, target action.Target, snap *server.Snapshot) (action.Plan, *action.Refusal) {
	refuse := func(text string) (action.Plan, *action.Refusal) {
		return action.Plan{}, action.Refuse(http.StatusConflict, text)
	}
	if reader == nil || string(reader.Flavor()) != string(target.App) || target.Do != action.Import || target.What != action.WhatImports || target.Item != 0 || target.Season != 0 || target.Req != 0 || target.ExternalID != 0 {
		return refuse(goneText)
	}
	offered := false
	for _, t := range importTargets(snap) {
		if t.SameTuple(target) {
			offered = true
		}
	}
	if !offered {
		return refuse("The app cannot safely re-check these downloads. Fix the folder mapping first.")
	}
	settings, err := reader.LiveSettings(ctx)
	if err != nil {
		return refuse("Queue Goblin could not check Completed Download Handling. Nothing was sent.")
	}
	if !settings.CompletedHandling {
		return refuse(target.App.Name() + "'s Completed Download Handling is off, so it never imports by itself. Import it in the app.")
	}
	queue, err := reader.LiveQueue(ctx)
	if err != nil || queue.Cut {
		return refuse("Queue Goblin could not read the whole queue. Nothing was sent.")
	}
	call, err := arr.CommandCall(arr.RefreshMonitoredDownloads())
	if err != nil {
		return refuse("Queue Goblin could not prepare the re-check. Nothing was sent.")
	}
	p := action.Plan{Target: target, Heading: "Re-check " + target.App.Name() + "'s finished downloads now", RunLabel: "Re-check now",
		Call:    action.Call{Method: call.Method, Path: call.Path, Query: call.Query, Body: call.Body},
		Effects: []string{"Ask the app to re-check every download in its queue now. It does this every minute by itself, so this helps only after the cause is fixed."},
		Pre:     []action.Fact{{Name: "completed-handling", Value: action.Hide("true")}}}
	listed, eligible := 0, false
	for _, live := range queue.Entries {
		entry := live.Entry
		if !importWaiting(entry.TrackedState) {
			continue
		}
		if !arr.ValidDownloadID(live.DownloadID.Value()) {
			return refuse("Queue Goblin cannot check a finished download's history. Nothing was sent.")
		}
		if importHandoff(snap.Downloads, target.App, entry.Client) {
			eligible = true
		}
		itemID := live.EpisodeID
		if target.App == action.Radarr {
			itemID = live.MovieID
		}
		prefix := "import." + strconv.Itoa(entry.ID) + "."
		for _, v := range []struct{ name, value string }{{"download", live.DownloadID.Value()}, {"state", entry.TrackedState}, {"status", entry.Status}, {"tracked", entry.TrackedStatus}, {"client", entry.Client}, {"title", entry.Title}, {"item", strconv.Itoa(itemID)}, {"label", importEntryLabel(entry)}} {
			p.Pre = append(p.Pre, action.Fact{Name: prefix + v.name, Value: action.Hide(v.value)})
		}
		if listed < 20 {
			title := importEntryLabel(entry)
			reason := ""
			if reasons := entry.Reasons(); len(reasons) > 0 {
				reason = importMessage(reasons[0])
			}
			line := title
			if reason != "" {
				line += ": " + reason
			}
			if importHandoffFailed(snap.Downloads, target.App, entry.Client) {
				line += ". " + target.App.Name() + " cannot see this item's download-client folder, so a re-check cannot help. Fix the path mapping first. See Downloads."
			}
			p.Warnings = append(p.Warnings, line)
			listed++
		}
	}
	if !eligible {
		return refuse("No finished downloads with a usable folder mapping remain. Nothing was sent.")
	}
	p.Item = library.Plural(listed, "finished item", "finished items") + " listed"
	return p, nil
}

// importDisplay is bounded, single-line display text only. Live download IDs,
// output paths and raw errors are never passed to it.
func importDisplay(s string) string {
	return boundActionDisplay(cleanActionDisplay(s))
}

func cleanActionDisplay(s string) string {
	return redact.Text(strings.TrimSpace(stripActionControls(s)))
}

func stripActionControls(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, s)
}

func boundActionDisplay(s string) string {
	r := []rune(s)
	if len(r) > 200 {
		s = string(r[:200])
	}
	return s
}

// importOutcomeFor reports the listed queue entries, not the command's success.
// Caller waits three seconds after the terminal command and repeats at 30 s.
func importOutcomeFor(ctx context.Context, reader *arr.Client, plan action.Plan, sent importSent) action.Result {
	return importObservationFor(ctx, reader, plan, sent).result
}

// importSent is when the re-check was sent, per listed queue id: the
// provenance an import is credited against (importObservationFor).
type importSent map[int]time.Time

// importSentAt is at for every queue id plan lists, at most 20 as the
// observation reads.
func importSentAt(plan action.Plan, at time.Time) importSent {
	out := importSent{}
	for _, fact := range plan.Pre {
		idText, _, ok := strings.Cut(strings.TrimPrefix(fact.Name, "import."), ".")
		if !ok || !strings.HasPrefix(fact.Name, "import.") {
			continue
		}
		if id, err := strconv.Atoi(idText); err == nil && id > 0 && len(out) < 20 {
			out[id] = at
		}
	}
	return out
}

type importObservation struct {
	result                         action.Result
	imported, waiting, unconfirmed int
	verified                       bool
}

// importObservationFor counts the listed entries: still waiting, imported,
// or unconfirmed. An entry that left the queue is imported only on an
// imported record (eventType 3) for its exact download id and item id,
// dated on or after the time the re-check was sent for it (sent). An
// older record, or none, proves nothing about this queue lifecycle: a
// reacquired download keeps its older records. A missing send time
// credits nothing.
func importObservationFor(ctx context.Context, reader *arr.Client, plan action.Plan, sent importSent) importObservation {
	unknown := func() importObservation {
		return importObservation{result: action.Result{Outcome: action.Unknown, Text: "The app accepted the re-check, but Queue Goblin could not verify its queue. Check the app's history."}}
	}
	if reader == nil {
		return unknown()
	}
	queue, err := reader.LiveQueue(ctx)
	if err != nil || queue.Cut {
		return unknown()
	}
	type listed struct {
		id, itemID      int
		download, title string
	}
	var items []listed
	byID := map[int]int{}
	for _, fact := range plan.Pre {
		if !strings.HasPrefix(fact.Name, "import.") {
			continue
		}
		idText, field, ok := strings.Cut(strings.TrimPrefix(fact.Name, "import."), ".")
		if !ok {
			continue
		}
		id, err := strconv.Atoi(idText)
		if err != nil || id <= 0 {
			continue
		}
		index, exists := byID[id]
		if !exists {
			if len(items) >= 20 {
				continue
			}
			index = len(items)
			byID[id] = index
			items = append(items, listed{id: id})
		}
		switch field {
		case "item":
			items[index].itemID, _ = strconv.Atoi(fact.Value.Value())
		case "download":
			items[index].download = fact.Value.Value()
		case "title":
			if items[index].title == "" {
				items[index].title = importDisplay(fact.Value.Value())
			}
		case "label":
			items[index].title = importDisplay(fact.Value.Value())
		}
	}
	if len(items) == 0 {
		return unknown()
	}
	type historyAnswer struct {
		events []arr.LiveEvent
		read   bool
	}
	history := map[string]historyAnswer{}
	var lines []string
	imported, waiting, unconfirmed := 0, 0, 0
	for _, item := range items {
		if !arr.ValidDownloadID(item.download) {
			return unknown()
		}
		present := false
		for _, live := range queue.Entries {
			if live.Entry.ID == item.id {
				present = true
				currentItem := live.EpisodeID
				if plan.Target.App == action.Radarr {
					currentItem = live.MovieID
				}
				if live.DownloadID.Value() != item.download || item.itemID <= 0 || currentItem != item.itemID {
					unconfirmed++
					lines = append(lines, item.title+": queue identity changed; the current import result is unconfirmed")
					break
				}
				waiting++
				reason := ""
				if reasons := live.Entry.Reasons(); len(reasons) > 0 {
					reason = importMessage(reasons[0])
				}
				text := item.title + ": still waiting"
				if reason != "" {
					text += "; the app says: " + reason
				}
				lines = append(lines, text)
				break
			}
		}
		if present {
			continue
		}
		evidence, known := history[item.download]
		if !known {
			events, err := reader.LiveEvents(ctx, item.download, arr.LiveEventImported)
			evidence = historyAnswer{events: events, read: err == nil}
			history[item.download] = evidence
		}
		sentAt := sent[item.id]
		matched, after := false, false
		for _, event := range evidence.events {
			if !evidence.read || item.itemID <= 0 || event.ItemID != item.itemID {
				continue
			}
			matched = true
			if !sentAt.IsZero() && !event.Date.IsZero() && !event.Date.Before(sentAt) {
				after = true
			}
		}
		switch {
		case after:
			imported++
			lines = append(lines, item.title+": imported")
		case matched:
			unconfirmed++
			lines = append(lines, item.title+": no longer listed; the app records a historical import from before the re-check, so the current result is unconfirmed")
		default:
			unconfirmed++
			lines = append(lines, item.title+": no longer listed, but no import was confirmed; check the app's history")
		}
	}
	return importObservation{result: action.Result{Outcome: action.Done, Text: fmt.Sprintf("%d imported, %d still waiting, %d unconfirmed. %s", imported, waiting, unconfirmed, strings.Join(lines, ". "))}, imported: imported, waiting: waiting, unconfirmed: unconfirmed, verified: true}
}

// importMessage implements S17: cut before removing line separators, so a
// second line (for example a stack trace) can never be joined to the first.
func importMessage(s string) string {
	if i := strings.IndexFunc(s, func(r rune) bool {
		switch r {
		case '\r', '\n', '\v', '\f', 0x85, 0x2028, 0x2029:
			return true
		}
		return false
	}); i >= 0 {
		s = s[:i]
	}
	return importDisplay(s)
}

// importVerb implements the foreground action contract.
type importVerb struct{}

func init() {
	registerVerb(action.Import, importVerb{})
}

func (importVerb) offers(e verbEnv, snap *server.Snapshot) []action.Target {
	current := e.snapshot()
	if current == nil || e.svc.st == nil || snap != current || e.limits == nil {
		return nil
	}
	var targets []action.Target
	for _, target := range importTargets(current) {
		if e.reader(target.App) != nil && e.writer(target.App) != nil && e.limits.Check(action.Need{Verb: action.Import, App: target.App}) == nil {
			targets = append(targets, target)
		}
	}
	return targets
}

func (importVerb) plan(ctx context.Context, e verbEnv, target action.Target) (action.Plan, *action.Refusal) {
	snap := e.snapshot()
	if snap == nil || e.svc.st == nil || e.limits == nil {
		return action.Plan{}, action.Refuse(http.StatusConflict, "Queue Goblin needs a fresh check before this action. Nothing was sent.")
	}
	if ref := e.limits.Check(action.Need{Verb: action.Import, App: target.App}); ref != nil {
		return action.Plan{}, ref
	}
	return importPlanFor(ctx, e.reader(target.App), target, snap)
}

func (v importVerb) recheck(ctx context.Context, e verbEnv, p action.Plan) ([]action.Fact, *action.Refusal) {
	newer, ref := v.plan(ctx, e, p.Target)
	if ref != nil {
		return nil, ref
	}
	if p.Call != newer.Call || p.Weight != 0 || len(p.Items) != 0 || len(p.Also) != 0 || p.NeedsCheck {
		return nil, action.Refuse(http.StatusConflict, "The re-check plan changed. Nothing was sent.")
	}
	return newer.Pre, nil
}

// importReadContext cancels on request cancellation AND generation replacement.
// Stopping the callback releases all references when a foreground step ends.
func importReadContext(ctx context.Context, e verbEnv) (context.Context, context.CancelFunc) {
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

func (importVerb) send(ctx context.Context, e verbEnv, p action.Plan) sent {
	expected, err := arr.CommandCall(arr.RefreshMonitoredDownloads())
	if err != nil || p.Call != (action.Call{Method: expected.Method, Path: expected.Path, Query: expected.Query, Body: expected.Body}) || p.Target.Do != action.Import || p.Target.What != action.WhatImports || p.Target.Item != 0 || p.Target.Season != 0 || p.Target.Req != 0 || p.Target.ExternalID != 0 || e.snapshot() == nil || e.svc.st == nil || e.writer(p.Target.App) == nil || e.reader(p.Target.App) == nil {
		return sent{NotSent: true, Result: action.Result{Outcome: action.Failed, Text: "The re-check could not be prepared. Nothing was sent."}}
	}
	// The send time is taken before the call: an import the re-check caused
	// is recorded after the app received it, so on or after this.
	sentAt := importSentAt(p, e.now())
	writeCtx, done := e.writeContext(ctx)
	id, err := e.writer(p.Target.App).Command(writeCtx, arr.RefreshMonitoredDownloads())
	done()
	if err != nil {
		return sent{Result: importWriteFailure(p.Target.App, err)}
	}
	// Writer.Command exposes no success HTTP code; leave HTTP zero instead
	// of inventing 201 when the app may have answered 200.
	check, armFollowup := importFollowupCheck(e, p, sentAt)
	return sent{Command: id, Check: check, Timeout: audit.NoteResultNotConfirmed, Result: action.Result{Outcome: action.Done, Pending: true, Text: p.Target.App.Name() + " accepted the re-check; imports are not yet confirmed."}, Finished: func(progress arr.CommandProgress) action.Result {
		if !commandWentWell(progress) {
			text := p.Target.App.Name() + " reported that the re-check did not finish."
			if message := importMessage(progress.Message); message != "" {
				text += " The app says: " + message
			}
			return action.Result{Outcome: action.Failed, Text: text}
		}
		// The delayed verification starts30s after this foreground observation,
		// not30s after the POST (which could already be long past).
		defer armFollowup()
		readCtx, stop := importReadContext(ctx, e)
		defer stop()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-readCtx.Done():
			return action.Result{Outcome: action.Unknown, Text: "The re-check was accepted, but its imports could not be verified. Check the app's history."}
		case <-timer.C:
		}
		return importOutcomeFor(readCtx, e.reader(p.Target.App), p, sentAt)
	}}
}

// evidence is what importTargets offers t on in the snapshot e holds and
// importPlanFor judges against: the app's hand-off rows, its ambiguity and
// unread markers, and its waiting stuck entries.
func (importVerb) evidence(e verbEnv, t action.Target) (string, bool) {
	snap := e.snapshot()
	if snap == nil || snap.Downloads == nil {
		return "", false
	}
	offered := false
	for _, o := range importTargets(snap) {
		if o.SameTuple(t) {
			offered = true
		}
	}
	if !offered {
		return "", false
	}
	app := string(t.App)
	parts := []any{"import", app, snap.Downloads.HasAmbiguousMapping(app), snap.Downloads.HasUnreadEvidence(app)}
	for _, row := range snap.Downloads.Rows {
		if strings.EqualFold(row.Service, app) {
			parts = append(parts, "row", row.Client, row.Status)
		}
	}
	for _, group := range snap.Stuck.Groups {
		for _, item := range group.Items {
			if strings.EqualFold(item.Service, app) && importWaiting(item.Entry.TrackedState) {
				parts = append(parts, "entry", item.Entry.ID, item.Entry.Client, item.Entry.TrackedState)
			}
		}
	}
	return evidenceDigest(parts...), true
}

func importWriteFailure(app action.App, err error) action.Result {
	result := action.Result{Outcome: action.Unknown, Text: "No usable answer from " + app.Name() + ": it may or may not have re-checked the downloads. Look again in a minute."}
	var failure *arr.WriteError
	if errors.As(err, &failure) {
		result.HTTP = failure.Status
		switch failure.Kind {
		case arr.WriteRefused, arr.WriteNotSent:
			result.Outcome = action.Failed
			result.Text = "Queue Goblin could not send the re-check to " + app.Name() + ". Nothing was sent."
		case arr.WriteStatus:
			result.Outcome = action.Failed
			result.Text = fmt.Sprintf("%s refused the re-check (HTTP %d). Check the app's history before trying again.", app.Name(), failure.Status)
		}
	}
	return result
}

func importEntryLabel(entry arr.QueueEntry) string {
	title := entry.ItemTitle
	if title == "" {
		title = entry.Title
	}
	if entry.Episode != "" {
		title += " " + entry.Episode
	}
	return importDisplay(title)
}

// importFollowupCheck owns no timer or goroutine. The shared bounded poller
// calls it after command success. Foreground completion arms the30s window;
// if the command was pending, its first post-success invocation arms it instead.
// The existing5-minute poller limit is not extended: very late success can end
// unconfirmed before this window elapses, rather than reading prematurely.
func importFollowupCheck(e verbEnv, p action.Plan, sent importSent) (followCheck, func()) {
	var mu sync.Mutex
	var anchor time.Time
	armed := false
	arm := func() {
		mu.Lock()
		defer mu.Unlock()
		if !armed && e.now != nil {
			anchor = e.now()
			armed = true
		}
	}
	var once sync.Once
	var memo audit.Followup
	check := func(ctx context.Context) (audit.Followup, bool) {
		if e.now == nil {
			return audit.Followup{App: p.Target.App, Note: audit.NoteResultNotConfirmed}, true
		}
		arm()
		mu.Lock()
		due := anchor.Add(30 * time.Second)
		mu.Unlock()
		if e.now().Before(due) {
			return audit.Followup{}, false
		}
		once.Do(func() {
			memo = audit.Followup{App: p.Target.App, Note: audit.NoteResultNotConfirmed}
			if e.svc == nil || e.svc.life == nil || e.svc.life.ctx.Err() != nil {
				memo.Note = audit.NoteNotChecked
				return
			}
			readCtx, cancel := importReadContext(ctx, e)
			defer cancel()
			observation := importObservationFor(readCtx, e.reader(p.Target.App), p, sent)
			if !observation.verified {
				return
			}
			memo.Import = &audit.ImportCounts{Imported: observation.imported, Waiting: observation.waiting, Unconfirmed: observation.unconfirmed}
			memo.Note = audit.NoteImportsUnconfirmed
			if observation.waiting == 0 && observation.unconfirmed == 0 {
				memo.Note = audit.NoteImportsConfirmed
			}
		})
		// Keep the cached observation immutable even if a caller alters its result.
		result := memo
		if memo.Import != nil {
			counts := *memo.Import
			result.Import = &counts
		}
		return result, true
	}
	return check, arm
}

// importHandoffFailed distinguishes affirmative failure from missing evidence.
// Warning text never includes remote paths, addresses, or client configuration.
func importHandoffFailed(report *paths.Report, app action.App, client string) bool {
	if report == nil || client == "" {
		return false
	}
	for _, row := range report.Rows {
		if strings.EqualFold(row.Service, string(app)) && row.Client == client && row.Status == paths.Fail {
			return true
		}
	}
	return false
}
