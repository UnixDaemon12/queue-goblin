package main

// What the fix-it wiring does after a run, and the goroutines it starts:
// the journal entry and the alert summary with its timer (S19), the look
// in the background (S22), the command watch inside a run and the
// follow-ups (spec 3.0, S12, S21). Every goroutine is counted, stops at
// shutdown (close), and a follow-up also stops when its generation ends.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/audit"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// summarySender is the part of notify.Notifier the summary timer uses.
type summarySender interface {
	NextSummary() (time.Time, bool)
	Due() bool
	Send(ctx context.Context, events []journal.Event) error
}

// afterFunc is time.AfterFunc as the summary timer uses it.
type afterFunc func(d time.Duration, f func()) (stop func() bool)

// actionTiming is the spec's timings; tests shorten them.
type actionTiming struct {
	// watchEvery and watchFor: a command is polled inside the run every
	// 2 s for up to 20 s (spec 3.0).
	watchEvery, watchFor time.Duration
	// followEvery and followFor: a follow-up polls every 10 s for up to 5
	// minutes (S12).
	followEvery, followFor time.Duration
	// refreshRetry is the wait before asking again for a look that could
	// not start because one was running (S22).
	refreshRetry time.Duration
	// minSummaryWait is the shortest wait the summary timer sets, so a
	// clock that disagrees by a moment cannot make it spin.
	minSummaryWait time.Duration
	// closeWait is how long close waits for the goroutines, within serve's
	// 25 s for background work at a stop.
	closeWait time.Duration
}

var defaultActionTiming = actionTiming{watchEvery: 2 * time.Second, watchFor: 20 * time.Second,
	followEvery: 10 * time.Second, followFor: 5 * time.Minute, refreshRetry: 2 * time.Second, minSummaryWait: time.Second, closeWait: 10 * time.Second}

// The deadlines of the work the runtime starts.
const (
	alertDeadline = 20 * time.Second // a send to the alert destination
	lookDeadline  = 60 * time.Second // the look after a run, as after a save
	checkDeadline = 15 * time.Second // one follow-up read
)

// actionRuntime holds what the wiring shares with the server's password
// forms (the security events) and the backend: the records, the summary
// timer, the look after a run, and every goroutine they start.
type actionRuntime struct {
	cur      func() *services
	jr       *journal.Journal
	logf     func(level, format string, args ...any)
	refresh  func(context.Context) bool
	now      func() time.Time
	notifier func() summarySender
	after    afterFunc
	timing   actionTiming

	ctx    context.Context // ends at close
	cancel context.CancelFunc
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
	// running counts the goroutines alive; follows counts the follow-ups.
	running atomic.Int32
	follows atomic.Int32

	// looking is 0 when no look after a run is pending, 1 while one runs,
	// 2 while one runs and another is wanted after it.
	looking atomic.Int32

	// The summary timer: at most one pending (stop), set again when the
	// generation it was set under ends (gen).
	sumMu   sync.Mutex
	sumStop func() bool
	sumGen  *generation
}

func newActionRuntime(d actionDeps) *actionRuntime {
	ctx, cancel := context.WithCancel(context.Background())
	return &actionRuntime{cur: d.cur, jr: d.jr, logf: d.logf, refresh: d.refresh, now: d.now, notifier: d.notifier,
		after: d.after, timing: d.timing, ctx: ctx, cancel: cancel}
}

// String gives "actionRuntime".
func (rt *actionRuntime) String() string { return "actionRuntime" }

// GoString gives the same as String.
func (rt *actionRuntime) GoString() string { return rt.String() }

// Format gives the same as String for every verb and flag.
func (rt *actionRuntime) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, rt.String()) }

// LogValue gives the same as String in log/slog.
func (rt *actionRuntime) LogValue() slog.Value { return slog.StringValue(rt.String()) }

