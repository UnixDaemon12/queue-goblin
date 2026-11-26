package main

// The fix-it backend (the actions design S8 steps 11 to 14, S16 to S23):
// what every verb shares around its own code (verbCode).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/audit"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
)

// maxOffers bounds the targets one look offers: far more than a page
// shows, so the list a post is matched against stays small.
const maxOffers = 2048

// The backend's fixed texts. None holds a secret, an app message, a title
// or a download id.
const (
	goneText            = "That item is no longer listed. Reload the page. Nothing was sent."
	settingsChangedText = "Queue Goblin's settings changed since you looked. Nothing was sent. Start again from the page."
	// logOffText stands in place of the buttons while the action log
	// cannot be trusted or written (S16): no action could run.
	logOffText = "Fix-it buttons are off: Queue Goblin cannot write its action log."
	// noEvidenceText: no fresh snapshot of this generation to judge.
	noEvidenceText = "Queue Goblin needs a fresh check before this action. Nothing was sent. Try again in a minute."
	// evidenceChangedText: a new check changed what the action rests on
	// between the run's final check and its send (the evidence guard).
	evidenceChangedText = "Queue Goblin's latest check changed what this action rests on. Nothing was sent. Start again from the page."
	// evidenceSlowText: more than evidenceBound passed after the last
	// live read before the send could start.
	evidenceSlowText = "Queue Goblin took too long between its last check and the send. Nothing was sent. Try again."
	// notSentText: the verb stopped before its write call and gave no
	// reason of its own.
	notSentText = "Queue Goblin stopped before sending. Nothing was sent. Try again."
)

// evidenceBound is the most time allowed from the end of a run's recheck
// (its last live read) to the start of its one write call (the actions
// report 3.4): checked before commit, and again after the started record.
const evidenceBound = 2 * time.Second

// actionsBackend runs fix-it actions for the server, over the services of
// one generation per action, and the verbs' code.
type actionsBackend struct {
	latest func() *server.Snapshot

	*actionRuntime
	sw     actionSwitch
	codes  map[action.Verb]verbCode // the verbs that are on and have code
	log    *audit.Log
	limits *action.Limiter
	// hold keeps the latest snapshot in place until its release is
	// called (server.Refresher.HoldEvidence): the evidence guard.
	hold func() (release func())
}

// String gives "actionsBackend", never what it holds.
func (b *actionsBackend) String() string { return "actionsBackend" }

// GoString gives the same as String.
func (b *actionsBackend) GoString() string { return b.String() }

// Format gives the same as String for every verb and flag.
func (b *actionsBackend) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, b.String()) }

// LogValue gives the same as String in log/slog.
func (b *actionsBackend) LogValue() slog.Value { return slog.StringValue(b.String()) }

func (b *actionsBackend) env(svc *services) verbEnv {
	return verbEnv{svc: svc, limits: b.limits, now: b.now, latest: b.latest}
}

// Offers lists the targets of the verbs that are on, in verb order: each
// verb's, for an app that has a writer and whose version in snap passes
// the gate (S23), at most maxOffers in all. It reads nothing live.
func (b *actionsBackend) Offers(snap *server.Snapshot) action.Offers {
	var out action.Offers
	if snap == nil || b.log.Err() != nil { // no action could run (S16)
		return out
	}
	svc := b.cur()
	if svc == nil {
		return out
	}
	e := b.env(svc)
	for _, v := range action.Verbs {
		code := b.codes[v]
		if code == nil {
			continue
		}
		for _, t := range code.offers(e, snap) {
			if len(out.Targets) >= maxOffers {
				return out
			}
			if t.Do != v || !svc.writers.has(t.App) {
				continue
			}
			if ver, read := snapVersion(snap, t.App); !read || !gateOKFor(t.App, ver, b.sw.prerelease) {
				continue
			}
			out.Targets = append(out.Targets, t)
		}
	}
	return out
}

// GateLine is the version gate's line for app (S23), shown in place of its
// buttons: "" when its version passes, when snap does not hold it (Queue Goblin
// does not read that app, or could not), or when no verb that is on
// changes it. While the action log cannot be written it is logOffText
// (S16), whatever the version.
func (b *actionsBackend) GateLine(snap *server.Snapshot, app action.App) string {
	if !b.covers(app) {
		return ""
	}
	ver, read := snapVersion(snap, app)
	if !read {
		return ""
	}
	if b.log.Err() != nil {
		return logOffText
	}
	_, line := gateFor(app, ver, b.sw.prerelease)
	return line
}

