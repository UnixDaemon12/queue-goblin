package main

// Fix-it actions, the wiring (the actions design, section 6 row A3;
// docs/actions.md). Serve reads QUEUE_GOBLIN_ACTIONS here, builds the writers
// of the verbs that are on as fields of services (S4, S21), and gives the
// server a backend (actions_backend.go) that wraps every verb: the live
// version re-read and gate (S23), the revalidation, the commit, the
// action log's started and result records (S16), the journal entry and
// the alert summary (S19), the log line (S18), the background look (S22)
// and the follow-ups (actions_follow.go). Each verb's own reads and call
// are implemented by a verbCode registered by that verb.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/audit"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/media"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
)

// --- the switch (S1) --------------------------------------------------------

// actionSwitch is what QUEUE_GOBLIN_ACTIONS, QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET and
// QUEUE_GOBLIN_UI_LOCKDOWN say about fix-it actions.
type actionSwitch struct {
	// asked are the verbs QUEUE_GOBLIN_ACTIONS names.
	asked action.Set
	// verbs are the verbs that are on: asked, and built into this Queue Goblin
	// (its code is registered with registerVerb). Only these reach the server.
	verbs action.Set
	// budget is the search budget per hour (S12).
	budget int
	// lockdown: QUEUE_GOBLIN_UI_LOCKDOWN. The verbs stay on, so the pages can
	// say the buttons are locked, but no writer is built (S4).
	lockdown bool
	// prerelease is QUEUE_GOBLIN_ACTIONS_PRERELEASE: "" (the default), or
	// the one prerelease family whose lab-tested rows of the version gate
	// it opens (prereleaseSonarr5). It never turns a verb on.
	prerelease string
}

// prereleaseSonarr5 is the only value QUEUE_GOBLIN_ACTIONS_PRERELEASE takes:
// it opens the gate's Sonarr 5 prerelease row (gateRows), and nothing else.
const prereleaseSonarr5 = "sonarr5"

// parsePrerelease reads QUEUE_GOBLIN_ACTIONS_PRERELEASE: unset or empty is
// off, and the only other value is exactly prereleaseSonarr5. Anything
// else stops the start, never quietly off or on, and the error never
// holds the text that was set.
func parsePrerelease(v string) (string, error) {
	switch v {
	case "", prereleaseSonarr5:
		return v, nil
	}
	return "", errors.New("QUEUE_GOBLIN_ACTIONS_PRERELEASE is not a value Queue Goblin knows: leave it unset, or set it to sonarr5 to allow fix-it buttons on the lab-tested Sonarr 5 prerelease build")
}

// parseActionSwitch reads QUEUE_GOBLIN_ACTIONS, QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET
// and QUEUE_GOBLIN_ACTIONS_PRERELEASE from getenv, which must be the process
// environment (vault refuses the three names, S2). Unset is off. A typo in any refuses the start, never
// quietly off or on, with an error that names the item's place and never
// its text (action.ParseSet, ParseSearchBudget); the budget is checked
// even while search is off. A verb this Queue Goblin does not have (built) is
// asked for but not on, and logStart says so.
func parseActionSwitch(getenv func(string) string, lockdown bool, built action.Set) (actionSwitch, error) {
	asked, err := action.ParseSet(getenv("QUEUE_GOBLIN_ACTIONS"))
	if err != nil {
		return actionSwitch{}, err
	}
	budget, err := action.ParseSearchBudget(getenv("QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET"))
	if err != nil {
		return actionSwitch{}, err
	}
	pre, err := parsePrerelease(getenv("QUEUE_GOBLIN_ACTIONS_PRERELEASE"))
	if err != nil {
		return actionSwitch{}, err
	}
	return actionSwitch{asked: asked, verbs: asked & built, budget: budget, lockdown: lockdown, prerelease: pre}, nil
}

// writing is the verbs whose writers and action-only reads exist: the
// verbs that are on, and none under lockdown (S4).
func (sw actionSwitch) writing() action.Set {
	if sw.lockdown {
		return 0
	}
	return sw.verbs
}

// serveBuild is serve's services build, at start and on every Settings
// save: the readers, and the writers and action-only reads of the verbs
// that are on, never under lockdown (fixit.writing, S4), all from the same
// settings through the same role check (S21).
func serveBuild(fixit actionSwitch, logf func(string, string, ...any), roles keyRoles) func(func(string) string) (*services, error) {
	writing := fixit.writing()
	return func(g func(string) string) (*services, error) { return buildActions(g, logf, roles, writing) }
}