// spawn runs f on its own goroutine, counted, unless the runtime is
// closed; it reports whether f will run.
func (rt *actionRuntime) spawn(f func()) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed {
		return false
	}
	rt.wg.Add(1)
	rt.running.Add(1)
	go func() {
		defer rt.wg.Done()
		defer rt.running.Add(-1)
		f()
	}()
	return true
}

// close ends the runtime once: nothing new starts, the summary timer
// stops, every goroutine's context ends, and close waits for them, at
// most timing.closeWait.
func (rt *actionRuntime) close() {
	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	rt.closed = true
	rt.mu.Unlock()
	rt.cancel()
	rt.sumMu.Lock()
	if rt.sumStop != nil {
		rt.sumStop()
		rt.sumStop = nil
	}
	rt.sumMu.Unlock()
	done := make(chan struct{})
	go func() { rt.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(rt.timing.closeWait):
		rt.logf("warn", "stopped without waiting any longer for the fix-it follow-ups")
	}
}

// --- records and alerts (S19) ------------------------------------------------

// record puts e in the journal and, when that took it, in the alert
// summary: the notifier counts it, sends the summary when one is due, and
// the summary timer waits for the next one otherwise. The journal refuses
// anything but a fix-it event with its fixed key (and, for the two
// security events, their fixed text); a refused event goes nowhere.
func (rt *actionRuntime) record(e journal.Event) {
	if rt.jr == nil {
		return
	}
	if err := rt.jr.Record(e); err != nil {
		rt.logf("warn", "a fix-it event was not recorded (%v)", err)
		return
	}
	n := rt.notifier()
	if n == nil {
		return
	}
	rt.spawn(func() {
		ctx, cancel := context.WithTimeout(rt.ctx, alertDeadline)
		defer cancel()
		if err := n.Send(ctx, []journal.Event{e}); err != nil {
			rt.logf("warn", "%s", strings.ReplaceAll(redact.Error(err), "\n", "; "))
		}
		rt.armSummary()
	})
}

// armSummary sets the summary timer when a summary waits and none is set:
// for the moment the next one may go out (NextSummary), at least
// minSummaryWait from now. So an action reaches an alert within an hour
// whatever QUEUE_GOBLIN_REFRESH is (S19). The timer is set again when the
// current generation ends, as a new notifier may be due sooner.
func (rt *actionRuntime) armSummary() {
	n := rt.notifier()
	if n == nil {
		return
	}
	at, waiting := n.NextSummary()
	if !waiting {
		return
	}
	rt.mu.Lock()
	closed := rt.closed
	rt.mu.Unlock()
	if closed {
		return
	}
	rt.sumMu.Lock()
	defer rt.sumMu.Unlock()
	if rt.sumStop != nil {
		return // at most one pending
	}
	wait := max(at.Sub(rt.now()), rt.timing.minSummaryWait)
	rt.sumStop = rt.after(wait, rt.fireSummary)
	if svc := rt.cur(); svc != nil && svc.life != rt.sumGen && svc.life.onEnd(rt.rearmSummary) {
		rt.sumGen = svc.life
	}
}

// fireSummary is the timer's end: the summary goes out when it is due,
// then the timer is set again if one still waits (a destination that
// refused waits out its pause).
func (rt *actionRuntime) fireSummary() {
	rt.sumMu.Lock()
	rt.sumStop = nil
	rt.sumMu.Unlock()
	rt.spawn(func() {
		if n := rt.notifier(); n != nil && n.Due() {
			ctx, cancel := context.WithTimeout(rt.ctx, alertDeadline)
			err := n.Send(ctx, nil)
			cancel()
			if err != nil {
				rt.logf("warn", "%s", strings.ReplaceAll(redact.Error(err), "\n", "; "))
			}
		}
		rt.armSummary()
	})
}

// rearmSummary stops the pending timer and sets it again for the current
// notifier: the generation it was set under ended (a Settings save).
func (rt *actionRuntime) rearmSummary() {
	rt.sumMu.Lock()
	if rt.sumStop != nil {
		rt.sumStop()
		rt.sumStop = nil
	}
	rt.sumGen = nil
	rt.sumMu.Unlock()
	rt.armSummary()
}