// GateNote is the prerelease opt-in's note for app (prereleaseNote), shown
// on the pages that hold its buttons: "" unless a verb that is on changes
// app, snap holds its version, the action log can be written, and that
// version passes only by a prerelease row.
func (b *actionsBackend) GateNote(snap *server.Snapshot, app action.App) string {
	if !b.covers(app) || b.log.Err() != nil {
		return ""
	}
	ver, read := snapVersion(snap, app)
	if !read {
		return ""
	}
	return prereleaseNote(app, ver, b.sw.prerelease)
}

// The server shows GateNote only through its ActionNotes interface; this
// fails to build if the two ever differ.
var _ server.ActionNotes = (*actionsBackend)(nil)

// RefusedRun records a run the server refused while the session held a
// live ticket for it (S16): a wrong password at S8 step 9 (401), and the
// refusals Run gives at step 11 (409: the generation, the version or the
// live state no longer match) and step 12 (429: a limit at the
// reservation). audit.Log.Refused looks the ticket up itself and writes
// nothing unless session holds it live for t, so a forged, expired, used
// or finished ticket, or another session's or target's, is never
// recorded; it also caps the file. Every other refusal is not one S16
// records. It is the server's ActionRefusals hook in the form that hook
// needs (docs/actions.md).
func (b *actionsBackend) RefusedRun(tickets *action.TicketStore, token, session string, t action.Target, by action.Caller, why *action.Refusal) {
	if tickets == nil || why == nil {
		return
	}
	var reason audit.Reason
	switch why.Status {
	case http.StatusUnauthorized:
		reason = audit.WrongPassword
	case http.StatusConflict:
		reason = audit.StateChanged
	case http.StatusTooManyRequests:
		reason = audit.LimitReached
	default:
		return
	}
	if err := b.log.Refused(tickets, token, session, t, by, reason, why.Status); err != nil {
		b.logf("warn", "a refused fix-it run was not recorded (%v)", err)
	}
}

// The server calls RefusedRun only through its ActionRefusals interface;
// this fails to build if the two ever differ again.
var _ server.ActionRefusals = (*actionsBackend)(nil)

// covers reports whether a verb that is on writes to app.
func (b *actionsBackend) covers(app action.App) bool {
	for v := range b.codes {
		switch {
		case v == action.Requests && app == action.Seerr:
			return true
		case v != action.Requests && (app == action.Sonarr || app == action.Radarr):
			return true
		}
	}
	return false
}

// generationContext cancels all live action reads and writes when settings change.
func generationContext(ctx context.Context, svc *services) (context.Context, context.CancelFunc) {
	child, cancel := context.WithCancel(ctx)
	if svc == nil || svc.life == nil {
		cancel()
		return child, cancel
	}
	stop := context.AfterFunc(svc.life.ctx, cancel)
	if svc.life.ctx.Err() != nil {
		cancel()
	}
	return child, func() { stop(); cancel() }
}

// Preview reads t live and builds its plan (S6, S8 step 11): the version
// first, read live and gated (S23), then the verb's own reads. The plan
// records the generation and the version.
func (b *actionsBackend) Preview(ctx context.Context, t action.Target) (action.Plan, *action.Refusal) {
	svc := b.cur()
	code := b.codes[t.Do]
	if code == nil || svc == nil || svc.life == nil || !svc.writers.has(t.App) {
		return action.Plan{}, action.Refuse(http.StatusConflict, goneText)
	}
	ctx, cancel := generationContext(ctx, svc)
	defer cancel()
	if ctx.Err() != nil {
		return action.Plan{}, action.Refuse(http.StatusConflict, settingsChangedText)
	}
	ver, ref := b.liveVersion(ctx, svc, t.App)
	if ref != nil {
		return action.Plan{}, ref
	}
	plan, ref := code.plan(ctx, b.env(svc), t)
	if ref != nil {
		return action.Plan{}, ref
	}
	if ctx.Err() != nil || svc.life.ctx.Err() != nil {
		return action.Plan{}, action.Refuse(http.StatusConflict, settingsChangedText)
	}
	plan.Target, plan.Generation, plan.Version = t, svc.life.n, ver
	if note := prereleaseNote(t.App, ver, b.sw.prerelease); note != "" {
		plan.Warnings = append([]string{note}, plan.Warnings...)
	}
	return plan, nil
}