// --- the writers (S4, S15, S21) ----------------------------------------------

// actionWriters are the writers of one services build. Each prints only
// its app, so the struct does too.
type actionWriters struct {
	sonarr, radarr *arr.Writer
	seerr          *media.SeerrWriter
}

// String names the writers that are there, never an address or a key.
func (w actionWriters) String() string {
	var have []string
	for _, a := range []action.App{action.Sonarr, action.Radarr, action.Seerr} {
		if w.has(a) {
			have = append(have, string(a))
		}
	}
	return "writers(" + strings.Join(have, ",") + ")"
}

// GoString gives the same as String.
func (w actionWriters) GoString() string { return w.String() }

// Format gives the same as String for every verb and flag.
func (w actionWriters) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, w.String()) }

// LogValue gives the same as String in log/slog.
func (w actionWriters) LogValue() slog.Value { return slog.StringValue(w.String()) }

// arr is the Sonarr or Radarr writer; nil for none.
func (w actionWriters) arr(app action.App) *arr.Writer {
	switch app {
	case action.Sonarr:
		return w.sonarr
	case action.Radarr:
		return w.radarr
	}
	return nil
}

// has reports whether app has a writer.
func (w actionWriters) has(app action.App) bool {
	if app == action.Seerr {
		return w.seerr != nil
	}
	return w.arr(app) != nil
}

// buildWriters makes the writers the verbs in verbs need, from get (the
// same settings and role check as the readers): Sonarr's and Radarr's
// while queue, search or import is on, Seerr's while requests is; each
// only for an app that is set up. Prowlarr, Lidarr, the download clients
// and every other app never get one.
func buildWriters(get func(string) string, verbs action.Set) (actionWriters, error) {
	var w actionWriters
	if verbs.Has(action.Queue) || verbs.Has(action.Search) || verbs.Has(action.Import) {
		for _, f := range []arr.Flavor{arr.Sonarr, arr.Radarr} {
			prefix := "QUEUE_GOBLIN_" + strings.ToUpper(string(f))
			rawURL := get(prefix + "_URL")
			key, err := secret(get, prefix+"_API_KEY")
			if err != nil {
				return actionWriters{}, err
			}
			if rawURL == "" && key == "" {
				continue
			}
			aw, err := arr.NewWriter(f, rawURL, key)
			if err != nil {
				return actionWriters{}, err
			}
			if f == arr.Sonarr {
				w.sonarr = aw
			} else {
				w.radarr = aw
			}
		}
	}
	if verbs.Has(action.Requests) {
		if u := get("QUEUE_GOBLIN_SEERR_URL"); u != "" {
			key, err := secret(get, "QUEUE_GOBLIN_SEERR_API_KEY")
			if err != nil {
				return actionWriters{}, err
			}
			if w.seerr, err = media.NewSeerrWriter(u, key); err != nil {
				return actionWriters{}, err
			}
		}
	}
	return w, nil
}

// quiet is get without the warning about a key file others can read: the
// readers' build has just given it for the same settings.
func (r *secretReads) quiet(name string) string {
	if base, ok := strings.CutSuffix(name, "_FILE"); ok && owns(base) {
		if s := r.load(base); s.err != nil {
			return readFailed + redact.Text(s.err.Error())
		}
		return ""
	}
	if owns(name) {
		return r.load(name).value.text()
	}
	return r.getenv(name)
}

// --- the generation (S21) --------------------------------------------------

// generation is one services build's life. Every build gets the next
// number; a plan records it, and a run under another is refused. A
// Settings save ends the old one (applySettings): its context ends, which
// stops its follow-ups, and its hooks run once.
type generation struct {
	n      uint64
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	hooks  []func()
	ended  bool
}

// maxGenerationHooks bounds the hooks one generation keeps; the wiring
// adds one (the summary timer).
const maxGenerationHooks = 4

var generations atomic.Uint64

func newGeneration() *generation {
	ctx, cancel := context.WithCancel(context.Background())
	return &generation{n: generations.Add(1), ctx: ctx, cancel: cancel}
}

// end ends the generation once: its context, then its hooks. A nil
// generation has nothing to end.
func (g *generation) end() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.ended {
		g.mu.Unlock()
		return
	}
	g.ended = true
	hooks := g.hooks
	g.hooks = nil
	g.mu.Unlock()
	g.cancel()
	for _, f := range hooks {
		f()
	}
}