// --- the look after a run (S22) ----------------------------------------------

// refreshSoon starts a look in the background, so the page the run lands
// on and the journal show the change as soon as it finishes. At most one
// runs; a run while one does asks for one more after it. A look that could
// not start because another was running (it may have read the apps before
// the write) is asked for again.
func (rt *actionRuntime) refreshSoon() {
	if rt.refresh == nil {
		return
	}
	for {
		switch state := rt.looking.Load(); state {
		case 0:
			if !rt.looking.CompareAndSwap(0, 1) {
				continue
			}
			if !rt.spawn(rt.lookLoop) {
				rt.looking.Store(0)
			}
			return
		case 1:
			if rt.looking.CompareAndSwap(1, 2) {
				return
			}
		default:
			return
		}
	}
}

func (rt *actionRuntime) lookLoop() {
	for {
		ctx, cancel := context.WithTimeout(rt.ctx, lookDeadline)
		for !rt.refresh(ctx) && ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(rt.timing.refreshRetry):
			}
		}
		cancel()
		switch {
		case rt.ctx.Err() != nil:
			rt.looking.Store(0)
			return
		case rt.looking.CompareAndSwap(1, 0):
			return
		}
		rt.looking.Store(1) // it was 2: a run asked for one more look
	}
}

// --- follow-ups (spec 3.0, S12, S21) ----------------------------------------

// followCheck is one follow-up read: what it found, and whether that is
// the end.
type followCheck func(ctx context.Context) (audit.Followup, bool)

// followups is how many follow-ups run now.
func (rt *actionRuntime) followups() int { return int(rt.follows.Load()) }

// follow polls check for act until it reports the end, for up to
// followFor, then records timeout. It takes one of the limits' 4 slots,
// or none and says so; it is bound to svc's generation: when that ends it
// stops and records "Not checked: Queue Goblin's settings changed.", so the old
// key never goes on to the old address. At shutdown it stops and records
// nothing.
func (b *actionsBackend) follow(svc *services, act *audit.Action, verb action.Verb, check followCheck, timeout audit.Followup) {
	if check == nil || svc == nil || svc.life == nil {
		return
	}
	stop, ok := b.limits.StartPoller()
	if !ok {
		b.logf("info", "action %s: no follow-up, %d are running already; see the app for the result", act.ID(), action.MaxPollers)
		return
	}
	b.follows.Add(1)
	if !b.spawn(func() {
		defer stop()
		defer b.follows.Add(-1)
		b.poll(svc.life, act, verb, check, timeout)
	}) {
		b.follows.Add(-1)
		stop()
	}
}

func (b *actionsBackend) poll(life *generation, act *audit.Action, verb action.Verb, check followCheck, timeout audit.Followup) {
	ctx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	defer context.AfterFunc(life.ctx, cancel)()
	tick := time.NewTicker(b.timing.followEvery)
	defer tick.Stop()
	limit := time.NewTimer(b.timing.followFor)
	defer limit.Stop()
	notChecked := audit.Followup{Note: audit.NoteNotChecked, App: timeout.App}
	for {
		select {
		case <-ctx.Done():
			if life.ctx.Err() != nil && b.ctx.Err() == nil {
				b.followed(act, verb, notChecked)
			}
			return
		case <-limit.C:
			b.followed(act, verb, timeout)
			return
		case <-tick.C:
		}
		if cur := b.cur(); cur == nil || cur.life != life {
			b.followed(act, verb, notChecked)
			return
		}
		f, done, failed := b.checkOnce(ctx, check)
		if failed {
			b.logf("error", "action %s: its follow-up failed unexpectedly; see the app for the result", act.ID())
			return
		}
		switch {
		case life.ctx.Err() != nil && b.ctx.Err() == nil:
			b.followed(act, verb, notChecked)
			return
		case ctx.Err() != nil:
			return
		case done && f.Note == 0:
			b.logf("info", "action %s: the follow-up stopped: Queue Goblin can no longer read the result", act.ID())
			return
		case done:
			b.followed(act, verb, f)
			return
		}
	}
}