// Run sends plan's one call, or nothing (S8 steps 11 to 14):
//  1. the services must be the plan's generation (S21); they are the
//     services used from here through the write;
//  2. the version is read live again and must be the plan's and pass the
//     gate (S23);
//  3. the verb reads the live state again against one snapshot, the
//     latest of this generation, which the run keeps (the judged
//     snapshot); its facts must be the plan's (SameFacts), and the verb's
//     evidence digest of that snapshot is kept;
//  4. the evidence guard (the actions report 3.4): the run holds the
//     latest snapshot in place, so no new one is published, and refuses
//     when the latest is no longer the judged one with the same digest,
//     or when more than evidenceBound passed since the recheck ended;
//  5. commit reserves the limits and uses up the ticket (S8 step 12);
//  6. the started record is written; when it cannot be, the reservation
//     is released and nothing is sent (503, S16); when evidenceBound has
//     passed by then, the reservation is released, the result record says
//     failed and nothing is sent;
//  7. the verb sends the call once, and the reservation is spent whatever
//     the answer, unless the verb stopped before its write call began
//     (sent.NotSent, before its writeContext): then the reservation is
//     released, the result record says failed and nothing is sent; the hold ends as soon as the write call returns, before
//     any read after it (verbEnv.writeContext), and the write call is
//     bounded by writeCallTimeout;
//  8. a command is watched for up to 20 s; then the result record, the
//     journal entry and alert (S19), the log line (S18), a look in the
//     background (S22) and, when something is still to learn, a
//     follow-up bound to this generation.
//
// A refusal in steps 1 to 6 sends nothing; one in steps 1 to 5 spends
// nothing and writes no action record.
func (b *actionsBackend) Run(ctx context.Context, plan action.Plan, by action.Caller, commit action.Commit) action.Result {
	svc := b.cur()
	app := plan.Target.App
	code := b.codes[plan.Target.Do]
	switch {
	case code == nil || svc == nil || !svc.writers.has(app):
		return action.Refuse(http.StatusConflict, goneText).Result()
	case svc.life == nil || plan.Generation != svc.life.n:
		return action.Refuse(http.StatusConflict, settingsChangedText).Result()
	}
	ctx, cancel := generationContext(ctx, svc)
	defer cancel()
	if ctx.Err() != nil {
		return action.Refuse(http.StatusConflict, settingsChangedText).Result()
	}
	ver, ref := b.liveVersion(ctx, svc, app)
	if ref != nil {
		return ref.Result()
	}
	if ver != plan.Version {
		return action.Refuse(http.StatusConflict, fmt.Sprintf("%s was updated since you looked (now %s). Nothing was sent. Start again from the page.",
			app.Name(), shownVersion(ver))).Result()
	}
	e := b.env(svc)
	judged := e.snapshot()
	if judged == nil {
		return action.Refuse(http.StatusConflict, noEvidenceText).Result()
	}
	pe := e.pinned(judged)
	facts, ref := code.recheck(ctx, pe, verbsOwnPlan(plan, b.sw.prerelease))
	lastRead := b.now()
	if ref != nil {
		return ref.Result()
	}
	if !action.SameFacts(facts, plan.Pre) {
		return action.Refuse(http.StatusConflict, app.Name()+" changed since you looked. Nothing was sent. Start again from the page.").Result()
	}
	digest, ok := code.evidence(pe, plan.Target)
	if !ok {
		return action.Refuse(http.StatusConflict, evidenceChangedText).Result()
	}
	if b.cur() != svc || ctx.Err() != nil || svc.life.ctx.Err() != nil { // a Settings save during the live reads
		return action.Refuse(http.StatusConflict, settingsChangedText).Result()
	}
	release := b.hold()
	defer release()
	if ref := b.evidenceGuard(code, e, plan.Target, judged, digest, lastRead); ref != nil {
		return ref.Result()
	}
	res, ref := commit()
	if ref != nil {
		return ref.Result()
	}
	act, err := b.log.Begin(plan, by)
	if err != nil {
		res.Release()
		b.logf("error", "a fix-it action was not sent: the action log could not be written (%v)", err)
		return action.Refuse(http.StatusServiceUnavailable, unrecordedText).Result()
	}
	if !b.withinBound(lastRead) {
		res.Release()
		release()
		r := action.Result{Outcome: action.Failed, Text: evidenceSlowText}
		if err := act.Result(r); err != nil {
			b.logf("error", "action %s: its result record could not be written (%v)", act.ID(), err)
		}
		b.logf("warn", "action %s was not sent: it took too long between its last check and the send", act.ID())
		return r
	}
	var began atomic.Bool
	e.wrote, e.began = release, &began
	out := b.send(ctx, code, e, plan)
	release()
	if out.NotSent && !began.Load() {
		res.Release()
		r := action.Result{Outcome: action.Failed, Text: notSentResultText(out.Result.Text)}
		if err := act.Result(r); err != nil {
			b.logf("error", "action %s: its result record could not be written (%v)", act.ID(), err)
		}
		b.logf("warn", "action %s was not sent: it stopped before its call", act.ID())
		return r
	}
	res.Spend()
	result := b.settled(ctx, e, plan, out)
	b.finish(svc, act, plan, out, result)
	return result
}