// onEnd adds f to run when the generation ends. It reports false, and
// keeps nothing, when the generation has ended or holds its most hooks.
func (g *generation) onEnd(f func()) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ended || len(g.hooks) >= maxGenerationHooks {
		return false
	}
	g.hooks = append(g.hooks, f)
	return true
}

// --- the verbs -------------------------------------------------------------

// verbEnv is what a verb's code may use, from the services of one
// generation: the readers and writers of the apps, and the limits (for
// the 15-minute memory, S12).
type verbEnv struct {
	latest func() *server.Snapshot

	svc    *services
	limits *action.Limiter
	now    func() time.Time
	// wrote is the run's evidence guard release (actionsBackend.Run): the
	// verb's writeContext calls it as soon as its one write call returns,
	// before any read after the write. Nil outside a run.
	wrote func()
	// began is set when the verb takes its writeContext: from then on the
	// write may have gone out, so a sent.NotSent claim is ignored. Nil
	// outside a run.
	began *atomic.Bool
}

// writeCallTimeout bounds a verb's one write call, answer included, on top
// of the writers' own timeouts; the evidence guard is held at most this
// long. A variable so tests can lower it.
var writeCallTimeout = 15 * time.Second

// writeContext is the context of the verb's one write call: ended by ctx,
// by the end of the services generation, and after writeCallTimeout. done
// ends it and releases the run's evidence guard; the verb calls it as soon
// as the write call returns, whatever the answer, and before any read after
// the write. Calling done again does nothing.
func (e verbEnv) writeContext(ctx context.Context) (context.Context, func()) {
	if e.began != nil {
		e.began.Store(true)
	}
	child, cancel := context.WithTimeout(ctx, writeCallTimeout)
	stop := func() bool { return false }
	if e.svc == nil || e.svc.life == nil {
		cancel()
	} else {
		stop = context.AfterFunc(e.svc.life.ctx, cancel)
		if e.svc.life.ctx.Err() != nil {
			cancel()
		}
	}
	var once sync.Once
	return child, func() {
		once.Do(func() {
			stop()
			cancel()
			if e.wrote != nil {
				e.wrote()
			}
		})
	}
}

// pinned is e with snap as its latest snapshot: what a run's recheck and
// the evidence digests judge, so both judge one snapshot.
func (e verbEnv) pinned(snap *server.Snapshot) verbEnv {
	e.latest = func() *server.Snapshot { return snap }
	return e
}

// snapshot returns current, immutable evidence from this services generation.
// Missing, stale, future-dated or settings-replaced evidence fails closed.
// Callers must still re-read the upstream facts required by their action.
func (e verbEnv) snapshot() *server.Snapshot {
	if e.latest == nil || e.now == nil || e.svc == nil || e.svc.life == nil || e.svc.life.ctx.Err() != nil {
		return nil
	}
	s := e.latest()
	now := e.now()
	if s == nil || s.ActionGeneration == 0 || s.ActionGeneration != e.svc.life.n || s.Taken.IsZero() || s.Taken.After(now) || s.Stale(now) {
		return nil
	}
	return s
}

// reader is the Sonarr or Radarr reader; nil when that app is not set up.
func (e verbEnv) reader(app action.App) *arr.Client {
	if e.svc == nil {
		return nil
	}
	for _, c := range e.svc.st.clients {
		if string(c.Flavor()) == string(app) && (app == action.Sonarr || app == action.Radarr) {
			return c
		}
	}
	return nil
}

// writer is the Sonarr or Radarr writer; nil when there is none.
func (e verbEnv) writer(app action.App) *arr.Writer {
	if e.svc == nil {
		return nil
	}
	return e.svc.writers.arr(app)
}

// seerr is the Seerr reader; nil when Seerr is not set up.
func (e verbEnv) seerr() *media.Seerr {
	if e.svc == nil {
		return nil
	}
	return e.svc.st.media.seerr
}

// seerrWriter is the Seerr writer; nil when there is none.
func (e verbEnv) seerrWriter() *media.SeerrWriter {
	if e.svc == nil {
		return nil
	}
	return e.svc.writers.seerr
}