// checkOnce is one follow-up read, at most checkDeadline. A verb's read
// that fails unexpectedly (a panic) reports failed, and Queue Goblin keeps
// serving: it runs on a goroutine of its own, where nothing else would
// recover it.
func (b *actionsBackend) checkOnce(ctx context.Context, check followCheck) (f audit.Followup, done, failed bool) {
	defer func() {
		if p := recover(); p != nil {
			f, done, failed = audit.Followup{}, true, true
		}
	}()
	cctx, cancel := context.WithTimeout(ctx, checkDeadline)
	defer cancel()
	f, done = check(cctx)
	return f, done, false
}

// followed records what a follow-up found: its record (S16), the journal
// entry and alert when the news is bad (S19), its log line, and the ids it
// saw (S12).
func (b *actionsBackend) followed(act *audit.Action, verb action.Verb, f audit.Followup) {
	if err := act.Followup(f); err != nil {
		b.logf("error", "action %s: its follow-up record could not be written (%v)", act.ID(), err)
	}
	if e, bad := act.FollowupEvent(f); bad {
		b.record(e)
	}
	b.logf("info", "%s", act.FollowupLine(f))
	if len(f.Items) > 0 {
		b.limits.Remember(verb, f.Items...)
	}
}

// commandCheck is the follow-up of a command: its state, read only through
// w.CommandStatus, which answers only ids w made in the last hour and
// refuses any other before a request (S15). It ends when the command has
// (NoteFinished, or NoteNotFinished when it did not succeed), and with no
// note when w refuses the id; a read that fails is tried again.
func commandCheck(w *arr.Writer, id int, app action.App) followCheck {
	return func(ctx context.Context) (audit.Followup, bool) {
		p, err := w.CommandStatus(ctx, id)
		var we *arr.WriteError
		switch {
		case errors.As(err, &we) && we.Kind == arr.WriteRefused:
			return audit.Followup{}, true
		case err != nil || !p.Done():
			return audit.Followup{}, false
		case commandWentWell(p):
			return audit.Followup{Note: audit.NoteFinished, App: app}, true
		}
		return audit.Followup{Note: audit.NoteNotFinished, App: app}, true
	}
}

// afterSuccessfulCommand chains one custom verification into the existing
// bounded poller. A successful command is not proof that its items changed.
// Failures and unreadable command IDs end without invoking the second read.
// The custom check owns its earliest-check time (for example the import delay).
func afterSuccessfulCommand(command, next followCheck) followCheck {
	commandDone := false
	return func(ctx context.Context) (audit.Followup, bool) {
		if ctx.Err() != nil {
			return audit.Followup{}, true
		}
		if !commandDone {
			f, done := command(ctx)
			if !done || f.Note != audit.NoteFinished {
				return f, done
			}
			commandDone = true
		}
		if ctx.Err() != nil {
			return audit.Followup{}, true
		}
		return next(ctx)
	}
}

// watch polls a command inside the run (spec 3.0), every watchEvery for up
// to watchFor and never past ctx, through w.CommandStatus only. It gives
// the command's last state and whether it has ended.
func (b *actionsBackend) watch(ctx context.Context, w *arr.Writer, id int) (arr.CommandProgress, bool) {
	tick := time.NewTicker(b.timing.watchEvery)
	defer tick.Stop()
	limit := time.NewTimer(b.timing.watchFor)
	defer limit.Stop()
	var last arr.CommandProgress
	for {
		select {
		case <-ctx.Done():
			return last, false
		case <-limit.C:
			return last, false
		case <-tick.C:
		}
		if ctx.Err() != nil {
			return last, false
		}
		p, err := w.CommandStatus(ctx, id)
		var we *arr.WriteError
		switch {
		case errors.As(err, &we) && we.Kind == arr.WriteRefused:
			return last, false
		case err != nil:
			continue
		}
		last = p
		if p.Done() {
			return p, true
		}
	}
}