// evidenceGuard is the run's check under the hold, in memory only: the
// latest snapshot of this generation must be the judged one, or one whose
// evidence digest for t is the same, and the recheck must have ended at
// most evidenceBound ago.
func (b *actionsBackend) evidenceGuard(code verbCode, e verbEnv, t action.Target, judged *server.Snapshot, digest string, lastRead time.Time) *action.Refusal {
	latest := e.snapshot()
	if latest == nil { // stale, or the generation ended: too old, not changed
		return action.Refuse(http.StatusConflict, noEvidenceText)
	}
	if latest != judged {
		if d, ok := code.evidence(e.pinned(latest), t); !ok || d != digest {
			return action.Refuse(http.StatusConflict, evidenceChangedText)
		}
	}
	if !b.withinBound(lastRead) {
		return action.Refuse(http.StatusConflict, evidenceSlowText)
	}
	return nil
}

// notSentResultText is the flash of a run that stopped before its write
// call: the verb's own text, which must then say nothing was sent.
func notSentResultText(verb string) string {
	switch {
	case verb == "":
		return notSentText
	case strings.Contains(verb, "Nothing was sent"):
		return verb
	default:
		return verb + " Nothing was sent."
	}
}

// withinBound reports whether at most evidenceBound has passed since
// lastRead; a clock that went back fails too.
func (b *actionsBackend) withinBound(lastRead time.Time) bool {
	d := b.now().Sub(lastRead)
	return d >= 0 && d <= evidenceBound
}

// unknownAfterPanic is the result of a run whose verb failed unexpectedly
// (a panic) after its started record: the call may have gone out.
func (b *actionsBackend) unknownAfterPanic(plan action.Plan, where string) action.Result {
	b.logf("error", "a fix-it action of %s failed unexpectedly %s; its outcome is unknown", plan.Target.Do, where)
	return action.Result{Outcome: action.Unknown, Sent: true,
		Text: "No answer from " + plan.Target.App.Name() + " Queue Goblin could use: it may or may not have done it. Look again in a minute."}
}

// send is the verb's send. A verb that fails unexpectedly (a panic) may
// have sent its call: the run's outcome is unknown, and Queue Goblin keeps
// serving.
func (b *actionsBackend) send(ctx context.Context, code verbCode, e verbEnv, plan action.Plan) (out sent) {
	defer func() {
		if p := recover(); p != nil {
			out = sent{Result: b.unknownAfterPanic(plan, "after its started record")}
		}
	}()
	return code.send(ctx, e, plan)
}

// settled is settle, and an unknown result when the verb's own part of it
// (sent.Finished) fails unexpectedly, so the run is still recorded.
func (b *actionsBackend) settled(ctx context.Context, e verbEnv, plan action.Plan, out sent) (r action.Result) {
	defer func() {
		if p := recover(); p != nil {
			r = b.unknownAfterPanic(plan, "after its call")
		}
	}()
	return b.settle(ctx, e, plan.Target.App, out)
}