// verbCode is one verb's own part of a fix-it action, which its file adds
// with registerVerb (A4: queue and import, A5: search, A6: requests).
// Everything the verbs share is the wiring's (actionsBackend): the gate,
// the generation, the commit, the records, the look after a run and the
// follow-ups. A verb reads with GET only, through e's readers, and writes
// only in send, through e's writers.
type verbCode interface {
	// offers lists the verb's targets in snap: the targets that get a
	// form and the only tuples a post may name (S8 step 7). It reads
	// nothing live. The wiring drops any for an app without a writer or
	// whose version the gate refuses.
	offers(e verbEnv, snap *server.Snapshot) []action.Target
	// plan reads t live, GET only, and builds its plan: the call, what it
	// does, its weight and items, and the live facts it relies on (Pre).
	// The wiring sets the plan's target, generation and version.
	plan(ctx context.Context, e verbEnv, t action.Target) (action.Plan, *action.Refusal)
	// recheck reads live again what p relies on and gives the facts it
	// finds now; the wiring compares them whole with p.Pre (SameFacts). A
	// refusal carries the plan's own reason (S8 step 11). Nothing is sent.
	recheck(ctx context.Context, e verbEnv, p action.Plan) ([]action.Fact, *action.Refusal)
	// evidence is a digest of what the verb's offer of t rests on in the
	// snapshot e holds (e.snapshot()): the offered entry, hand-off rows,
	// search safety or request journey that plan and recheck judge. It is
	// memory only and never reads live. ok is false when that snapshot is
	// missing or no longer offers t. The run compares the digest of the
	// snapshot its recheck judged with the latest one's just before it
	// commits (the evidence guard, actionsBackend.Run).
	evidence(e verbEnv, t action.Target) (digest string, ok bool)
	// send sends p's one call, once, never again, and says how it ended.
	// The write call runs under e.writeContext, whose done is called as
	// soon as the call returns and before any read after it.
	send(ctx context.Context, e verbEnv, p action.Plan) sent
}

// sent is how a verb's send ended, and what the wiring does next.
type sent struct {
	// NotSent says the verb stopped before its one write call began
	// (nothing reached the app). The run then releases the reservation and
	// records a failed result; the claim is ignored once the verb's
	// writeContext was taken.
	NotSent bool
	// Result is the outcome: done, failed or unknown, the app's HTTP
	// status, and the flash text (constants, matched names and cleaned app
	// messages, S10, S17). The wiring marks it sent.
	Result action.Result
	// Command is a command the app runs (actions 2 and 3), 0 for none:
	// the wiring watches it inside the run (spec 3.0, every 2 s for up to
	// 20 s) and, when it is still running, in a follow-up for up to 5
	// minutes, through the writer's CommandStatus only.
	Command int
	// Finished turns the command's end inside the run into the result,
	// in the verb's words; nil gives the wiring's.
	Finished func(arr.CommandProgress) action.Result
	// Check is another follow-up (action 1's failed record, action 5's
	// re-read): polled until it reports done, for up to 5 minutes, then
	// Timeout's note. It reads with GET only.
	Check   func(ctx context.Context) (audit.Followup, bool)
	Timeout audit.Note
	// FollowApp names the downstream app for timeout/cancellation notes.
	// Empty or invalid keeps the target app.
	FollowApp action.App
	// Remember are app item ids the run reached that the plan did not
	// name, for the 15-minute memory (S12).
	Remember []action.ItemKey
}

// verbCodes maps built-in verbs to their implementations.
var verbCodes = map[action.Verb]verbCode{}

// registerVerb adds a verb's code, from its file's init. A second code for
// one verb, or a word that is not a verb, is a programming error.
func registerVerb(v action.Verb, c verbCode) {
	if _, ok := action.ParseVerb(string(v)); !ok || c == nil {
		panic("actions: registerVerb needs a verb and its code")
	}
	if _, dup := verbCodes[v]; dup {
		panic("actions: verb " + string(v) + " registered twice")
	}
	verbCodes[v] = c
}

// builtVerbs is the verbs this Queue Goblin has code for.
func builtVerbs() action.Set {
	var s action.Set
	for v := range verbCodes {
		s |= action.Of(v)
	}
	return s
}

// --- the wiring -------------------------------------------------------------

// actionDeps is what startActions needs from serve; the rest is for tests.
type actionDeps struct {
	latest func() *server.Snapshot

	sw      actionSwitch
	dir     string // the data folder, for the action log
	cur     func() *services
	jr      *journal.Journal
	logf    func(level, format string, args ...any)
	refresh func(context.Context) bool // a look now, however recent the last (S22)
	// hold keeps the latest snapshot in place until its release is called
	// (server.Refresher.HoldEvidence); nil is a lock of the backend's own,
	// for tests without a refresher.
	hold func() (release func())
	// codes are the verbs' code; nil is the registered ones.
	codes map[action.Verb]verbCode
	// now, after, timing and notifier: time.Now, time.AfterFunc, the
	// spec's timings and the services' notifier when nil or zero.
	now      func() time.Time
	after    afterFunc
	timing   actionTiming
	notifier func() summarySender
}

// actionsWiring is what serve gives the server, and stops at shutdown.
type actionsWiring struct {
	// backend is nil while no verb is on, so POST /actions stays an
	// unknown path; the locked stub under lockdown (S4).
	backend action.Backend[*server.Snapshot]
	// limits are seeded from the action log (S14); nil while no verb is
	// on or under lockdown.
	limits *action.Limiter
	rt     *actionRuntime
	sw     actionSwitch
	path   string // the action log, for the start warning
	logErr error  // why the action log cannot be written, from its open
	logf   func(level, format string, args ...any)
}

// String gives "actionsWiring".
func (w *actionsWiring) String() string { return "actionsWiring" }

// GoString gives the same as String.
func (w *actionsWiring) GoString() string { return w.String() }

// Format gives the same as String for every verb and flag.
func (w *actionsWiring) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, w.String()) }

// LogValue gives the same as String in log/slog.
func (w *actionsWiring) LogValue() slog.Value { return slog.StringValue(w.String()) }

// startActions wires fix-it actions as d.sw says. While no verb is on it
// makes the recorder of the password forms' security events only. Under
// lockdown the backend is the stub, and the action log is not opened.
// Otherwise it opens the action log (a log that cannot be trusted is
// logged at start, and no action can run: Begin refuses, so the run
// answers 503), seeds the limits from it and makes the backend.
func startActions(d actionDeps) *actionsWiring {
	if d.logf == nil {
		d.logf = func(string, string, ...any) {}
	}
	if d.now == nil {
		d.now = time.Now
	}
	if d.after == nil {
		d.after = func(dur time.Duration, f func()) func() bool { return time.AfterFunc(dur, f).Stop }
	}
	if d.timing == (actionTiming{}) {
		d.timing = defaultActionTiming
	}
	if d.timing.closeWait <= 0 {
		d.timing.closeWait = defaultActionTiming.closeWait
	}
	if d.notifier == nil {
		cur := d.cur
		d.notifier = func() summarySender {
			if svc := cur(); svc != nil && svc.notifier != nil {
				return svc.notifier
			}
			return nil // never a typed nil
		}
	}
	if d.codes == nil {
		d.codes = verbCodes
	}
	rt := newActionRuntime(d)
	w := &actionsWiring{rt: rt, sw: d.sw, path: filepath.Join(d.dir, audit.MainFile), logf: d.logf}
	switch {
	case d.sw.verbs.Empty():
		return w
	case d.sw.lockdown:
		w.backend = lockedActions{}
		return w
	}
	log, err := audit.Open(d.dir, d.now)
	if log == nil {
		// Only a missing folder or clock fails this way; neither happens
		// in serve. Nothing can be recorded, so nothing may run.
		w.backend, w.logErr = lockedActions{why: unrecordedText}, err
		return w
	}
	w.logErr = err
	limits, lerr := action.NewLimiter(d.sw.budget, d.now)
	if lerr != nil {
		w.backend, w.logErr = lockedActions{why: unrecordedText}, errors.Join(err, lerr)
		return w
	}
	limits.Seed(log.Seed())
	codes := map[action.Verb]verbCode{}
	for v, c := range d.codes {
		if d.sw.verbs.Has(v) && c != nil {
			codes[v] = c
		}
	}
	w.limits = limits
	hold := d.hold
	if hold == nil {
		var mu sync.RWMutex
		hold = func() func() {
			mu.RLock()
			var once sync.Once
			return func() { once.Do(mu.RUnlock) }
		}
	}
	w.backend = &actionsBackend{actionRuntime: rt, sw: d.sw, codes: codes, log: log, limits: limits, latest: d.latest, hold: hold}
	return w
}

// securityEvent is the server's SecurityEvent (S19, S25): a wrong password
// on a fix-it action, or a session signed out after 3 wrong passwords on
// any password form, goes to the journal and the alert summary. Its text
// must be the event's fixed text; any other is refused by the journal and
// goes nowhere.
func (w *actionsWiring) securityEvent(key, text string) {
	w.rt.record(journal.Event{Time: w.rt.now(), Key: key, Kind: journal.KindAction, Status: journal.Warn, Text: text})
}