// settle is the run's result: the verb's, sent, with a command watched
// inside the run (spec 3.0). A command still running at the end of the
// watch leaves the result done but pending.
func (b *actionsBackend) settle(ctx context.Context, e verbEnv, app action.App, out sent) action.Result {
	r := out.Result
	r.Sent, r.Refusal = true, nil
	switch r.Outcome {
	case action.Done, action.Failed, action.Unknown:
	default: // a verb that says nothing true: the call went out
		r.Outcome, r.Text = action.Unknown, "No answer from "+app.Name()+" Queue Goblin could use: it may or may not have done it. Look again in a minute."
	}
	if out.Command <= 0 || r.Outcome != action.Done {
		return r
	}
	// A committed command belongs to this settings generation, including its
	// foreground reads. Never keep polling its old address/key after replacement.
	watchCtx, cancel := generationContext(ctx, e.svc)
	defer cancel()
	w := e.writer(app)
	p, finished := b.watch(watchCtx, w, out.Command)
	if watchCtx.Err() != nil || (e.svc != nil && e.svc.life != nil && e.svc.life.ctx.Err() != nil) {
		r.Outcome, r.Pending = action.Unknown, false
		r.Text = "Queue Goblin stopped checking this command; its result is not confirmed."
		return r
	}
	if !finished {
		r.Pending = true
		r.Text = app.Name() + " is still working on it; the result will appear in History."
		return r
	}
	if out.Finished != nil {
		f := out.Finished(p)
		f.Sent, f.Refusal = true, nil
		if f.Outcome == action.Done || f.Outcome == action.Failed || f.Outcome == action.Unknown {
			return f
		}
	}
	if commandWentWell(p) {
		r.Pending, r.Text = false, app.Name()+" finished it."
		return r
	}
	r.Outcome, r.Pending = action.Failed, false
	r.Text = app.Name() + " reported that it did not finish it."
	if p.Message != "" {
		r.Text += " " + app.Name() + " says: " + p.Message
	}
	return r
}

// commandWentWell reports a command that completed and was not reported
// unsuccessful.
func commandWentWell(p arr.CommandProgress) bool {
	return p.Status == "completed" && p.Result == "successful"
}

// finish records a sent run: the result record (S16), the journal entry
// and the alert summary (S19), the log line (S18), the ids the run reached
// (S12), a look in the background (S22), and the follow-up when there is
// one, bound to svc's generation (S21).
// A failure after the result record (a panic) stops the rest and never
// takes the run down: the result stands.
func (b *actionsBackend) finish(svc *services, act *audit.Action, plan action.Plan, out sent, result action.Result) {
	defer func() {
		if p := recover(); p != nil {
			b.logf("error", "action %s: recording it failed unexpectedly after its result record", act.ID())
		}
	}()
	if err := act.Result(result); err != nil {
		b.logf("error", "action %s: its result record could not be written (%v)", act.ID(), err)
	}
	b.record(act.Event(result))
	b.logf("info", "%s", act.LogLine(result))
	if len(out.Remember) > 0 {
		b.limits.Remember(plan.Target.Do, out.Remember...)
	}
	b.refreshSoon()
	app := plan.Target.App
	followApp := app
	if _, ok := action.ParseApp(string(out.FollowApp)); ok {
		followApp = out.FollowApp
	}
	switch {
	case result.Pending && out.Command > 0:
		check := commandCheck(svc.writers.arr(app), out.Command, app)
		note := audit.NoteStillRunning
		if out.Check != nil {
			check = afterSuccessfulCommand(check, out.Check)
			note = out.Timeout
			if note == 0 {
				note = audit.NoteResultNotConfirmed
			}
		}
		b.follow(svc, act, plan.Target.Do, check, audit.Followup{Note: note, App: followApp})
	case out.Check != nil && result.Outcome != action.Failed:
		note := out.Timeout
		if note == 0 {
			note = audit.NoteResultNotConfirmed
		}
		b.follow(svc, act, plan.Target.Do, out.Check, audit.Followup{Note: note, App: followApp})
	}
}