// close stops the follow-ups, the summary timer and the sends they
// started, and waits for them, briefly. Calling it again does nothing.
func (w *actionsWiring) close() { w.rt.close() }

// logStart says at start what the switch does (S3): a warning while a
// verb is on, naming what Queue Goblin may change and where each action is
// recorded; a warning under lockdown; a warning for each verb asked for
// that this Queue Goblin does not have; a note for a search budget without
// search; and an error when the action log cannot be trusted.
func (w *actionsWiring) logStart() {
	sw := w.sw
	if missing := sw.asked &^ sw.verbs; !missing.Empty() {
		w.logf("warn", "QUEUE_GOBLIN_ACTIONS names %s, which this version of Queue Goblin does not have yet: no fix-it button for %s.", listed(missing), them(missing))
	}
	switch {
	case sw.verbs.Empty():
	case sw.lockdown:
		w.logf("warn", "QUEUE_GOBLIN_ACTIONS is set (%s) but QUEUE_GOBLIN_UI_LOCKDOWN is on: no fix-it action can run, and Queue Goblin builds no writer.", listed(sw.verbs))
	default:
		w.logf("warn", "QUEUE_GOBLIN_ACTIONS is on (%s): Queue Goblin may %s when a signed-in admin confirms with the Queue Goblin password. Each action is recorded in %s.",
			listed(sw.verbs), mayDo(sw.verbs), w.path)
		if w.logErr != nil {
			w.logf("error", "%v", w.logErr)
		}
	}
	if sw.prerelease != "" {
		switch {
		case sw.lockdown || !(sw.verbs.Has(action.Queue) || sw.verbs.Has(action.Import)):
			w.logf("info", "QUEUE_GOBLIN_ACTIONS_PRERELEASE does nothing without queue or import in QUEUE_GOBLIN_ACTIONS")
		default:
			w.logf("warn", "QUEUE_GOBLIN_ACTIONS_PRERELEASE=%s: fix-it buttons also work on %s, a prerelease build tested in the lab. A prerelease can change without notice.", sw.prerelease, prereleaseRows(sw.prerelease))
		}
	}
	if !sw.verbs.Has(action.Search) && sw.budget != action.DefaultSearchBudget {
		w.logf("info", "QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET does nothing without search in QUEUE_GOBLIN_ACTIONS")
	}
}

// them is "it" for one verb, "them" for more.
func them(s action.Set) string {
	if len(s.List()) == 1 {
		return "it"
	}
	return "them"
}

// mayDo says what the verbs in s may change, in a fixed order: "remove
// downloads, blocklist releases and start searches".
func mayDo(s action.Set) string {
	words := map[action.Verb]string{
		action.Queue:    "remove downloads, blocklist releases",
		action.Search:   "start searches",
		action.Import:   "retry imports",
		action.Requests: "retry Seerr requests",
	}
	var parts []string
	for _, v := range s.List() {
		parts = append(parts, words[v])
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// --- the locked stub (S4) -------------------------------------------------

// The texts of the stub.
const (
	lockedText     = "Fix-it buttons are locked (QUEUE_GOBLIN_UI_LOCKDOWN). Nothing was sent."
	unrecordedText = "Queue Goblin could not write its action log, so it sent nothing."
)

// lockedActions is the backend under QUEUE_GOBLIN_UI_LOCKDOWN (S4), and when the
// action log cannot even be opened: it offers nothing and refuses every
// call, and never calls a commit. The server refuses a locked post at its
// step 3 before it gets here; this is the backstop.
type lockedActions struct{ why string }

func (l lockedActions) refusal() *action.Refusal {
	if l.why != "" {
		return action.Refuse(http.StatusServiceUnavailable, l.why)
	}
	return action.Refuse(http.StatusForbidden, lockedText)
}

// Offers offers nothing.
func (lockedActions) Offers(*server.Snapshot) action.Offers { return action.Offers{} }

// Preview refuses.
func (l lockedActions) Preview(context.Context, action.Target) (action.Plan, *action.Refusal) {
	return action.Plan{}, l.refusal()
}

// Run refuses, and never calls commit.
func (l lockedActions) Run(context.Context, action.Plan, action.Caller, action.Commit) action.Result {
	return l.refusal().Result()
}

// listed is the verbs in s as the start lines name them: "queue, search".
func listed(s action.Set) string { return strings.ReplaceAll(s.String(), ",", ", ") }