// liveVersion reads app's version live (S23): Sonarr's and Radarr's from
// /system/status, which must name the app, Seerr's from /api/v1/status,
// and gates it. A failed read or a refused version sends nothing.
func (b *actionsBackend) liveVersion(ctx context.Context, svc *services, app action.App) (string, *action.Refusal) {
	// 409 as every backend refusal (S8 row 11), never 502, which a proxy
	// may swap for its own page and lose "Nothing was sent".
	readFailed := action.Refuse(http.StatusConflict, "Queue Goblin could not read "+app.Name()+"'s version just now. Nothing was sent. Try again in a minute.")
	var ver string
	switch app {
	case action.Sonarr, action.Radarr:
		c := b.env(svc).reader(app)
		if c == nil {
			return "", action.Refuse(http.StatusConflict, goneText)
		}
		st, err := c.Status(ctx)
		if err != nil {
			return "", readFailed
		}
		if !strings.EqualFold(strings.TrimSpace(st.AppName), app.Name()) {
			return "", action.Refuse(http.StatusConflict, "The address set for "+app.Name()+" answers as another app. Nothing was sent. Check it under Settings.")
		}
		ver = st.Version
	case action.Seerr:
		s := svc.st.media.seerr
		if s == nil {
			return "", action.Refuse(http.StatusConflict, goneText)
		}
		v, err := s.LiveVersion(ctx) // an answer without a version fails too
		if err != nil {
			return "", readFailed
		}
		ver = v
	default:
		return "", action.Refuse(http.StatusConflict, goneText)
	}
	if ok, line := gateFor(app, ver, b.sw.prerelease); !ok {
		return "", action.Refuse(http.StatusConflict, line)
	}
	return ver, nil
}

// snapVersion is app's version in snap, and whether snap read the app.
func snapVersion(snap *server.Snapshot, app action.App) (string, bool) {
	if snap == nil {
		return "", false
	}
	switch app {
	case action.Sonarr, action.Radarr:
		for _, s := range snap.Services {
			if s.Name == string(app) {
				return s.Version, s.Up
			}
		}
	case action.Seerr:
		if r := snap.Requests; r != nil && r.Seerr {
			return r.Version, r.Up
		}
	}
	return "", false
}

// --- the version gate (S23) ------------------------------------------------

// gateRow is one allowed range: from (inclusive) up to below (exclusive),
// compared on all four parts (the fourth is the build; a missing part is 0).
type gateRow struct {
	app         action.App
	from, below [4]int
	says        string // what the line says Queue Goblin supports
	// optIn is "" for a row from a stable release. A prerelease row names
	// the QUEUE_GOBLIN_ACTIONS_PRERELEASE value that opens it, and is closed
	// (and never named in the line) without it.
	optIn string
}

// gateRows is the allowlist (spec 3.0): only these versions get buttons.
// A row opens only with a lab receipt covering its reads and writes: a
// stable row with a stable-release receipt, a prerelease row with a
// prerelease receipt of exactly the builds it spans, and only while
// QUEUE_GOBLIN_ACTIONS_PRERELEASE names it (the 2026-11-23 decision).
// Sonarr 5 is closed by default: every Sonarr 5 build so far is a
// prerelease. QUEUE_GOBLIN_ACTIONS_PRERELEASE=sonarr5 opens the one tested
// develop build, 5.0.0.3041, and no other.
// Radarr 7 opens only from the tested stable build 7.0.3.10918 up to 7.0.4:
// the 7.0.3.10912 build before it and 7.1 are prereleases. A version no row
// names is refused. An app may have several rows.
var gateRows = []gateRow{
	{action.Sonarr, [4]int{4, 0, 0, 0}, [4]int{5, 0, 0, 0}, "Sonarr 4", ""},
	{action.Radarr, [4]int{6, 0, 0, 0}, [4]int{7, 0, 0, 0}, "Radarr 6", ""},
	{action.Radarr, [4]int{7, 0, 3, 10918}, [4]int{7, 0, 4, 0}, "Radarr 7.0.3 (build 10918 or later)", ""},
	{action.Seerr, [4]int{3, 5, 0, 0}, [4]int{4, 0, 0, 0}, "Seerr 3.5 or a later 3.x", ""},
	{action.Sonarr, [4]int{5, 0, 0, 3041}, [4]int{5, 0, 0, 3042}, "Sonarr 5.0.0.3041 (prerelease)", prereleaseSonarr5},
}

// prereleaseRows lists what the prerelease rows optIn opens, for the
// start's log line.
func prereleaseRows(optIn string) string {
	var says []string
	for _, row := range gateRows {
		if row.optIn != "" && row.optIn == optIn {
			says = append(says, row.says)
		}
	}
	return strings.Join(says, " and ")
}

// gate reports whether app's version gets fix-it buttons, and when not, the
// one line the pages and the 409 say. A version is 2 to 4 dot-separated
// whole numbers of at most 9 digits, nothing else (no "v", no suffix such
// as -develop); anything else, or an empty one, is refused, and the line
// never echoes text that is not a version.
func gate(app action.App, version string) (bool, string) {
	return gateFor(app, version, "")
}

// gateFor is gate with QUEUE_GOBLIN_ACTIONS_PRERELEASE's value: a
// prerelease row counts only when optIn names it.
func gateFor(app action.App, version, optIn string) (bool, string) {
	row, line := gateRowFor(app, version, optIn)
	return row != nil, line
}

// gateRowFor is the open row app's version falls in, or nil and the line.
func gateRowFor(app action.App, version, optIn string) (*gateRow, string) {
	v, ok := parseVersion(version)
	var says []string
	for i := range gateRows {
		row := &gateRows[i]
		if row.app != app || row.optIn != "" && row.optIn != optIn {
			continue
		}
		if ok && !less(v, row.from) && less(v, row.below) {
			return row, ""
		}
		says = append(says, row.says)
	}
	if len(says) == 0 {
		return nil, "Queue Goblin's fix-it buttons do not change this app."
	}
	return nil, fmt.Sprintf("Queue Goblin's fix-it buttons support %s; this %s %s.", strings.Join(says, " and "), app.Name(), reports(version))
}

// verbsOwnPlan is plan as its verb built it: without the prerelease note
// Preview put first in its warnings, which the verb's recheck compares
// with a plan it builds again.
func verbsOwnPlan(plan action.Plan, optIn string) action.Plan {
	if note := prereleaseNote(plan.Target.App, plan.Version, optIn); note != "" && len(plan.Warnings) > 0 && plan.Warnings[0] == note {
		plan.Warnings = plan.Warnings[1:]
	}
	return plan
}

// prereleaseNote is the short note every page that offers app's actions
// shows while its version passes only by a prerelease row; "" otherwise.
func prereleaseNote(app action.App, version, optIn string) string {
	row, _ := gateRowFor(app, version, optIn)
	if row == nil || row.optIn == "" {
		return ""
	}
	return app.Name() + " " + version + " is a prerelease: its fix-it buttons are on by the prerelease opt-in (QUEUE_GOBLIN_ACTIONS_PRERELEASE=" + row.optIn + ")."
}

// gateOK is gate's first answer.
func gateOK(app action.App, version string) bool {
	ok, _ := gate(app, version)
	return ok
}

// gateOKFor is gateFor's first answer.
func gateOKFor(app action.App, version, optIn string) bool {
	ok, _ := gateFor(app, version, optIn)
	return ok
}

// reports says what version an app reports, for the gate's line.
func reports(version string) string {
	switch {
	case strings.TrimSpace(version) == "":
		return "does not report its version"
	case shownVersion(version) == "":
		return "reports a version Queue Goblin cannot read"
	}
	return "reports " + version
}

// shownVersion is version when it is safe to show (letters, digits, dots,
// dashes, plus and underscore, at most 40); "" otherwise.
func shownVersion(version string) string {
	if version == "" || len(version) > 40 {
		return ""
	}
	for _, c := range version {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || strings.ContainsRune(".-+_", c)) {
			return ""
		}
	}
	return version
}

// parseVersion reads 2 to 4 dot-separated whole numbers; a missing part
// is 0.
func parseVersion(s string) ([4]int, bool) {
	var v [4]int
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 4 {
		return v, false
	}
	for i, p := range parts {
		if p == "" || len(p) > 9 {
			return v, false
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return v, false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func less(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// evidenceDigest is a digest of parts, each written with %v and kept apart
// by a separator, for the evidence guard. It is compared and never shown,
// so the titles and ids it covers never leave memory. Parts must hold no
// pointers, whose addresses would differ between equal snapshots.
func evidenceDigest(parts ...any) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%v\x1f", p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
